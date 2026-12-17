package operation

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"hiops/internal/agentproto"
)

type registeredOperation struct {
	Application string            `json:"application"`
	Environment string            `json:"environment"`
	User        string            `json:"executeUser"`
	Digest      string            `json:"sha256"`
	Type        string            `json:"scriptType"`
	File        string            `json:"file"`
	Parameters  map[string]string `json:"parameters"`
}

func readOperationFile(name string, limit int64) ([]byte, error) {
	return readLocalOperationFile(name, limit, false)
}

func readLocalOperationFile(name string, limit int64, trusted bool) ([]byte, error) {
	if !filepath.IsAbs(name) {
		return nil, basicFileError("节点未配置对应的本地运维文件")
	}
	flags := os.O_RDONLY | syscall.O_NONBLOCK
	if trusted {
		flags |= syscall.O_NOFOLLOW
	}
	f, e := os.OpenFile(name, flags, 0)
	if e != nil {
		return nil, basicFileError("无法读取已登记的运维文件")
	}
	defer f.Close()
	info, e := f.Stat()
	if e != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0022 != 0 || info.Size() > limit {
		return nil, basicFileError("本地运维文件的类型、权限或大小无效")
	}
	if trusted {
		identity, ok := info.Sys().(*syscall.Stat_t)
		if !ok || identity.Uid != 0 && identity.Uid != uint32(os.Geteuid()) {
			return nil, basicFileError("本地运维文件必须由系统管理员或节点服务账号所有")
		}
	}
	data, e := io.ReadAll(io.LimitReader(f, limit+1))
	if e != nil || int64(len(data)) > limit {
		return nil, basicFileError("本地运维文件读取失败")
	}
	return data, nil
}

var operationParam = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]{0,63}$`)

// Keep registered script output small while always draining both process streams.
type basicOutput struct{ data bytes.Buffer }

func (w *basicOutput) Write(p []byte) (int, error) {
	if left := 7900 - w.data.Len(); left > 0 {
		_, _ = w.data.Write(p[:min(len(p), left)])
	}
	return len(p), nil
}

func (a *agent) RunRegisteredOperation(ctx context.Context, w *agentproto.OperationWork) (string, error) {
	out, _, err := a.runRegisteredOperation(ctx, w)
	return out, err
}

func (a *agent) runRegisteredOperation(ctx context.Context, w *agentproto.OperationWork) (string, *int, error) {
	var (
		execUser    string
		scriptType  string
		paramRules  map[string]string
		workDirFile string
		source      []byte
	)
	// Always consult the platform-signed script registry first (enforcing revocations
	// and post-import legacy file disablement). OperationsFile fallback is retained
	// solely as a pre-import compatibility switch scheduled for removal in P8-01.
	signed, signedSrc, allowLegacy, e := a.resolveSignedScriptPolicy(ctx, w.Application, w.Environment, w.User, w.ScriptType, w.ScriptDigest, a.Opts.OperationsFile != "")
	if e != nil {
		return "", nil, e
	}
	if signed != nil {
		// B01: If a newer product version bumped param_rules on the same script SHA-256,
		// refresh the signed script registry once before rejecting on parameter-key mismatch.
		if !paramKeysMatch(w.Parameters, signed.Parameters) && a.Base != "" && a.HTTP != nil && a.signedScriptCachePath() != "" {
			if syncErr := a.SyncScriptRegistry(ctx); syncErr == nil && a.HasSignedScriptCache() {
				if reg, lerr := a.loadSignedScriptRegistry(); lerr == nil {
					if slices.Contains(reg.RevokedDigests, w.ScriptDigest) {
						return "", nil, basicFileError("该脚本已在平台撤销，节点拒绝执行")
					}
					if refreshed, refreshedSrc, ferr := findSignedScriptInBundle(reg, w.Application, w.Environment, w.User, w.ScriptType, w.ScriptDigest); ferr == nil && refreshed != nil {
						signed = refreshed
						signedSrc = refreshedSrc
					}
				}
			}
		}
		execUser = signed.ExecuteUser
		if execUser == "" {
			execUser = w.User
		}
		if e := checkBasicFileIdentity(execUser, ""); e != nil {
			return "", nil, e
		}
		scriptType = signed.ScriptType
		paramRules = signed.Parameters
		workDirFile = filepath.Join(a.Opts.Root, "script")
		source = signedSrc
	} else if allowLegacy && a.Opts.OperationsFile != "" {
		file, e := readOperationFile(a.Opts.OperationsFile, 512<<10)
		if e != nil {
			return "", nil, e
		}
		var entries []registeredOperation
		decoder := json.NewDecoder(bytes.NewReader(file))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&entries) != nil || decoder.Decode(new(any)) != io.EOF || len(entries) > 256 {
			return "", nil, basicFileError("节点运维命令登记格式错误")
		}
		var entry *registeredOperation
		for i := range entries {
			row := &entries[i]
			if row.Application == w.Application && row.Environment == w.Environment && row.User == w.User && row.Type == w.ScriptType && row.Digest == w.ScriptDigest {
				if entry != nil {
					return "", nil, basicFileError("节点存在重复的运维命令登记")
				}
				entry = row
			}
		}
		if entry == nil {
			return "", nil, basicFileError("节点未登记对应环境、执行账号与已批准脚本摘要")
		}
		if e := checkBasicFileIdentity(entry.User, ""); e != nil {
			return "", nil, e
		}
		src, e := verifiedOperationSource(entry, 64<<10, false)
		if e != nil {
			return "", nil, e
		}
		scriptType = entry.Type
		paramRules = entry.Parameters
		workDirFile = entry.File
		source = src
	}
	if source == nil {
		return "", nil, basicFileError("节点未登记对应环境、执行账号与已批准脚本摘要")
	}
	var interpreter string
	var arguments []string
	switch scriptType {
	case "shell", "sh":
		interpreter, arguments = "/bin/sh", []string{"-s"}
	case "python", "python3":
		interpreter, arguments = "/usr/bin/python3", []string{"-I", "-"}
	default:
		return "", nil, basicFileError("节点未登记该脚本类型")
	}
	if len(w.Parameters) != len(paramRules) {
		return "", nil, basicFileError("运维脚本参数与节点登记不符")
	}
	var keys []string
	for key := range paramRules {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	env := []string{"PATH=/usr/bin:/bin", "LC_ALL=C"}
	for _, key := range keys {
		value, ok := w.Parameters[key]
		expression := paramRules[key]
		if !ok || len(expression) == 0 || len(expression) > 256 || !operationParam.MatchString(key) || len(value) > 2048 || reservedEnvKey(key) {
			return "", nil, basicFileError("运维脚本参数与节点登记不符")
		}
		valid, e := regexp.Compile("^(?:" + expression + ")$")
		if e != nil || !valid.MatchString(value) {
			return "", nil, basicFileError("参数值不符合已登记格式")
		}
		env = append(env, key+"="+value)
	}
	cmd, waitDone := registeredOperationCommandWithGrace(ctx, workDirFile, source, env, interpreter, arguments...)
	var output basicOutput
	cmd.Stdout = &output
	cmd.Stderr = &output
	runErr := cmd.Run()
	close(waitDone)
	if runErr != nil {
		message := strings.TrimSpace(strings.ToValidUTF8(output.data.String(), ""))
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
		if interpreter == "/usr/bin/python3" && errors.Is(runErr, os.ErrNotExist) {
			return "", nil, basicFileError("节点受限环境缺少 /usr/bin/python3 解释器")
		}
		return "", exitCode, basicFileError("节点运维脚本未成功退出")
	}
	var exitCode *int
	if cmd.ProcessState != nil && cmd.ProcessState.Exited() {
		if code := cmd.ProcessState.ExitCode(); code == 0 {
			exitCode = &code
		}
	}
	return strings.TrimSpace(strings.ToValidUTF8(output.data.String(), "")), exitCode, nil
}

func verifiedOperationSource(entry *registeredOperation, limit int64, trusted bool) ([]byte, error) {
	source, err := readLocalOperationFile(entry.File, limit, trusted)
	if err != nil {
		return nil, err
	}
	digest := sha256.Sum256(source)
	if hex.EncodeToString(digest[:]) != entry.Digest {
		return nil, basicFileError("本地运维文件与登记摘要不符")
	}
	return source, nil
}

func registeredOperationCommand(ctx context.Context, file string, source []byte, env []string, interpreter string, arguments ...string) *exec.Cmd {
	cmd, _ := registeredOperationCommandWithGrace(ctx, file, source, env, interpreter, arguments...)
	return cmd
}

// registeredOperationCommandWithGrace launches the script in its own process group and,
// on context cancellation/timeout, sends SIGTERM to the entire process group first and
// escalates to SIGKILL after 10 seconds if any process in the group survives (B20).
func registeredOperationCommandWithGrace(ctx context.Context, file string, source []byte, env []string, interpreter string, arguments ...string) (*exec.Cmd, chan struct{}) {
	done := make(chan struct{})
	cmd := exec.CommandContext(ctx, interpreter, arguments...)
	// Only the verified local file is interpreted. Request values are separate
	// environment entries and are never appended to the script or its command line.
	cmd.Stdin = bytes.NewReader(source)
	cmd.Env = env
	cmd.Dir = filepath.Dir(file)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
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
	return cmd, done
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

func reservedEnvKey(key string) bool {
	switch key {
	case "PATH", "IFS", "ENV", "BASH_ENV", "SHELLOPTS", "BASHOPTS", "CDPATH", "GCONV_PATH", "LC_ALL", "LANG", "LOCPATH", "NLSPATH", "TMPDIR":
		return true
	}
	return strings.HasPrefix(key, "LD_") || strings.HasPrefix(key, "PYTHON")
}
