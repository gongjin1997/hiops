package stackops

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/stack"
	"hiops/internal/httpx"
	"hiops/internal/observe"
)

func statusError(w http.ResponseWriter, err error) {
	var re *httpx.ReleaseError
	switch {
	case errors.Is(err, sql.ErrNoRows):
		httpx.Fail(w, 404, "运维堆栈不存在或不可访问")
	case errors.Is(err, stack.ErrCheckDenied):
		httpx.Fail(w, 403, stack.ErrCheckDenied.Error())
	case errors.Is(err, stack.ErrCheckChanged), errors.Is(err, stack.ErrCheckUnbound):
		httpx.Fail(w, 409, stack.ErrCheckChanged.Error())
	case errors.Is(err, stack.ErrNoChecks):
		httpx.FailField(w, "statusChecks", stack.ErrNoChecks.Error())
	case errors.Is(err, stack.ErrCheckConfig):
		httpx.FailField(w, "statusChecks", stack.ErrCheckConfig.Error())
	case errors.As(err, &re) && re.Code == httpx.ErrCodeProductionConfirmRequired:
		httpx.RespondReleaseError(w, re)
	default:
		httpx.InternalError(w, err)
	}
}

func (s *Service) scope(r *http.Request, app, actor, confirm string) stack.CheckScope {
	return stack.CheckScope{Env: r.PathValue("project"), App: app, ID: r.PathValue("stackId"), Actor: actor,
		Confirm: confirm, Request: r, Select: s.SelectMemberSteps}
}

func (s *Service) getStackOpsView(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	actor, ok := s.ProjectAuth(w, r, "viewer")
	if !ok {
		return
	}
	ctx := r.Context()
	env, cleanup, err := s.OpenEnvScope(ctx, r.PathValue("project"))
	if err != nil {
		statusError(w, err)
		return
	}
	defer cleanup()
	tx, err := env.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		statusError(w, err)
		return
	}
	defer tx.Rollback()
	scope := s.scope(r, env.AppID, actor.ID, "")
	if err = scope.Authorize(ctx, tx, false); err != nil {
		statusError(w, err)
		return
	}
	b, err := scope.Read(ctx, tx, false)
	if err != nil {
		statusError(w, err)
		return
	}
	out := statusView(b)
	available, err := b.SaltCommandAvailable(ctx, tx)
	if err != nil {
		statusError(w, err)
		return
	}
	if available {
		out["commandExecutionAvailable"] = true
		out["commandTarget"] = map[string]string{"memberId": b.ID, "hostName": b.Doc.String("hostName"), "channel": "salt"}
	}
	httpx.WriteJSON(w, 200, out)
}

func statusView(b *stack.OpsBinding) map[string]any {
	c := b.Config
	checks, commands := []map[string]any{}, []map[string]any{}
	for _, chk := range c.StatusChecks {
		checks = append(checks, map[string]any{"id": chk.ID, "name": chk.Name, "checkType": chk.CheckType, "timeoutSeconds": chk.TimeoutSeconds})
	}
	for _, cmd := range c.Commands {
		commands = append(commands, map[string]any{"id": cmd.ID, "commandName": cmd.CommandName, "scriptStatus": cmd.ScriptStatus})
	}
	state := b.VisibleState()
	out := map[string]any{
		"stackId": b.ID, "templateId": c.TemplateID, "templateVersion": c.TemplateVersion, "hasNewerOpsConfig": c.HasNewerOpsConfig,
		"members": b.Members, "commands": commands, "statusChecks": checks, "statusCheckResults": state.Results,
		"checkSequence": state.Sequence, "checkState": state.Status, "bindingState": "unverified",
		"commandExecutionAvailable": b.Legacy && b.Binding != "",
	}
	if !b.Legacy {
		targets := b.CommandTargets
		if targets == nil {
			targets = []stack.CommandTarget{}
		}
		out["commandTargets"] = targets
		if b.CommandBinding != "" && len(targets) > 0 {
			out["commandExecutionAvailable"] = true
			out["commandBinding"] = b.CommandBinding
		} else {
			out["commandExecutionAvailable"] = false
			if b.CommandUnavailableReason != "" {
				out["commandUnavailableReason"] = b.CommandUnavailableReason
			}
		}
	}
	if b.Binding != "" {
		out["bindingState"] = "verified"
		if len(checks) > 0 {
			out["checkBinding"] = b.Binding
		}
	}
	if b.Legacy {
		out["hostName"] = b.Doc["hostName"]
		if b.State.Sequence == 0 {
			for _, k := range []string{"serviceStatus", "runningStatus"} {
				switch v := b.Doc.String(k); v {
				case "running", "normal", "abnormal", "unknown", "create", "stopped", "success", "fail":
					out[k] = v
				}
			}
		}
	}
	if state.Finished != "" {
		out["lastStatusCheckAt"] = state.Finished
		out["serviceStatus"], out["runningStatus"] = "unknown", "unknown"
		switch state.Verdict {
		case "passed":
			out["serviceStatus"], out["runningStatus"] = "normal", "running"
		case "failed", "timeout":
			out["serviceStatus"], out["runningStatus"] = "abnormal", "abnormal"
		}
	}
	return out
}

// DeployStackOpsStatusCheckRequest is the optional request payload for POST /environments/{project}/deploy/stacks/{stackId}/ops/status/check (G01).
type DeployStackOpsStatusCheckRequest struct {
	Confirm  string `json:"confirmEnvironment,omitempty" label:"生产环境确认名称" desc:"生产环境触发状态检查时须填写当前环境名称"`
	Expected string `json:"expectedBinding,omitempty" label:"期望检查绑定摘要" minLength:"64" maxLength:"64" desc:"64 位检查绑定指纹，用于校验堆栈绑定未变更"`
	Sequence *int64 `json:"expectedCheckSequence,omitempty" label:"期望检查序号" minimum:"0" desc:"用于并发控制的状态检查序号"`
}

func decodeCheck(w http.ResponseWriter, r *http.Request, in *DeployStackOpsStatusCheckRequest) bool {
	if r.Body == nil || r.Body == http.NoBody {
		return true
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
	if err != nil {
		return false
	}
	// An absent body and the old client's JSON-encoded nil both mean
	// no optional expectations. Never accept another value after null.
	if len(raw) == 0 || bytes.Equal(bytes.Trim(raw, " \t\r\n"), []byte("null")) {
		return true
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	start, err := d.Token()
	if err != nil || start != json.Delim('{') {
		return false
	}
	seen := map[string]bool{}
	for d.More() {
		t, err := d.Token()
		k, ok := t.(string)
		if err != nil || !ok || seen[k] {
			return false
		}
		seen[k] = true
		switch k {
		case "expectedBinding":
			if d.Decode(&in.Expected) != nil || len(in.Expected) != 64 {
				return false
			}
		case "expectedCheckSequence":
			if d.Decode(&in.Sequence) != nil || in.Sequence == nil || *in.Sequence < 0 {
				return false
			}
		case "confirmEnvironment":
			var confirm *string
			if d.Decode(&confirm) != nil || confirm == nil {
				return false
			}
			in.Confirm = *confirm
		default:
			return false
		}
	}
	end, err := d.Token()
	return err == nil && end == json.Delim('}') && d.Decode(new(any)) == io.EOF
}

func (s *Service) triggerStackOpsStatusCheck(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	var req DeployStackOpsStatusCheckRequest
	if !decodeCheck(w, r, &req) {
		httpx.Fail(w, 400, "堆栈检查请求格式无效")
		return
	}
	ctx := r.Context()
	env, cleanup, err := s.OpenEnvScope(ctx, r.PathValue("project"))
	if err != nil {
		statusError(w, err)
		return
	}
	defer cleanup()
	scope := s.scope(r, env.AppID, actor.ID, req.Confirm)
	b, err := scope.Start(ctx, env.DB, req.Expected, req.Sequence)
	if err != nil {
		statusError(w, err)
		return
	}
	results, _, runErr := env.Service.RunStackOpsChecks(b.Context(ctx), b.App, b.Actor, b.ID, "", "", b.Config.StatusChecks)
	if err = b.Finish(ctx, env.DB, results, runErr); err != nil {
		statusError(w, err)
		return
	}
	if s.AuditPlatformEvent != nil {
		_ = s.AuditPlatformEvent(ctx, b.Env, b.Actor, "deploy.stack.status.check", b.ID)
	}
	httpx.WriteJSON(w, 200, map[string]any{"stackId": b.ID, "checkSequence": b.State.Sequence, "checkState": b.State.Status,
		"verdict": b.State.Verdict, "results": b.State.Results})
}

func (s *Service) RunStackOpsChecks(ctx context.Context, app, actor, stackID, _, _ string, checks []contract.StackOpsCheck) ([]observe.CheckResult, string, error) {
	b := stack.ActiveCheck(ctx)
	if b == nil || b.ID != stackID || b.Actor != actor || b.Env != s.LegacyProject() || b.App != app || s.RunNodeServiceCheck == nil {
		return nil, "", stack.ErrCheckUnbound
	}
	results := []observe.CheckResult{}
	verdicts := []string{}
	for _, c := range checks {
		def := b.Definition(c)
		run, err := s.RunNodeServiceCheck(ctx, b.Env, actor, def, def.Config.TargetHosts, observe.TriggerStack, stackID)
		if err != nil {
			return nil, "", err
		}
		if run.CheckID != def.ID || run.ProjectID != b.Env || run.TriggerRef != stackID || run.TriggerType != observe.TriggerStack || run.ID == "" {
			return nil, "", stack.ErrCheckChanged
		}
		for _, r := range run.Results {
			if r.CheckID != def.ID || r.RunID != run.ID {
				return nil, "", stack.ErrCheckChanged
			}
			r.CheckID = c.ID
			results = append(results, r)
		}
		verdicts = append(verdicts, run.Status)
	}
	return results, observe.EvaluateRun(verdicts, 100).Verdict, nil
}
