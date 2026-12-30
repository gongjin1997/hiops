package operation

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"hiops/internal/agentproto"
)

func readLocalOperationFile(name string, limit int64) ([]byte, error) {
	if !filepath.IsAbs(name) {
		return nil, basicFileError("节点未配置对应的本地运维文件")
	}
	f, e := os.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if e != nil {
		return nil, basicFileError("无法读取已登记的运维文件")
	}
	defer f.Close()
	info, e := f.Stat()
	if e != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0022 != 0 || info.Size() > limit {
		return nil, basicFileError("本地运维文件的类型、权限或大小无效")
	}
	data, e := io.ReadAll(io.LimitReader(f, limit+1))
	if e != nil || int64(len(data)) > limit {
		return nil, basicFileError("本地运维文件读取失败")
	}
	return data, nil
}

// 脚本输出只留开头和结尾，两条输出流始终读完。失败的原因多在最后几行，输出再长也不能丢。
const (
	basicOutputHead = 1900
	basicOutputTail = 5900
)

type basicOutput struct {
	head, tail []byte
	total      int
}

func (w *basicOutput) Write(p []byte) (int, error) {
	n := len(p)
	w.total += n
	if left := basicOutputHead - len(w.head); left > 0 {
		take := min(len(p), left)
		w.head, p = append(w.head, p[:take]...), p[take:]
	}
	w.tail = append(w.tail, p[max(0, len(p)-basicOutputTail):]...)
	if over := len(w.tail) - basicOutputTail; over > basicOutputTail {
		w.tail = append(w.tail[:0], w.tail[over:]...)
	}
	return n, nil
}

func (w *basicOutput) String() string {
	tail := w.tail[max(0, len(w.tail)-basicOutputTail):]
	text := string(w.head)
	if cut := w.total - len(w.head) - len(tail); cut > 0 {
		text += fmt.Sprintf("\n…（中间省略 %d 字节）…\n", cut)
	}
	return strings.TrimSpace(strings.ToValidUTF8(text+string(tail), ""))
}

func (a *Runner) RunRegisteredOperationForTest(ctx context.Context, w *agentproto.OperationWork) (string, error) {
	out, _, err := a.runRegisteredOperation(ctx, w)
	return out, err
}

func (a *Runner) runRegisteredOperation(ctx context.Context, w *agentproto.OperationWork) (string, *int, error) {
	signed, source, e := a.resolveSignedScript(ctx, w.Environment, w.User, w.ScriptType, w.ScriptDigest)
	if e != nil {
		return "", nil, e
	}
	// B01: If a newer product version bumped param_rules on the same script SHA-256,
	// refresh the signed script registry once before rejecting on parameter-key mismatch.
	if !paramKeysMatch(w.Parameters, signed.Parameters) && a.Base != "" && a.HTTP != nil && a.signedScriptCachePath() != "" {
		if syncErr := a.SyncScriptRegistry(ctx); syncErr == nil && a.HasSignedScriptCache() {
			if reg, lerr := a.loadSignedScriptRegistry(); lerr == nil {
				if slices.Contains(reg.RevokedDigests, w.ScriptDigest) {
					return "", nil, basicFileError("该脚本已在平台撤销，节点拒绝执行")
				}
				if refreshed, refreshedSrc, ferr := findSignedScriptInBundle(reg, w.Environment, w.User, w.ScriptType, w.ScriptDigest); ferr == nil && refreshed != nil {
					signed, source = refreshed, refreshedSrc
				}
			}
		}
	}
	cmd, message, runErr := a.runScript(ctx, signed, source, w.User, w.Parameters)
	if cmd == nil {
		return "", nil, runErr
	}
	if runErr != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return "", nil, basicFileError(fmt.Sprintf("脚本执行超时（%d 秒）", w.Timeout))
		}
		if errors.Is(ctx.Err(), context.Canceled) {
			if message != "" {
				return "节点作业已取消：" + message, nil, errBasicOperationCanceled
			}
			return "节点作业已取消", nil, errBasicOperationCanceled
		}
		var exitCode *int
		var exitErr *exec.ExitError
		if errors.As(runErr, &exitErr) && exitErr.ProcessState != nil && exitErr.ProcessState.Exited() {
			if code := exitErr.ExitCode(); code > 0 && code <= 255 {
				exitCode = &code
			}
		}
		if message != "" {
			return "", exitCode, basicFileError("节点运维脚本失败 " + message)
		}
		if cmd.Path == "/usr/bin/python3" && errors.Is(runErr, os.ErrNotExist) {
			return "", nil, basicFileError("节点受限环境缺少 /usr/bin/python3 解释器")
		}
		return "", exitCode, basicFileError("节点运维脚本未成功退出")
	}
	if cmd.ProcessState == nil || !cmd.ProcessState.Exited() || cmd.ProcessState.ExitCode() != 0 {
		return "", nil, basicFileError("未收到脚本正常退出的结果")
	}
	code := cmd.ProcessState.ExitCode()
	return message, &code, nil
}

// Both operations and service checks run a registered script. A nil command
// means the inputs were rejected before execution. Callers interpret exit codes.
func (a *Runner) runScript(ctx context.Context, signed *agentproto.SignedScriptEntry, source []byte, user string, values map[string]string) (*exec.Cmd, string, error) {
	var interpreter string
	var arguments []string
	switch signed.ScriptType {
	case "shell", "sh":
		interpreter, arguments = "/bin/sh", []string{"-s"}
	case "python", "python3":
		interpreter, arguments = "/usr/bin/python3", []string{"-I", "-"}
	default:
		return nil, "", basicFileError("节点未登记该脚本类型")
	}
	if len(values) != len(signed.Parameters) {
		return nil, "", basicFileError("脚本参数与节点登记不符")
	}
	env := []string{"PATH=/usr/bin:/bin", "LC_ALL=C"}
	for _, key := range slices.Sorted(maps.Keys(signed.Parameters)) {
		value, ok := values[key]
		rule, err := agentproto.CompileScriptParamRule(key, signed.Parameters[key])
		if !ok || err != nil || !agentproto.ValidScriptParamValue(value) {
			return nil, "", basicFileError("脚本参数与节点登记不符")
		}
		if !rule.MatchString(value) {
			return nil, "", basicFileError("脚本参数值不符合已登记格式")
		}
		env = append(env, key+"="+value)
	}
	done := make(chan struct{})
	cmd := exec.CommandContext(ctx, interpreter, arguments...)
	// Only the verified local file is interpreted. Request values are separate
	// environment entries and are never appended to the script or its command line.
	cmd.Stdin = bytes.NewReader(source)
	cmd.Env = env
	cmd.Dir = filepath.Clean(a.Opts.Root)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := setScriptIdentity(cmd, cmp.Or(signed.ExecuteUser, user)); err != nil {
		return nil, "", err
	}
	// Give the process group ten seconds to exit. Stop the timer when Run returns.
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return os.ErrProcessDone
		}
		pid := cmd.Process.Pid
		e := syscall.Kill(-pid, syscall.SIGTERM)
		if errors.Is(e, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		go func() {
			timer := time.NewTimer(10 * time.Second)
			defer timer.Stop()
			select {
			case <-done:
			case <-timer.C:
				_ = syscall.Kill(-pid, syscall.SIGKILL)
			}
		}()
		return e
	}
	cmd.WaitDelay = 12 * time.Second
	var output basicOutput
	cmd.Stdout, cmd.Stderr = &output, &output
	err := cmd.Run()
	close(done)
	return cmd, output.String(), err
}

func paramKeysMatch(got map[string]string, rules map[string]string) bool {
	if len(got) != len(rules) {
		return false
	}
	for k := range rules {
		if _, ok := got[k]; !ok {
			return false
		}
	}
	return true
}
