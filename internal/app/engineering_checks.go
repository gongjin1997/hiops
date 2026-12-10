package app

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"hiops/internal/agentproto"
	"hiops/internal/deploy"
	"hiops/internal/httpx"
	"hiops/internal/observe"
	"hiops/internal/ops"
	"hiops/internal/store"
)

const serviceCheckPendingMessage = "存在待配置的服务检查项，请在服务目录补全检查配置后继续"

type resolvedCheckNode struct {
	ID      string
	Name    string
	Address string
}

type dispatchedNodeCheckJob struct {
	JobID       string   `json:"jobId"`
	CheckID     string   `json:"checkId"`
	CheckName   string   `json:"checkName"`
	CheckType   string   `json:"checkType"`
	Attempt     int      `json:"attempt"`
	TargetHosts []string `json:"targetHosts"`
}

func (s *Server) resolveEngineeringServiceChecks(ctx context.Context, tx *sql.Tx, i engineeringItem) ([]observe.CheckDefinition, error) {
	project := s.legacyProject()
	options := mapField(mapField(i.config, i.stage), "config")
	if rawIDs, ok := options["checkIds"].([]any); ok && len(rawIDs) > 0 {
		ids := make([]string, 0, len(rawIDs))
		for _, v := range rawIDs {
			if id, ok := v.(string); ok && strings.TrimSpace(id) != "" {
				ids = append(ids, strings.TrimSpace(id))
			}
		}
		if len(ids) > 0 {
			return observe.ListChecksByIDsTx(ctx, tx, project, ids)
		}
	}

	scopeIDs := []string{i.service, portalText(i.config, "model"), portalText(i.config, "serviceName"), portalText(i.config, "name")}
	serviceName := portalText(i.config, "serviceName")
	if serviceName == "" {
		serviceName = portalText(i.config, "name")
	}
	appID := portalText(i.config, "app")
	if serviceName != "" {
		rows, err := tx.QueryContext(ctx, `SELECT id FROM legacy_deploy_service_list WHERE service_name=$1 AND ($2='' OR app_id=$2) ORDER BY id ASC`, serviceName, appID)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var cid string
			if err = rows.Scan(&cid); err != nil {
				rows.Close()
				return nil, err
			}
			scopeIDs = append(scopeIDs, cid)
		}
		if err = rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	return observe.ListServiceChecksByScopesTx(ctx, tx, project, scopeIDs, i.stage)
}

func engineeringCheckTriggerType(stage string) string {
	if stage == "start" {
		return observe.TriggerDeliveryStart
	}
	return observe.TriggerDeliveryTest
}

func buildCheckItemsReceipt(results []observe.CheckResult) []any {
	items := make([]any, 0, len(results))
	for _, r := range results {
		entry := portalInput{
			"checkId":    r.CheckID,
			"checkName":  r.CheckName,
			"checkType":  r.CheckType,
			"executor":   r.Executor,
			"targetHost": r.TargetHost,
			"attempt":    r.Attempt,
			"verdict":    r.Verdict,
			"durationMs": r.DurationMS,
			"message":    r.Message,
		}
		if r.StatusCode != 0 {
			entry["statusCode"] = r.StatusCode
		}
		if len(r.Detail) > 0 {
			entry["detail"] = r.Detail
		}
		items = append(items, entry)
	}
	return items
}

func populateServiceCheckReceipt(receipt portalInput, run observe.CheckRun) {
	receipt["provider"] = "service_check"
	receipt["runId"] = run.ID
	receipt["verdict"] = run.Status
	receipt["totalItems"] = run.TotalItems
	receipt["passedItems"] = run.PassedItems
	receipt["passRate"] = run.PassRate
	receipt["summary"] = run.Summary
	receipt["checkItems"] = buildCheckItemsReceipt(run.Results)
	if run.Status == observe.VerdictPendingConfig {
		receipt["pendingConfig"] = true
	} else {
		delete(receipt, "pendingConfig")
	}
}

func (s *Server) suspendEngineeringPendingChecks(ctx context.Context, tx *sql.Tx, i engineeringItem, pendingDefs []observe.CheckDefinition, message string) (bool, error) {
	if message == "" {
		message = serviceCheckPendingMessage
	}
	now := time.Now()
	results := make([]observe.CheckResult, 0, max(1, len(pendingDefs)))
	if len(pendingDefs) == 0 {
		name := portalText(i.config, "serviceName")
		if name == "" {
			name = portalText(i.config, "name")
		}
		results = append(results, observe.CheckResult{
			CheckName: name + "检查",
			CheckType: observe.CheckTypeHTTP,
			Executor:  observe.ExecutorPlatform,
			Attempt:   1,
			Verdict:   observe.VerdictPendingConfig,
			Message:   message,
			CheckedAt: now,
		})
	} else {
		for _, def := range pendingDefs {
			results = append(results, observe.CheckResult{
				CheckID:   def.ID,
				CheckName: def.Name,
				CheckType: def.CheckType,
				Executor:  def.Executor,
				Attempt:   1,
				Verdict:   observe.VerdictPendingConfig,
				Message:   "检查项尚未配置目标地址或脚本，请补全配置",
				CheckedAt: now,
			})
		}
	}
	run, err := observe.RecordCheckRunTx(ctx, tx, observe.CheckRun{
		ProjectID:   s.legacyProject(),
		TriggerType: engineeringCheckTriggerType(i.stage),
		TriggerRef:  i.run + ":" + i.service,
		Status:      observe.VerdictPendingConfig,
		TotalItems:  len(results),
		PassedItems: 0,
		PassRate:    0,
		Summary:     message,
		StartedBy:   i.actor,
		StartedAt:   now,
		FinishedAt:  &now,
		Results:     results,
	}, pendingDefs)
	if err != nil {
		return false, err
	}
	receipt := portalInput{}
	populateServiceCheckReceipt(receipt, run)

	if _, err = tx.ExecContext(ctx, "UPDATE "+store.LegacyTablePrefix+"engineering_items SET state='cancel',detail=$3,receipt=$4 WHERE run_id=$1 AND service=$2",
		i.run, i.service, message, marshalEngineering(receipt)); err != nil {
		return false, err
	}
	if err = writeEngineeringLog(ctx, tx, i.service, i.stage, "suspend", message, i.actor, receipt); err != nil {
		return false, err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE legacy_deploy_schedule SET run_type='paused/runBatch' WHERE project_id=$1 AND run_type='runBatch'", i.project); err != nil {
		return false, err
	}
	if i.level != "M3" {
		rows, err := tx.QueryContext(ctx, "UPDATE "+store.LegacyTablePrefix+"engineering_items SET state='cancel',detail='前置服务存在待配置检查项' WHERE run_id=$1 AND state='waiting' RETURNING service", i.run)
		if err != nil {
			return false, err
		}
		var waitingIDs []string
		for rows.Next() {
			var sid string
			if err = rows.Scan(&sid); err != nil {
				rows.Close()
				return false, err
			}
			waitingIDs = append(waitingIDs, sid)
		}
		if err = rows.Err(); err != nil {
			rows.Close()
			return false, err
		}
		rows.Close()
		for _, sid := range waitingIDs {
			if err = writeEngineeringLog(ctx, tx, sid, i.stage, "suspend", "前置服务存在待配置检查项，请补全检查配置后继续", i.actor, nil); err != nil {
				return false, err
			}
		}
	}
	if err = finishEngineeringRun(ctx, tx, i.run); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

func (s *Server) runEngineeringServiceChecks(ctx context.Context, tx *sql.Tx, i engineeringItem, defs []observe.CheckDefinition) (bool, error) {
	var pendingDefs []observe.CheckDefinition
	for _, def := range defs {
		if observe.IsPendingConfig(def) {
			pendingDefs = append(pendingDefs, def)
		}
	}
	if len(pendingDefs) > 0 {
		return s.suspendEngineeringPendingChecks(ctx, tx, i, pendingDefs, serviceCheckPendingMessage)
	}

	project := s.legacyProject()
	app := s.legacyAppID()
	run, err := observe.CreateRunningCheckRunTx(ctx, tx, observe.CheckRun{
		ProjectID:   project,
		TriggerType: engineeringCheckTriggerType(i.stage),
		TriggerRef:  i.run + ":" + i.service,
		Status:      "running",
		TotalItems:  len(defs),
		StartedBy:   i.actor,
		StartedAt:   time.Now(),
	})
	if err != nil {
		return false, err
	}

	var platformDefs []observe.CheckDefinition
	var nodeJobs []dispatchedNodeCheckJob
	var immediateResults []observe.CheckResult
	checkIDs := make([]string, 0, len(defs))

	for _, def := range defs {
		checkIDs = append(checkIDs, def.ID)
		if def.Executor == observe.ExecutorPlatform {
			platformDefs = append(platformDefs, def)
			continue
		}
		nodes, resolveErr := s.resolveNodeCheckTargets(ctx, tx, project, def.Config.TargetHosts, i.config)
		if resolveErr != nil || len(nodes) == 0 {
			msg := "未找到可用的节点侧检查目标主机"
			if resolveErr != nil {
				msg = resolveErr.Error()
			}
			immediateResults = append(immediateResults, observe.CheckResult{
				CheckID:   def.ID,
				CheckName: def.Name,
				CheckType: def.CheckType,
				Executor:  def.Executor,
				Attempt:   1,
				Verdict:   observe.VerdictFailed,
				Message:   msg,
				CheckedAt: time.Now(),
			})
			continue
		}
		work, workErr := s.buildServiceCheckWork(ctx, tx, app, def)
		if workErr != nil {
			immediateResults = append(immediateResults, observe.CheckResult{
				CheckID:   def.ID,
				CheckName: def.Name,
				CheckType: def.CheckType,
				Executor:  def.Executor,
				Attempt:   1,
				Verdict:   observe.VerdictFailed,
				Message:   workErr.Error(),
				CheckedAt: time.Now(),
			})
			continue
		}
		jobID, qErr := s.queueNodeServiceCheckJob(ctx, tx, project, app, i.actor, run.ID, def, work, nodes)
		if qErr != nil {
			immediateResults = append(immediateResults, observe.CheckResult{
				CheckID:   def.ID,
				CheckName: def.Name,
				CheckType: def.CheckType,
				Executor:  def.Executor,
				Attempt:   1,
				Verdict:   observe.VerdictFailed,
				Message:   "派发节点检查作业失败：" + qErr.Error(),
				CheckedAt: time.Now(),
			})
			continue
		}
		hosts := make([]string, 0, len(nodes))
		for _, n := range nodes {
			hosts = append(hosts, n.Name)
		}
		nodeJobs = append(nodeJobs, dispatchedNodeCheckJob{
			JobID:       jobID,
			CheckID:     def.ID,
			CheckName:   def.Name,
			CheckType:   def.CheckType,
			Attempt:     1,
			TargetHosts: hosts,
		})
	}
	if len(immediateResults) > 0 {
		if err = observe.AppendCheckResultsTx(ctx, tx, run.ID, immediateResults); err != nil {
			return false, err
		}
	}

	rawJobs, _ := json.Marshal(nodeJobs)
	var jobsAny []any
	_ = json.Unmarshal(rawJobs, &jobsAny)
	idsAny := make([]any, len(checkIDs))
	for idx, id := range checkIDs {
		idsAny[idx] = id
	}
	receipt := portalInput{
		"provider": "service_check",
		"runId":    run.ID,
		"checkIds": idsAny,
		"nodeJobs": jobsAny,
		"attempt":  engineeringInt(i.receipt["attempt"]) + 1,
	}

	if len(platformDefs) == 0 {
		if len(nodeJobs) == 0 {
			finalRun, fErr := observe.FinalizeCheckRunTx(ctx, tx, project, run.ID, defs)
			if fErr != nil {
				return false, fErr
			}
			populateServiceCheckReceipt(receipt, finalRun)
			state := "fail"
			if finalRun.Status == observe.VerdictPassed {
				state = "success"
			}
			i.receipt = receipt
			if err = s.advanceEngineeringCheck(ctx, tx, i, state, finalRun.Summary); err != nil {
				return false, err
			}
			return true, tx.Commit()
		}
		if err = s.scheduleEngineeringWatch(ctx, tx, i, receipt, "等待节点侧服务检查完成"); err != nil {
			return false, err
		}
		return true, tx.Commit()
	}

	if _, err = tx.ExecContext(ctx, `UPDATE `+store.LegacyTablePrefix+`engineering_items SET state='dispatch',due=clock_timestamp()+interval '3 minutes',receipt=$3 WHERE run_id=$1 AND service=$2`,
		i.run, i.service, marshalEngineering(receipt)); err != nil {
		return false, err
	}
	if err = writeEngineeringLog(ctx, tx, i.service, i.stage, "run", "正在执行服务检查", i.actor, receipt); err != nil {
		return false, err
	}
	if err = tx.Commit(); err != nil {
		return false, err
	}

	// Execute platform-side HTTP/TCP checks outside any DB transaction.
	runner := observe.DefaultPlatformRunner()
	var platformResults []observe.CheckResult
	for _, def := range platformDefs {
		_, results := runner.Execute(ctx, def)
		platformResults = append(platformResults, results...)
	}
	if ctx.Err() != nil {
		return false, ctx.Err()
	}

	finish, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer finish.Rollback()
	var curState string
	err = finish.QueryRowContext(ctx, `SELECT i.state FROM `+store.LegacyTablePrefix+`engineering_items i JOIN `+store.LegacyTablePrefix+`engineering_runs r ON r.id=i.run_id WHERE r.id=$1 AND i.service=$2 FOR UPDATE OF r,i`, i.run, i.service).Scan(&curState)
	if err != nil {
		return false, err
	}
	if curState != "dispatch" {
		return false, nil
	}
	if len(platformResults) > 0 {
		if err = observe.AppendCheckResultsTx(ctx, finish, run.ID, platformResults); err != nil {
			return false, err
		}
	}
	if len(nodeJobs) > 0 {
		if err = s.scheduleEngineeringWatch(ctx, finish, i, receipt, "等待节点侧服务检查完成"); err != nil {
			return false, err
		}
		return true, finish.Commit()
	}
	finalRun, err := observe.FinalizeCheckRunTx(ctx, finish, project, run.ID, defs)
	if err != nil {
		return false, err
	}
	populateServiceCheckReceipt(receipt, finalRun)
	state := "fail"
	if finalRun.Status == observe.VerdictPassed {
		state = "success"
	}
	i.receipt = receipt
	if err = s.advanceEngineeringCheck(ctx, finish, i, state, finalRun.Summary); err != nil {
		return false, err
	}
	return true, finish.Commit()
}

func (s *Server) watchEngineeringServiceChecks(ctx context.Context, tx *sql.Tx, receipt portalInput) (string, string, error) {
	runID := portalText(receipt, "runId")
	if runID == "" {
		return "fail", "缺少服务检查运行编号", nil
	}
	var jobs []dispatchedNodeCheckJob
	if raw, ok := receipt["nodeJobs"]; ok && raw != nil {
		blob, _ := json.Marshal(raw)
		_ = json.Unmarshal(blob, &jobs)
	}
	var collected []observe.CheckResult
	for _, job := range jobs {
		done, results, err := s.readNodeServiceCheckJob(ctx, tx, job.JobID, job.CheckID, job.CheckName, job.CheckType, job.Attempt)
		if err != nil {
			return "", "", err
		}
		if !done {
			return "run", "等待节点侧服务检查完成", nil
		}
		collected = append(collected, results...)
	}

	if len(collected) > 0 {
		var existingNodeResults int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM observe_check_results WHERE run_id=$1 AND executor=$2`, runID, observe.ExecutorNode).Scan(&existingNodeResults); err != nil {
			return "", "", err
		}
		if existingNodeResults == 0 {
			if err := observe.AppendCheckResultsTx(ctx, tx, runID, collected); err != nil {
				return "", "", err
			}
		}
	}

	var checkIDs []string
	if rawIDs, ok := receipt["checkIds"].([]any); ok {
		for _, v := range rawIDs {
			if id, ok := v.(string); ok && id != "" {
				checkIDs = append(checkIDs, id)
			}
		}
	}
	defs, err := observe.ListChecksByIDsTx(ctx, tx, s.legacyProject(), checkIDs)
	if err != nil {
		return "", "", err
	}
	finalRun, err := observe.FinalizeCheckRunTx(ctx, tx, s.legacyProject(), runID, defs)
	if err != nil {
		return "", "", err
	}
	populateServiceCheckReceipt(receipt, finalRun)
	if finalRun.Status == observe.VerdictPassed {
		return "success", finalRun.Summary, nil
	}
	return "fail", finalRun.Summary, nil
}

func (s *Server) resolveNodeCheckTargets(ctx context.Context, tx *sql.Tx, project string, targetHosts []string, engineeringConfig portalInput) ([]resolvedCheckNode, error) {
	candidates := make([]string, 0, len(targetHosts))
	for _, h := range targetHosts {
		if trimmed := strings.TrimSpace(h); trimmed != "" {
			candidates = append(candidates, trimmed)
		}
	}
	if len(candidates) == 0 && engineeringConfig != nil {
		params := mapField(engineeringConfig, "params")
		if native := mapField(params, "goRelease"); native != nil {
			if ids, ok := native["nodeIds"].([]any); ok {
				for _, v := range ids {
					if id, ok := v.(string); ok && strings.TrimSpace(id) != "" {
						candidates = append(candidates, strings.TrimSpace(id))
					}
				}
			}
		}
		if len(candidates) == 0 {
			for _, row := range splitEngineeringInput(params["serviceConfig"]) {
				name := strings.ToLower(strings.TrimSpace(portalText(row, "name")))
				if strings.Contains(name, "host") || strings.Contains(name, "ip") || strings.Contains(name, "node") {
					val := strings.TrimSpace(portalText(row, "value"))
					for _, part := range strings.Split(val, ",") {
						if trimmed := strings.TrimSpace(part); trimmed != "" {
							candidates = append(candidates, trimmed)
						}
					}
				}
			}
		}
	}
	if len(candidates) == 0 {
		return nil, errors.New("节点侧检查缺少目标主机配置")
	}

	resolved := make([]resolvedCheckNode, 0, len(candidates))
	seen := make(map[string]bool, len(candidates))
	for _, cand := range candidates {
		rows, err := tx.QueryContext(ctx, `SELECT id,name,coalesce(address,'') FROM nodes
 WHERE project_id=$1 AND disabled_at IS NULL AND (id=$2 OR name=$2 OR address=$2)
 ORDER BY id ASC LIMIT 2`, project, cand)
		if err != nil {
			return nil, err
		}
		var matched []resolvedCheckNode
		for rows.Next() {
			var n resolvedCheckNode
			if err = rows.Scan(&n.ID, &n.Name, &n.Address); err != nil {
				rows.Close()
				return nil, err
			}
			matched = append(matched, n)
		}
		if err = rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
		if len(matched) == 0 {
			return nil, fmt.Errorf("未找到已接入的节点主机：%s", cand)
		}
		if len(matched) > 1 {
			return nil, fmt.Errorf("目标主机标识 %s 匹配到多个节点，请使用唯一节点名或编号", cand)
		}
		if !seen[matched[0].ID] {
			seen[matched[0].ID] = true
			resolved = append(resolved, matched[0])
		}
	}
	return resolved, nil
}

func (s *Server) buildServiceCheckWork(ctx context.Context, tx *sql.Tx, app string, def observe.CheckDefinition) (*agentproto.ServiceCheckWork, error) {
	work := &agentproto.ServiceCheckWork{
		CheckID:            def.ID,
		CheckName:          def.Name,
		CheckType:          def.CheckType,
		Method:             def.Config.Method,
		URL:                def.Config.URL,
		Headers:            def.Config.Headers,
		ExpectStatusMin:    def.Config.ExpectStatusMin,
		ExpectStatusMax:    def.Config.ExpectStatusMax,
		ExpectBodyContains: def.Config.ExpectBodyContains,
		Host:               def.Config.Host,
		Port:               def.Config.Port,
		ProcessName:        def.Config.ProcessName,
		ProcessPattern:     def.Config.ProcessPattern,
		MinInstances:       def.Config.MinInstances,
		ScriptType:         def.Config.ScriptType,
		ScriptDigest:       def.Config.ScriptDigest,
		ScriptUser:         def.Config.ExecuteUser,
		ScriptArgs:         def.Config.ScriptArgs,
		ExpectExitCode:     def.Config.ExpectExitCode,
		TimeoutSeconds:     def.TimeoutSeconds,
	}
	if def.CheckType == observe.CheckTypeScript && (work.ScriptDigest == "" || work.ScriptType == "") {
		var scriptType, content, rawStatus, storedDigest string
		var err error
		if def.Config.ScriptID != "" {
			err = tx.QueryRowContext(ctx, `SELECT lower(type), content, coalesce(script_status,''), coalesce(sha256,'') FROM ops_script_t WHERE appid=$1 AND id=$2`, app, def.Config.ScriptID).Scan(&scriptType, &content, &rawStatus, &storedDigest)
		} else if def.Config.ScriptName != "" {
			err = tx.QueryRowContext(ctx, `SELECT lower(type), content, coalesce(script_status,''), coalesce(sha256,'') FROM ops_script_t WHERE appid=$1 AND script_name=$2 ORDER BY created_date DESC LIMIT 1`, app, def.Config.ScriptName).Scan(&scriptType, &content, &rawStatus, &storedDigest)
		} else {
			err = sql.ErrNoRows
		}
		if errors.Is(err, sql.ErrNoRows) {
			return nil, errors.New("脚本库中未找到指定的检查脚本")
		}
		if err != nil {
			return nil, err
		}
		if ops.NormalizeScriptStatus(rawStatus) != ops.ScriptStatusApproved {
			return nil, fmt.Errorf("检查脚本当前状态为「%s」，尚未批准", ops.ScriptStatusLabel(rawStatus))
		}
		sum := sha256.Sum256([]byte(content))
		computedDigest := hex.EncodeToString(sum[:])
		if !strings.EqualFold(strings.TrimSpace(storedDigest), computedDigest) {
			return nil, errors.New("检查脚本内容与批准时不一致")
		}
		work.ScriptType = scriptType
		work.ScriptDigest = computedDigest
	}
	if !work.Valid() {
		return nil, errors.New("节点侧检查参数校验未通过")
	}
	return work, nil
}

func (s *Server) queueNodeServiceCheckJob(ctx context.Context, tx *sql.Tx, project, app, actor, runID string, def observe.CheckDefinition, spec *agentproto.ServiceCheckWork, nodes []resolvedCheckNode) (string, error) {
	jobID := "chkjob-" + uid()[:16]
	timeout := def.TimeoutSeconds + 15
	if timeout < 20 {
		timeout = 20
	}
	if timeout > 300 {
		timeout = 300
	}
	opWork := agentproto.OperationWork{
		Timeout:      timeout,
		User:         spec.ScriptUser,
		ServiceCheck: spec,
	}
	fp := ops.ServiceCheckFingerprintPrefix + runID + "/" + def.ID + "/" + uid()[:8]
	plan := deploy.IACAgentBatch{
		ID:          jobID,
		Environment: project,
		App:         app,
		Actor:       actor,
		Timeout:     timeout,
		Hosts:       make([]string, 0, len(nodes)),
		Nodes:       make(map[string]deploy.IACNode, len(nodes)),
	}
	for _, n := range nodes {
		plan.Hosts = append(plan.Hosts, n.Name)
		plan.Nodes[n.Name] = deploy.IACNode{Address: n.Address}
	}
	if _, err := queueIACBasicJob(ctx, tx, plan, opWork, "runscript", "服务检查:"+def.Name, "节点服务检查已登记", fp); err != nil {
		return "", err
	}
	return jobID, nil
}

func (s *Server) readNodeServiceCheckJob(ctx context.Context, tx *sql.Tx, jobID, checkID, checkName, checkType string, attempt int) (bool, []observe.CheckResult, error) {
	if attempt < 1 {
		attempt = 1
	}
	rows, err := tx.QueryContext(ctx, `SELECT t.node_name, t.status, coalesce(t.receipt,'{}'::jsonb), j.deadline <= clock_timestamp()
 FROM `+store.LegacyTablePrefix+`basic_targets t JOIN `+store.LegacyTablePrefix+`basic_jobs j ON j.job=t.job
 WHERE t.job=$1 ORDER BY t.ordinal ASC, t.id ASC`, jobID)
	if err != nil {
		return false, nil, err
	}
	defer rows.Close()

	type targetRow struct {
		host    string
		status  string
		receipt []byte
		expired bool
	}
	var targets []targetRow
	for rows.Next() {
		var r targetRow
		if err = rows.Scan(&r.host, &r.status, &r.receipt, &r.expired); err != nil {
			return false, nil, err
		}
		targets = append(targets, r)
	}
	if err = rows.Err(); err != nil {
		return false, nil, err
	}
	if len(targets) == 0 {
		return true, []observe.CheckResult{{
			CheckID:   checkID,
			CheckName: checkName,
			CheckType: checkType,
			Executor:  observe.ExecutorNode,
			Attempt:   attempt,
			Verdict:   observe.VerdictFailed,
			Message:   "未找到节点检查目标记录",
			CheckedAt: time.Now(),
		}}, nil
	}

	results := make([]observe.CheckResult, 0, len(targets))
	now := time.Now()
	for _, t := range targets {
		if t.status == "queued" || t.status == "running" {
			if !t.expired {
				return false, nil, nil
			}
			results = append(results, observe.CheckResult{
				CheckID:    checkID,
				CheckName:  checkName,
				CheckType:  checkType,
				Executor:   observe.ExecutorNode,
				TargetHost: t.host,
				Attempt:    attempt,
				Verdict:    observe.VerdictTimeout,
				Message:    "等待节点回执超时",
				CheckedAt:  now,
			})
			continue
		}
		var opRes agentproto.OperationResult
		if json.Unmarshal(t.receipt, &opRes) == nil && opRes.ServiceCheck != nil {
			sc := opRes.ServiceCheck
			detail := map[string]any{}
			if sc.MatchedInstances > 0 || checkType == observe.CheckTypeProcess {
				detail["matchedInstances"] = sc.MatchedInstances
			}
			if sc.ExitCode != nil {
				detail["exitCode"] = *sc.ExitCode
			}
			verdict := sc.Verdict
			if verdict != observe.VerdictPassed && verdict != observe.VerdictFailed && verdict != observe.VerdictTimeout {
				verdict = observe.VerdictFailed
			}
			results = append(results, observe.CheckResult{
				CheckID:    checkID,
				CheckName:  checkName,
				CheckType:  checkType,
				Executor:   observe.ExecutorNode,
				TargetHost: t.host,
				Attempt:    attempt,
				Verdict:    verdict,
				DurationMS: sc.DurationMS,
				StatusCode: sc.StatusCode,
				Message:    sc.Message,
				Detail:     detail,
				CheckedAt:  now,
			})
			continue
		}
		msg := strings.TrimSpace(opRes.Message)
		if msg == "" {
			msg = "节点未返回有效的服务检查回执"
		}
		results = append(results, observe.CheckResult{
			CheckID:    checkID,
			CheckName:  checkName,
			CheckType:  checkType,
			Executor:   observe.ExecutorNode,
			TargetHost: t.host,
			Attempt:    attempt,
			Verdict:    observe.VerdictFailed,
			Message:    msg,
			CheckedAt:  now,
		})
	}
	return true, results, nil
}

// runNodeServiceCheck executes one node-side CheckDefinition via Go Agent and waits for completion.
func (s *Server) runNodeServiceCheck(ctx context.Context, project, actor string, def observe.CheckDefinition, targetHosts []string, triggerType, triggerRef string) (observe.CheckRun, error) {
	if triggerType == "" {
		triggerType = observe.TriggerManual
	}
	if observe.IsPendingConfig(def) {
		now := time.Now()
		res := observe.CheckResult{
			CheckID:   def.ID,
			CheckName: def.Name,
			CheckType: def.CheckType,
			Executor:  def.Executor,
			Attempt:   1,
			Verdict:   observe.VerdictPendingConfig,
			Message:   serviceCheckPendingMessage,
			CheckedAt: now,
		}
		return s.observeService().RecordCheckRun(ctx, observe.CheckRun{
			ProjectID:   project,
			CheckID:     def.ID,
			TriggerType: triggerType,
			TriggerRef:  triggerRef,
			Status:      observe.VerdictPendingConfig,
			TotalItems:  1,
			PassedItems: 0,
			PassRate:    0,
			Summary:     serviceCheckPendingMessage,
			StartedBy:   actor,
			StartedAt:   now,
			FinishedAt:  &now,
			Results:     []observe.CheckResult{res},
		}, &def)
	}
	hosts := targetHosts
	if len(hosts) == 0 {
		hosts = def.Config.TargetHosts
	}
	if def.StartupDelaySeconds > 0 {
		t := time.NewTimer(time.Duration(def.StartupDelaySeconds) * time.Second)
		select {
		case <-ctx.Done():
			t.Stop()
			return observe.CheckRun{}, ctx.Err()
		case <-t.C:
		}
	}

	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return observe.CheckRun{}, err
	}
	defer tx.Rollback()
	nodes, err := s.resolveNodeCheckTargets(ctx, tx, project, hosts, nil)
	if err != nil {
		return observe.CheckRun{}, &observe.CheckValidationError{Message: err.Error()}
	}
	spec, err := s.buildServiceCheckWork(ctx, tx, s.legacyAppID(), def)
	if err != nil {
		return observe.CheckRun{}, &observe.CheckValidationError{Message: err.Error()}
	}
	run, err := observe.CreateRunningCheckRunTx(ctx, tx, observe.CheckRun{
		ProjectID:   project,
		CheckID:     def.ID,
		TriggerType: triggerType,
		TriggerRef:  triggerRef,
		Status:      "running",
		StartedBy:   actor,
		StartedAt:   time.Now(),
	})
	if err != nil {
		return observe.CheckRun{}, err
	}
	if err = tx.Commit(); err != nil {
		return observe.CheckRun{}, err
	}

	attempts := def.Attempts
	if attempts < 1 {
		attempts = 1
	}
	for attempt := 1; attempt <= attempts; attempt++ {
		if attempt > 1 && def.IntervalSeconds > 0 {
			timer := time.NewTimer(time.Duration(def.IntervalSeconds) * time.Second)
			select {
			case <-ctx.Done():
				timer.Stop()
				return observe.CheckRun{}, ctx.Err()
			case <-timer.C:
			}
		}
		qTx, err := s.DB.BeginTx(ctx, nil)
		if err != nil {
			return observe.CheckRun{}, err
		}
		jobID, qErr := s.queueNodeServiceCheckJob(ctx, qTx, project, s.legacyAppID(), actor, run.ID, def, spec, nodes)
		if qErr != nil {
			qTx.Rollback()
			return observe.CheckRun{}, qErr
		}
		if err = qTx.Commit(); err != nil {
			return observe.CheckRun{}, err
		}

		waitLimit := time.Duration(def.TimeoutSeconds+10) * time.Second
		if waitLimit < 15*time.Second {
			waitLimit = 15 * time.Second
		}
		deadline := time.Now().Add(waitLimit)
		var attemptResults []observe.CheckResult
		for {
			pTx, err := s.DB.BeginTx(ctx, nil)
			if err != nil {
				return observe.CheckRun{}, err
			}
			done, res, rErr := s.readNodeServiceCheckJob(ctx, pTx, jobID, def.ID, def.Name, def.CheckType, attempt)
			pTx.Rollback()
			if rErr != nil {
				return observe.CheckRun{}, rErr
			}
			if done {
				attemptResults = res
				break
			}
			if time.Now().After(deadline) {
				for _, n := range nodes {
					attemptResults = append(attemptResults, observe.CheckResult{
						CheckID:    def.ID,
						CheckName:  def.Name,
						CheckType:  def.CheckType,
						Executor:   observe.ExecutorNode,
						TargetHost: n.Name,
						Attempt:    attempt,
						Verdict:    observe.VerdictTimeout,
						Message:    "等待节点服务检查回执超时",
						CheckedAt:  time.Now(),
					})
				}
				break
			}
			t := time.NewTimer(50 * time.Millisecond)
			select {
			case <-ctx.Done():
				t.Stop()
				return observe.CheckRun{}, ctx.Err()
			case <-t.C:
			}
		}

		wTx, err := s.DB.BeginTx(ctx, nil)
		if err != nil {
			return observe.CheckRun{}, err
		}
		if err = observe.AppendCheckResultsTx(ctx, wTx, run.ID, attemptResults); err != nil {
			wTx.Rollback()
			return observe.CheckRun{}, err
		}
		if err = wTx.Commit(); err != nil {
			return observe.CheckRun{}, err
		}
	}

	fTx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return observe.CheckRun{}, err
	}
	defer fTx.Rollback()
	finalRun, err := observe.FinalizeCheckRunTx(ctx, fTx, project, run.ID, []observe.CheckDefinition{def})
	if err != nil {
		return observe.CheckRun{}, err
	}
	return finalRun, fTx.Commit()
}

func isServiceCheckLegacyProbePending(i engineeringItem, probe portalInput) bool {
	if probe == nil {
		return false
	}
	if i.stage == "start" && strings.EqualFold(portalText(probe, "testType"), httpx.LegacyProbeType) {
		return true
	}
	return i.stage == "test"
}

func (s *Server) advanceEngineeringCheck(ctx context.Context, tx *sql.Tx, i engineeringItem, state, message string) error {
	if i.stage != "test" || i.runState == "cancelling" {
		return s.completeEngineering(ctx, tx, i, state, message, i.receipt)
	}
	if state == "success" && i.receipt["awaitScript"] == true {
		return s.runEngineeringScriptCheck(ctx, tx, i, i.receipt)
	}
	max := engineeringStageSeconds(i.config, i.stage, "maxtime")
	attempt := engineeringInt(i.receipt["attempt"])
	if state != "fail" || attempt < 1 || attempt >= max || max > 604800/engineeringPollSeconds(i) {
		return s.completeEngineering(ctx, tx, i, state, message, i.receipt)
	}
	const summary = "检查结果失败，等待下一次检查"
	_, err := tx.ExecContext(ctx, `UPDATE `+store.LegacyTablePrefix+`engineering_items SET
 state='waiting',due=clock_timestamp()+make_interval(secs=>$3::double precision),deadline=NULL,detail=$4
 WHERE run_id=$1 AND service=$2`, i.run, i.service, engineeringPollSeconds(i), summary)
	if err != nil {
		return err
	}
	return writeEngineeringLog(ctx, tx, i.service, i.stage, "create", summary, i.actor, i.receipt)
}

func (s *Server) runEngineeringScriptCheck(ctx context.Context, tx *sql.Tx, i engineeringItem, receipt portalInput) error {
	script := mapField(mapField(mapField(i.config, i.stage), "config"), "scriptTest")
	app := portalText(script, "appId")
	if app == "" {
		app = s.legacyAppID()
	}
	serviceApp := portalText(i.config, "app")
	if app != s.legacyAppID() && app != serviceApp {
		return s.completeEngineering(ctx, tx, i, "fail", "检查脚本不属于已登记应用", receipt)
	}
	if err := authorizeChange(ctx, tx, s.legacyProject(), i.actor, "operator"); err != nil {
		return s.completeEngineering(ctx, tx, i, "fail", "提交人的环境权限已撤销", receipt)
	}
	if err := allowDeploy(ctx, tx, s.legacyProject(), serviceApp, i.actor); err != nil {
		return s.completeEngineering(ctx, tx, i, "fail", "提交人的应用部署权限已撤销", receipt)
	}
	if _, err := tx.ExecContext(ctx, "SAVEPOINT run_test_model"); err != nil {
		return err
	}
	id, status, err := deploy.RunDeliveryModelWithRuntime(ctx, tx, app, i.actor, portalText(script, "testScriptId"),
		portalText(i.config, "name")+"测试", app, splitEngineeringInput(script["serviceConfig"]), s.runtimeDeliveryScope(i))
	if err != nil {
		if _, restore := tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT run_test_model"); restore != nil {
			return restore
		}
		return s.completeEngineering(ctx, tx, i, "fail", "无法发起所选模板的检查脚本", receipt)
	}
	delete(receipt, "awaitScript")
	results, _ := receipt["checks"].([]any)
	receipt["checks"] = append(results, portalInput{"provider": "appDeploy", "jobId": id, "appId": app, "status": status})
	return s.scheduleEngineeringWatch(ctx, tx, i, receipt, "等待脚本作业回执")
}
