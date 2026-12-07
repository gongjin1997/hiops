package platform

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
)

type engineeringHistory struct {
	project, app, kind, stage, state string
	callback, result                 string
	recentDeployment                 bool
	startObservationSkipped          bool
}

func checkHistoricalEngineering(ctx context.Context, tx *sql.Tx, h engineeringHistory, id, actor string, s *Server, manual bool) (string, error) {
	if h.stage != "deploy" && h.stage != "start" && h.stage != "test" {
		return marshalEngineering(portalInput{"status": "fail", "message": "服务部署执行阶段不对"}), nil
	}
	if h.state != "run" && h.state != "running" {
		return h.result, nil
	}
	if h.stage == "deploy" && h.recentDeployment {
		return marshalEngineering(portalInput{"status": "run", "message": "服务发起时间太近，需要等待一段时间后才能刷新部署结果"}), nil
	}
	receipt, err := historicalEngineeringReceipt(h, s.legacyAppID())
	if err != nil {
		return "", err
	}
	if receipt == nil {
		return h.result, nil
	}
	var status legacyEngineeringStatus
	if startup := oldEngineeringStart(h.result); h.stage == "start" && portalText(receipt, "provider") == "gaia" && startup != nil {
		report := portalText(receipt, "reportId")
		bound := strings.EqualFold(portalText(mapField(startup, "config"), "testType"), "GAIA") &&
			portalText(mapField(startup, "result"), "jobId") == report
		status, err = s.engineeringHistoricalStart(ctx, startup, report, bound)
	} else {
		status, err = s.historicalEngineeringStatus(ctx, tx, receipt)
	}
	state, message := status.state, status.message
	if errors.Is(err, sql.ErrNoRows) {
		// The migration may not contain the associated execution report.
		// Absence cannot authorize re-dispatch or change the previous state.
		return h.result, nil
	}
	if err != nil {
		return "", err
	}
	if state == "run" && status.startup == nil && (h.stage != "deploy" || status.result == "") {
		return h.result, nil
	}
	shouldAdvance := (state == "success" || status.continueNext) && h.stage != "test"
	resumeTest := h.stage == "test" && state == "success" && receipt["awaitScript"] == true
	dialing := oldDialingAttempt(h, status, resumeTest)
	retryDialing := dialing != nil && state == "fail" && dialing.count < dialing.limit
	if h.stage == "start" {
		if err = authorizeChange(ctx, tx, s.legacyProject(), actor, "operator"); err != nil {
			return "", err
		}
		if err = allowDeploy(ctx, tx, s.legacyProject(), h.app, actor); err != nil {
			return "", err
		}
	}
	if manual && shouldAdvance || resumeTest || status.retryAfter > 0 || retryDialing {
		if err = lockEngineeringProject(ctx, tx, h.project); err != nil {
			return "", err
		}
	}
	// Recheck the imported attempt after provider I/O in case an operator
	// cancelled or retried while its old receipt was being fetched.
	var currentStage, currentStatus, currentCallback, currentApp string
	err = tx.QueryRowContext(ctx, `SELECT coalesce(stage,'deploy'),coalesce(status,''),coalesce(callback_parameter,''),app_id
 FROM legacy_deploy_service_log WHERE id=$1 AND project_id=$2 FOR UPDATE`, id, h.project).
		Scan(&currentStage, &currentStatus, &currentCallback, &currentApp)
	if err != nil {
		return "", err
	}
	currentResult, err := readEngineeringServiceStage(ctx, tx, id, currentStage)
	if err != nil {
		return "", err
	}
	if currentStage != h.stage || currentStatus != h.state || currentCallback != h.callback || currentApp != h.app || currentResult != h.result {
		return currentResult, nil
	}
	if status.observationSkipped {
		var blocked bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM legacy_deploy_schedule WHERE project_id=$1 AND run_type LIKE 'paused/%')
 OR EXISTS(SELECT 1 FROM liveops_engineering_runs r JOIN liveops_engineering_items i ON i.run_id=r.id
 WHERE r.project=$1 AND i.service=$2 AND r.ended IS NULL)`, h.project, id).Scan(&blocked)
		if err != nil {
			return "", err
		}
		if blocked {
			return currentResult, nil
		}
		h.startObservationSkipped = true
	}
	if resumeTest {
		return s.resumeImportedEngineeringScript(ctx, tx, h, id, actor, receipt)
	}
	if retryDialing {
		return s.retryImportedDialing(ctx, tx, h, id, actor, dialing)
	}
	if dialing != nil {
		if _, err = tx.ExecContext(ctx, `UPDATE legacy_deploy_service_log SET dialing_test=
 (dialing_test::jsonb || jsonb_build_object('retryTime',$2::int))::text WHERE id=$1`, id, dialing.count); err != nil {
			return "", err
		}
	}
	if err = writeEngineeringLog(ctx, tx, id, h.stage, state, message, actor, nil); err != nil {
		return "", err
	}
	if err = writeHistoricalStartDocument(ctx, tx, id, status); err != nil {
		return "", err
	}
	if status.retryAfter > 0 {
		return s.continueImportedStartup(ctx, tx, h, id, actor, status)
	}
	if h.stage == "deploy" && status.result != "" {
		if _, err = tx.ExecContext(ctx, `UPDATE legacy_deploy_service_log SET deploy_result=
 (deploy_result::jsonb || jsonb_build_object('result',$2::jsonb) ||
 CASE WHEN $2::jsonb ? 'successPercentage' THEN jsonb_build_object('successPercentage',$2::jsonb->'successPercentage') ELSE '{}'::jsonb END)::text WHERE id=$1`, id, status.result); err != nil {
			return "", err
		}
	}
	if shouldAdvance {
		if err = s.planHistoricalEngineeringNext(ctx, tx, h, id, actor, manual, ""); err != nil {
			return "", err
		}
	}
	return readEngineeringServiceStage(ctx, tx, id, h.stage)
}

func (s *Server) planHistoricalEngineeringNext(ctx context.Context, tx *sql.Tx, h engineeringHistory, id, actor string, manual bool, predecessor string) error {
	next := "test"
	if h.stage == "deploy" {
		next = "start"
	}
	var projectType, level, nextResult string
	var scheduled bool
	err := tx.QueryRowContext(ctx, `SELECT coalesce(p.type,''),coalesce(l.deploy_level,''),
 coalesce(nullif(CASE $3 WHEN 'start' THEN l.start_result ELSE l.dialing_test END,''),'{}'),
 EXISTS(SELECT 1 FROM liveops_engineering_schedules q JOIN legacy_deploy_schedule e ON e.project_id=q.project
 WHERE q.project=l.project_id AND e.run_type='runBatch')
 FROM legacy_deploy_service_log l JOIN legacy_deploy_project p ON p.id=l.project_id WHERE l.id=$1 AND p.id=$2`,
		id, h.project, next).Scan(&projectType, &level, &nextResult, &scheduled)
	if err != nil {
		return err
	}
	if !scheduled && !manual && predecessor == "" || (projectType != "deploy" && projectType != "upgrade" && projectType != "scaleOut") ||
		(level != "M1" && level != "M2" && level != "M3") || (h.stage == "deploy" && projectType == "deploy" && level == "M1") {
		return nil
	}
	var document portalInput
	if err = json.Unmarshal([]byte(nextResult), &document); err != nil {
		return err
	}
	config := mapField(document, "config")
	if (len(config) == 0 && !h.startObservationSkipped) || historicalNextHasResult(document, next) {
		return nil
	}
	if next == "start" && (!strings.EqualFold(portalText(config, "testType"), "GAIA") ||
		portalText(config, "appId") == "" || portalText(config, "reportName") == "") {
		return nil
	}
	if next == "test" && !h.startObservationSkipped && portalText(config, "gaiaTestConfig") != "require" && portalText(config, "scriptTestConfig") != "require" {
		return nil
	}
	if scheduled {
		return writeEngineeringLog(ctx, tx, id, next, "inplan", "等待本工程调度", actor, nil)
	}
	if err = writeEngineeringLog(ctx, tx, id, next, "create", "待执行", actor, nil); err != nil {
		return err
	}
	if predecessor != "" {
		_, err = tx.ExecContext(ctx, `UPDATE liveops_engineering_items i SET receipt=i.receipt || jsonb_build_object(
 CASE $3 WHEN 'start' THEN 'pendingStartFromDeploy' ELSE 'pendingTestFromStartup' END,
 md5(CASE $3 WHEN 'start' THEN l.deploy_result ELSE l.start_result END))
 FROM legacy_deploy_service_log l WHERE i.run_id=$2 AND i.service=$1 AND l.id=i.service`, id, predecessor, next)
		return err
	}
	_, err = s.queueEngineeringTx(ctx, tx, engineeringRunInput{
		project: h.project, stage: next, level: level, kind: "single", services: []string{id}, imported: &h,
	}, actor)
	return err
}

func historicalNextHasResult(document portalInput, stage string) bool {
	result := mapField(document, "result")
	if stage != "test" {
		return len(result) != 0
	}
	// TestResultBean.reset() serializes empty response objects for both
	// checks. They do not represent started attempts.
	for key, value := range result {
		if value == nil {
			continue
		}
		if check, ok := value.(map[string]any); (key == "gaiaTest" || key == "scriptTest") && ok && len(check) == 0 {
			continue
		}
		return true
	}
	call := mapField(document, "call")
	return portalText(call, "gaiaTestCall") != "" || portalText(call, "scriptTestCall") != ""
}

func readEngineeringServiceStage(ctx context.Context, tx *sql.Tx, id, stage string) (string, error) {
	var raw string
	err := tx.QueryRowContext(ctx, `SELECT coalesce(nullif(CASE $2 WHEN 'test' THEN dialing_test
 WHEN 'start' THEN start_result ELSE deploy_result END,''),'{}')
 FROM legacy_deploy_service_log WHERE id=$1`, id, stage).Scan(&raw)
	return raw, err
}

func historicalEngineeringReceipt(h engineeringHistory, runtimeApp string) (portalInput, error) {
	var callback portalInput
	raw := h.callback
	if h.stage != "deploy" {
		raw = h.result
	}
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	if err := json.Unmarshal([]byte(raw), &callback); err != nil {
		return nil, policyError("旧服务回调格式无效")
	}
	if len(callback) == 0 {
		return nil, nil
	}
	if h.stage == "deploy" {
		app := historicalText(callback, "appid", "appId", "app")
		if app != "" && app != h.app && app != runtimeApp {
			return nil, policyError("旧回调不属于当前服务应用")
		}
		provider := portalText(callback, "provider")
		if strings.EqualFold(h.kind, "iac") || provider == "iac" {
			stack := historicalText(callback, "stackId", "id")
			if !validReleaseText(stack, 256) {
				return nil, nil
			}
			return portalInput{"provider": "iac", "stackId": stack, "previousUpdate": historicalPreviousUpdate(callback)}, nil
		}
		if provider == "liveops" {
			id := portalText(callback, "releaseId")
			if !validReleaseText(id, 256) {
				return nil, nil
			}
			return portalInput{"provider": "liveops", "releaseId": id}, nil
		}
		job := portalText(callback, "jobId")
		group := strings.EqualFold(portalText(callback, "templateType"), "groupModel")
		if group {
			job = historicalText(callback, "id", "jobId")
		}
		if !validReleaseText(job, 256) {
			return nil, nil
		}
		receipt := portalInput{"provider": "appDeploy", "jobId": job}
		if group {
			receipt["provider"] = "appDeployGroup"
		}
		if app != "" {
			receipt["appId"] = app
		}
		return receipt, nil
	}
	if receipt := mapField(callback, "result"); historicalIsCheck(receipt) {
		return normalizedHistoricalCheck(receipt, h.app, runtimeApp)
	}
	if historicalIsCheck(callback) {
		return normalizedHistoricalCheck(callback, h.app, runtimeApp)
	}
	cfg, result := mapField(callback, "config"), mapField(callback, "result")
	if h.stage == "start" {
		id := historicalText(result, "jobId", "reportId")
		if strings.EqualFold(portalText(cfg, "testType"), "GAIA") && validReleaseText(id, 256) {
			return portalInput{"provider": "gaia", "reportId": id}, nil
		}
		return nil, nil
	}
	checks := []any{}
	call := mapField(callback, "call")
	runScript := portalText(call, "scriptTestCall") == "run"
	if portalText(cfg, "gaiaTestConfig") == "require" && !runScript {
		id := historicalText(mapField(result, "gaiaTest"), "jobId", "reportId")
		if !validReleaseText(id, 256) {
			return nil, nil
		}
		checks = append(checks, portalInput{"provider": "gaia", "reportId": id})
	}
	awaitScript := false
	if portalText(cfg, "scriptTestConfig") == "require" {
		id := portalText(mapField(result, "scriptTest"), "jobId")
		script := mapField(cfg, "scriptTest")
		if validReleaseText(id, 256) {
			app := portalText(script, "appId")
			check, err := normalizedHistoricalCheck(portalInput{"provider": "appDeploy", "jobId": id, "appId": app}, h.app, runtimeApp)
			if err != nil {
				return nil, err
			}
			checks = append(checks, check)
		} else if !runScript && len(checks) > 0 && validReleaseText(portalText(script, "testScriptId"), 256) {
			awaitScript = true
		} else {
			return nil, nil
		}
	}
	if len(checks) == 0 {
		return nil, nil
	}
	return portalInput{"provider": "checks", "checks": checks, "awaitScript": awaitScript}, nil
}

func historicalPreviousUpdate(callback portalInput) int64 {
	if value := engineeringInt(callback["stackPrevUpdateTime"]); value > 0 {
		return value
	}
	return engineeringInt(callback["previousUpdate"])
}

func historicalIsCheck(receipt portalInput) bool {
	switch portalText(receipt, "provider") {
	case "gaia":
		return validReleaseText(portalText(receipt, "reportId"), 256)
	case "appDeploy":
		return validReleaseText(portalText(receipt, "jobId"), 256)
	case "checks":
		items, ok := receipt["checks"].([]any)
		return ok && len(items) > 0 && len(items) <= 8
	}
	return false
}

func historicalText(row portalInput, keys ...string) string {
	for _, key := range keys {
		if value := portalText(row, key); value != "" {
			return value
		}
	}
	return ""
}

func normalizedHistoricalCheck(receipt portalInput, application, runtimeApp string) (portalInput, error) {
	provider := portalText(receipt, "provider")
	switch provider {
	case "gaia":
		return portalInput{"provider": "gaia", "reportId": portalText(receipt, "reportId")}, nil
	case "appDeploy":
		app := portalText(receipt, "appId")
		if app == "" {
			app = runtimeApp
		}
		if app != runtimeApp && app != application {
			return nil, policyError("旧拨测回执不属于当前服务应用")
		}
		return portalInput{"provider": "appDeploy", "jobId": portalText(receipt, "jobId"), "appId": app}, nil
	case "checks":
		values, _ := receipt["checks"].([]any)
		clean := []any{}
		for _, raw := range values {
			entry, _ := raw.(map[string]any)
			if portalText(entry, "provider") == "checks" || !historicalIsCheck(entry) {
				return nil, nil
			}
			item, err := normalizedHistoricalCheck(entry, application, runtimeApp)
			if err != nil {
				return nil, err
			}
			if item == nil {
				return nil, nil
			}
			clean = append(clean, item)
		}
		if len(clean) != 0 {
			return portalInput{"provider": "checks", "checks": clean}, nil
		}
	}
	return nil, nil
}

func (s *Server) resumeImportedEngineeringStage(ctx context.Context, tx *sql.Tx, h engineeringHistory, id, actor string) (string, error) {
	if h.stage != "deploy" && h.stage != "start" && h.stage != "test" {
		return "", policyError("旧服务的执行阶段无效")
	}
	if err := lockEngineeringProject(ctx, tx, h.project); err != nil {
		return "", err
	}
	var currentStage, status, callback, level, app string
	var active bool
	err := tx.QueryRowContext(ctx, `SELECT coalesce(stage,'deploy'),coalesce(status,''),coalesce(callback_parameter,''),coalesce(deploy_level,''),app_id,
 EXISTS(SELECT 1 FROM liveops_engineering_items i JOIN liveops_engineering_runs r ON r.id=i.run_id
 WHERE i.service=l.id AND r.ended IS NULL AND i.state IN ('waiting','dispatch','watch','held'))
 FROM legacy_deploy_service_log l WHERE id=$1 AND project_id=$2`, id, h.project).
		Scan(&currentStage, &status, &callback, &level, &app, &active)
	if err != nil {
		return "", err
	}
	document, err := readEngineeringServiceStage(ctx, tx, id, currentStage)
	if err != nil {
		return "", err
	}
	if active || currentStage != h.stage || status != h.state || callback != h.callback || app != h.app || document != h.result {
		return document, nil
	}
	receipt, err := historicalEngineeringReceipt(h, s.legacyAppID())
	if err != nil {
		return "", err
	}
	if receipt != nil {
		// A prior attempt may already have reached its provider. A create
		// row with a receipt cannot authorize a new dispatch by itself.
		return "", policyError("旧待执行服务已保存作业回执，需要核对既有作业")
	}
	_, err = s.queueEngineeringTx(ctx, tx, engineeringRunInput{
		project: h.project, stage: h.stage, level: level, kind: "single", services: []string{id}, imported: &h,
	}, actor)
	if err != nil {
		return "", err
	}
	if h.stage != "deploy" {
		if err = clearHistoricalFollowup(ctx, tx, id); err != nil {
			return "", err
		}
	}
	return readEngineeringServiceStage(ctx, tx, id, h.stage)
}

func lockEngineeringProject(ctx context.Context, tx *sql.Tx, project string) error {
	if _, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtext($1))", "legacy-delivery/service-project/"+project); err != nil {
		return err
	}
	return tx.QueryRowContext(ctx, "SELECT id FROM legacy_deploy_project WHERE id=$1 FOR UPDATE", project).Scan(&project)
}

func (s *Server) resumeImportedEngineeringScript(ctx context.Context, tx *sql.Tx, h engineeringHistory, id, actor string, previous portalInput) (string, error) {
	var level string
	if err := tx.QueryRowContext(ctx, "SELECT coalesce(deploy_level,'') FROM legacy_deploy_service_log WHERE id=$1", id).Scan(&level); err != nil {
		return "", err
	}
	receipt := portalInput{"provider": "checks", "checks": []any{}, "confirmedChecks": previous["checks"], "attempt": 1, "resumeScript": true}
	if err := writeEngineeringLog(ctx, tx, id, h.stage, "create", "感知检查已通过，等待脚本检查", actor, nil); err != nil {
		return "", err
	}
	_, err := s.queueEngineeringTx(ctx, tx, engineeringRunInput{
		project: h.project, stage: "test", level: level, kind: "single", services: []string{id}, imported: &h, receipt: receipt,
	}, actor)
	if err != nil {
		return "", err
	}
	return readEngineeringServiceStage(ctx, tx, id, h.stage)
}
