package engineering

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
	"hiops/internal/deploy/contract"
	depstack "hiops/internal/deploy/stack"
	execpkg "hiops/internal/exec"
	"hiops/internal/httpx"
	"hiops/internal/observe"
	"hiops/internal/ops"
	"hiops/internal/release"
	"hiops/internal/scheduler"
	"hiops/internal/store"
)

const (
	serviceCheckPendingMessage     = "存在待配置的服务检查项，请在服务目录补全检查配置后继续"
	unsupportedCheckChannelMessage = "该主机的执行通道不支持此检查"
)

var errCheckTargetsPendingConfig = errors.New("节点侧检查尚未配置目标主机")

type dispatchedNodeCheckJob struct {
	JobID       string   `json:"jobId"`
	CheckID     string   `json:"checkId"`
	CheckName   string   `json:"checkName"`
	CheckType   string   `json:"checkType"`
	Attempt     int      `json:"attempt"`
	TargetHosts []string `json:"targetHosts"`
}

func (s *Service) resolveEngineeringServiceChecks(ctx context.Context, tx *sql.Tx, i engineeringItem) ([]observe.CheckDefinition, error) {
	project := s.LegacyProject()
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

	scopeIDs := []string{i.service, httpx.PortalText(i.config, "model"), httpx.PortalText(i.config, "serviceName"), httpx.PortalText(i.config, "name")}
	serviceName := httpx.PortalText(i.config, "serviceName")
	if serviceName == "" {
		serviceName = httpx.PortalText(i.config, "name")
	}
	appID := httpx.PortalText(i.config, "app")
	if serviceName != "" {
		rows, err := tx.QueryContext(ctx, `SELECT id FROM delivery_services WHERE service_name=$1 AND ($2='' OR app_id=$2) ORDER BY id ASC`, serviceName, appID)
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
		entry := httpx.PortalInput{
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

func populateServiceCheckReceipt(receipt httpx.PortalInput, run observe.CheckRun) {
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

func (s *Service) suspendEngineeringPendingChecks(ctx context.Context, tx *sql.Tx, i engineeringItem, pendingDefs []observe.CheckDefinition, message string) (bool, error) {
	if message == "" {
		message = serviceCheckPendingMessage
	}
	now := time.Now()
	results := make([]observe.CheckResult, 0, max(1, len(pendingDefs)))
	if len(pendingDefs) == 0 {
		name := httpx.PortalText(i.config, "serviceName")
		if name == "" {
			name = httpx.PortalText(i.config, "name")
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
		ProjectID:   s.LegacyProject(),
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
	receipt := httpx.PortalInput{}
	populateServiceCheckReceipt(receipt, run)

	if _, err = tx.ExecContext(ctx, "UPDATE delivery_engineering_items SET state='cancel',detail=$3,receipt=$4 WHERE run_id=$1 AND service=$2", i.run, i.service, message, Marshal(receipt)); err != nil {
		return false, err
	}
	if err = writeEngineeringLog(ctx, tx, i.service, i.stage, "suspend", message, i.actor, receipt); err != nil {
		return false, err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE delivery_project_schedules SET run_type='paused/runBatch' WHERE project_id=$1 AND run_type='runBatch'", i.project); err != nil {
		return false, err
	}
	if i.level != "M3" {
		rows, err := tx.QueryContext(ctx, "UPDATE delivery_engineering_items SET state='cancel',detail='前置服务存在待配置检查项' WHERE run_id=$1 AND state='waiting' RETURNING service", i.run)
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

func (s *Service) runEngineeringServiceChecks(ctx context.Context, tx *sql.Tx, i engineeringItem, defs []observe.CheckDefinition) (bool, error) {
	var pendingDefs []observe.CheckDefinition
	for _, def := range defs {
		if observe.IsPendingConfig(def) ||
			(def.Executor == observe.ExecutorNode && len(ExtractExplicitCheckTargetHosts(def.Config.TargetHosts, i.config)) == 0) {
			pendingDefs = append(pendingDefs, def)
		}
	}
	if len(pendingDefs) > 0 {
		return s.suspendEngineeringPendingChecks(ctx, tx, i, pendingDefs, serviceCheckPendingMessage)
	}

	project := s.LegacyProject()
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

	checkIDs := make([]string, 0, len(defs))
	idsAny := make([]any, 0, len(defs))
	for _, def := range defs {
		checkIDs = append(checkIDs, def.ID)
		idsAny = append(idsAny, def.ID)
	}

	taskID, _, err := scheduler.Enqueue(ctx, tx, scheduler.EnqueueInput{
		Kind:      KindEngineeringCheck,
		Env:       project,
		DedupeKey: i.run + ":" + i.service + ":" + run.ID,
		Payload: EngineeringCheckTaskPayload{
			Project:    project,
			RunID:      i.run,
			Service:    i.service,
			Stage:      i.stage,
			CheckRunID: run.ID,
			CheckIDs:   checkIDs,
		},
	})
	if err != nil {
		return false, err
	}

	receipt := httpx.PortalInput{
		"provider":       "service_check",
		"runId":          run.ID,
		"checkIds":       idsAny,
		"scheduledCheck": true,
		"schedulerTask":  taskID,
		"attempt":        Int(i.receipt["attempt"]) + 1,
	}
	const watchMessage = "已提交服务检查任务，正在后台执行"
	if _, err = tx.ExecContext(ctx, `UPDATE delivery_engineering_items
SET state='watch',
    due=clock_timestamp()+make_interval(secs=>$5::double precision),
    deadline=NULL,
    receipt=$3,
    detail=$4
WHERE run_id=$1 AND service=$2`, i.run, i.service, Marshal(receipt), watchMessage, engineeringPollSeconds(i)); err != nil {
		return false, err
	}
	if err = writeEngineeringLog(ctx, tx, i.service, i.stage, "run", watchMessage, i.actor, receipt); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

func (s *Service) watchEngineeringServiceChecks(ctx context.Context, tx *sql.Tx, receipt httpx.PortalInput) (string, string, error) {
	runID := httpx.PortalText(receipt, "runId")
	if runID == "" {
		return "fail", "缺少服务检查运行编号", nil
	}
	if isScheduledServiceCheckReceipt(receipt) {
		var runStatus, summary string
		var totalItems, passedItems, passRate int
		err := tx.QueryRowContext(ctx, `SELECT status, total_items, passed_items, pass_rate, summary
FROM observe_check_runs WHERE project_id=$1 AND id=$2`, s.LegacyProject(), runID).Scan(
			&runStatus, &totalItems, &passedItems, &passRate, &summary)
		if errors.Is(err, sql.ErrNoRows) {
			return "fail", "服务检查运行记录不存在", nil
		}
		if err != nil {
			return "", "", err
		}
		if runStatus == "running" {
			return "run", "服务检查正在后台执行", nil
		}
		rows, err := tx.QueryContext(ctx, `SELECT id, run_id, check_id, check_name, check_type, executor, target_host,
 attempt, verdict, duration_ms, status_code, message, detail, checked_at
FROM observe_check_results WHERE run_id=$1 ORDER BY id ASC`, runID)
		if err != nil {
			return "", "", err
		}
		defer rows.Close()
		var results []observe.CheckResult
		for rows.Next() {
			var res observe.CheckResult
			var detailRaw []byte
			if err := rows.Scan(&res.ID, &res.RunID, &res.CheckID, &res.CheckName, &res.CheckType, &res.Executor,
				&res.TargetHost, &res.Attempt, &res.Verdict, &res.DurationMS, &res.StatusCode, &res.Message,
				&detailRaw, &res.CheckedAt); err != nil {
				return "", "", err
			}
			if len(detailRaw) > 0 {
				_ = json.Unmarshal(detailRaw, &res.Detail)
			}
			results = append(results, res)
		}
		if err := rows.Err(); err != nil {
			return "", "", err
		}
		populateServiceCheckReceipt(receipt, observe.CheckRun{
			ID:          runID,
			ProjectID:   s.LegacyProject(),
			Status:      runStatus,
			TotalItems:  totalItems,
			PassedItems: passedItems,
			PassRate:    passRate,
			Summary:     summary,
			Results:     results,
		})
		if runStatus == observe.VerdictPassed {
			return "success", summary, nil
		}
		return "fail", summary, nil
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
		var toAppend []observe.CheckResult
		for _, r := range collected {
			var exists bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM observe_check_results
 WHERE run_id=$1 AND executor=$2 AND coalesce(check_id,'')=$3 AND target_host=$4 AND attempt=$5)`,
				runID, observe.ExecutorNode, r.CheckID, r.TargetHost, r.Attempt).Scan(&exists); err != nil {
				return "", "", err
			}
			if !exists {
				toAppend = append(toAppend, r)
			}
		}
		if len(toAppend) > 0 {
			if err := observe.AppendCheckResultsTx(ctx, tx, runID, toAppend); err != nil {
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
	defs, err := observe.ListChecksByIDsTx(ctx, tx, s.LegacyProject(), checkIDs)
	if err != nil {
		return "", "", err
	}
	finalRun, err := observe.FinalizeCheckRunTx(ctx, tx, s.LegacyProject(), runID, defs)
	if err != nil {
		return "", "", err
	}
	populateServiceCheckReceipt(receipt, finalRun)
	if finalRun.Status == observe.VerdictPassed {
		return "success", finalRun.Summary, nil
	}
	return "fail", finalRun.Summary, nil
}

// ExtractExplicitCheckTargetHosts returns only explicitly configured target
// hosts (check definition targetHosts or engineering goRelease.nodeIds).
// Parameter-name substring heuristics are intentionally not used.
func ExtractExplicitCheckTargetHosts(targetHosts []string, engineeringConfig httpx.PortalInput) []string {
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
	}
	return candidates
}

func (s *Service) ResolveNodeCheckTargets(ctx context.Context, tx *sql.Tx, project string, targetHosts []string, engineeringConfig httpx.PortalInput) ([]execpkg.Target, error) {
	candidates := ExtractExplicitCheckTargetHosts(targetHosts, engineeringConfig)
	if len(candidates) == 0 {
		return nil, errCheckTargetsPendingConfig
	}

	var hasCMDB, hasSaltBindings bool
	if err := tx.QueryRowContext(ctx, `SELECT to_regclass('cmdb_instances') IS NOT NULL`).Scan(&hasCMDB); err != nil {
		return nil, err
	}
	if err := tx.QueryRowContext(ctx, `SELECT to_regclass('node_salt_minion_bindings') IS NOT NULL`).Scan(&hasSaltBindings); err != nil {
		return nil, err
	}

	resolved := make([]execpkg.Target, 0, len(candidates))
	seen := make(map[string]bool, len(candidates))
	for _, cand := range candidates {
		tgt, err := resolveCheckHostAssetTx(ctx, tx, project, cand, hasCMDB, hasSaltBindings)
		if err != nil {
			return nil, err
		}
		key := tgt.HostName
		if key == "" {
			key = tgt.HostID
		}
		if !seen[key] {
			seen[key] = true
			resolved = append(resolved, tgt)
		}
	}
	return resolved, nil
}

func resolveCheckHostAssetTx(ctx context.Context, tx *sql.Tx, project, cand string, hasCMDB, hasSaltBindings bool) (execpkg.Target, error) {
	// 1. Enrolled Go Agent nodes
	rows, err := tx.QueryContext(ctx, `SELECT id,name,coalesce(address,'') FROM node_agents
 WHERE project_id=$1 AND disabled_at IS NULL AND retired_at IS NULL AND (id=$2 OR name=$2 OR address=$2)
 ORDER BY id ASC LIMIT 2`, project, cand)
	if err != nil {
		return execpkg.Target{}, err
	}
	var nodeMatches []execpkg.Target
	for rows.Next() {
		var t execpkg.Target
		if err = rows.Scan(&t.HostID, &t.HostName, &t.Address); err != nil {
			rows.Close()
			return execpkg.Target{}, err
		}
		t.Environment = project
		nodeMatches = append(nodeMatches, t)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return execpkg.Target{}, err
	}
	rows.Close()
	if len(nodeMatches) > 1 {
		return execpkg.Target{}, fmt.Errorf("目标主机标识 %s 匹配到多个节点，请使用唯一主机名或编号", cand)
	}
	if len(nodeMatches) == 1 {
		return nodeMatches[0], nil
	}

	// 2. Native host assets (inventory_assets, covering Salt and un-enrolled managed hosts)
	assetRows, err := tx.QueryContext(ctx, `SELECT id,name,coalesce(attrs->>'ip', attrs->>'address', '') FROM cmdb_inventory_assets
 WHERE project_id=$1 AND retired_at IS NULL
   AND (id=$2 OR name=$2 OR external_key=$2 OR coalesce(attrs->>'ip','')=$2 OR coalesce(attrs->>'address','')=$2)
 ORDER BY id ASC LIMIT 2`, project, cand)
	if err != nil {
		return execpkg.Target{}, err
	}
	var assetMatches []execpkg.Target
	for assetRows.Next() {
		var t execpkg.Target
		if err = assetRows.Scan(&t.HostID, &t.HostName, &t.Address); err != nil {
			assetRows.Close()
			return execpkg.Target{}, err
		}
		t.Environment = project
		assetMatches = append(assetMatches, t)
	}
	if err = assetRows.Err(); err != nil {
		assetRows.Close()
		return execpkg.Target{}, err
	}
	assetRows.Close()
	if len(assetMatches) > 1 {
		return execpkg.Target{}, fmt.Errorf("目标主机标识 %s 匹配到多个主机资产，请使用唯一主机名或编号", cand)
	}
	if len(assetMatches) == 1 {
		return assetMatches[0], nil
	}

	// 3. CMDB host assets (cmdb_host_t)
	if hasCMDB {
		cmdbRows, err := tx.QueryContext(ctx, `SELECT id, coalesce(payload->>'host_name',''), coalesce(payload->>'host_innerip','')
 FROM cmdb_instances
 WHERE kind='cmdb_host_t'
   AND coalesce(payload->>'lifecycle_status','')<>'retired'
   AND coalesce(payload->>'retired_at','')=''
   AND (id=$1 OR payload->>'host_name'=$1 OR payload->>'host_innerip'=$1)
 ORDER BY id ASC LIMIT 2`, cand)
		if err != nil {
			return execpkg.Target{}, err
		}
		var cmdbMatches []execpkg.Target
		for cmdbRows.Next() {
			var t execpkg.Target
			if err = cmdbRows.Scan(&t.HostID, &t.HostName, &t.Address); err != nil {
				cmdbRows.Close()
				return execpkg.Target{}, err
			}
			t.Environment = project
			cmdbMatches = append(cmdbMatches, t)
		}
		if err = cmdbRows.Err(); err != nil {
			cmdbRows.Close()
			return execpkg.Target{}, err
		}
		cmdbRows.Close()
		if len(cmdbMatches) > 1 {
			return execpkg.Target{}, fmt.Errorf("目标主机标识 %s 匹配到多个 CMDB 主机资产，请使用唯一主机名或编号", cand)
		}
		if len(cmdbMatches) == 1 {
			return cmdbMatches[0], nil
		}
	}

	// 4. Salt minion bindings fallback by minion_id / asset_id / host_name
	if hasSaltBindings {
		var t execpkg.Target
		err := tx.QueryRowContext(ctx, `SELECT asset_id, coalesce(nullif(host_name,''), minion_id), coalesce(host_ip,'')
 FROM node_salt_minion_bindings WHERE (minion_id=$1 OR asset_id=$1 OR host_name=$1) ORDER BY asset_id ASC LIMIT 1`, cand).
			Scan(&t.HostID, &t.HostName, &t.Address)
		if err == nil {
			t.Environment = project
			return t, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return execpkg.Target{}, err
		}
	}

	return execpkg.Target{}, fmt.Errorf("未找到已登记的目标主机资产：%s", cand)
}

func (s *Service) BuildServiceCheckWork(ctx context.Context, tx *sql.Tx, app string, def observe.CheckDefinition) (*agentproto.ServiceCheckWork, string, error) {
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
	scriptContent := ""
	if def.CheckType == observe.CheckTypeScript {
		var scriptType, content, rawStatus, storedDigest string
		var err error
		if def.Config.ScriptID != "" {
			err = tx.QueryRowContext(ctx, `SELECT lower(type), content, coalesce(script_status,''), coalesce(sha256,'') FROM ops_scripts WHERE appid=$1 AND id=$2`, app, def.Config.ScriptID).Scan(&scriptType, &content, &rawStatus, &storedDigest)
		} else if def.Config.ScriptName != "" {
			err = tx.QueryRowContext(ctx, `SELECT lower(type), content, coalesce(script_status,''), coalesce(sha256,'') FROM ops_scripts WHERE appid=$1 AND script_name=$2 ORDER BY created_date DESC LIMIT 1`, app, def.Config.ScriptName).Scan(&scriptType, &content, &rawStatus, &storedDigest)
		} else if work.ScriptDigest != "" {
			err = tx.QueryRowContext(ctx, `SELECT lower(type), content, coalesce(script_status,''), coalesce(sha256,'') FROM ops_scripts WHERE appid=$1 AND lower(coalesce(sha256,''))=$2 ORDER BY created_date DESC LIMIT 1`, app, strings.ToLower(strings.TrimSpace(work.ScriptDigest))).Scan(&scriptType, &content, &rawStatus, &storedDigest)
		} else {
			err = sql.ErrNoRows
		}
		if errors.Is(err, sql.ErrNoRows) {
			return nil, "", errors.New("脚本库中未找到指定的检查脚本")
		}
		if err != nil {
			return nil, "", err
		}
		if ops.NormalizeScriptStatus(rawStatus) != ops.ScriptStatusApproved {
			return nil, "", fmt.Errorf("检查脚本当前状态为「%s」，尚未批准", ops.ScriptStatusLabel(rawStatus))
		}
		sum := sha256.Sum256([]byte(content))
		computedDigest := hex.EncodeToString(sum[:])
		if !strings.EqualFold(strings.TrimSpace(storedDigest), computedDigest) {
			return nil, "", errors.New("检查脚本内容与批准时不一致")
		}
		work.ScriptType = scriptType
		work.ScriptDigest = computedDigest
		scriptContent = content
	}
	if !work.Valid() {
		return nil, "", errors.New("节点侧检查参数校验未通过")
	}
	return work, scriptContent, nil
}

func (s *Service) DispatchNodeServiceCheckTx(ctx context.Context, tx *sql.Tx, project, app, actor, runID string, def observe.CheckDefinition, spec *agentproto.ServiceCheckWork, scriptContent string, targets []execpkg.Target, attempt int) ([]dispatchedNodeCheckJob, []observe.CheckResult, error) {
	// Acquire the project advisory lock before ResolveHostChannelsTx takes FOR SHARE on
	// node_agents so lock order matches node/release paths (internal/node/node_lifecycle.go,
	// internal/release/releases_agent.go: LockReleaseProject -> node_agents) and cannot
	// deadlock when mixed Agent+Salt checks invoke ResolveBasicSaltOps.
	if err := store.LockReleaseProject(ctx, tx, project); err != nil {
		return nil, nil, err
	}
	timeout := def.TimeoutSeconds + 15
	if timeout < 20 {
		timeout = 20
	}
	if timeout > 300 {
		timeout = 300
	}
	baseFP := ops.ServiceCheckFingerprintPrefix + runID + "/" + def.ID + "/" + store.UID()[:8]

	router := execpkg.TxRouter{
		Resolve: func(ctx context.Context, tx *sql.Tx, tgts []execpkg.Target, w execpkg.Work) ([]execpkg.Target, error) {
			resolved, err := execpkg.ResolveHostChannelsTx(ctx, tx, w.Environment, tgts, w.AllowSalt)
			if errors.Is(err, execpkg.ErrHostRetired) {
				return nil, errors.New("目标主机已退役，不能执行服务检查")
			}
			if errors.Is(err, execpkg.ErrHostUnregistered) {
				return nil, errors.New("目标主机未唯一登记在当前环境")
			}
			return resolved, err
		},
		Agent: func(ctx context.Context, tx *sql.Tx, tgts []execpkg.Target, w execpkg.Work) ([]execpkg.Receipt, error) {
			agentJobID := "chkjob-" + store.UID()[:16]
			opWork := agentproto.OperationWork{
				Timeout:      timeout,
				User:         spec.ScriptUser,
				ServiceCheck: spec,
			}
			plan := contract.IACAgentBatch{
				ID:          agentJobID,
				Environment: project,
				App:         app,
				Actor:       actor,
				Timeout:     timeout,
				Hosts:       make([]string, 0, len(tgts)),
				Nodes:       make(map[string]contract.IACNode, len(tgts)),
			}
			for _, t := range tgts {
				plan.Hosts = append(plan.Hosts, t.HostName)
				plan.Nodes[t.HostName] = contract.IACNode{Address: t.Address}
			}
			if _, err := s.QueueIACBasicJob(ctx, tx, plan, opWork, "runscript", "服务检查:"+def.Name, "节点服务检查已登记", baseFP); err != nil {
				return nil, err
			}
			out := make([]execpkg.Receipt, len(tgts))
			for i, t := range tgts {
				out[i] = execpkg.Receipt{
					HostID:   t.NodeID,
					HostName: t.HostName,
					Address:  t.Address,
					Channel:  execpkg.ChannelAgent,
					JobID:    agentJobID,
					Status:   "queued",
				}
			}
			return out, nil
		},
		Salt: func(ctx context.Context, tx *sql.Tx, tgts []execpkg.Target, w execpkg.Work) ([]execpkg.Receipt, error) {
			if def.CheckType != observe.CheckTypeScript {
				out := make([]execpkg.Receipt, len(tgts))
				for i, t := range tgts {
					out[i] = execpkg.Receipt{
						HostID:   t.HostID,
						HostName: t.HostName,
						Address:  t.Address,
						Channel:  execpkg.ChannelSalt,
						Status:   "unsupported",
						Message:  unsupportedCheckChannelMessage,
					}
				}
				return out, nil
			}
			saltJobID := "chkjob-" + store.UID()[:16]
			saltWork := agentproto.OperationWork{
				Timeout:      timeout,
				User:         spec.ScriptUser,
				ScriptType:   spec.ScriptType,
				ScriptDigest: spec.ScriptDigest,
				Parameters:   spec.ScriptArgs,
			}
			return s.OpsService().QueueSaltServiceCheckScriptTx(ctx, tx, project, app, actor, saltJobID, "服务检查:"+def.Name, baseFP+"-salt", saltWork, tgts)
		},
	}

	receipts, err := router.DispatchTx(ctx, tx, targets, execpkg.Work{
		ID:            runID + ":" + def.ID,
		Environment:   project,
		App:           app,
		Actor:         actor,
		Kind:          execpkg.WorkCheck,
		JobName:       "服务检查:" + def.Name,
		AllowSalt:     true,
		ScriptID:      def.Config.ScriptID,
		ScriptType:    spec.ScriptType,
		ScriptContent: scriptContent,
		ScriptDigest:  spec.ScriptDigest,
		RunAs:         spec.ScriptUser,
		TimeoutSec:    timeout,
		Extra:         spec,
	})
	if err != nil {
		return nil, nil, err
	}

	jobIndex := map[string]int{}
	var dispatched []dispatchedNodeCheckJob
	var immediate []observe.CheckResult
	now := time.Now()
	for _, r := range receipts {
		if r.Status == "unsupported" {
			msg := strings.TrimSpace(r.Message)
			if msg == "" {
				msg = unsupportedCheckChannelMessage
			}
			immediate = append(immediate, observe.CheckResult{
				CheckID:    def.ID,
				CheckName:  def.Name,
				CheckType:  def.CheckType,
				Executor:   observe.ExecutorNode,
				TargetHost: r.HostName,
				Attempt:    attempt,
				Verdict:    observe.VerdictFailed,
				Message:    msg,
				CheckedAt:  now,
			})
			continue
		}
		if r.JobID == "" {
			continue
		}
		if idx, exists := jobIndex[r.JobID]; exists {
			dispatched[idx].TargetHosts = append(dispatched[idx].TargetHosts, r.HostName)
		} else {
			jobIndex[r.JobID] = len(dispatched)
			dispatched = append(dispatched, dispatchedNodeCheckJob{
				JobID:       r.JobID,
				CheckID:     def.ID,
				CheckName:   def.Name,
				CheckType:   def.CheckType,
				Attempt:     attempt,
				TargetHosts: []string{r.HostName},
			})
		}
	}
	return dispatched, immediate, nil
}

func (s *Service) readNodeServiceCheckJob(ctx context.Context, tx *sql.Tx, jobID, checkID, checkName, checkType string, attempt int) (bool, []observe.CheckResult, error) {
	if attempt < 1 {
		attempt = 1
	}
	rows, err := tx.QueryContext(ctx, `SELECT t.node_name, t.status, coalesce(t.transport,'agent'), coalesce(t.receipt,'{}'::jsonb), j.deadline <= clock_timestamp()
 FROM ops_basic_targets t JOIN ops_basic_jobs j ON j.job=t.job
 WHERE t.job=$1 ORDER BY t.ordinal ASC, t.id ASC`, jobID)
	if err != nil {
		return false, nil, err
	}
	defer rows.Close()

	type targetRow struct {
		host      string
		status    string
		transport string
		receipt   []byte
		expired   bool
	}
	var targets []targetRow
	for rows.Next() {
		var r targetRow
		if err = rows.Scan(&r.host, &r.status, &r.transport, &r.receipt, &r.expired); err != nil {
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
		if t.transport == string(execpkg.ChannelSalt) {
			verdict := observe.VerdictFailed
			if opRes.Success || t.status == "succeeded" {
				verdict = observe.VerdictPassed
			}
			msg := strings.TrimSpace(opRes.Message)
			if msg == "" {
				if verdict == observe.VerdictPassed {
					msg = "Salt 脚本检查通过"
				} else {
					msg = "Salt 脚本检查失败"
				}
			}
			results = append(results, observe.CheckResult{
				CheckID:    checkID,
				CheckName:  checkName,
				CheckType:  checkType,
				Executor:   observe.ExecutorNode,
				TargetHost: t.host,
				Attempt:    attempt,
				Verdict:    verdict,
				Message:    msg,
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

// runNodeServiceCheck executes one node-side CheckDefinition via the unified
// execution channel (Go Agent / Salt) and waits for completion.
func (s *Service) RunNodeServiceCheck(ctx context.Context, project, actor string, def observe.CheckDefinition, targetHosts []string, triggerType, triggerRef string) (observe.CheckRun, error) {
	if triggerType == "" {
		triggerType = observe.TriggerManual
	}
	hosts := targetHosts
	if len(hosts) == 0 {
		hosts = def.Config.TargetHosts
	}
	if observe.IsPendingConfig(def) || len(ExtractExplicitCheckTargetHosts(hosts, nil)) == 0 {
		now := time.Now()
		msg := serviceCheckPendingMessage
		if !observe.IsPendingConfig(def) {
			msg = errCheckTargetsPendingConfig.Error()
		}
		res := observe.CheckResult{
			CheckID:   def.ID,
			CheckName: def.Name,
			CheckType: def.CheckType,
			Executor:  def.Executor,
			Attempt:   1,
			Verdict:   observe.VerdictPendingConfig,
			Message:   msg,
			CheckedAt: now,
		}
		return s.ObserveService().RecordCheckRun(ctx, observe.CheckRun{
			ProjectID:   project,
			CheckID:     def.ID,
			TriggerType: triggerType,
			TriggerRef:  triggerRef,
			Status:      observe.VerdictPendingConfig,
			TotalItems:  1,
			PassedItems: 0,
			PassRate:    0,
			Summary:     msg,
			StartedBy:   actor,
			StartedAt:   now,
			FinishedAt:  &now,
			Results:     []observe.CheckResult{res},
		}, &def)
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
	bound := depstack.ActiveCheck(ctx)
	if bound != nil {
		if triggerType != observe.TriggerStack {
			return observe.CheckRun{}, depstack.ErrCheckChanged
		}
		if err = store.LockReleaseProject(ctx, tx, project); err != nil {
			return observe.CheckRun{}, err
		}
	}
	targets, err := s.ResolveNodeCheckTargets(ctx, tx, project, hosts, nil)
	if err != nil {
		return observe.CheckRun{}, &observe.CheckValidationError{Message: err.Error()}
	}
	if bound != nil {
		if err = bound.PrepareDispatch(ctx, tx, project, s.LegacyAppID(), actor, triggerRef, def, targets); err != nil {
			return observe.CheckRun{}, err
		}
	}
	spec, scriptContent, err := s.BuildServiceCheckWork(ctx, tx, s.LegacyAppID(), def)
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
	needsClose := false
	if bound == nil {
		if err = tx.Commit(); err != nil {
			return observe.CheckRun{}, err
		}
	} else {
		// A failed first handoff rolls back the run. On interruption after
		// handoff, do not leave the accepted observation permanently running.
		defer func() {
			if !needsClose {
				return
			}
			detached, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			_, _ = s.DB.ExecContext(detached, `UPDATE observe_check_runs SET status='failed',finished_at=clock_timestamp(),
            summary='堆栈检查结果未确认' WHERE project_id=$1 AND id=$2 AND status='running'`, project, run.ID)
		}()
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
		qTx := tx
		if bound == nil {
			qTx, err = s.DB.BeginTx(ctx, nil)
			if err != nil {
				return observe.CheckRun{}, err
			}
		}
		dispatchedJobs, immediateResults, qErr := s.DispatchNodeServiceCheckTx(ctx, qTx, project, s.LegacyAppID(), actor, run.ID, def, spec, scriptContent, targets, attempt)
		if qErr != nil {
			qTx.Rollback()
			return observe.CheckRun{}, qErr
		}
		if err = qTx.Commit(); err != nil {
			return observe.CheckRun{}, err
		}

		needsClose = bound != nil
		attemptResults := append([]observe.CheckResult{}, immediateResults...)
		if len(dispatchedJobs) > 0 {
			waitLimit := time.Duration(def.TimeoutSeconds+10) * time.Second
			if waitLimit < 15*time.Second {
				waitLimit = 15 * time.Second
			}
			deadline := time.Now().Add(waitLimit)
			doneByJob := make(map[string]bool, len(dispatchedJobs))
			for len(doneByJob) < len(dispatchedJobs) {
				for _, dj := range dispatchedJobs {
					if doneByJob[dj.JobID] {
						continue
					}
					pTx, err := s.DB.BeginTx(ctx, nil)
					if err != nil {
						return observe.CheckRun{}, err
					}
					done, res, rErr := s.readNodeServiceCheckJob(ctx, pTx, dj.JobID, def.ID, def.Name, def.CheckType, attempt)
					pTx.Rollback()
					if rErr != nil {
						return observe.CheckRun{}, rErr
					}
					if done {
						doneByJob[dj.JobID] = true
						attemptResults = append(attemptResults, res...)
					}
				}
				if len(doneByJob) == len(dispatchedJobs) {
					break
				}
				if time.Now().After(deadline) {
					for _, dj := range dispatchedJobs {
						if doneByJob[dj.JobID] {
							continue
						}
						for _, hName := range dj.TargetHosts {
							attemptResults = append(attemptResults, observe.CheckResult{
								CheckID:    def.ID,
								CheckName:  def.Name,
								CheckType:  def.CheckType,
								Executor:   observe.ExecutorNode,
								TargetHost: hName,
								Attempt:    attempt,
								Verdict:    observe.VerdictTimeout,
								Message:    "等待节点服务检查回执超时",
								CheckedAt:  time.Now(),
							})
						}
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
		}

		if bound != nil {
			for i := range attemptResults {
				attemptResults[i].Message = ""
				attemptResults[i].Detail = nil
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
	err = fTx.Commit()
	if err == nil {
		needsClose = false
	}
	return finalRun, err
}

func (s *Service) advanceEngineeringCheck(ctx context.Context, tx *sql.Tx, i engineeringItem, state, message string) error {
	if i.stage != "test" || i.runState == "cancelling" {
		return s.completeEngineering(ctx, tx, i, state, message, i.receipt)
	}
	if state == "success" && i.receipt["awaitScript"] == true {
		return s.runEngineeringScriptCheck(ctx, tx, i, i.receipt)
	}
	max := engineeringStageSeconds(i.config, i.stage, "maxtime")
	attempt := Int(i.receipt["attempt"])
	if state != "fail" || attempt < 1 || attempt >= max || max > 604800/engineeringPollSeconds(i) {
		return s.completeEngineering(ctx, tx, i, state, message, i.receipt)
	}
	const summary = "检查结果失败，等待下一次检查"
	_, err := tx.ExecContext(ctx, `UPDATE delivery_engineering_items SET
 state='waiting',due=clock_timestamp()+make_interval(secs=>$3::double precision),deadline=NULL,detail=$4
 WHERE run_id=$1 AND service=$2`, i.run, i.service, engineeringPollSeconds(i), summary)
	if err != nil {
		return err
	}
	return writeEngineeringLog(ctx, tx, i.service, i.stage, "create", summary, i.actor, i.receipt)
}

func (s *Service) runEngineeringScriptCheck(ctx context.Context, tx *sql.Tx, i engineeringItem, receipt httpx.PortalInput) error {
	script := mapField(mapField(mapField(i.config, i.stage), "config"), "scriptTest")
	app := httpx.PortalText(script, "appId")
	if app == "" {
		app = s.LegacyAppID()
	}
	serviceApp := httpx.PortalText(i.config, "app")
	if app != s.LegacyAppID() && app != serviceApp {
		return s.completeEngineering(ctx, tx, i, "fail", "检查脚本不属于已登记应用", receipt)
	}
	if err := release.AuthorizeChange(ctx, tx, s.LegacyProject(), i.actor, "operator"); err != nil {
		return s.completeEngineering(ctx, tx, i, "fail", "提交人的环境权限已撤销", receipt)
	}
	if _, err := tx.ExecContext(ctx, "SAVEPOINT run_test_model"); err != nil {
		return err
	}
	id, status, err := deploy.RunDeliveryModelWithRuntime(ctx, tx, app, i.actor, httpx.PortalText(script, "testScriptId"),
		httpx.PortalText(i.config, "name")+"测试", app, splitEngineeringInput(script["serviceConfig"]), s.runtimeDeliveryScope(i))
	if err != nil {
		if _, restore := tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT run_test_model"); restore != nil {
			return restore
		}
		return s.completeEngineering(ctx, tx, i, "fail", "无法发起所选模板的检查脚本", receipt)
	}
	delete(receipt, "awaitScript")
	results, _ := receipt["checks"].([]any)
	receipt["checks"] = append(results, httpx.PortalInput{"provider": "appDeploy", "jobId": id, "appId": app, "status": status})
	return s.scheduleEngineeringWatch(ctx, tx, i, receipt, "等待脚本作业回执")
}
