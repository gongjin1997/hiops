package stackops

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"hiops/internal/agentproto"
	"hiops/internal/approval"
	deploy "hiops/internal/deploy/contract"
	"hiops/internal/exec"
	"hiops/internal/httpx"

	"hiops/internal/iam/perm"
	"hiops/internal/observe"
	"hiops/internal/ops"
	"hiops/internal/release"
	"hiops/internal/store"
)

const stackCommandFingerprintPrefix = "stack-cmd-v1/"

func (s *Service) RegisterRoutes(m *http.ServeMux) {
	s.registerDeclared(m, httpx.RouteSpec{Method: http.MethodGet, Pattern: "/environments/{project}/deploy/templates/{templateId}/stack-ops", Permission: perm.PermDeployTemplateRead, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, s.getTemplateStackOps)
	s.registerDeclared(m, httpx.RouteSpec{Method: http.MethodPut, Pattern: "/environments/{project}/deploy/templates/{templateId}/stack-ops", Permission: perm.PermDeployTemplateWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, s.saveTemplateStackOps)
	s.registerDeclared(m, httpx.RouteSpec{Method: http.MethodGet, Pattern: "/environments/{project}/deploy/stacks/{stackId}/ops", Permission: perm.PermDeployStackRead, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, s.getStackOpsView)
	s.registerDeclared(m, httpx.RouteSpec{Method: http.MethodPost, Pattern: "/environments/{project}/deploy/stacks/{stackId}/ops/commands/{commandName}/run", Permission: perm.PermDeployStackOpsExec, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, s.runStackOpsCommand)
	s.registerDeclared(m, httpx.RouteSpec{Method: http.MethodPost, Pattern: "/environments/{project}/deploy/stacks/{stackId}/ops/status/check", Permission: perm.PermDeployStackOpsExec, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, s.triggerStackOpsStatusCheck)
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
		httpx.Fail(w, http.StatusInternalServerError, "读取堆栈运维配置失败")
		return
	}
	defer tx.Rollback()
	cfg, err := s.GetTemplateStackOpsTx(r.Context(), tx, scoped.AppID, templateID, version)
	if err != nil {
		httpx.Fail(w, http.StatusUnprocessableEntity, err.Error())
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
	var body struct {
		TemplateVersion string                   `json:"templateVersion"`
		Commands        []deploy.StackOpsCommand `json:"commands"`
		StatusChecks    []deploy.StackOpsCheck   `json:"statusChecks"`
	}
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
		httpx.Fail(w, http.StatusInternalServerError, "保存堆栈运维配置失败")
		return
	}
	defer tx.Rollback()
	saved, err := s.SaveTemplateStackOpsTx(r.Context(), tx, scoped.AppID, templateID, version, actor.ID, body.Commands, body.StatusChecks)
	if err != nil {
		httpx.Fail(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "提交堆栈运维配置失败")
		return
	}
	_ = s.AuditPlatformEvent(r.Context(), project, actor.ID, "deploy.template.stack_ops.save", templateID)
	httpx.WriteJSON(w, http.StatusOK, saved)
}

func (s *Service) getStackOpsView(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	project := r.PathValue("project")
	stackID := strings.TrimSpace(r.PathValue("stackId"))
	scoped, cleanup, err := s.OpenEnvScope(r.Context(), project)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	defer cleanup()
	tx, err := scoped.DB.BeginTx(r.Context(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "读取堆栈运维视图失败")
		return
	}
	defer tx.Rollback()
	stack, cfg, err := s.ResolveStackOpsForStack(r.Context(), tx, scoped.AppID, stackID)
	if err != nil {
		httpx.Fail(w, http.StatusNotFound, err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"stackId":            stackID,
		"hostName":           stack["hostName"],
		"hostIp":             stack["hostIp"],
		"runningStatus":      stack["runningStatus"],
		"serviceStatus":      stack["serviceStatus"],
		"lastStatusCheckAt":  stack["lastStatusCheckAt"],
		"statusCheckResults": stack["statusCheckResults"],
		"templateId":         cfg.TemplateID,
		"templateVersion":    cfg.TemplateVersion,
		"hasNewerOpsConfig":  cfg.HasNewerOpsConfig,
		"commands":           cfg.Commands,
		"statusChecks":       cfg.StatusChecks,
	})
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
	scoped, cleanup, err := s.OpenEnvScope(r.Context(), project)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	defer cleanup()
	tx, err := scoped.DB.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "启动堆栈运维命令失败")
		return
	}
	defer tx.Rollback()
	app := scoped.AppID
	stack, cfg, err := s.ResolveStackOpsForStack(r.Context(), tx, app, stackID)
	if err != nil {
		httpx.Fail(w, http.StatusNotFound, err.Error())
		return
	}
	var chosen *deploy.StackOpsCommand
	for i := range cfg.Commands {
		if cfg.Commands[i].CommandName == commandName {
			c := cfg.Commands[i]
			chosen = &c
			break
		}
	}
	if chosen == nil {
		httpx.Fail(w, http.StatusNotFound, "模板堆栈运维配置中不存在命令: "+commandName)
		return
	}
	if chosen.ScriptStatus != "approved" {
		httpx.Fail(w, http.StatusUnprocessableEntity, "命令绑定的脚本未处于已批准状态("+chosen.ScriptStatus+")，无法执行")
		return
	}
	var scriptType, scriptContent, scriptStatus, storedDigest string
	err = tx.QueryRowContext(r.Context(), `SELECT lower(coalesce(type,'shell')), coalesce(content,''), coalesce(script_status,''), coalesce(sha256,'') FROM ops_scripts WHERE appid=$1 AND id=$2`, app, chosen.ScriptID).
		Scan(&scriptType, &scriptContent, &scriptStatus, &storedDigest)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, http.StatusUnprocessableEntity, "命令绑定的脚本不存在")
		return
	}
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "查询命令脚本失败")
		return
	}
	if ops.NormalizeScriptStatus(scriptStatus) != ops.ScriptStatusApproved {
		httpx.Fail(w, http.StatusUnprocessableEntity, "命令绑定的脚本尚未批准，无法执行")
		return
	}
	actualDigest := release.ReleaseHash([]byte(scriptContent))
	if !strings.EqualFold(strings.TrimSpace(storedDigest), actualDigest) {
		httpx.Fail(w, http.StatusUnprocessableEntity, "命令绑定的脚本内容与批准时不一致，无法执行")
		return
	}
	user, _ := stack["runUser"].(string)
	if strings.TrimSpace(chosen.ExecUser) != "" {
		user = strings.TrimSpace(chosen.ExecUser)
	}
	hostName, _ := stack["hostName"].(string)
	hostIP, _ := stack["hostIp"].(string)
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
		Parameters:  s.ResolveStackParamMapping(stack, chosen.ParamMappings),
		TimeoutSec:  timeout,
		Request:     r,
	}
	receipt, err := scoped.Service.queueStackCommandTx(r.Context(), tx, req)
	if err != nil {
		var rejected deploy.IACScriptRejection
		if errors.As(err, &rejected) {
			httpx.Fail(w, http.StatusUnprocessableEntity, rejected.Error())
			return
		}
		httpx.RespondReleaseError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "提交堆栈运维作业失败")
		return
	}
	_ = s.AuditPlatformEvent(r.Context(), project, actor.ID, "deploy.stack.command.run", stackID+":"+commandName)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"jobId":       jobID,
		"stackId":     stackID,
		"commandName": commandName,
		"receipt":     receipt,
	})
}

func (s *Service) triggerStackOpsStatusCheck(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	project := r.PathValue("project")
	stackID := strings.TrimSpace(r.PathValue("stackId"))
	scoped, cleanup, err := s.OpenEnvScope(r.Context(), project)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	defer cleanup()
	rtx, err := scoped.DB.BeginTx(r.Context(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "读取堆栈状态检查配置失败")
		return
	}
	app := scoped.AppID
	stack, cfg, err := s.ResolveStackOpsForStack(r.Context(), rtx, app, stackID)
	_ = rtx.Rollback()
	if err != nil {
		httpx.Fail(w, http.StatusNotFound, err.Error())
		return
	}
	if len(cfg.StatusChecks) == 0 {
		httpx.Fail(w, http.StatusUnprocessableEntity, "这个模板没有配置状态检查")
		return
	}
	hostName, _ := stack["hostName"].(string)
	hostIP, _ := stack["hostIp"].(string)
	results, verdict, err := scoped.Service.RunStackOpsChecks(r.Context(), app, actor.ID, stackID, hostName, hostIP, cfg.StatusChecks)
	if err != nil {
		httpx.Fail(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	wtx, err := scoped.DB.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "保存堆栈状态检查结果失败")
		return
	}
	defer wtx.Rollback()
	if err := s.UpdateStackCheckResultTx(r.Context(), wtx, app, stackID, verdict, results); err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "更新堆栈状态失败")
		return
	}
	if err := wtx.Commit(); err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "提交堆栈状态检查结果失败")
		return
	}
	_ = s.AuditPlatformEvent(r.Context(), project, actor.ID, "deploy.stack.status.check", stackID)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"stackId": stackID,
		"verdict": verdict,
		"results": results,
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
	if err := ops.CheckBasicScriptRules(ctx, tx, req.Script); err != nil {
		return exec.Receipt{}, deploy.IACScriptRejection(err.Error())
	}
	env := s.LegacyProject()
	if req.Request != nil {
		// Enforce high-risk policy for stack.command (primary) or command.run (fallback) on the control DB.
		consumeStackRisk := func(ctrlTx *sql.Tx) error {
			requiredOp := ""
			if enabled, err := approval.ReadRiskPolicy(ctx, ctrlTx, env, approval.RiskStackCommand); err != nil {
				return err
			} else if enabled {
				requiredOp = approval.RiskStackCommand
			} else if enabled, err := approval.ReadRiskPolicy(ctx, ctrlTx, env, approval.RiskRunScript); err != nil {
				return err
			} else if enabled {
				requiredOp = approval.RiskRunScript
			}
			if requiredOp == "" {
				return nil
			}
			_, err := approval.ConsumeOperationRisk(req.Request, ctrlTx, req.Actor, env, requiredOp, req.App)
			return err
		}
		var riskErr error
		if s.RootDB == nil || s.DB == s.controlDB() {
			riskErr = consumeStackRisk(tx)
		} else {
			ctrlTx, beginErr := s.controlDB().BeginTx(ctx, nil)
			if beginErr != nil {
				return exec.Receipt{}, beginErr
			}
			riskErr = consumeStackRisk(ctrlTx)
			if riskErr == nil {
				riskErr = ctrlTx.Commit()
			} else {
				_ = ctrlTx.Rollback()
			}
		}
		if riskErr != nil {
			var denied *httpx.ReleaseError
			if errors.As(riskErr, &denied) {
				return exec.Receipt{}, deploy.IACScriptRejection(denied.Message)
			}
			return exec.Receipt{}, riskErr
		}
	}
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
	fp := stackCommandFingerprintPrefix + req.StackID + "/" + req.JobID
	deadline := time.Now().Add(time.Duration(timeout) * time.Second)
	if _, err = tx.ExecContext(ctx, `INSERT INTO ops_jobs(job_oid,job_name,appid,job_group,status,content,timeout,apply_type,created_by,last_updated_by,created_date,last_updated_date,start_time)
 VALUES($1,$2,$3,'runscript','running',$4,$5,0,$6,$6,clock_timestamp(),clock_timestamp(),clock_timestamp())`, req.JobID, "堆栈运维:"+req.CommandName, req.App, string(wire), timeout, req.Actor); err != nil {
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
	receipts, err := s.OpsService().DispatchBasicJobTx(ctx, tx, env, req.App, req.Actor, req.JobID, "runscript", in, work, true)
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

func (s *Service) RunStackOpsChecks(ctx context.Context, app, actor, stackID, hostName, address string, checks []deploy.StackOpsCheck) ([]observe.CheckResult, string, error) {
	env := s.LegacyProject()
	platformDB := s.controlDB()
	allResults := make([]observe.CheckResult, 0, len(checks))
	verdicts := make([]string, 0, len(checks))
	for _, chk := range checks {
		cfg := chk.Config
		if len(cfg.TargetHosts) == 0 && strings.TrimSpace(hostName) != "" {
			cfg.TargetHosts = []string{hostName}
		}
		timeout := chk.TimeoutSeconds
		if timeout <= 0 {
			timeout = 15
		}
		def := observe.CheckDefinition{
			ID:                   chk.ID,
			ProjectID:            env,
			Name:                 chk.Name,
			ScopeType:            observe.ScopeStack,
			ScopeID:              chk.TemplateID,
			CheckType:            chk.CheckType,
			Executor:             observe.ExecutorNode,
			Config:               cfg,
			TimeoutSeconds:       timeout,
			Attempts:             1,
			IntervalSeconds:      1,
			PassThresholdPercent: 100,
			Status:               observe.CheckStatusActive,
		}
		cfgJSON, _ := json.Marshal(def.Config)
		if _, err := platformDB.ExecContext(ctx, `INSERT INTO observe_checks
 (id,project_id,scope_type,scope_id,stage,name,check_type,executor,status,config,startup_delay_seconds,attempts,interval_seconds,timeout_seconds,pass_threshold_percent,period_seconds,alert_after_failures,created_by,updated_by)
 VALUES($1,$2,'stack',$3,'',$4,$5,'node','active',$6::jsonb,0,1,1,$7,100,0,3,$8,$8)
 ON CONFLICT (id) DO UPDATE SET
  name=EXCLUDED.name,
  check_type=EXCLUDED.check_type,
  config=EXCLUDED.config,
  timeout_seconds=EXCLUDED.timeout_seconds,
  updated_by=EXCLUDED.updated_by,
  updated_at=now()`,
			def.ID, env, def.ScopeID, def.Name, def.CheckType, string(cfgJSON), def.TimeoutSeconds, actor); err != nil {
			return nil, observe.VerdictFailed, err
		}
		run, err := s.RunNodeServiceCheck(ctx, env, actor, def, cfg.TargetHosts, observe.TriggerStack, stackID)
		if err != nil {
			return nil, observe.VerdictFailed, err
		}
		allResults = append(allResults, run.Results...)
		verdicts = append(verdicts, run.Status)
	}
	eval := observe.EvaluateRun(verdicts, 100)
	return allResults, eval.Verdict, nil
}
