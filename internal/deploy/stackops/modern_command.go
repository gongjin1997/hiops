package stackops

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"hiops/internal/agentproto"
	deploy "hiops/internal/deploy/contract"
	"hiops/internal/deploy/stack"
	"hiops/internal/exec"
	"hiops/internal/httpx"
	"hiops/internal/ops"
	"hiops/internal/release"
	"hiops/internal/store"
)

var (
	modernParamKeyPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)
	modernReservedEnvKeys = map[string]bool{
		"PATH": true, "LD_PRELOAD": true, "LD_LIBRARY_PATH": true, "IFS": true,
		"ENV": true, "BASH_ENV": true, "SHELL": true, "HOME": true,
		"USER": true, "LOGNAME": true, "TMPDIR": true, "LC_ALL": true,
		"LANG": true, "PYTHONPATH": true, "PYTHONHOME": true, "PYTHONSTARTUP": true,
		"PERL5OPT": true, "RUBYOPT": true, "NODE_OPTIONS": true, "GCONV_PATH": true,
		"HOSTALIASES": true, "LOCALDOMAIN": true, "RES_OPTIONS": true, "TZ": true,
	}
	legacyPerHostPlaceholders = map[string]bool{
		"hostName": true, "hostIp": true,
	}
)

type modernCommandRequest struct {
	JobID       string
	App         string
	Actor       string
	StackID     string
	CommandName string
	Targets     []stack.CommandTarget
	ExecUser    string
	ScriptID    string
	ScriptType  string
	Script      string
	Digest      string
	Parameters  map[string]string
	TimeoutSec  int
}

func (s *Service) runModernStackOpsCommand(
	w http.ResponseWriter,
	r *http.Request,
	tx *sql.Tx,
	scoped EnvScope,
	actor httpx.Actor,
	project, stackID, commandName string,
	body DeployStackOpsCommandRunRequest,
	bound *stack.OpsBinding,
) {
	ctx := r.Context()
	app := scoped.AppID
	if bound.Config.TemplateID == "" || bound.Config.TemplateVersion == "" || len(bound.CommandTargets) == 0 || bound.CommandBinding == "" {
		msg := bound.CommandUnavailableReason
		if msg == "" {
			msg = "堆栈命令目标未绑定或已变更，请刷新后重试"
		}
		httpx.Fail(w, 409, msg)
		return
	}
	if body.ExpectedBinding == "" || body.ExpectedBinding != bound.CommandBinding {
		httpx.Fail(w, 409, "堆栈成员或命令绑定已变更，请刷新后重试")
		return
	}
	chosen := stackCommand(bound, commandName)
	if chosen == nil {
		httpx.Fail(w, http.StatusNotFound, "模板堆栈运维配置中不存在命令: "+commandName)
		return
	}
	if err := stack.LockStackCommand(ctx, tx, app, *chosen); err != nil {
		statusError(w, err)
		return
	}
	active, err := hasActiveModernStackCommandJobTx(ctx, tx, app, stackID, commandName)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if active {
		httpx.Fail(w, 409, "当前堆栈该运维命令仍有未结束的作业，请先查看原作业状态")
		return
	}
	if chosen.ScriptStatus != "approved" {
		httpx.Fail(w, http.StatusUnprocessableEntity, "命令绑定的脚本未处于已登记状态("+chosen.ScriptStatus+")，无法执行")
		return
	}
	var (
		scriptType     string
		scriptContent  string
		scriptStatus   string
		storedDigest   string
		scriptExecUser string
		paramRulesRaw  []byte
		registryRev    int64
	)
	err = tx.QueryRowContext(ctx, `SELECT lower(coalesce(type,'shell')), coalesce(content,''), coalesce(script_status,''),
		coalesce(sha256,''), coalesce(execute_user,''), coalesce(param_rules,'{}'::jsonb), coalesce(registry_revision,0)
		FROM ops_scripts WHERE appid=$1 AND id=$2 FOR SHARE`, app, chosen.ScriptID).
		Scan(&scriptType, &scriptContent, &scriptStatus, &storedDigest, &scriptExecUser, &paramRulesRaw, &registryRev)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, http.StatusUnprocessableEntity, "命令绑定的脚本不存在")
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if ops.NormalizeScriptStatus(scriptStatus) != ops.ScriptStatusApproved || registryRev < 1 {
		httpx.Fail(w, http.StatusUnprocessableEntity, "命令绑定的脚本尚未登记，无法执行")
		return
	}
	actualDigest := release.ReleaseHash([]byte(scriptContent))
	if !strings.EqualFold(strings.TrimSpace(storedDigest), actualDigest) {
		httpx.Fail(w, http.StatusUnprocessableEntity, "命令绑定的脚本内容与批准时不一致，无法执行")
		return
	}
	user := strings.TrimSpace(chosen.ExecUser)
	scriptUser := strings.TrimSpace(scriptExecUser)
	if user == "" {
		httpx.Fail(w, http.StatusUnprocessableEntity, "现代堆栈运维命令必须明确配置执行账号")
		return
	}
	if scriptUser == "" || user != scriptUser {
		httpx.Fail(w, http.StatusUnprocessableEntity, "命令执行账号与已登记脚本执行账号不一致")
		return
	}
	sharedParams, err := s.readModernSharedParams(ctx, tx, bound)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	resolvedParams, paramErrMsg := resolveModernStackCommandParams(bound.ID, chosen.ParamMappings, sharedParams, paramRulesRaw)
	if paramErrMsg != "" {
		httpx.Fail(w, http.StatusUnprocessableEntity, paramErrMsg)
		return
	}
	if err := lockModernCommandNodesTx(ctx, tx, bound); err != nil {
		statusError(w, err)
		return
	}

	jobID := store.UID()
	timeout := chosen.TimeoutSeconds
	if timeout <= 0 {
		timeout = 300
	}
	req := modernCommandRequest{
		JobID:       jobID,
		App:         app,
		Actor:       actor.ID,
		StackID:     stackID,
		CommandName: commandName,
		Targets:     bound.CommandTargets,
		ExecUser:    user,
		ScriptID:    chosen.ScriptID,
		ScriptType:  scriptType,
		Script:      scriptContent,
		Digest:      actualDigest,
		Parameters:  resolvedParams,
		TimeoutSec:  timeout,
	}
	receipts, err := scoped.Service.queueMultiCommandTx(ctx, tx, req)
	if err != nil {
		var rejected deploy.IACScriptRejection
		if errors.As(err, &rejected) {
			httpx.Fail(w, http.StatusUnprocessableEntity, rejected.Error())
			return
		}
		httpx.RespondReleaseError(w, err)
		return
	}
	safeReceipts, err := bindMultiCommandJob(ctx, tx, bound, *chosen, resolvedParams, jobID, receipts)
	if err != nil {
		statusError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if s.RecordExternalChange != nil {
		actorLabel := strings.TrimSpace(actor.Name)
		if actorLabel == "" {
			actorLabel = actor.ID
		}
		for _, m := range bound.CommandTargets {
			if strings.TrimSpace(m.HostName) != "" {
				_ = s.RecordExternalChange(ctx, project, m.HostName, "stack_ops", jobID, "堆栈命令 "+commandName, actorLabel)
			}
		}
	}
	if s.AuditPlatformEvent != nil {
		_ = s.AuditPlatformEvent(ctx, project, actor.ID, "deploy.stack.command.run", stackID+":"+commandName)
	}
	httpx.WriteJSON(w, http.StatusOK, DeployStackOpsCommandRunResponse{
		JobID:          jobID,
		StackID:        stackID,
		CommandName:    commandName,
		CommandBinding: bound.CommandBinding,
		Receipts:       safeReceipts,
	})
}

func (s *Service) readModernSharedParams(ctx context.Context, tx *sql.Tx, bound *stack.OpsBinding) (map[string]string, error) {
	if s.ReadStackSharedParams == nil {
		return map[string]string{}, nil
	}
	params, err := s.ReadStackSharedParams(
		ctx, tx, bound.Env, bound.App, bound.ID,
		bound.Config.TemplateID, bound.Config.TemplateVersion, bound.Doc.String("templateRevision"),
	)
	if err != nil {
		return nil, err
	}
	if params == nil {
		return map[string]string{}, nil
	}
	return params, nil
}

func resolveModernStackCommandParams(stackID string, mappings, shared map[string]string, rulesRaw []byte) (map[string]string, string) {
	var rules map[string]string
	if len(rulesRaw) == 0 {
		rules = map[string]string{}
	} else if json.Unmarshal(rulesRaw, &rules) != nil || rules == nil || len(rules) > 64 {
		return nil, "已登记脚本的参数规则无效，无法执行"
	}
	resolved := make(map[string]string, len(mappings))
	for key, expr := range mappings {
		if !modernParamKeyPattern.MatchString(key) || modernReservedEnvKeys[key] {
			return nil, "命令参数键名不合法或使用了受保护环境变量"
		}
		val, errMsg := expandModernCommandExpr(stackID, expr, shared)
		if errMsg != "" {
			return nil, errMsg
		}
		if len(val) > 2048 || strings.ContainsRune(val, 0) {
			return nil, "命令参数值超出长度限制或包含非法字符"
		}
		resolved[key] = val
	}
	if len(resolved) != len(rules) {
		return nil, "命令参数映射与已登记脚本声明的参数集合不一致"
	}
	for key, pattern := range rules {
		val, ok := resolved[key]
		if !ok || !modernParamKeyPattern.MatchString(key) || modernReservedEnvKeys[key] || len(pattern) == 0 || len(pattern) > 256 {
			return nil, "命令参数映射与已登记脚本声明的参数规则不符"
		}
		re, err := regexp.Compile("^(?:" + pattern + ")$")
		if err != nil || !re.MatchString(val) {
			return nil, "命令参数值不符合已登记脚本的参数规则"
		}
	}
	return resolved, ""
}

func expandModernCommandExpr(stackID, expr string, shared map[string]string) (string, string) {
	if !strings.Contains(expr, "${") {
		return expr, ""
	}
	var out strings.Builder
	rest := expr
	for {
		start := strings.Index(rest, "${")
		if start < 0 {
			out.WriteString(rest)
			return out.String(), ""
		}
		out.WriteString(rest[:start])
		after := rest[start+2:]
		end := strings.IndexByte(after, '}')
		if end <= 0 {
			return "", "命令参数映射包含未闭合或空的占位符"
		}
		token := after[:end]
		if strings.Contains(token, "${") || strings.ContainsAny(token, " \t\r\n") || !modernParamKeyPattern.MatchString(token) {
			return "", "命令参数映射包含不支持的占位符格式"
		}
		if legacyPerHostPlaceholders[token] {
			return "", "整栈运维命令不支持按主机区分的旧占位符，请改用固定值或经验证的共享堆栈参数"
		}
		if token == "stackId" {
			out.WriteString(stackID)
		} else if val, ok := shared[token]; ok {
			out.WriteString(val)
		} else {
			return "", "命令参数引用的堆栈参数不存在、属于敏感/主机参数或无法按主机安全展开"
		}
		rest = after[end+1:]
	}
}

func lockModernCommandNodesTx(ctx context.Context, tx *sql.Tx, bound *stack.OpsBinding) error {
	for _, m := range bound.CommandTargets {
		if m.Channel != "agent" || m.MemberID == "" || m.NodeID == "" || m.HostName == "" || m.Address == "" {
			return stack.ErrCheckChanged
		}
		var id string
		err := tx.QueryRowContext(ctx, `SELECT id FROM node_agents
			WHERE project_id=$1 AND id=$2 AND name=$3 AND address=$4
			  AND disabled_at IS NULL AND retired_at IS NULL
			  AND NOT EXISTS(SELECT FROM cmdb_inventory_assets a WHERE a.project_id=$1 AND a.node_id=node_agents.id AND a.retired_at IS NOT NULL)
			FOR SHARE`, bound.Env, m.NodeID, m.HostName, m.Address).Scan(&id)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return stack.ErrCheckChanged
			}
			return err
		}
	}
	return nil
}

func hasActiveModernStackCommandJobTx(ctx context.Context, tx *sql.Tx, app, stackID, commandName string) (bool, error) {
	var active bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1
		FROM ops_jobs o
		JOIN ops_basic_jobs j ON j.job=o.job_oid AND j.kind='runscript'
		JOIN ops_basic_targets t ON t.job=j.job
		WHERE o.appid=$1 AND o.job_group='runscript' AND o.job_name=$2
		  AND starts_with(j.fingerprint, $3)
		  AND j.deadline > clock_timestamp()
		  AND t.status IN ('queued', 'running')
	)`, app, "堆栈运维:"+commandName, stackMultiCommandFingerprintPrefix+stackID+"/").Scan(&active)
	return active, err
}

func (s *Service) queueMultiCommandTx(ctx context.Context, tx *sql.Tx, req modernCommandRequest) ([]exec.Receipt, error) {
	if err := ops.CheckBasicScriptRules(ctx, tx, req.Script); err != nil {
		var rejected *httpx.ReleaseError
		if errors.As(err, &rejected) {
			return nil, deploy.IACScriptRejection(rejected.Message)
		}
		return nil, err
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
		return nil, err
	}
	fp := stackMultiCommandFingerprintPrefix + req.StackID + "/" + req.JobID
	deadline := time.Now().Add(time.Duration(timeout) * time.Second)
	if _, err = tx.ExecContext(ctx, `INSERT INTO ops_jobs(job_oid,job_name,appid,job_group,status,content,timeout,apply_type,created_by,last_updated_by,created_date,last_updated_date,start_time)
 VALUES($1,$2,$3,'runscript','running','{}',$4,0,$5,$5,clock_timestamp(),clock_timestamp(),clock_timestamp())`,
		req.JobID, "堆栈运维:"+req.CommandName, req.App, timeout, req.Actor); err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO ops_basic_jobs(job,kind,parameters,payload,size_bytes,digest,requester,fingerprint,deadline)
 VALUES($1,'runscript',$2,$3,$4,$5,$6,$7,$8)`,
		req.JobID, string(wire), []byte(req.Script), len(req.Script), req.Digest, req.Actor, fp, deadline); err != nil {
		return nil, err
	}
	servers := make([]ops.BasicServer, len(req.Targets))
	for i, m := range req.Targets {
		servers[i] = ops.BasicServer{HostName: m.HostName, Address: m.Address}
	}
	mode := 0
	in := ops.BasicJobInput{
		Type:    "runscript",
		Timeout: timeout,
		Mode:    &mode,
		Servers: servers,
	}
	dispatch := s.DispatchStackTargets
	if dispatch == nil {
		dispatch = s.OpsService().DispatchBasicJobTx
	}
	// Modern whole-stack commands currently prove Go Agent groups only; never allow silent rerouting to Salt.
	receipts, err := dispatch(ctx, tx, env, req.App, req.Actor, req.JobID, "runscript", in, work, false)
	if err != nil {
		var rejected *httpx.ReleaseError
		if errors.As(err, &rejected) {
			return nil, deploy.IACScriptRejection(rejected.Message)
		}
		return nil, err
	}
	if len(receipts) != len(req.Targets) {
		return nil, deploy.IACScriptRejection("堆栈运维命令未返回完整的主机回执")
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO ops_job_logs(id,job_oid,running_log,created_date,created_by)
 VALUES($1,$1,jsonb_build_array(jsonb_build_object('taskType','start','message','已通过统一执行通道登记整栈运维命令'))::text,clock_timestamp(),$2)`,
		req.JobID, req.Actor); err != nil {
		return nil, err
	}
	return receipts, nil
}

const multiCommandJobSQL = `SELECT j.fingerprint, t.id, t.node_id, t.node_name, t.address, t.transport, t.status, t.finished_at,
 coalesce(t.receipt,'{}'::jsonb), j.deadline<=clock_timestamp(),
 encode(sha256(convert_to(jsonb_build_array(
   j.requester, j.digest, j.parameters, extract(epoch from j.deadline),
   x.registry_revision, x.execute_user, x.type,
   t.task, t.node_id, t.address, t.environment, t.credential_hash
 )::text,'UTF8')),'hex')
 FROM ops_jobs o
 JOIN ops_basic_jobs j ON j.job=o.job_oid AND j.kind='runscript' AND j.requester=o.created_by
 JOIN ops_basic_targets t ON t.job=j.job
 JOIN ops_tasks k ON k.id=t.task AND k.job_oid=j.job AND k.task_type='runscript'
 JOIN ops_scripts x ON x.appid=o.appid AND x.id=$4 AND x.script_status='approved'
   AND lower(x.sha256)=j.digest AND coalesce(x.execute_user,'')=$5 AND x.execute_user<>''
 LEFT JOIN node_basic_salt_ops a ON a.target=t.id
 JOIN node_agents n ON n.project_id=$6 AND n.id=t.node_id AND n.name=t.node_name
   AND coalesce(n.address,'')=t.address AND n.environment=t.environment
   AND n.token_hash=t.credential_hash AND n.disabled_at IS NULL AND n.retired_at IS NULL
 WHERE o.job_oid=$1 AND o.appid=$2 AND o.job_group='runscript' AND o.job_name=$3
   AND j.parameters->>'scriptDigest'=j.digest
   AND t.transport='agent' AND a.target IS NULL
   AND (SELECT count(*) FROM ops_basic_targets WHERE job=j.job)=$7
   AND (SELECT count(*) FROM ops_task_hosts WHERE task_oid=t.task)=$7
   AND (SELECT count(DISTINCT host_name) FROM ops_task_hosts WHERE task_oid=t.task)=$7
   AND EXISTS(SELECT 1 FROM ops_task_hosts h WHERE h.task_oid=t.task AND h.host_name=t.node_name)
   AND NOT EXISTS(SELECT 1 FROM cmdb_inventory_assets i WHERE i.project_id=$6 AND i.node_id=n.id AND i.retired_at IS NOT NULL)
 ORDER BY t.node_name COLLATE "C", t.id`

func (s *Service) readModernCommandJob(ctx context.Context, tx *sql.Tx, b *stack.OpsBinding, cmd deploy.StackOpsCommand, job string) (StackCommandJob, string, string, error) {
	if b.Legacy || b.CommandBinding == "" || len(b.CommandTargets) == 0 || cmd.ScriptStatus != "approved" || strings.TrimSpace(cmd.ExecUser) == "" {
		return StackCommandJob{}, "", "", sql.ErrNoRows
	}
	var paramRulesRaw []byte
	err := tx.QueryRowContext(ctx, `SELECT coalesce(param_rules,'{}'::jsonb) FROM ops_scripts WHERE appid=$1 AND id=$2 AND script_status='approved'`, b.App, cmd.ScriptID).Scan(&paramRulesRaw)
	if err != nil {
		return StackCommandJob{}, "", "", err
	}
	sharedParams, err := s.readModernSharedParams(ctx, tx, b)
	if err != nil {
		return StackCommandJob{}, "", "", err
	}
	resolvedParams, errMsg := resolveModernStackCommandParams(b.ID, cmd.ParamMappings, sharedParams, paramRulesRaw)
	if errMsg != "" {
		return StackCommandJob{}, "", "", sql.ErrNoRows
	}
	return readMultiCommandJob(ctx, tx, b, cmd, resolvedParams, job)
}

func readMultiCommandJob(ctx context.Context, tx *sql.Tx, b *stack.OpsBinding, cmd deploy.StackOpsCommand, resolvedParams map[string]string, job string) (StackCommandJob, string, string, error) {
	view := StackCommandJob{
		JobID:           job,
		StackID:         b.ID,
		TemplateID:      b.Config.TemplateID,
		TemplateVersion: b.Config.TemplateVersion,
		CommandID:       cmd.ID,
		CommandName:     cmd.CommandName,
	}
	if b.Legacy || b.CommandBinding == "" || len(b.CommandTargets) == 0 || cmd.ScriptStatus != "approved" || strings.TrimSpace(cmd.ExecUser) == "" {
		return view, "", "", sql.ErrNoRows
	}
	rows, err := tx.QueryContext(ctx, multiCommandJobSQL, job, b.App, "堆栈运维:"+cmd.CommandName, cmd.ScriptID, strings.TrimSpace(cmd.ExecUser), b.Env, len(b.CommandTargets))
	if err != nil {
		return view, "", "", err
	}
	defer rows.Close()

	type rowData struct {
		fp, targetID, nodeID, nodeName, address, channel, status, proof string
		finished                                                        sql.NullTime
		receipt                                                         []byte
		expired                                                         bool
	}
	found := make([]rowData, 0, len(b.CommandTargets))
	for rows.Next() {
		var r rowData
		if err := rows.Scan(&r.fp, &r.targetID, &r.nodeID, &r.nodeName, &r.address, &r.channel, &r.status, &r.finished, &r.receipt, &r.expired, &r.proof); err != nil {
			return view, "", "", err
		}
		found = append(found, r)
	}
	if err := rows.Err(); err != nil {
		return view, "", "", err
	}
	if len(found) != len(b.CommandTargets) {
		return view, "", "", sql.ErrNoRows
	}

	fp := found[0].fp
	targetProofs := make([][]string, len(found))
	targets := make([]StackCommandJobTarget, len(found))
	var latestFinish time.Time
	allHaveFinish := true
	for i, m := range b.CommandTargets {
		r := found[i]
		if r.fp != fp || r.targetID == "" || r.nodeID != m.NodeID || r.nodeName != m.HostName || r.address != m.Address || r.channel != "agent" {
			return view, "", "", sql.ErrNoRows
		}
		targetProofs[i] = []string{m.MemberID, r.targetID, r.nodeName, r.channel, r.proof}
		st, fin, code, diag := projectCommandReceipt(r.status, r.receipt, r.finished, r.expired)
		targets[i] = StackCommandJobTarget{
			MemberID:   m.MemberID,
			TargetID:   r.targetID,
			HostName:   r.nodeName,
			Channel:    r.channel,
			Status:     st,
			FinishedAt: fin,
			ExitCode:   code,
			Diagnostic: diag,
		}
		if fin == "" {
			allHaveFinish = false
		} else if t, err := time.Parse(time.RFC3339Nano, fin); err == nil && t.After(latestFinish) {
			latestFinish = t
		}
	}

	stamp, err := json.Marshal([]any{
		b.Env, b.App, b.ID, b.Doc.String("executionRunId"), b.Doc.String("templateRevision"), b.CommandBinding,
		cmd.ID, cmd.CommandName, cmd.TemplateID, cmd.TemplateVersion, cmd.ScriptID, cmd.TimeoutSeconds, cmd.ExecUser,
		cmd.ParamMappings, resolvedParams, job, targetProofs,
	})
	if err != nil {
		return view, "", "", err
	}
	expected := stackMultiCommandFingerprintPrefix + b.ID + "/" + job + "/" + store.TokenDigest(string(stamp))

	view.Targets = targets
	view.Status = aggregateStackCommandStatus(targets)
	if allHaveFinish && !latestFinish.IsZero() && (view.Status == "success" || view.Status == "fail" || view.Status == "canceled") {
		view.FinishedAt = latestFinish.UTC().Format(time.RFC3339Nano)
	}
	return view, fp, expected, nil
}

func aggregateStackCommandStatus(targets []StackCommandJobTarget) string {
	var hasUnknown, hasRunning, hasQueued, hasTimeout, hasFail, hasCanceled, hasSuccess bool
	for _, t := range targets {
		switch t.Status {
		case "unknown":
			hasUnknown = true
		case "running":
			hasRunning = true
		case "queued":
			hasQueued = true
		case "timeout":
			hasTimeout = true
		case "fail":
			hasFail = true
		case "canceled":
			hasCanceled = true
		case "success":
			hasSuccess = true
		default:
			hasUnknown = true
		}
	}
	switch {
	case hasUnknown:
		return "unknown"
	case hasRunning || (hasQueued && (hasSuccess || hasFail || hasCanceled || hasTimeout)):
		return "running"
	case hasQueued:
		return "queued"
	case hasTimeout:
		return "timeout"
	case hasFail:
		return "fail"
	case hasCanceled:
		return "canceled"
	case hasSuccess:
		return "success"
	default:
		return "unknown"
	}
}

func bindMultiCommandJob(
	ctx context.Context,
	tx *sql.Tx,
	b *stack.OpsBinding,
	c deploy.StackOpsCommand,
	resolvedParams map[string]string,
	job string,
	acks []exec.Receipt,
) ([]StackCommandReceipt, error) {
	v, fp, expected, err := readMultiCommandJob(ctx, tx, b, c, resolvedParams, job)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if err != nil || fp != stackMultiCommandFingerprintPrefix+b.ID+"/"+job || v.Status != "queued" || len(v.Targets) != len(b.CommandTargets) || len(acks) != len(b.CommandTargets) {
		return nil, stack.ErrCheckChanged
	}
	ackByHost := make(map[string]exec.Receipt, len(acks))
	for _, ack := range acks {
		if ack.HostName == "" {
			return nil, stack.ErrCheckChanged
		}
		if _, dup := ackByHost[ack.HostName]; dup {
			return nil, stack.ErrCheckChanged
		}
		ackByHost[ack.HostName] = ack
	}
	out := make([]StackCommandReceipt, len(b.CommandTargets))
	for i, m := range b.CommandTargets {
		t := v.Targets[i]
		ack, ok := ackByHost[m.HostName]
		if !ok || ack.HostID != m.NodeID || ack.Status != "queued" || ack.JobID != job || ack.TargetID != t.TargetID ||
			string(ack.Channel) != t.Channel || ack.HostName != t.HostName || ack.Address != m.Address || t.Status != "queued" {
			return nil, stack.ErrCheckChanged
		}
		out[i] = StackCommandReceipt{
			MemberID: m.MemberID,
			JobID:    job,
			TargetID: t.TargetID,
			HostName: t.HostName,
			Channel:  t.Channel,
			Status:   t.Status,
		}
	}
	res, err := tx.ExecContext(ctx, "UPDATE ops_basic_jobs SET fingerprint=$3 WHERE job=$1 AND fingerprint=$2", job, fp, expected)
	if err != nil {
		return nil, err
	}
	if n, e := res.RowsAffected(); e != nil || n != 1 {
		return nil, stack.ErrCheckChanged
	}
	return out, nil
}
