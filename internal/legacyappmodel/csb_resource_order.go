package legacyappmodel

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"time"
)

const (
	csbResourceExecutor = "csb-v1"
	csbPollPhase        = "csb-poll"
	csbDonePhase        = "csb-awaiting-node-handoff"
	esImportCSBApproved = "csb-review-approved"
)

func csbReceiptClaimed(ctx context.Context, tx *sql.Tx, app, sourceApp, task, receipt string) (bool, error) {
	var claimed bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM liveops_deployment_doc
WHERE family=$1 AND id<>$2 AND payload->>'appId'=$3 AND payload->>'esImportSourceApp'=$4
 AND payload->>'taskType'='createEC2' AND payload->>'csbOrderReceipt'=$5)`,
		resourceTaskFamily, task, app, sourceApp, receipt).Scan(&claimed)
	return claimed, err
}

func csbStep(ctx context.Context, tx *sql.Tx, app, order string) (document, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id,payload FROM liveops_deployment_doc
WHERE family=$1 AND payload->>'appId'=$2 AND payload->>'opsId'=$3 AND payload->>'taskType'='createEC2' LIMIT 2`, resourceTaskFamily, app, order)
	if err != nil {
		return nil, err
	}
	tasks, err := readDocuments(rows, "taskId")
	if err != nil {
		return nil, err
	}
	if len(tasks) != 1 {
		return nil, nil
	}
	return tasks[0], nil
}

func csbBindingMatches(reader *CSBOrderReader, order document) bool {
	return reader != nil && order.string("esImportSourceApp") == reader.connection.SourceApp &&
		(order.string("executor") == "" || order.string("csbScope") == reader.scope)
}

func csbOrderStepMatches(order, task document, receipt string) bool {
	return validHistoricalEC2ID(receipt) && validHistoricalEC2ID(task.string("taskId")) &&
		task.string("esImportSourceApp") == order.string("esImportSourceApp") && task.string("esImportState") == esImportPending
}

func (s service) modifyCSBResourceOrder(r *http.Request, tx *sql.Tx, app, next string, order document) (bool, reply, error) {
	if isNativeCSB(order.string("executor")) {
		out, err := s.modifyNativeCSB(r, tx, next, order)
		return true, out, err
	}
	attached := order.string("executor") == csbResourceExecutor
	if !attached && (next != "running" || order.string("esImportState") != esImportPending || order.string("executor") != "") {
		return false, reply{}, nil
	}
	ctx, id, actor := r.Context(), order.string("id"), r.Header.Get("userid")
	status, phase := order.string("status"), order.string("providerPhase")
	if attached && next == "stop" {
		if status == "stop" {
			return true, reply{Code: "200"}, nil
		}
		if status != "running" {
			return true, reply{}, modelError("资源栈任务已结束，无法停止")
		}
		order["status"], order["stopScope"], order["pausedPhase"] = "stop", "scheduler", phase
		order["lastUpdateBy"], order["lastUpdateTime"] = actor, time.Now().Format(timeFormat)
		return true, reply{Code: "200"}, saveDocument(ctx, tx, resourceOrderFamily, id, order)
	}
	task, err := csbStep(ctx, tx, app, id)
	if err != nil || !attached && task.string("csbOrderReceipt") == "" {
		return attached, reply{}, err
	}
	receipt := task.string("csbOrderReceipt")
	reader := s.provider.csbReader()
	switch {
	case r.Header.Get("LiveOps-Role") != "admin" || actor == "":
		return true, reply{}, modelError("仅环境管理员可以核对历史 CSB 订单")
	case !csbBindingMatches(reader, order):
		return true, reply{}, modelError("历史 CSB 订单没有匹配的本环境只读连接")
	case !validHistoricalEC2ID(id) || !csbOrderStepMatches(order, task, receipt):
		return true, reply{}, modelError("历史 CSB 订单缺少明确的原步骤回执")
	case attached && (task.string("taskId") != order.string("csbTaskId") || receipt != order.string("providerJobId")):
		return true, reply{}, modelError("历史 CSB 编号与已核对步骤冲突")
	}
	claimed, err := csbReceiptClaimed(ctx, tx, app, order.string("esImportSourceApp"), task.string("taskId"), receipt)
	if err != nil {
		return true, reply{}, err
	}
	if claimed {
		return true, reply{}, modelError("历史 CSB 编号归属冲突")
	}
	owned, err := claimCSBNumber(ctx, tx, reader, s.csbOwner(app, id, task.string("taskId")), receipt)
	if err != nil {
		return true, reply{}, err
	}
	if !owned {
		return true, reply{}, modelError("该云端订单编号已有其他作业核对")
	}
	if phase == csbDonePhase {
		if status != "stop" || order.string("stopScope") != "scheduler" || task.string("status") != "success" {
			return true, reply{}, modelError("CSB 已确认计算完成，正在等待已登记节点交接")
		}
		delete(order, "stopScope")
		delete(order, "pausedPhase")
		order["status"], order["lastUpdateBy"], order["lastUpdateTime"] = "running", actor, time.Now().Format(timeFormat)
		return true, reply{Code: "200"}, saveDocument(ctx, tx, resourceOrderFamily, id, order)
	}
	switch status {
	case "create", "pending", "running", "stop", "fail", "timeout":
	default:
		return true, reply{}, modelError("历史 CSB 订单当前状态不能核对")
	}
	if task.string("status") == "success" {
		return true, reply{}, modelError("历史 CSB 计算步骤已结束，需另外核对后续阶段")
	}
	if attached && phase == csbPollPhase && order.string("csbActor") == actor {
		// Repeated resume preserves the same deadline. A paused, in-flight
		// detail read may finish after resuming this same order.
		if status == "running" {
			return true, reply{Code: "200"}, nil
		}
		delete(order, "stopScope")
		delete(order, "pausedPhase")
		order["status"], order["lastUpdateBy"], order["lastUpdateTime"] = "running", actor, time.Now().Format(timeFormat)
		return true, reply{Code: "200"}, saveDocument(ctx, tx, resourceOrderFamily, id, order)
	}
	now := time.Now()
	delete(order, "workerCheckedAt")
	delete(order, "stopScope")
	delete(order, "pausedPhase")
	delete(order, "endTime")
	delete(order, "endDate")
	delete(task, "endDate")
	order["executor"], order["esImportState"], order["status"] = csbResourceExecutor, esImportCSBApproved, "running"
	order["providerPhase"], order["providerStatus"], order["providerJobId"] = csbPollPhase, "accepted", receipt
	order["csbScope"], order["csbTaskId"], order["csbActor"] = reader.scope, task.string("taskId"), actor
	order["csbReviewStartedAt"] = workerTimestamp(now)
	order["lastUpdateBy"], order["lastUpdateTime"] = actor, now.Format(timeFormat)
	task["status"], task["providerStatus"] = "running", "accepted"
	if err := saveDocument(ctx, tx, resourceTaskFamily, task.string("taskId"), task); err != nil {
		return true, reply{}, err
	}
	return true, reply{Code: "200"}, saveDocument(ctx, tx, resourceOrderFamily, id, order)
}

func matchingCSBClaim(reader *CSBOrderReader, order, step document, item environmentWork) bool {
	receipt := order.string("providerJobId")
	return csbBindingMatches(reader, order) && order.string("esImportState") == esImportCSBApproved &&
		order.string("executor") == csbResourceExecutor && order.string("providerPhase") == csbPollPhase &&
		order.string("csbActor") == item.actor && order.string("workerCheckedAt") == item.claimAt &&
		order.string("csbTaskId") == step.string("taskId") && csbOrderStepMatches(order, step, receipt) &&
		step.string("csbOrderReceipt") == receipt && step.string("status") == "running" &&
		(order.string("status") == "running" || order.string("status") == "stop" && order.string("stopScope") == "scheduler")
}

func loadCSBClaim(ctx context.Context, tx *sql.Tx, reader *CSBOrderReader, app string, item environmentWork) (document, document, error) {
	order, err := findDocument(ctx, tx, resourceOrderFamily, item.id, "id", app, false)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	step, err := csbStep(ctx, tx, app, item.id)
	if err != nil || !matchingCSBClaim(reader, order, step, item) {
		return nil, nil, err
	}
	other, err := csbReceiptClaimed(ctx, tx, app, order.string("esImportSourceApp"), step.string("taskId"), step.string("csbOrderReceipt"))
	if err != nil || other {
		return nil, nil, err
	}
	return order, step, nil
}

func csbReviewExpired(order, step document, now time.Time) bool {
	start, err := time.Parse(time.RFC3339Nano, order.string("csbReviewStartedAt"))
	budget, numErr := strconv.ParseUint(step.string("timeOut"), 10, 32)
	return err == nil && numErr == nil && budget > 0 && budget <= 214748364 &&
		now.Sub(start) > time.Duration(budget*10)*time.Second
}

func (s service) reconcileCSBResourceOrder(ctx context.Context, app string, item environmentWork) error {
	reader := s.provider.csbReader()
	if reader == nil {
		return nil
	}
	// Existing read-only orders can predate installation-wide CSB number
	// ownership. Claim the original receipt before their first new detail read.
	read, err := s.lockWrites(ctx)
	if err != nil {
		return err
	}
	defer read.Rollback()
	order, step, err := loadCSBClaim(ctx, read, reader, app, item)
	if err != nil || order == nil {
		return err
	}
	owned, err := claimCSBNumber(ctx, read, reader, s.csbOwner(app, item.id, step.string("taskId")), order.string("providerJobId"))
	if err != nil || !owned {
		return err
	}
	if err := read.Commit(); err != nil {
		return err
	}
	result := csbOrderResult{status: "timeout"}
	if !csbReviewExpired(order, step, time.Now()) {
		result = reader.detail(ctx, order.string("providerJobId"))
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	allowed, err := s.authorizeWork(ctx, item.actor)
	if err != nil || !allowed {
		return err
	}
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	order, step, err = loadCSBClaim(ctx, tx, reader, app, item)
	if err != nil || order == nil {
		return err
	}
	stamp := time.Now().Format(timeFormat)
	actual, phase := "", csbPollPhase
	switch result.status {
	case "complete":
		actual, phase = "success", csbDonePhase
		step["csbOutputCount"] = result.outputs
	case "rejected":
		actual, phase = "fail", "csb-rejected"
	case "timeout":
		actual, phase = "timeout", "csb-timeout"
	}
	order["providerPhase"], order["providerStatus"], order["lastUpdateTime"] = phase, result.status, stamp
	step["providerStatus"], step["lastUpdateTime"] = result.status, stamp
	if order.string("status") == "stop" {
		order["pausedPhase"] = phase
	} else if actual == "fail" || actual == "timeout" {
		order["status"], order["endTime"] = actual, stamp
	}
	if actual != "" {
		step["status"], step["endDate"] = actual, stamp
	}
	if err := saveDocument(ctx, tx, resourceTaskFamily, step.string("taskId"), step); err != nil {
		return err
	}
	if err := saveDocument(ctx, tx, resourceOrderFamily, item.id, order); err != nil {
		return err
	}
	return tx.Commit()
}
