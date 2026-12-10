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
	execpkg "hiops/internal/exec"
	"hiops/internal/httpx"
	"hiops/internal/observe"
	"hiops/internal/ops"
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

func (s *Service) suspendEngineeringPendingChecks(ctx context.Context, tx *sql.Tx, i engineeringItem, pendingDefs []observe.CheckDefinition, message string) (bool, error) {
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
		targets, resolveErr := s.resolveNodeCheckTargets(ctx, tx, project, def.Config.TargetHosts, i.config)
		if resolveErr != nil || len(targets) == 0 {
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
		work, scriptContent, workErr := s.buildServiceCheckWork(ctx, tx, app, def)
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
		dispatched, channelImmediate, qErr := s.dispatchNodeServiceCheckTx(ctx, tx, project, app, i.actor, run.ID, def, work, scriptContent, targets, 1)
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
		immediateResults = append(immediateResults, channelImmediate...)
		nodeJobs = append(nodeJobs, dispatched...)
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

func (s *Service) watchEngineeringServiceChecks(ctx context.Context, tx *sql.Tx, receipt portalInput) (string, string, error) {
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

// ExtractExplicitCheckTargetHosts returns only explicitly configured target
// hosts (check definition targetHosts or engineering goRelease.nodeIds).
// Parameter-name substring heuristics are intentionally not used.
func ExtractExplicitCheckTargetHosts(targetHosts []string, engineeringConfig portalInput) []string {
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

func (s *Service) resolveNodeCheckTargets(ctx context.Context, tx *sql.Tx, project string, targetHosts []string, engineeringConfig portalInput) ([]execpkg.Target, error) {
	candidates := ExtractExplicitCheckTargetHosts(targetHosts, engineeringConfig)
	if len(candidates) == 0 {
		return nil, errCheckTargetsPendingConfig
	}

	var hasCMDB, hasSaltBindings bool
	_ = tx.QueryRowContext(ctx, `SELECT to_regclass('legacy_cmdb_documents') IS NOT NULL`).Scan(&hasCMDB)
	_ = tx.QueryRowContext(ctx, `SELECT to_regclass('salt_minion_bindings') IS NOT NULL`).Scan(&hasSaltBindings)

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
	rows, err := tx.QueryContext(ctx, `SELECT id,name,coalesce(address,'') FROM nodes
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
	assetRows, err := tx.QueryContext(ctx, `SELECT id,name,coalesce(attrs->>'ip', attrs->>'address', '') FROM inventory_assets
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
 FROM legacy_cmdb_documents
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

	// 4. Salt minion bindings fallback by minion_id / asset_id
	if hasSaltBindings {
		var t execpkg.Target
		err := tx.QueryRowContext(ctx, `SELECT asset_id, minion_id, coalesce(host_ip,'')
 FROM salt_minion_bindings WHERE project_id=$1 AND (minion_id=$2 OR asset_id=$2) LIMIT 1`, project, cand).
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

func (s *Service) buildServiceCheckWork(ctx context.Context, tx *sql.Tx, app string, def observe.CheckDefinition) (*agentproto.ServiceCheckWork, string, error) {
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
			err = tx.QueryRowContext(ctx, `SELECT lower(type), content, coalesce(script_status,''), coalesce(sha256,'') FROM ops_script_t WHERE appid=$1 AND id=$2`, app, def.Config.ScriptID).Scan(&scriptType, &content, &rawStatus, &storedDigest)
		} else if def.Config.ScriptName != "" {
			err = tx.QueryRowContext(ctx, `SELECT lower(type), content, coalesce(script_status,''), coalesce(sha256,'') FROM ops_script_t WHERE appid=$1 AND script_name=$2 ORDER BY created_date DESC LIMIT 1`, app, def.Config.ScriptName).Scan(&scriptType, &content, &rawStatus, &storedDigest)
		} else if work.ScriptDigest != "" {
			err = tx.QueryRowContext(ctx, `SELECT lower(type), content, coalesce(script_status,''), coalesce(sha256,'') FROM ops_script_t WHERE appid=$1 AND lower(coalesce(sha256,''))=$2 ORDER BY created_date DESC LIMIT 1`, app, strings.ToLower(strings.TrimSpace(work.ScriptDigest))).Scan(&scriptType, &content, &rawStatus, &storedDigest)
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

func (s *Service) dispatchNodeServiceCheckTx(ctx context.Context, tx *sql.Tx, project, app, actor, runID string, def observe.CheckDefinition, spec *agentproto.ServiceCheckWork, scriptContent string, targets []execpkg.Target, attempt int) ([]dispatchedNodeCheckJob, []observe.CheckResult, error) {
	timeout := def.TimeoutSeconds + 15
	if timeout < 20 {
		timeout = 20
	}
	if timeout > 300 {
		timeout = 300
	}
	baseFP := ops.ServiceCheckFingerprintPrefix + runID + "/" + def.ID + "/" + uid()[:8]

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
			agentJobID := "chkjob-" + uid()[:16]
			opWork := agentproto.OperationWork{
				Timeout:      timeout,
				User:         spec.ScriptUser,
				ServiceCheck: spec,
			}
			plan := deploy.IACAgentBatch{
				ID:          agentJobID,
				Environment: project,
				App:         app,
				Actor:       actor,
				Timeout:     timeout,
				Hosts:       make([]string, 0, len(tgts)),
				Nodes:       make(map[string]deploy.IACNode, len(tgts)),
			}
			for _, t := range tgts {
				plan.Hosts = append(plan.Hosts, t.HostName)
				plan.Nodes[t.HostName] = deploy.IACNode{Address: t.Address}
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
			saltJobID := "chkjob-" + uid()[:16]
			saltWork := agentproto.OperationWork{
				Timeout:      timeout,
				User:         spec.ScriptUser,
				ScriptType:   spec.ScriptType,
				ScriptDigest: spec.ScriptDigest,
				Parameters:   spec.ScriptArgs,
			}
			return s.opsService().QueueSaltServiceCheckScriptTx(ctx, tx, project, app, actor, saltJobID, "服务检查:"+def.Name, baseFP+"-salt", saltWork, tgts)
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
 FROM `+store.LegacyTablePrefix+`basic_targets t JOIN `+store.LegacyTablePrefix+`basic_jobs j ON j.job=t.job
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
func (s *Service) runNodeServiceCheck(ctx context.Context, project, actor string, def observe.CheckDefinition, targetHosts []string, triggerType, triggerRef string) (observe.CheckRun, error) {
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
		return s.observeService().RecordCheckRun(ctx, observe.CheckRun{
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
	targets, err := s.resolveNodeCheckTargets(ctx, tx, project, hosts, nil)
	if err != nil {
		return observe.CheckRun{}, &observe.CheckValidationError{Message: err.Error()}
	}
	spec, scriptContent, err := s.buildServiceCheckWork(ctx, tx, s.legacyAppID(), def)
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
		dispatchedJobs, immediateResults, qErr := s.dispatchNodeServiceCheckTx(ctx, qTx, project, s.legacyAppID(), actor, run.ID, def, spec, scriptContent, targets, attempt)
		if qErr != nil {
			qTx.Rollback()
			return observe.CheckRun{}, qErr
		}
		if err = qTx.Commit(); err != nil {
			return observe.CheckRun{}, err
		}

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

func (s *Service) advanceEngineeringCheck(ctx context.Context, tx *sql.Tx, i engineeringItem, state, message string) error {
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

func (s *Service) runEngineeringScriptCheck(ctx context.Context, tx *sql.Tx, i engineeringItem, receipt portalInput) error {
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
