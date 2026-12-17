package stackops

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/lib/pq"
	"hiops/internal/agentproto"
	deploy "hiops/internal/deploy/contract"
	"hiops/internal/deploy/stack"
	"hiops/internal/exec"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/openapi"
	"hiops/internal/ops"
	"hiops/internal/release"
	"hiops/internal/store"
)

const (
	stackCommandFingerprintPrefix      = "stack-cmd-v1/"
	stackMultiCommandFingerprintPrefix = "stack-cmd-v2/"
)

// DeployStackOpsSaveRequest is the request payload for PUT /environments/{project}/deploy/templates/{templateId}/stack-ops (G01).
type DeployStackOpsSaveRequest struct {
	TemplateVersion string                   `json:"templateVersion,omitempty" label:"模板版本" desc:"可由查询参数 version 或请求体提供"`
	Commands        []deploy.StackOpsCommand `json:"commands,omitempty" label:"运维命令列表"`
	StatusChecks    []deploy.StackOpsCheck   `json:"statusChecks,omitempty" label:"状态检查列表"`
}

// DeployStackOpsCommandRunRequest is the request payload for POST /environments/{project}/deploy/stacks/{stackId}/ops/commands/{commandName}/run (G01).
type DeployStackOpsCommandRunRequest struct {
	ConfirmEnvironment string `json:"confirmEnvironment,omitempty" label:"生产环境确认名称" desc:"生产环境执行堆栈运维命令时须填写当前环境名称"`
	ExpectedBinding    string `json:"expectedBinding,omitempty" label:"期望命令绑定摘要" minLength:"64" maxLength:"64" desc:"现代应用堆栈执行整栈命令时必填，须与运维视图返回的 64 位 commandBinding 一致"`
}

// StackCommandReceipt is the safe per-target admission receipt returned on command run.
type StackCommandReceipt struct {
	MemberID string `json:"memberId,omitempty" label:"成员编号"`
	JobID    string `json:"jobId" label:"作业编号"`
	TargetID string `json:"targetId" label:"目标作业编号"`
	HostName string `json:"hostName" label:"主机名"`
	Channel  string `json:"channel" label:"执行通道" enum:"agent,salt"`
	Status   string `json:"status" label:"受理状态"`
}

// DeployStackOpsCommandRunResponse is the response payload for POST /environments/{project}/deploy/stacks/{stackId}/ops/commands/{commandName}/run.
type DeployStackOpsCommandRunResponse struct {
	JobID          string                `json:"jobId" label:"作业编号"`
	StackID        string                `json:"stackId" label:"堆栈编号"`
	CommandName    string                `json:"commandName" label:"运维命令名称"`
	CommandBinding string                `json:"commandBinding,omitempty" label:"命令绑定摘要"`
	Receipt        *StackCommandReceipt  `json:"receipt,omitempty" label:"单成员受理回执"`
	Receipts       []StackCommandReceipt `json:"receipts,omitempty" label:"整栈逐机受理回执"`
}

func init() {
	schemas := map[string]any{}
	openapi.ReflectSchema(struct {
		Save       DeployStackOpsSaveRequest
		CommandRun DeployStackOpsCommandRunRequest
		CommandRes DeployStackOpsCommandRunResponse
		StatusChk  DeployStackOpsStatusCheckRequest
		CmdTarget  stack.CommandTarget
	}{}, schemas)
	// StackOpsCheck.Config uses observe.CheckConfig. Preserve the strict
	// definition, defaults and bounds registered by observe_check_writes.
	delete(schemas, "CheckConfig")
	openapi.RegisterFragment(openapi.Fragment{
		Name:    "deploy_stackops_v1",
		Schemas: schemas,
		Operations: map[string]openapi.OperationOverride{
			"PUT /environments/{project}/deploy/templates/{templateId}/stack-ops": {
				RequestSchema: "DeployStackOpsSaveRequest",
			},
			"POST /environments/{project}/deploy/stacks/{stackId}/ops/commands/{commandName}/run": {
				RequestSchema:       "DeployStackOpsCommandRunRequest",
				ResponseSchema:      "DeployStackOpsCommandRunResponse",
				RequestBodyOptional: true,
			},
			"POST /environments/{project}/deploy/stacks/{stackId}/ops/status/check": {
				RequestSchema:       "DeployStackOpsStatusCheckRequest",
				RequestBodyOptional: true,
			},
		},
	})
}

func (s *Service) RegisterRoutes(m *http.ServeMux) {
	s.registerDeclared(m, httpx.RouteSpec{Method: http.MethodGet, Pattern: "/environments/{project}/deploy/stacks/{stackId}/ops/commands/{commandName}/jobs/{jobId}",
		Permission: perm.PermDeployStackRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "deploy", OperationID: "getStackCommandJob",
		Summary: "按堆栈版本和作业编号读取堆栈命令状态", Response: StackCommandJob{}}, s.getStackCommandJob)
	s.registerDeclared(m, httpx.RouteSpec{Method: http.MethodGet, Pattern: "/environments/{project}/deploy/templates/{templateId}/stack-ops", Permission: perm.PermDeployTemplateRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "deploy", Summary: "读取模板堆栈运维配置"}, s.getTemplateStackOps)
	s.registerDeclared(m, httpx.RouteSpec{Method: http.MethodPut, Pattern: "/environments/{project}/deploy/templates/{templateId}/stack-ops", Permission: perm.PermDeployTemplateWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "deploy", Summary: "保存模板堆栈运维配置", Request: DeployStackOpsSaveRequest{}}, s.saveTemplateStackOps)
	s.registerDeclared(m, httpx.RouteSpec{Method: http.MethodGet, Pattern: "/environments/{project}/deploy/stacks/{stackId}/ops", Permission: perm.PermDeployStackRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "deploy", Summary: "获取部署堆栈运维视图"}, s.getStackOpsView)
	s.registerDeclared(m, httpx.RouteSpec{Method: http.MethodPost, Pattern: "/environments/{project}/deploy/stacks/{stackId}/ops/commands/{commandName}/run", Permission: perm.PermDeployStackOpsExec, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "deploy", Summary: "执行部署堆栈运维命令", Request: DeployStackOpsCommandRunRequest{}, Response: DeployStackOpsCommandRunResponse{}}, s.runStackOpsCommand)
	s.registerDeclared(m, httpx.RouteSpec{Method: http.MethodPost, Pattern: "/environments/{project}/deploy/stacks/{stackId}/ops/status/check", Permission: perm.PermDeployStackOpsExec, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "deploy", Summary: "触发部署堆栈状态检查", Request: DeployStackOpsStatusCheckRequest{}}, s.triggerStackOpsStatusCheck)
}

func stackOpsRequestID(w http.ResponseWriter, r *http.Request) string {
	src := w.Header()
	if src.Get(httpx.RequestIDHeader) == "" && r != nil {
		src = r.Header
	}
	return httpx.SetRequestID(w.Header(), src)
}

// writeTemplateStackOpsError separates typed validation/sentinel rejections
// from database/driver/wrapped internal errors while keeping the original
// HTTP status code and recording a safe request-ID log entry.
func writeTemplateStackOpsError(w http.ResponseWriter, r *http.Request, op, fallback string, err error) {
	if fe, ok := httpx.AsFieldErrors(err); ok {
		httpx.FailFields(w, fe.List())
		return
	}
	var re *httpx.ReleaseError
	if errors.As(err, &re) {
		httpx.RespondReleaseError(w, re)
		return
	}
	switch {
	case errors.Is(err, stack.ErrCheckConfig):
		httpx.Fail(w, http.StatusUnprocessableEntity, stack.ErrCheckConfig.Error())
		return
	case errors.Is(err, stack.ErrStackOpsNotInitialized):
		httpx.Fail(w, http.StatusUnprocessableEntity, stack.ErrStackOpsNotInitialized.Error())
		return
	case errors.Is(err, stack.ErrInvalidTemplateID):
		httpx.Fail(w, http.StatusUnprocessableEntity, stack.ErrInvalidTemplateID.Error())
		return
	}
	var pqErr *pq.Error
	if errors.As(err, &pqErr) && pqErr.Code == "23505" {
		httpx.Fail(w, http.StatusUnprocessableEntity, "同一模板版本内的堆栈运维命令或状态检查名称不能重复")
		return
	}
	reqID := stackOpsRequestID(w, r)
	log.Printf("request failed id=%s: %s (type=%T)", reqID, op, err)
	httpx.Fail(w, http.StatusUnprocessableEntity, fallback)
}

func (s *Service) getTemplateStackOps(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	project := r.PathValue("project")
	templateID := strings.TrimSpace(r.PathValue("templateId"))
	version := strings.TrimSpace(r.URL.Query().Get("version"))
	if templateID == "" {
		httpx.Fail(w, http.StatusUnprocessableEntity, "部署模板标识不能为空")
		return
	}
	scoped, cleanup, err := s.OpenEnvScope(r.Context(), project)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	defer cleanup()
	tx, err := scoped.DB.BeginTx(r.Context(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	cfg, err := s.GetTemplateStackOpsTx(r.Context(), tx, scoped.AppID, templateID, version)
	if err != nil {
		writeTemplateStackOpsError(w, r, "get template stack ops", "读取堆栈运维配置失败，请稍后重试或联系管理员", err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, cfg)
}

func (s *Service) saveTemplateStackOps(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	project := r.PathValue("project")
	templateID := strings.TrimSpace(r.PathValue("templateId"))
	version := strings.TrimSpace(r.URL.Query().Get("version"))
	if templateID == "" {
		httpx.Fail(w, http.StatusUnprocessableEntity, "部署模板标识不能为空")
		return
	}
	var body DeployStackOpsSaveRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20)).Decode(&body); err != nil {
		httpx.Fail(w, http.StatusBadRequest, "堆栈运维配置格式无效")
		return
	}
	if version == "" {
		version = strings.TrimSpace(body.TemplateVersion)
	}
	scoped, cleanup, err := s.OpenEnvScope(r.Context(), project)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	defer cleanup()
	tx, err := scoped.DB.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	saved, err := s.SaveTemplateStackOpsTx(r.Context(), tx, scoped.AppID, templateID, version, actor.ID, body.Commands, body.StatusChecks)
	if err != nil {
		writeTemplateStackOpsError(w, r, "save template stack ops", "保存堆栈运维配置失败，请稍后重试或联系管理员", err)
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	_ = s.AuditPlatformEvent(r.Context(), project, actor.ID, "deploy.template.stack_ops.save", templateID)
	httpx.WriteJSON(w, http.StatusOK, saved)
}

func decodeCommandRun(w http.ResponseWriter, r *http.Request, in *DeployStackOpsCommandRunRequest) bool {
	if r.Body == nil || r.Body == http.NoBody {
		return true
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
	if err != nil {
		return false
	}
	trimmed := bytes.Trim(raw, " \t\r\n")
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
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
		case "confirmEnvironment":
			var confirm *string
			if d.Decode(&confirm) != nil || confirm == nil {
				return false
			}
			in.ConfirmEnvironment = *confirm
		case "expectedBinding":
			var binding *string
			if d.Decode(&binding) != nil || binding == nil || len(*binding) != 64 || strings.Trim(*binding, "0123456789abcdef") != "" {
				return false
			}
			in.ExpectedBinding = *binding
		default:
			// Explicitly reject client-supplied member/host/target/parameter overrides.
			return false
		}
	}
	end, err := d.Token()
	return err == nil && end == json.Delim('}') && d.Decode(new(any)) == io.EOF
}

func (s *Service) runStackOpsCommand(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	project := r.PathValue("project")
	stackID := strings.TrimSpace(r.PathValue("stackId"))
	commandName := strings.TrimSpace(r.PathValue("commandName"))
	if stackID == "" || commandName == "" {
		httpx.Fail(w, http.StatusUnprocessableEntity, "堆栈编号与命令名不能为空")
		return
	}
	var body DeployStackOpsCommandRunRequest
	if !decodeCommandRun(w, r, &body) {
		httpx.Fail(w, 400, "堆栈命令请求格式无效")
		return
	}
	if err := httpx.RequireProductionConfirm(r.Context(), s.controlDB(), project, body.ConfirmEnvironment); err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	scoped, cleanup, err := s.OpenEnvScope(r.Context(), project)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	defer cleanup()
	tx, err := scoped.DB.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	app := scoped.AppID
	scope := s.scope(r, app, actor.ID, body.ConfirmEnvironment)
	if err = scope.Authorize(r.Context(), tx, true); err != nil {
		statusError(w, err)
		return
	}
	bound, err := scope.Read(r.Context(), tx, true)
	if err != nil {
		statusError(w, err)
		return
	}
	if !bound.Legacy {
		s.runModernStackOpsCommand(w, r, tx, scoped, actor, project, stackID, commandName, body, bound)
		return
	}
	if body.ExpectedBinding != "" || bound.Config.TemplateVersion == "" {
		httpx.Fail(w, 409, "原运维命令需要单个已绑定版本的成员")
		return
	}
	chosen := stackCommand(bound, commandName)
	if chosen == nil {
		httpx.Fail(w, http.StatusNotFound, "模板堆栈运维配置中不存在命令: "+commandName)
		return
	}
	if err = stack.LockStackCommand(r.Context(), tx, app, *chosen); err != nil {
		statusError(w, err)
		return
	}
	if chosen.ScriptStatus != "approved" {
		httpx.Fail(w, http.StatusUnprocessableEntity, "命令绑定的脚本未处于已登记状态("+chosen.ScriptStatus+")，无法执行")
		return
	}
	var scriptType, scriptContent, scriptStatus, storedDigest string
	err = tx.QueryRowContext(r.Context(), `SELECT lower(coalesce(type,'shell')), coalesce(content,''), coalesce(script_status,''), coalesce(sha256,'') FROM ops_scripts WHERE appid=$1 AND id=$2 FOR SHARE`, app, chosen.ScriptID).
		Scan(&scriptType, &scriptContent, &scriptStatus, &storedDigest)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, http.StatusUnprocessableEntity, "命令绑定的脚本不存在")
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if ops.NormalizeScriptStatus(scriptStatus) != ops.ScriptStatusApproved {
		httpx.Fail(w, http.StatusUnprocessableEntity, "命令绑定的脚本尚未登记，无法执行")
		return
	}
	actualDigest := release.ReleaseHash([]byte(scriptContent))
	if !strings.EqualFold(strings.TrimSpace(storedDigest), actualDigest) {
		httpx.Fail(w, http.StatusUnprocessableEntity, "命令绑定的脚本内容与批准时不一致，无法执行")
		return
	}
	user, _ := bound.Doc["runUser"].(string)
	if strings.TrimSpace(chosen.ExecUser) != "" {
		user = strings.TrimSpace(chosen.ExecUser)
	}
	hostName, _ := bound.Doc["hostName"].(string)
	hostIP, _ := bound.Doc["hostIp"].(string)
	jobID := store.UID()
	timeout := chosen.TimeoutSeconds
	if timeout <= 0 {
		timeout = 300
	}
	req := deploy.StackCommandRequest{
		JobID:       jobID,
		App:         app,
		Actor:       actor.ID,
		StackID:     stackID,
		CommandName: commandName,
		HostName:    hostName,
		Address:     hostIP,
		ExecUser:    user,
		ScriptID:    chosen.ScriptID,
		ScriptType:  scriptType,
		Script:      scriptContent,
		Digest:      release.ReleaseHash([]byte(scriptContent)),
		Parameters:  s.ResolveStackParamMapping(bound.Doc, chosen.ParamMappings),
		TimeoutSec:  timeout,
		Request:     r,
	}
	receipt, err := scoped.Service.queueCommandTx(r.Context(), tx, req, true)
	if err != nil {
		var rejected deploy.IACScriptRejection
		if errors.As(err, &rejected) {
			httpx.Fail(w, http.StatusUnprocessableEntity, rejected.Error())
			return
		}
		httpx.RespondReleaseError(w, err)
		return
	}
	receipt, err = bindCommandJob(r.Context(), tx, bound, *chosen, jobID, receipt)
	if err != nil {
		statusError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if s.RecordExternalChange != nil && strings.TrimSpace(hostName) != "" {
		actorLabel := strings.TrimSpace(actor.Name)
		if actorLabel == "" {
			actorLabel = actor.ID
		}
		_ = s.RecordExternalChange(r.Context(), project, hostName, "stack_ops", jobID, "堆栈命令 "+commandName, actorLabel)
	}
	_ = s.AuditPlatformEvent(r.Context(), project, actor.ID, "deploy.stack.command.run", stackID+":"+commandName)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"jobId":       jobID,
		"stackId":     stackID,
		"commandName": commandName,
		"receipt":     receipt,
	})
}

func (s *Service) StackCommandBackend() deploy.StackCommandBackend {
	return deploy.StackCommandBackend{
		Queue: s.queueStackCommandTx,
		State: s.readStackCommandStateTx,
	}
}

// queueStackCommandTx dispatches a stack ops command through internal/exec
// (via opsService().DispatchBasicJobTx), transparently routing to Go Agent or Salt.
func (s *Service) queueStackCommandTx(ctx context.Context, tx *sql.Tx, req deploy.StackCommandRequest) (exec.Receipt, error) {
	return s.queueCommandTx(ctx, tx, req, false)
}

func (s *Service) queueCommandTx(ctx context.Context, tx *sql.Tx, req deploy.StackCommandRequest, v1 bool) (exec.Receipt, error) {
	if err := ops.CheckBasicScriptRules(ctx, tx, req.Script); err != nil {
		var rejected *httpx.ReleaseError
		if errors.As(err, &rejected) {
			return exec.Receipt{}, deploy.IACScriptRejection(rejected.Message)
		}
		return exec.Receipt{}, err
	}
	env := s.LegacyProject()
	timeout := req.TimeoutSec
	if timeout <= 0 {
		timeout = 300
	}
	scriptType := strings.ToLower(strings.TrimSpace(req.ScriptType))
	if scriptType == "" {
		scriptType = "shell"
	}
	work := agentproto.OperationWork{
		User:         req.ExecUser,
		ScriptType:   scriptType,
		ScriptDigest: req.Digest,
		Parameters:   req.Parameters,
		Timeout:      timeout,
	}
	wire, err := json.Marshal(work)
	if err != nil {
		return exec.Receipt{}, err
	}
	public := string(wire)
	if v1 {
		public = "{}"
	}
	fp := stackCommandFingerprintPrefix + req.StackID + "/" + req.JobID
	deadline := time.Now().Add(time.Duration(timeout) * time.Second)
	if _, err = tx.ExecContext(ctx, `INSERT INTO ops_jobs(job_oid,job_name,appid,job_group,status,content,timeout,apply_type,created_by,last_updated_by,created_date,last_updated_date,start_time)
 VALUES($1,$2,$3,'runscript','running',$4,$5,0,$6,$6,clock_timestamp(),clock_timestamp(),clock_timestamp())`, req.JobID, "堆栈运维:"+req.CommandName, req.App, public, timeout, req.Actor); err != nil {
		return exec.Receipt{}, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO ops_basic_jobs(job,kind,parameters,payload,size_bytes,digest,requester,fingerprint,deadline)
 VALUES($1,'runscript',$2,$3,$4,$5,$6,$7,$8)`, req.JobID, string(wire), []byte(req.Script), len(req.Script), req.Digest, req.Actor, fp, deadline); err != nil {
		return exec.Receipt{}, err
	}
	mode := 0
	in := ops.BasicJobInput{
		Type:    "runscript",
		Timeout: timeout,
		Mode:    &mode,
		Servers: []ops.BasicServer{{HostName: req.HostName, Address: req.Address}},
	}
	dispatch := s.DispatchStackTargets
	if !v1 || dispatch == nil {
		dispatch = s.OpsService().DispatchBasicJobTx
	}
	receipts, err := dispatch(ctx, tx, env, req.App, req.Actor, req.JobID, "runscript", in, work, true)
	if err != nil {
		var rejected *httpx.ReleaseError
		if errors.As(err, &rejected) {
			return exec.Receipt{}, deploy.IACScriptRejection(rejected.Message)
		}
		return exec.Receipt{}, err
	}
	if len(receipts) != 1 {
		return exec.Receipt{}, deploy.IACScriptRejection("堆栈运维命令未返回有效主机回执")
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO ops_job_logs(id,job_oid,running_log,created_date,created_by)
 VALUES($1,$1,jsonb_build_array(jsonb_build_object('taskType','start','message','已通过统一执行通道登记堆栈运维命令'))::text,clock_timestamp(),$2)`, req.JobID, req.Actor); err != nil {
		return exec.Receipt{}, err
	}
	return receipts[0], nil
}

func (s *Service) readStackCommandStateTx(ctx context.Context, tx *sql.Tx, jobID, app string) (deploy.StackCommandStatus, error) {
	var status, transport string
	var receipt []byte
	var expired bool
	err := tx.QueryRowContext(ctx, `SELECT t.status, t.transport, coalesce(t.receipt,'{}'::jsonb), j.deadline <= clock_timestamp()
 FROM ops_basic_targets t
 JOIN ops_basic_jobs j ON j.job=t.job
 JOIN ops_jobs o ON o.job_oid=j.job
 WHERE j.job=$1 AND o.appid=$2 AND starts_with(j.fingerprint,$3)
 ORDER BY t.ordinal LIMIT 1`, jobID, app, stackCommandFingerprintPrefix).Scan(&status, &transport, &receipt, &expired)
	if errors.Is(err, sql.ErrNoRows) {
		return deploy.StackCommandStatus{}, nil
	}
	if err != nil {
		return deploy.StackCommandStatus{}, err
	}
	out := deploy.StackCommandStatus{
		Status:  status,
		Channel: exec.Channel(transport),
	}
	if (status == "queued" || status == "running") && expired {
		out.Status = "timeout"
		out.Message = "堆栈运维命令执行超时"
		return out, nil
	}
	if status == "queued" || status == "running" {
		return out, nil
	}
	var res agentproto.OperationResult
	if json.Unmarshal(receipt, &res) == nil {
		out.Message = res.Message
		if res.IACScript != nil {
			out.ExitCode = res.IACScript.ExitCode
			out.Outputs = res.IACScript.Outputs
		}
	}
	if status == "failed" || status == "canceled" {
		out.Status = "fail"
	}
	return out, nil
}
