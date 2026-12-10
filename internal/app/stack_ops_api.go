package app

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
	auditpkg "hiops/internal/audit"
	"hiops/internal/deploy"
	"hiops/internal/exec"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/observe"
	"hiops/internal/ops"
	"hiops/internal/store"
)

const stackCommandFingerprintPrefix = "stack-cmd-v1/"

func (s *Server) registerStackOpsRoutes(m *http.ServeMux) {
	s.registerDeclared(m, httpx.RouteSpec{Method: http.MethodGet, Pattern: "/environments/{project}/deploy/templates/{templateId}/stack-ops", Permission: iam.PermDeployTemplateRead, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, s.getTemplateStackOps)
	s.registerDeclared(m, httpx.RouteSpec{Method: http.MethodPut, Pattern: "/environments/{project}/deploy/templates/{templateId}/stack-ops", Permission: iam.PermDeployTemplateWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, s.saveTemplateStackOps)
	s.registerDeclared(m, httpx.RouteSpec{Method: http.MethodGet, Pattern: "/environments/{project}/deploy/stacks/{stackId}/ops", Permission: iam.PermDeployStackRead, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, s.getStackOpsView)
	s.registerDeclared(m, httpx.RouteSpec{Method: http.MethodPost, Pattern: "/environments/{project}/deploy/stacks/{stackId}/ops/commands/{commandName}/run", Permission: iam.PermDeployStackOpsExec, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, s.runStackOpsCommand)
	s.registerDeclared(m, httpx.RouteSpec{Method: http.MethodPost, Pattern: "/environments/{project}/deploy/stacks/{stackId}/ops/status/check", Permission: iam.PermDeployStackOpsExec, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, s.triggerStackOpsStatusCheck)
}

func (s *Server) openStackOpsScope(ctx context.Context, project string) (*Server, func(), error) {
	if project == s.legacyProject() {
		return s, func() {}, nil
	}
	scoped, err := s.legacyEnvironment(ctx, project)
	if err != nil {
		return nil, nil, err
	}
	return scoped.server, func() { _ = scoped.db.Close() }, nil
}

func (s *Server) getTemplateStackOps(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.project(w, r, "viewer"); !ok {
		return
	}
	project := r.PathValue("project")
	templateID := strings.TrimSpace(r.PathValue("templateId"))
	version := strings.TrimSpace(r.URL.Query().Get("version"))
	if templateID == "" {
		fail(w, http.StatusUnprocessableEntity, "部署模板标识不能为空")
		return
	}
	scoped, cleanup, err := s.openStackOpsScope(r.Context(), project)
	if err != nil {
		respondReleaseError(w, err)
		return
	}
	defer cleanup()
	tx, err := scoped.DB.BeginTx(r.Context(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		fail(w, http.StatusInternalServerError, "读取堆栈运维配置失败")
		return
	}
	defer tx.Rollback()
	cfg, err := deploy.GetTemplateStackOpsTx(r.Context(), tx, scoped.legacyAppID(), templateID, version)
	if err != nil {
		fail(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, cfg)
}

func (s *Server) saveTemplateStackOps(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.project(w, r, "operator")
	if !ok {
		return
	}
	project := r.PathValue("project")
	templateID := strings.TrimSpace(r.PathValue("templateId"))
	version := strings.TrimSpace(r.URL.Query().Get("version"))
	if templateID == "" {
		fail(w, http.StatusUnprocessableEntity, "部署模板标识不能为空")
		return
	}
	var body struct {
		TemplateVersion string                   `json:"templateVersion"`
		Commands        []deploy.StackOpsCommand `json:"commands"`
		StatusChecks    []deploy.StackOpsCheck   `json:"statusChecks"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20)).Decode(&body); err != nil {
		fail(w, http.StatusBadRequest, "堆栈运维配置格式无效")
		return
	}
	if version == "" {
		version = strings.TrimSpace(body.TemplateVersion)
	}
	scoped, cleanup, err := s.openStackOpsScope(r.Context(), project)
	if err != nil {
		respondReleaseError(w, err)
		return
	}
	defer cleanup()
	tx, err := scoped.DB.BeginTx(r.Context(), nil)
	if err != nil {
		fail(w, http.StatusInternalServerError, "保存堆栈运维配置失败")
		return
	}
	defer tx.Rollback()
	saved, err := deploy.SaveTemplateStackOpsTx(r.Context(), tx, scoped.legacyAppID(), templateID, version, actor.ID, body.Commands, body.StatusChecks)
	if err != nil {
		fail(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	if err := tx.Commit(); err != nil {
		fail(w, http.StatusInternalServerError, "提交堆栈运维配置失败")
		return
	}
	_ = s.auditPlatformEvent(r.Context(), project, actor.ID, "deploy.template.stack_ops.save", templateID)
	writeJSON(w, http.StatusOK, saved)
}

func (s *Server) getStackOpsView(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.project(w, r, "viewer"); !ok {
		return
	}
	project := r.PathValue("project")
	stackID := strings.TrimSpace(r.PathValue("stackId"))
	scoped, cleanup, err := s.openStackOpsScope(r.Context(), project)
	if err != nil {
		respondReleaseError(w, err)
		return
	}
	defer cleanup()
	tx, err := scoped.DB.BeginTx(r.Context(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		fail(w, http.StatusInternalServerError, "读取堆栈运维视图失败")
		return
	}
	defer tx.Rollback()
	stack, cfg, err := deploy.ResolveStackOpsForStackTx(r.Context(), tx, scoped.legacyAppID(), stackID)
	if err != nil {
		fail(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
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

func (s *Server) runStackOpsCommand(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.project(w, r, "operator")
	if !ok {
		return
	}
	project := r.PathValue("project")
	stackID := strings.TrimSpace(r.PathValue("stackId"))
	commandName := strings.TrimSpace(r.PathValue("commandName"))
	if stackID == "" || commandName == "" {
		fail(w, http.StatusUnprocessableEntity, "堆栈编号与命令名不能为空")
		return
	}
	scoped, cleanup, err := s.openStackOpsScope(r.Context(), project)
	if err != nil {
		respondReleaseError(w, err)
		return
	}
	defer cleanup()
	tx, err := scoped.DB.BeginTx(r.Context(), nil)
	if err != nil {
		fail(w, http.StatusInternalServerError, "启动堆栈运维命令失败")
		return
	}
	defer tx.Rollback()
	app := scoped.legacyAppID()
	stack, cfg, err := deploy.ResolveStackOpsForStackTx(r.Context(), tx, app, stackID)
	if err != nil {
		fail(w, http.StatusNotFound, err.Error())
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
		fail(w, http.StatusNotFound, "模板堆栈运维配置中不存在命令: "+commandName)
		return
	}
	if chosen.ScriptStatus != "approved" {
		fail(w, http.StatusUnprocessableEntity, "命令绑定的脚本未处于已批准状态("+chosen.ScriptStatus+")，无法执行")
		return
	}
	var scriptType, scriptContent, scriptStatus, storedDigest string
	err = tx.QueryRowContext(r.Context(), `SELECT lower(coalesce(type,'shell')), coalesce(content,''), coalesce(script_status,''), coalesce(sha256,'') FROM ops_script_t WHERE appid=$1 AND id=$2`, app, chosen.ScriptID).
		Scan(&scriptType, &scriptContent, &scriptStatus, &storedDigest)
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, http.StatusUnprocessableEntity, "命令绑定的脚本不存在")
		return
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, "查询命令脚本失败")
		return
	}
	if ops.NormalizeScriptStatus(scriptStatus) != ops.ScriptStatusApproved {
		fail(w, http.StatusUnprocessableEntity, "命令绑定的脚本尚未批准，无法执行")
		return
	}
	actualDigest := releaseHash([]byte(scriptContent))
	if !strings.EqualFold(strings.TrimSpace(storedDigest), actualDigest) {
		fail(w, http.StatusUnprocessableEntity, "命令绑定的脚本内容与批准时不一致，无法执行")
		return
	}
	user, _ := stack["runUser"].(string)
	if strings.TrimSpace(chosen.ExecUser) != "" {
		user = strings.TrimSpace(chosen.ExecUser)
	}
	hostName, _ := stack["hostName"].(string)
	hostIP, _ := stack["hostIp"].(string)
	jobID := uid()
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
		Digest:      releaseHash([]byte(scriptContent)),
		Parameters:  deploy.ResolveStackParamMappings(stack, chosen.ParamMappings),
		TimeoutSec:  timeout,
		Request:     r,
	}
	receipt, err := scoped.queueStackCommandTx(r.Context(), tx, req)
	if err != nil {
		var rejected deploy.IACScriptRejection
		if errors.As(err, &rejected) {
			fail(w, http.StatusUnprocessableEntity, rejected.Error())
			return
		}
		respondReleaseError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		fail(w, http.StatusInternalServerError, "提交堆栈运维作业失败")
		return
	}
	_ = s.auditPlatformEvent(r.Context(), project, actor.ID, "deploy.stack.command.run", stackID+":"+commandName)
	writeJSON(w, http.StatusOK, map[string]any{
		"jobId":       jobID,
		"stackId":     stackID,
		"commandName": commandName,
		"receipt":     receipt,
	})
}

func (s *Server) triggerStackOpsStatusCheck(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.project(w, r, "operator")
	if !ok {
		return
	}
	project := r.PathValue("project")
	stackID := strings.TrimSpace(r.PathValue("stackId"))
	scoped, cleanup, err := s.openStackOpsScope(r.Context(), project)
	if err != nil {
		respondReleaseError(w, err)
		return
	}
	defer cleanup()
	rtx, err := scoped.DB.BeginTx(r.Context(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		fail(w, http.StatusInternalServerError, "读取堆栈状态检查配置失败")
		return
	}
	app := scoped.legacyAppID()
	stack, cfg, err := deploy.ResolveStackOpsForStackTx(r.Context(), rtx, app, stackID)
	_ = rtx.Rollback()
	if err != nil {
		fail(w, http.StatusNotFound, err.Error())
		return
	}
	if len(cfg.StatusChecks) == 0 {
		fail(w, http.StatusUnprocessableEntity, "这个模板没有配置状态检查")
		return
	}
	hostName, _ := stack["hostName"].(string)
	hostIP, _ := stack["hostIp"].(string)
	results, verdict, err := scoped.runStackOpsChecks(r.Context(), app, actor.ID, stackID, hostName, hostIP, cfg.StatusChecks)
	if err != nil {
		fail(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	wtx, err := scoped.DB.BeginTx(r.Context(), nil)
	if err != nil {
		fail(w, http.StatusInternalServerError, "保存堆栈状态检查结果失败")
		return
	}
	defer wtx.Rollback()
	if err := deploy.UpdateStackCheckResultTx(r.Context(), wtx, app, stackID, verdict, results); err != nil {
		fail(w, http.StatusInternalServerError, "更新堆栈状态失败")
		return
	}
	if err := wtx.Commit(); err != nil {
		fail(w, http.StatusInternalServerError, "提交堆栈状态检查结果失败")
		return
	}
	_ = s.auditPlatformEvent(r.Context(), project, actor.ID, "deploy.stack.status.check", stackID)
	writeJSON(w, http.StatusOK, map[string]any{
		"stackId": stackID,
		"verdict": verdict,
		"results": results,
	})
}

func (s *Server) stackCommandBackend() deploy.StackCommandBackend {
	return deploy.StackCommandBackend{
		Queue: s.queueStackCommandTx,
		State: s.readStackCommandStateTx,
	}
}

// queueStackCommandTx dispatches a stack ops command through internal/exec
// (via opsService().DispatchBasicJobTx), transparently routing to Go Agent or Salt.
func (s *Server) queueStackCommandTx(ctx context.Context, tx *sql.Tx, req deploy.StackCommandRequest) (exec.Receipt, error) {
	if err := checkBasicScriptRules(ctx, tx, req.Script); err != nil {
		return exec.Receipt{}, deploy.IACScriptRejection(err.Error())
	}
	env := s.legacyProject()
	if req.Request != nil {
		// Enforce high-risk policy for stack.command (primary) or command.run (fallback) on the control DB.
		consumeStackRisk := func(ctrlTx *sql.Tx) error {
			requiredOp := ""
			if enabled, err := readRiskPolicy(ctx, ctrlTx, env, approval.RiskStackCommand); err != nil {
				return err
			} else if enabled {
				requiredOp = approval.RiskStackCommand
			} else if enabled, err := readRiskPolicy(ctx, ctrlTx, env, riskRunScript); err != nil {
				return err
			} else if enabled {
				requiredOp = riskRunScript
			}
			if requiredOp == "" {
				return nil
			}
			_, err := consumeOperationRisk(req.Request, ctrlTx, req.Actor, env, requiredOp, req.App)
			return err
		}
		var riskErr error
		if s.legacyRoot == nil || s.DB == s.platformServer().DB {
			riskErr = consumeStackRisk(tx)
		} else {
			ctrlTx, beginErr := s.platformServer().DB.BeginTx(ctx, nil)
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
			var denied *releaseError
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
	if _, err = tx.ExecContext(ctx, `INSERT INTO ops_job_t(job_oid,job_name,appid,job_group,status,content,timeout,apply_type,created_by,last_updated_by,created_date,last_updated_date,start_time)
 VALUES($1,$2,$3,'runscript','running',$4,$5,0,$6,$6,clock_timestamp(),clock_timestamp(),clock_timestamp())`,
		req.JobID, "堆栈运维:"+req.CommandName, req.App, string(wire), timeout, req.Actor); err != nil {
		return exec.Receipt{}, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO `+store.LegacyTablePrefix+`basic_jobs(job,kind,parameters,payload,size_bytes,digest,requester,fingerprint,deadline)
 VALUES($1,'runscript',$2,$3,$4,$5,$6,$7,$8)`,
		req.JobID, string(wire), []byte(req.Script), len(req.Script), req.Digest, req.Actor, fp, deadline); err != nil {
		return exec.Receipt{}, err
	}
	mode := 0
	in := basicJobInput{
		Type:    "runscript",
		Timeout: timeout,
		Mode:    &mode,
		Servers: []basicServer{{HostName: req.HostName, Address: req.Address}},
	}
	receipts, err := s.opsService().DispatchBasicJobTx(ctx, tx, env, req.App, req.Actor, req.JobID, "runscript", in, work, true)
	if err != nil {
		var rejected *releaseError
		if errors.As(err, &rejected) {
			return exec.Receipt{}, deploy.IACScriptRejection(rejected.Message)
		}
		return exec.Receipt{}, err
	}
	if len(receipts) != 1 {
		return exec.Receipt{}, deploy.IACScriptRejection("堆栈运维命令未返回有效主机回执")
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO ops_job_log_t(id,job_oid,running_log,created_date,created_by)
 VALUES($1,$1,jsonb_build_array(jsonb_build_object('taskType','start','message','已通过统一执行通道登记堆栈运维命令'))::text,clock_timestamp(),$2)`,
		req.JobID, req.Actor); err != nil {
		return exec.Receipt{}, err
	}
	return receipts[0], nil
}

func (s *Server) readStackCommandStateTx(ctx context.Context, tx *sql.Tx, jobID, app string) (deploy.StackCommandStatus, error) {
	var status, transport string
	var receipt []byte
	var expired bool
	err := tx.QueryRowContext(ctx, `SELECT t.status, t.transport, coalesce(t.receipt,'{}'::jsonb), j.deadline <= clock_timestamp()
 FROM `+store.LegacyTablePrefix+`basic_targets t
 JOIN `+store.LegacyTablePrefix+`basic_jobs j ON j.job=t.job
 JOIN ops_job_t o ON o.job_oid=j.job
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

func (s *Server) runStackOpsChecks(ctx context.Context, app, actor, stackID, hostName, address string, checks []deploy.StackOpsCheck) ([]observe.CheckResult, string, error) {
	env := s.legacyProject()
	platformDB := s.platformServer().DB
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
		run, err := s.runNodeServiceCheck(ctx, env, actor, def, cfg.TargetHosts, observe.TriggerStack, stackID)
		if err != nil {
			return nil, observe.VerdictFailed, err
		}
		allResults = append(allResults, run.Results...)
		verdicts = append(verdicts, run.Status)
	}
	eval := observe.EvaluateRun(verdicts, 100)
	return allResults, eval.Verdict, nil
}

func (s *Server) auditPlatformEvent(ctx context.Context, project, actor, action, target string) error {
	return auditpkg.RecordEnvSimple(ctx, s.platformServer().DB, project, actor, action, target)
}
