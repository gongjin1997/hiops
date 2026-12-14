package operation

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"hiops/internal/agent/transport"
	"hiops/internal/agentproto"
)

const (
	iacScriptReportTokenBytes = 16
	maxIACScriptReport        = agentproto.MaxIACScriptOutputBytes + agentproto.MaxIACScriptOutputNames + 2*iacScriptReportTokenBytes + 1
)

type iacRegisteredOperation struct {
	RegisteredOperation
	EnvironmentID string   `json:"environmentId"`
	Outputs       []string `json:"outputs,omitempty"`
}

func DecodeBasicOperationClaim(reader io.Reader) (*agentproto.OperationWork, error) {
	var envelope struct {
		Work json.RawMessage `json:"work"`
	}
	if err := json.NewDecoder(reader).Decode(&envelope); err != nil || len(envelope.Work) == 0 {
		return nil, err
	}
	var w *agentproto.OperationWork
	if err := json.Unmarshal(envelope.Work, &w); err != nil || w == nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(envelope.Work, &fields); err != nil {
		return nil, err
	}
	if w.Kind == agentproto.CollectionKind || w.Kind == agentproto.ScopedCollectionKind {
		if w.Kind == agentproto.ScopedCollectionKind {
			d := json.NewDecoder(bytes.NewReader(fields["collection"]))
			d.DisallowUnknownFields()
			var opt agentproto.CollectionOptions
			if d.Decode(&opt) != nil || w.Collection == nil || opt != *w.Collection {
				return nil, errCollectionScope
			}
		}
		if !validCollectionWork(w) {
			return nil, errCollectionScope
		}
		for field := range fields {
			switch field {
			case "collection":
				if w.Kind != agentproto.ScopedCollectionKind {
					return nil, errCollectionScope
				}
			case "id", "lease", "kind", "application", "environment", "user", "path", "timeout":
			default:
				return nil, errCollectionScope
			}
		}
		return w, nil
	}
	for key := range fields {
		if strings.EqualFold(key, "modelFile") && (w.ModelFile == nil || !validModelFileWireFields(fields)) {
			return nil, errors.New("模型文件任务包含不受支持的字段")
		}
	}
	for key := range fields {
		if strings.EqualFold(key, "serviceCheck") {
			if w.ServiceCheck == nil || !validServiceCheckWireFields(fields) {
				return nil, errors.New("服务检查任务包含不受支持的字段")
			}
			break
		}
		if strings.EqualFold(key, "stackStatus") {
			if w.StackStatus == nil || !validStackStatusWireFields(fields) {
				return nil, errors.New("堆栈状态任务包含不受支持的字段")
			}
			break
		}
		if strings.EqualFold(key, "iacScript") {
			if w.IACScript == nil || !validIACScriptWireFields(fields) {
				return nil, errors.New("IaC 脚本任务包含不受支持的字段")
			}
			break
		}
	}
	return w, nil
}

func validModelFileWireFields(fields map[string]json.RawMessage) bool {
	for field := range fields {
		switch field {
		case "id", "lease", "kind", "application", "environment", "timeout", "modelFile",
			"path", "size", "sha256", "mode", "user", "ownerPrimaryGroup":
		default:
			return false
		}
	}
	var spec map[string]json.RawMessage
	return json.Unmarshal(fields["modelFile"], &spec) == nil && len(spec) == 1 && spec["deadline"] != nil
}

func validStackStatusWireFields(fields map[string]json.RawMessage) bool {
	for field := range fields {
		switch field {
		case "id", "lease", "kind", "application", "environment", "timeout", "stackStatus":
		default:
			return false
		}
	}
	var scope map[string]json.RawMessage
	if err := json.Unmarshal(fields["stackStatus"], &scope); err != nil || scope == nil {
		return false
	}
	for field := range scope {
		if field != "environmentId" && field != "serviceId" && field != "selector" && field != "deadline" {
			return false
		}
	}
	return true
}

func validIACScriptWireFields(fields map[string]json.RawMessage) bool {
	for field := range fields {
		switch field {
		case "id", "lease", "kind", "application", "environment", "user", "scriptDigest", "scriptType", "timeout", "iacScript":
		default:
			return false
		}
	}
	var scope map[string]json.RawMessage
	if err := json.Unmarshal(fields["iacScript"], &scope); err != nil || scope == nil {
		return false
	}
	for field := range scope {
		if field != "environmentId" && field != "outputs" && field != "deadline" {
			return false
		}
	}
	return true
}

func (a *agent) registeredIACOperation(w *agentproto.OperationWork) (*iacRegisteredOperation, error) {
	binding := agentproto.IACScriptResult{Digest: w.ScriptDigest, User: w.User}
	if w.Kind != "runscript" || w.ScriptType != "shell" && w.ScriptType != "sh" ||
		!transport.ApplicationPattern.MatchString(w.Application) || !transport.SafeComponent(w.Environment, 80) || !transport.SafeComponent(w.IACScript.EnvironmentID, 128) ||
		!agentproto.ValidIACScriptNames(w.IACScript.Outputs) || w.Path != "" || w.Size != 0 || w.SHA256 != "" ||
		w.Mode != 0 || w.Backup || w.OwnerPrimaryGroup || w.Group != "" || w.Check != "" || w.Parameters != nil ||
		!binding.ValidFor(w.ScriptDigest, w.User, nil, false) {
		return nil, basicFileError("IaC 脚本任务范围、账号、摘要或输出声明无效")
	}
	file, err := readLocalOperationFile(a.Opts.IACOperationsFile, 512<<10, true)
	if err != nil {
		return nil, err
	}
	var entries []iacRegisteredOperation
	decoder := json.NewDecoder(bytes.NewReader(file))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&entries) != nil || entries == nil || decoder.Decode(new(any)) != io.EOF || len(entries) > 256 {
		return nil, basicFileError("节点 IaC 运维脚本登记格式错误")
	}
	var entry *iacRegisteredOperation
	for i := range entries {
		row := &entries[i]
		if row.Application == w.Application && row.Environment == w.Environment && row.EnvironmentID == w.IACScript.EnvironmentID &&
			row.User == w.User && row.Type == w.ScriptType && row.Digest == w.ScriptDigest {
			if entry != nil {
				return nil, basicFileError("节点存在重复的 IaC 脚本登记")
			}
			entry = row
		}
	}
	if entry == nil {
		return nil, basicFileError("节点未登记此环境、应用、区域、账号与脚本摘要")
	}
	if len(entry.Parameters) != 0 || !agentproto.ValidIACScriptNames(entry.Outputs) {
		return nil, basicFileError("节点 IaC 脚本的公开变量登记无效")
	}
	for _, output := range w.IACScript.Outputs {
		if !slices.Contains(entry.Outputs, output) {
			return nil, basicFileError("节点未登记本次申请的公开脚本输出")
		}
	}
	if err := checkBasicFileIdentity(entry.User, ""); err != nil {
		return nil, err
	}
	return entry, nil
}

func (a *agent) RunIACScriptOperation(ctx context.Context, w *agentproto.OperationWork) agentproto.OperationResult {
	result := agentproto.OperationResult{IACScript: &agentproto.IACScriptResult{Digest: w.ScriptDigest, User: w.User}}
	deadline := w.IACScript.Deadline
	if deadline.IsZero() || !time.Now().Before(deadline) {
		result.Message = "节点 IaC 脚本缺少有效截止时间或已到期"
		return result
	}
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	var (
		entry  *iacRegisteredOperation
		source []byte
		err    error
	)
	signed, signedSrc, allowLegacy, policyErr := a.resolveSignedScriptPolicy(ctx, w.Application, w.Environment, w.User, w.ScriptType, w.ScriptDigest, a.Opts.IACOperationsFile != "")
	if policyErr != nil {
		result.Message = policyErr.Error()
		return result
	}
	if signed != nil {
		binding := agentproto.IACScriptResult{Digest: w.ScriptDigest, User: w.User}
		if w.Kind != "runscript" || w.ScriptType != "shell" && w.ScriptType != "sh" ||
			!transport.ApplicationPattern.MatchString(w.Application) || !transport.SafeComponent(w.Environment, 80) || !transport.SafeComponent(w.IACScript.EnvironmentID, 128) ||
			!agentproto.ValidIACScriptNames(w.IACScript.Outputs) || w.Path != "" || w.Size != 0 || w.SHA256 != "" ||
			w.Mode != 0 || w.Backup || w.OwnerPrimaryGroup || w.Group != "" || w.Check != "" || w.Parameters != nil ||
			!binding.ValidFor(w.ScriptDigest, w.User, nil, false) {
			result.Message = "IaC 脚本任务范围、账号、摘要或输出声明无效"
			return result
		}
		execUser := signed.ExecuteUser
		if execUser == "" {
			execUser = w.User
		}
		if len(signed.Parameters) != 0 || !agentproto.ValidIACScriptNames(signed.Outputs) {
			result.Message = "节点 IaC 脚本的公开变量登记无效"
			return result
		}
		for _, output := range w.IACScript.Outputs {
			if !slices.Contains(signed.Outputs, output) {
				result.Message = "节点未登记本次申请的公开脚本输出"
				return result
			}
		}
		if err := checkBasicFileIdentity(execUser, ""); err != nil {
			result.Message = err.Error()
			return result
		}
		entry = &iacRegisteredOperation{
			RegisteredOperation: registeredOperation{
				Application: signed.Application,
				Environment: signed.Environment,
				User:        execUser,
				Digest:      signed.Digest,
				Type:        signed.ScriptType,
				File:        filepath.Join(a.Opts.Root, "script"),
			},
			EnvironmentID: w.IACScript.EnvironmentID,
			Outputs:       signed.Outputs,
		}
		source = signedSrc
	} else if allowLegacy && a.Opts.IACOperationsFile != "" {
		entry, err = a.registeredIACOperation(w)
		if err != nil {
			result.Message = err.Error()
			return result
		}
		source, err = verifiedOperationSource(&entry.RegisteredOperation, 128<<10, true)
		if err != nil {
			result.Message = err.Error()
			return result
		}
	} else {
		result.Message = "节点未登记对应环境、执行账号与已批准脚本摘要"
		return result
	}
	if !utf8.Valid(source) || bytes.IndexByte(source, 0) >= 0 {
		result.Message = "节点 IaC 脚本必须是有效的 shell 文本"
		return result
	}
	return executeIACScript(ctx, entry, source, w.IACScript.Outputs, result)
}

func executeIACScript(ctx context.Context, entry *iacRegisteredOperation, source []byte, names []string, result agentproto.OperationResult) agentproto.OperationResult {
	var writer *os.File
	var reports <-chan iacScriptReport
	var reportToken string
	if len(names) != 0 {
		read, write, err := os.Pipe()
		if err != nil {
			result.Message = "无法创建节点 IaC 变量回执通道"
			return result
		}
		defer read.Close()
		writer = write
		defer writer.Close()
		channel := make(chan iacScriptReport, 1)
		go readIACScriptReport(read, channel)
		reports = channel
		var token [iacScriptReportTokenBytes]byte
		_, _ = rand.Read(token[:])
		reportToken = hex.EncodeToString(token[:])
		source = appendIACScriptEpilogue(source, names, reportToken)
	}
	cmd := registeredOperationCommand(ctx, entry.File, source, []string{"PATH=/usr/bin:/bin", "LC_ALL=C"}, "/bin/sh", "-s")
	if writer != nil {
		cmd.ExtraFiles = []*os.File{writer}
	}
	var logs basicOutput
	cmd.Stdout, cmd.Stderr = &logs, &logs
	if err := cmd.Start(); err != nil {
		result.Message = "节点未能启动 IaC 脚本"
		return result
	}
	if writer != nil {
		_ = writer.Close()
	}
	runErr := cmd.Wait()
	if code := cmd.ProcessState.ExitCode(); code >= 0 {
		result.IACScript.ExitCode = &code
	}
	result.Message = cleanIACScriptMessage(logs.data.String())
	failure := ""
	switch {
	case ctx.Err() != nil:
		failure = "节点 IaC 脚本已超时或中断"
	case runErr != nil:
		failure = "节点 IaC 脚本未成功退出"
	case reports != nil:
		select {
		case <-ctx.Done():
			failure = "节点 IaC 脚本输出收集已超时或中断"
		case <-time.After(2 * time.Second):
			failure = "节点 IaC 脚本输出通道未关闭"
		case report := <-reports:
			if report.err == nil {
				result.IACScript.Outputs = parseIACScriptReport(report.body, names, reportToken)
			}
		}
	}
	if failure == "" && !result.IACScript.ValidFor(entry.Digest, entry.User, names, true) {
		failure = "节点 IaC 脚本输出缺失或超出允许范围"
	}
	if failure != "" {
		result.IACScript.Outputs = nil
		result.Message = cleanIACScriptMessage(failure + "\n" + result.Message)
		return result
	}
	result.Success = true
	return result
}

func appendIACScriptEpilogue(source []byte, names []string, token string) []byte {
	var suffix strings.Builder
	// Preserve the approved script's exit status. An unset variable leaves an
	// incomplete report and fails the receipt while preserving exit code zero.
	suffix.WriteString("\n\ncase $? in 0) ;; *) exit ;; esac\n(\nset +x\nset --")
	for _, name := range names {
		suffix.WriteString(` "${` + name + `?hiops output unavailable}"`)
	}
	suffix.WriteString("\ncommand printf '%s\\000' '" + token + "' \"$@\" >&3\n) || :\n")
	return append(source, suffix.String()...)
}

type iacScriptReport struct {
	body []byte
	err  error
}

func readIACScriptReport(reader *os.File, result chan<- iacScriptReport) {
	body, err := io.ReadAll(io.LimitReader(reader, maxIACScriptReport+1))
	if err == nil && len(body) > maxIACScriptReport {
		_, _ = io.Copy(io.Discard, reader)
	}
	result <- iacScriptReport{body, err}
}

func parseIACScriptReport(body []byte, names []string, token string) map[string]string {
	if len(body) > maxIACScriptReport || !bytes.HasPrefix(body, []byte(token+"\x00")) {
		return nil
	}
	body = body[len(token)+1:]
	values := make(map[string]string, len(names))
	for _, name := range names {
		value, rest, found := bytes.Cut(body, []byte{0})
		if !found {
			return nil
		}
		values[name], body = string(value), rest
	}
	if len(body) != 0 {
		return nil
	}
	return values
}

func cleanIACScriptMessage(text string) string {
	text = strings.ReplaceAll(text[:min(len(text), 7900)], "\x00", "")
	return strings.TrimSpace(strings.ToValidUTF8(text, ""))
}
