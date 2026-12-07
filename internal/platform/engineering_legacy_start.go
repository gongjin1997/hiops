package platform

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"time"

	"liveops/internal/gaiaprovider"
)

func oldEngineeringStart(raw string) portalInput {
	var document portalInput
	if json.Unmarshal([]byte(raw), &document) != nil || engineeringInt(mapField(document, "call")["beginTime"]) <= 0 {
		return nil
	}
	return document
}

func (s *Server) engineeringHistoricalStart(ctx context.Context, document portalInput, report string, importedReport bool) (legacyEngineeringStatus, error) {
	if !s.options.Dialing.DetailAvailable() {
		return legacyEngineeringStatus{state: "run", message: "当前环境未配置拨测回执提供方"}, nil
	}
	call, config := mapField(document, "call"), mapField(document, "config")
	result, summary := mapField(document, "result"), mapField(document, "startSummary")
	var data portalInput
	var err error
	if importedReport {
		previous := mapField(result, "response")
		data, err = s.options.Dialing.BoundDetail(ctx, gaiaprovider.ReportBinding{
			ReportID: report, AppID: portalText(config, "appId"),
			AccountID: historicalReportOwner(config, previous, "accountId"),
			TenantID:  historicalReportOwner(config, previous, "tenantId"),
		})
	} else {
		data, err = s.options.Dialing.Detail(ctx, report)
	}
	if err != nil {
		if importedReport && ctx.Err() == nil && gaiaprovider.HistoricalObservationFailed(err) {
			return interruptedHistoricalStartup(document, report, err.Error()), nil
		}
		return legacyEngineeringStatus{}, err
	}
	if actual := historicalText(data, "id", "reportId"); actual != "" && actual != report {
		return legacyEngineeringStatus{}, errors.New("启动拨测回执与登记报告不一致")
	}
	state := portalText(data, "state")
	total, totalErr := strconv.ParseInt(portalText(data, "totalNum"), 10, 32)
	success, successErr := strconv.ParseInt(portalText(data, "totalSuccessNum"), 10, 32)
	if importedReport && ctx.Err() == nil {
		var invalid string
		switch {
		case totalErr != nil:
			invalid = "totalNum"
		case successErr != nil:
			invalid = "totalSuccessNum"
		case data["state"] == nil:
			invalid = "state"
		}
		if invalid != "" {
			return interruptedHistoricalStartup(document, report, "拨测报告解析失败："+invalid), nil
		}
	}
	if state == "" || totalErr != nil || successErr != nil || total < 0 || success < 0 || success > total {
		return legacyEngineeringStatus{}, errors.New("启动拨测回执缺少有效计数")
	}
	if result == nil {
		result = portalInput{}
		document["result"] = result
	}
	if summary == nil {
		summary = portalInput{}
		document["startSummary"] = summary
	}
	now := time.Now().UnixMilli()
	age := max(int64(0), (now-engineeringInt(call["beginTime"]))/1000)
	delay, interval, timeout := engineeringInt(config["delay"]), engineeringInt(config["interval"]), engineeringInt(config["timeout"])
	if timeout <= 0 || timeout > 604800 {
		timeout = 3600
	}
	if delay < 0 || delay > 604800 {
		delay = 0
	}
	if interval < 1 || interval > 604800 {
		interval = 2
	}
	result["jobId"], result["totalCount"], result["successCount"] = report, total, success
	result["response"] = portalInput{"state": state, "totalNum": total, "totalSuccessNum": success}
	summary["timeoutUse"] = age
	summary["status"] = "启动检测中"
	best := engineeringInt(call["accrueSuccessPercentage"])
	percentage := int64(0)
	if total > 0 {
		percentage = success * 100 / total
	}
	call["accrueSuccessPercentage"] = max(best, percentage)
	status := legacyEngineeringStatus{state: "run", message: "启动阶段拨测中", startup: document}
	switch {
	case total == 0:
		status.state, status.message, status.continueNext = "fail", "启动阶段没有配置拨测任务", true
		summary["status"] = "执行失败"
	case state != "0" && success == total:
		status.state, status.message, status.continueNext = "success", "启动阶段执行成功", true
		summary["status"] = "执行成功"
	case age > delay+timeout && percentage <= best:
		status.state, status.message, status.continueNext = "fail", "启动超时跳过", true
		summary["status"] = "执行超时"
	case state != "0":
		status.state, status.message, status.retryAfter = "create", "启动阶段等待再次拨测", interval
		call["loopBeginTime"] = now
		summary["status"] = "间隔等待中"
	}
	if state != "0" && total > 0 {
		count := engineeringInt(call["callTime"])
		if count >= 0 && count < math.MaxInt32 {
			call["callTime"] = count + 1
		}
	}
	document["status"], document["message"] = status.state, status.message
	result["status"], result["message"] = status.state, status.message
	return status, nil
}

func historicalReportOwner(config, previous portalInput, field string) string {
	if value := portalText(config, field); value != "" {
		return value
	}
	return portalText(previous, field)
}

func interruptedHistoricalStartup(document portalInput, report, reason string) legacyEngineeringStatus {
	const message = "启动观测异常，跳过启动观测"
	document["status"], document["message"] = "fail", message
	document["observation"] = portalInput{"state": "skipped", "reportId": report, "reason": reason, "at": time.Now().UTC().Format(time.RFC3339)}
	result := mapField(document, "result")
	result["status"], result["message"] = "fail", message
	summary := mapField(document, "startSummary")
	if summary == nil {
		summary = portalInput{}
		document["startSummary"] = summary
	}
	summary["status"] = "观测异常"
	return legacyEngineeringStatus{state: "fail", message: message, continueNext: true, observationSkipped: true, startup: document}
}

func writeHistoricalStartDocument(ctx context.Context, tx *sql.Tx, id string, status legacyEngineeringStatus) error {
	if status.startup == nil {
		return nil
	}
	_, err := tx.ExecContext(ctx, "UPDATE legacy_deploy_service_log SET start_result=$2 WHERE id=$1", id, marshalEngineering(status.startup))
	return err
}

func (s *Server) continueImportedStartup(ctx context.Context, tx *sql.Tx, h engineeringHistory, id, actor string, status legacyEngineeringStatus) (string, error) {
	var level string
	if err := tx.QueryRowContext(ctx, "SELECT coalesce(deploy_level,'') FROM legacy_deploy_service_log WHERE id=$1", id).Scan(&level); err != nil {
		return "", err
	}
	receipt := portalInput{"oldStartup": status.startup}
	_, err := s.queueEngineeringTx(ctx, tx, engineeringRunInput{
		project: h.project, stage: "start", level: level, kind: "single", services: []string{id}, imported: &h, receipt: receipt, retryAfter: status.retryAfter,
	}, actor)
	if err != nil {
		return "", err
	}
	return readEngineeringServiceStage(ctx, tx, id, h.stage)
}

func (s *Server) queuedHistoricalStart(ctx context.Context, tx *sql.Tx, item engineeringItem, status legacyEngineeringStatus) error {
	var err error
	if status.startup == nil {
		return nil
	}
	item.receipt["oldStartup"] = status.startup
	switch status.state {
	case "create":
		delete(item.receipt, "checks")
		_, err = tx.ExecContext(ctx, `UPDATE liveops_engineering_items
 SET state='waiting',deadline=NULL,due=clock_timestamp()+make_interval(secs=>$4::double precision),receipt=$3,detail=$5
 WHERE run_id=$1 AND service=$2`, item.run, item.service, marshalEngineering(item.receipt), status.retryAfter, status.message)
		if err == nil {
			err = writeEngineeringLog(ctx, tx, item.service, "start", "create", status.message, item.actor, nil)
		}
	case "run":
		_, err = tx.ExecContext(ctx, `UPDATE liveops_engineering_items SET receipt=$3,
 due=clock_timestamp()+make_interval(secs=>$4::double precision) WHERE run_id=$1 AND service=$2`,
			item.run, item.service, marshalEngineering(item.receipt), engineeringPollSeconds(item))
	default:
		state := status.state
		if status.continueNext {
			// Timeout and no-task are reported as failures in the original
			// startup document, even when the scheduler may continue.
			state = "success"
		}
		err = s.completeEngineering(ctx, tx, item, state, status.message, item.receipt)
		if err == nil {
			err = writeHistoricalStartDocument(ctx, tx, item.service, status)
		}
		if err == nil && status.continueNext && item.runState != "cancelling" {
			history := engineeringHistory{stage: "start", project: item.project, app: portalText(item.config, "app")}
			err = s.planHistoricalEngineeringNext(ctx, tx, history, item.service, item.actor, false, item.run)
		}
		return err
	}
	if err != nil {
		return err
	}
	return writeHistoricalStartDocument(ctx, tx, item.service, status)
}

func (s *Server) readQueuedHistoricalStart(ctx context.Context, item engineeringItem) (legacyEngineeringStatus, error) {
	document := mapField(item.receipt, "oldStartup")
	results, _ := item.receipt["checks"].([]any)
	if len(results) != 1 {
		return legacyEngineeringStatus{}, errors.New("历史启动拨测缺少本次回执")
	}
	check, _ := results[0].(map[string]any)
	id := portalText(check, "reportId")
	if !validReleaseText(id, 256) {
		return legacyEngineeringStatus{}, errors.New("历史启动拨测回执无效")
	}
	return s.engineeringHistoricalStart(ctx, document, id, false)
}

func armHistoricalStartDocument(document portalInput, report string) {
	call := mapField(document, "call")
	call["loopBeginTime"] = time.Now().UnixMilli()
	document["status"], document["message"] = "run", "启动阶段执行检测中"
	document["result"] = portalInput{"jobId": report, "status": "run", "message": "启动阶段执行检测中"}
}
