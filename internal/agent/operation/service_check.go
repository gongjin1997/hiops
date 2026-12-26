package operation

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"hiops/internal/agentproto"
)

const (
	maxNodeHTTPCheckBodyBytes = 256 << 10
	maxNodeHTTPCheckRedirects = 3
)

func (a *Runner) RunServiceCheck(ctx context.Context, w *agentproto.OperationWork) agentproto.OperationResult {
	spec := w.ServiceCheck
	if spec == nil {
		return agentproto.OperationResult{
			Success: false,
			Message: "缺少服务检查配置",
		}
	}
	res := &agentproto.ServiceCheckResult{
		CheckID:   spec.CheckID,
		CheckType: spec.CheckType,
		Verdict:   agentproto.CheckVerdictFailed,
	}
	if w.Kind != "check" || !spec.Valid() {
		res.Message = "节点服务检查任务参数无效"
		return agentproto.OperationResult{Success: false, Message: res.Message, ServiceCheck: res}
	}
	if !spec.Deadline.IsZero() && !time.Now().Before(spec.Deadline) {
		res.Verdict = agentproto.CheckVerdictTimeout
		res.Message = "节点服务检查任务已超过截止时间"
		return agentproto.OperationResult{Success: false, Message: res.Message, ServiceCheck: res}
	}

	checkCtx := ctx
	var cancel context.CancelFunc
	if !spec.Deadline.IsZero() {
		checkCtx, cancel = context.WithDeadline(checkCtx, spec.Deadline)
		defer cancel()
	}
	timeoutSec := spec.TimeoutSeconds
	if timeoutSec <= 0 {
		timeoutSec = 10
	}
	if w.Timeout > 0 && timeoutSec > w.Timeout {
		timeoutSec = w.Timeout
	}
	checkCtx, cancelTimeout := context.WithTimeout(checkCtx, time.Duration(timeoutSec)*time.Second)
	defer cancelTimeout()

	started := time.Now()
	switch spec.CheckType {
	case "http":
		runNodeHTTPCheck(checkCtx, spec, res)
	case "tcp":
		runNodeTCPCheck(checkCtx, spec, res)
	case "process":
		RunNodeProcessCheck(checkCtx, "/proc", spec, res)
	case "script":
		a.runNodeScriptCheck(checkCtx, w, spec, res)
	case "file":
		a.runNodeFileCheck(checkCtx, w, spec, res)
	default:
		res.Verdict = agentproto.CheckVerdictFailed
		res.Message = "不支持的节点检查类型"
	}
	res.DurationMS = time.Since(started).Milliseconds()
	if res.DurationMS < 0 {
		res.DurationMS = 0
	}
	res.Message = truncateCheckMessage(res.Message)
	return agentproto.OperationResult{
		Success:      res.Verdict == agentproto.CheckVerdictPassed,
		Message:      res.Message,
		ServiceCheck: res,
	}
}

func truncateCheckMessage(msg string) string {
	msg = strings.TrimSpace(strings.ToValidUTF8(msg, ""))
	msg = strings.ReplaceAll(msg, "\x00", "")
	if len(msg) > 4000 {
		msg = msg[:4000]
	}
	return msg
}

func isTimeoutError(ctx context.Context, err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

func runNodeHTTPCheck(ctx context.Context, spec *agentproto.ServiceCheckWork, res *agentproto.ServiceCheckResult) {
	u, err := url.Parse(spec.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || strings.TrimSpace(u.Hostname()) == "" {
		res.Verdict = agentproto.CheckVerdictFailed
		res.Message = "HTTP 检查目标地址无效"
		return
	}
	method := spec.Method
	if method == "" {
		method = http.MethodGet
	}
	req, err := http.NewRequestWithContext(ctx, method, spec.URL, nil)
	if err != nil {
		res.Verdict = agentproto.CheckVerdictFailed
		res.Message = "构造 HTTP 检查请求失败"
		return
	}
	for k, v := range spec.Headers {
		if strings.TrimSpace(k) != "" {
			req.Header.Set(k, v)
		}
	}
	client := &http.Client{
		Transport: &http.Transport{
			DisableKeepAlives: true,
		},
		CheckRedirect: func(r *http.Request, via []*http.Request) error {
			if len(via) >= maxNodeHTTPCheckRedirects {
				return errors.New("HTTP 重定向次数超过限制")
			}
			if r.URL.Scheme != "http" && r.URL.Scheme != "https" {
				return errors.New("HTTP 重定向协议不受支持")
			}
			return nil
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		if isTimeoutError(ctx, err) {
			res.Verdict = agentproto.CheckVerdictTimeout
			res.Message = "HTTP 检查超时"
		} else {
			res.Verdict = agentproto.CheckVerdictFailed
			res.Message = fmt.Sprintf("HTTP 请求失败：%v", err)
		}
		return
	}
	defer resp.Body.Close()
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxNodeHTTPCheckBodyBytes))
	if readErr != nil {
		if isTimeoutError(ctx, readErr) {
			res.Verdict = agentproto.CheckVerdictTimeout
			res.Message = "读取 HTTP 响应体超时"
		} else {
			res.Verdict = agentproto.CheckVerdictFailed
			res.Message = fmt.Sprintf("读取 HTTP 响应体失败：%v", readErr)
		}
		return
	}
	res.StatusCode = resp.StatusCode
	minCode, maxCode := spec.ExpectStatusMin, spec.ExpectStatusMax
	if minCode == 0 && maxCode == 0 {
		minCode, maxCode = 200, 399
	} else if maxCode == 0 {
		maxCode = minCode
	}
	if resp.StatusCode < minCode || resp.StatusCode > maxCode {
		res.Verdict = agentproto.CheckVerdictFailed
		res.Message = fmt.Sprintf("HTTP 状态码 %d 不在期望范围 [%d, %d] 内", resp.StatusCode, minCode, maxCode)
		return
	}
	if spec.ExpectBodyContains != "" && !strings.Contains(string(body), spec.ExpectBodyContains) {
		res.Verdict = agentproto.CheckVerdictFailed
		res.Message = "HTTP 响应内容未包含期望关键字"
		return
	}
	res.Verdict = agentproto.CheckVerdictPassed
	res.Message = fmt.Sprintf("HTTP %d 检查通过", resp.StatusCode)
}

func runNodeTCPCheck(ctx context.Context, spec *agentproto.ServiceCheckWork, res *agentproto.ServiceCheckResult) {
	addr := net.JoinHostPort(strings.TrimSpace(spec.Host), strconv.Itoa(spec.Port))
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		if isTimeoutError(ctx, err) {
			res.Verdict = agentproto.CheckVerdictTimeout
			res.Message = fmt.Sprintf("TCP 连接 %s 超时", addr)
		} else {
			res.Verdict = agentproto.CheckVerdictFailed
			res.Message = fmt.Sprintf("TCP 连接 %s 失败：%v", addr, err)
		}
		return
	}
	_ = conn.Close()
	res.Verdict = agentproto.CheckVerdictPassed
	res.Message = fmt.Sprintf("TCP 连接 %s 成功", addr)
}

func RunNodeProcessCheck(ctx context.Context, procRoot string, spec *agentproto.ServiceCheckWork, res *agentproto.ServiceCheckResult) {
	minInstances := spec.MinInstances
	if minInstances <= 0 {
		minInstances = 1
	}
	var pattern *regexp.Regexp
	if strings.TrimSpace(spec.ProcessPattern) != "" {
		compiled, err := regexp.Compile(spec.ProcessPattern)
		if err != nil {
			res.Verdict = agentproto.CheckVerdictFailed
			res.Message = "进程匹配正则表达式无效"
			return
		}
		pattern = compiled
	}
	entries, err := os.ReadDir(procRoot)
	if err != nil {
		res.Verdict = agentproto.CheckVerdictFailed
		res.Message = "无法读取本地进程列表"
		return
	}
	wantName := strings.TrimSpace(spec.ProcessName)
	matched := 0
	for _, entry := range entries {
		if ctx.Err() != nil {
			res.Verdict = agentproto.CheckVerdictTimeout
			res.Message = "进程检查超时"
			return
		}
		if !entry.IsDir() {
			continue
		}
		if _, err := strconv.ParseUint(entry.Name(), 10, 31); err != nil {
			continue
		}
		procDir := filepath.Join(procRoot, entry.Name())
		// Skip zombie/dead processes if /proc/<pid>/stat is readable.
		if statRaw, err := readProcFile(filepath.Join(procDir, "stat"), 8<<10); err == nil {
			text := string(statRaw)
			if end := strings.LastIndex(text, ")"); end >= 0 {
				fields := strings.Fields(text[end+1:])
				if len(fields) > 0 && (fields[0] == "Z" || fields[0] == "X") {
					continue
				}
			}
		}
		commRaw, commErr := readProcFile(filepath.Join(procDir, "comm"), 4<<10)
		cmdlineRaw, cmdErr := readProcFile(filepath.Join(procDir, "cmdline"), 32<<10)
		if commErr != nil && cmdErr != nil {
			continue
		}
		comm := strings.TrimSpace(string(commRaw))
		var args []string
		for _, part := range bytes.Split(cmdlineRaw, []byte{0}) {
			if len(part) > 0 {
				args = append(args, string(part))
			}
		}
		cmdline := strings.Join(args, " ")
		if wantName != "" {
			nameOK := comm == wantName
			if !nameOK && len(args) > 0 {
				base := filepath.Base(args[0])
				nameOK = base == wantName || args[0] == wantName
			}
			if !nameOK {
				continue
			}
		}
		if pattern != nil {
			if !pattern.MatchString(cmdline) && !pattern.MatchString(comm) {
				continue
			}
		}
		matched++
	}
	res.MatchedInstances = matched
	if matched >= minInstances {
		res.Verdict = agentproto.CheckVerdictPassed
		res.Message = fmt.Sprintf("进程检查通过（匹配实例数 %d，要求至少 %d）", matched, minInstances)
	} else {
		res.Verdict = agentproto.CheckVerdictFailed
		res.Message = fmt.Sprintf("进程实例数不足（匹配 %d，要求至少 %d）", matched, minInstances)
	}
}

func (a *Runner) runNodeScriptCheck(ctx context.Context, w *agentproto.OperationWork, spec *agentproto.ServiceCheckWork, res *agentproto.ServiceCheckResult) {
	wantUser := spec.ScriptUser
	if wantUser == "" {
		wantUser = w.User
	}
	var (
		scriptType  string
		paramRules  map[string]string
		workDirFile string
		source      []byte
	)
	signed, signedSrc, allowLegacy, policyErr := a.resolveSignedScriptPolicy(ctx, w.Application, w.Environment, wantUser, spec.ScriptType, spec.ScriptDigest, a.Opts.OperationsFile != "")
	if policyErr != nil {
		res.Verdict = agentproto.CheckVerdictFailed
		res.Message = policyErr.Error()
		return
	}
	if signed != nil {
		if signed.ExecuteUser != "" {
			wantUser = signed.ExecuteUser
		}
		scriptType = signed.ScriptType
		paramRules = signed.Parameters
		workDirFile = filepath.Join(a.Opts.Root, "script")
		source = signedSrc
	} else if allowLegacy && a.Opts.OperationsFile != "" {
		file, err := readOperationFile(a.Opts.OperationsFile, 512<<10)
		if err != nil {
			res.Verdict = agentproto.CheckVerdictFailed
			res.Message = err.Error()
			return
		}
		var entries []RegisteredOperation
		decoder := json.NewDecoder(bytes.NewReader(file))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&entries) != nil || decoder.Decode(new(any)) != io.EOF || len(entries) > 256 {
			res.Verdict = agentproto.CheckVerdictFailed
			res.Message = "节点运维命令登记格式错误"
			return
		}
		var entry *RegisteredOperation
		for i := range entries {
			row := &entries[i]
			if row.Application == w.Application && row.Environment == w.Environment &&
				(wantUser == "" || row.User == wantUser) &&
				row.Type == spec.ScriptType && row.Digest == spec.ScriptDigest {
				if entry != nil {
					res.Verdict = agentproto.CheckVerdictFailed
					res.Message = "节点存在重复的检查脚本登记"
					return
				}
				entry = row
			}
		}
		if entry == nil {
			res.Verdict = agentproto.CheckVerdictFailed
			res.Message = "节点未登记对应环境、执行账号与脚本摘要"
			return
		}
		wantUser = entry.User
		src, err := verifiedOperationSource(entry, 64<<10, false)
		if err != nil {
			res.Verdict = agentproto.CheckVerdictFailed
			res.Message = err.Error()
			return
		}
		scriptType = entry.Type
		paramRules = entry.Parameters
		workDirFile = entry.File
		source = src
	}
	if source == nil {
		res.Verdict = agentproto.CheckVerdictFailed
		res.Message = "节点未登记对应环境、执行账号与脚本摘要"
		return
	}
	var interpreter string
	var arguments []string
	switch scriptType {
	case "shell", "sh":
		interpreter, arguments = "/bin/sh", []string{"-s"}
	case "python", "python3":
		interpreter, arguments = "/usr/bin/python3", []string{"-I", "-"}
	default:
		res.Verdict = agentproto.CheckVerdictFailed
		res.Message = "节点未登记该脚本类型"
		return
	}
	if len(spec.ScriptArgs) != len(paramRules) {
		res.Verdict = agentproto.CheckVerdictFailed
		res.Message = "检查脚本参数与节点登记不符"
		return
	}
	var keys []string
	for key := range paramRules {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	env := []string{"PATH=/usr/bin:/bin", "LC_ALL=C"}
	for _, key := range keys {
		value, ok := spec.ScriptArgs[key]
		expression := paramRules[key]
		if !ok || len(expression) == 0 || len(expression) > 256 || !operationParam.MatchString(key) || len(value) > 2048 || reservedEnvKey(key) {
			res.Verdict = agentproto.CheckVerdictFailed
			res.Message = "检查脚本参数与节点登记不符"
			return
		}
		valid, compErr := regexp.Compile("^(?:" + expression + ")$")
		if compErr != nil || !valid.MatchString(value) {
			res.Verdict = agentproto.CheckVerdictFailed
			res.Message = "检查脚本参数值不符合已登记格式"
			return
		}
		env = append(env, key+"="+value)
	}
	cmd := registeredOperationCommand(ctx, workDirFile, source, env, interpreter, arguments...)
	if err := setScriptIdentity(cmd, wantUser); err != nil {
		res.Verdict = agentproto.CheckVerdictFailed
		res.Message = err.Error()
		return
	}
	var output basicOutput
	cmd.Stdout = &output
	cmd.Stderr = &output
	runErr := cmd.Run()
	exitCode := 0
	if runErr != nil {
		if isTimeoutError(ctx, runErr) {
			res.Verdict = agentproto.CheckVerdictTimeout
			res.Message = "节点检查脚本执行超时"
			return
		}
		var exitErr *exec.ExitError
		if errors.As(runErr, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else {
			exitCode = -1
		}
	}
	res.ExitCode = &exitCode
	wantExit := 0
	if spec.ExpectExitCode != nil {
		wantExit = *spec.ExpectExitCode
	}
	outText := strings.TrimSpace(strings.ToValidUTF8(output.data.String(), ""))
	if exitCode == wantExit {
		res.Verdict = agentproto.CheckVerdictPassed
		if outText != "" {
			res.Message = outText
		} else {
			res.Message = fmt.Sprintf("检查脚本退出码 %d 符合期望", exitCode)
		}
		return
	}
	res.Verdict = agentproto.CheckVerdictFailed
	if outText != "" {
		res.Message = fmt.Sprintf("检查脚本退出码 %d（期望 %d）：%s", exitCode, wantExit, outText)
	} else {
		res.Message = fmt.Sprintf("检查脚本退出码 %d（期望 %d）", exitCode, wantExit)
	}
}

func readProcFile(path string, max int64) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, max+1))
	if int64(len(raw)) > max {
		return nil, os.ErrInvalid
	}
	return raw, err
}

func validServiceCheckWireFields(fields map[string]json.RawMessage) bool {
	for field := range fields {
		switch field {
		case "id", "lease", "kind", "application", "environment", "timeout", "user", "serviceCheck":
		default:
			return false
		}
	}
	var spec map[string]json.RawMessage
	if json.Unmarshal(fields["serviceCheck"], &spec) != nil || len(spec) == 0 {
		return false
	}
	for field := range spec {
		switch field {
		case "checkId", "checkName", "checkType", "method", "url", "headers",
			"expectStatusMin", "expectStatusMax", "expectBodyContains",
			"host", "port", "processName", "processPattern", "minInstances",
			"scriptType", "scriptDigest", "scriptUser", "scriptArgs", "expectExitCode",
			"filePath", "fileSha256", "timeoutSeconds", "deadline":
		default:
			return false
		}
	}
	return true
}
