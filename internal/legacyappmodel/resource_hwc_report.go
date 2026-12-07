package legacyappmodel

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
)

const hwcReportLease = 45 * time.Second

type hwcResourceReport struct {
	app, order, task, attempt, key, subscription, account, actor string
	body                                                         document
}

func (s service) refreshHWCResourceReport(ctx context.Context, app, id string) error {
	if s.provider == nil || s.provider.cloudRuntime == nil || s.provider.cloudRuntime.catalog.HWCReportKey == "" {
		return nil
	}
	// Most queries do not concern an order at this stage. Take the write
	// lock only when this exact environment has an eligible order.
	var pending bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM liveops_deployment_doc
WHERE family=$1 AND id=$2 AND payload->>'appId'=$3 AND payload->>'executor'=$4
 AND payload->>'status'='running' AND payload->>'providerPhase'='requires-report')`,
		resourceOrderFamily, id, app, hwcResourceExecutor).Scan(&pending); err != nil || !pending {
		return err
	}
	job, err := s.claimHWCResourceReport(ctx, app, id)
	if err != nil || job == nil {
		return err
	}
	reportErr := s.sendHWCResourceReport(ctx, job)
	persist, cancel := context.WithTimeout(context.WithoutCancel(ctx), 4*time.Second)
	defer cancel()
	return s.finishHWCResourceReport(persist, job, reportErr)
}

func (s service) claimHWCResourceReport(ctx context.Context, app, id string) (*hwcResourceReport, error) {
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	order, err := findDocument(ctx, tx, resourceOrderFamily, id, "id", app, false)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if order.string("executor") != hwcResourceExecutor || order.string("status") != "running" || order.string("providerPhase") != "requires-report" {
		return nil, nil
	}
	taskID := resourceNetworkID(id, "reportSubResult")
	task, err := findDocument(ctx, tx, resourceTaskFamily, taskID, "taskId", app, false)
	if err != nil {
		return nil, err
	}
	if task.string("opsId") != id || task.string("taskType") != "reportSubResult" ||
		(task.string("status") != "create" && task.string("status") != "running") {
		return nil, modelError("资源订单的订购回传任务状态不一致")
	}
	now := time.Now().UTC()
	if until, err := time.Parse(time.RFC3339Nano, task.string("reportLeaseUntil")); err == nil && now.Before(until) {
		return nil, nil
	}
	accountID := s.provider.cloudRuntime.catalog.OrderAccountID
	if registered := order.string("cloudAccountId"); registered != "" && registered != accountID {
		return nil, modelError("开通服务的云操作账号设置已变化")
	}
	body := objectField(task, "execBody")
	if body == nil {
		body, err = buildHWCResourceReport(order, now)
		if err != nil {
			return nil, err
		}
	}
	items := body.objects("data")
	if len(items) != 1 {
		return nil, modelError("资源订购回传缺少结果")
	}
	attrs := objectField(items[0], "attributes")
	root, leaf, status := attrs.string("subscription_id"), attrs.string("sub_subscription_id"), attrs.string("status")
	if !validCloudComputeID(root) || !validCloudComputeID(leaf) || (status != "1" && status != "2") {
		return nil, modelError("资源订购回传缺少有效标识或结果")
	}
	key := "resource-result-" + resourceNetworkID(app, id, root, leaf, status)
	if prior := task.string("reportKey"); prior != "" && prior != key {
		return nil, modelError("资源订购回传的结果已变化")
	}
	attempt := uuid()
	task["status"], task["providerPhase"], task["execBody"] = "running", "report-dispatching", body
	task["reportKey"], task["reportAttempt"], task["reportLeaseUntil"] = key, attempt, now.Add(hwcReportLease).Format(time.RFC3339Nano)
	task["lastUpdateTime"] = now.Format(timeFormat)
	if err := saveDocument(ctx, tx, resourceTaskFamily, taskID, task); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &hwcResourceReport{app: app, order: id, task: taskID, attempt: attempt, key: key,
		subscription: root, account: accountID, actor: order.string("createBy"), body: body}, nil
}

func buildHWCResourceReport(order document, now time.Time) (document, error) {
	subscription := objectField(order, "subScription")
	attrs := objectField(subscription, "attributes")
	result := document{"subscription_id": attrs.string("subId"), "sub_subscription_id": attrs.string("childSubId"), "status": "1", "details": ""}
	if order.string("deploymentResult") != "success" && order.string("deploymentResult") != "" {
		result["status"], result["details"] = "2", "liveops deploy fail!"
	} else {
		resources, err := resourceSubscriptionHRNs(attrs["resourceHrns"])
		if err != nil {
			return nil, err
		}
		for _, value := range resources {
			if item, ok := value.(map[string]any); ok {
				item["time"], item["name"], item["resource_id"] = now.UnixMilli(), order["stackName"], order["id"]
			}
		}
		if len(resources) > 0 {
			result["resource_hrns"] = resources
		}
	}
	kind := subscription.string("type")
	if kind == "" {
		kind = "subscription"
	}
	return document{"data": []any{map[string]any{"type": kind, "attributes": map[string]any(result)}}}, nil
}

func resourceSubscriptionHRNs(raw any) ([]any, error) {
	if raw == nil {
		return nil, nil
	}
	resources, ok := raw.([]any)
	if !ok || len(resources) > 100 {
		return nil, modelError("资源订购标识列表无效")
	}
	items := make([]any, 0, len(resources))
	for _, value := range resources {
		switch item := value.(type) {
		case string:
			if item == "" || len(item) > 4096 {
				return nil, modelError("资源订购标识无效")
			}
			items = append(items, item)
		case map[string]any:
			raw, err := json.Marshal(item)
			if err != nil || len(raw) > 4096 {
				return nil, modelError("资源订购标识对象无效")
			}
			copy := make(map[string]any, len(item))
			for name, v := range item {
				copy[name] = v
			}
			items = append(items, copy)
		default:
			return nil, modelError("资源订购标识无效")
		}
	}
	return items, nil
}

func (s service) sendHWCResourceReport(ctx context.Context, job *hwcResourceReport) error {
	account, err := s.readOwnedCloudConnection(ctx, job.app, job.account)
	if err != nil {
		return err
	}
	token, err := s.cloudTokenForAccount(ctx, job.app, account)
	if err != nil {
		return err
	}
	cloud := s.provider.cloudRuntime
	raw, err := json.Marshal(job.body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cloud.endpoint, bytes.NewReader(raw))
	if err != nil || job.actor == "" || len(job.actor) > 255 || strings.ContainsAny(job.actor, "\r\n\x00") {
		return modelError("资源订购回传请求无效")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json;charset=utf-8;version=2")
	req.Header.Set("Authorization", token)
	req.Header.Set("appkey", cloud.catalog.HWCReportKey)
	req.Header.Set("appid", account.string("project"))
	req.Header.Set("userid", job.actor)
	req.Header.Set("subscriptionid", job.subscription)
	req.Header.Set("Idempotency-Key", job.key)
	res, err := cloud.client.Do(req)
	if err != nil {
		return modelError("资源订购回传没有收到提供方响应")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return modelError("资源订购回传被提供方拒绝")
	}
	raw, err = io.ReadAll(io.LimitReader(res.Body, (256<<10)+1))
	if err != nil || len(raw) > 256<<10 {
		return modelError("资源订购回传确认无效")
	}
	out, err := decodeDocument(raw)
	if err != nil || out == nil || out.string("success") == "false" || out["errors"] != nil ||
		(out.string("code") != "" && out.string("code") != "200") {
		return modelError("资源订购回传未获提供方确认")
	}
	switch result := out["data"].(type) {
	case []any:
		if len(result) > 0 {
			return nil
		}
	case map[string]any:
		if result := document(result); len(result) > 0 && result["errors"] == nil && result.string("success") != "false" &&
			(result.string("code") == "" || result.string("code") == "200") {
			return nil
		}
	}
	return modelError("资源订购回传未获有效结果")
}

func (s service) finishHWCResourceReport(ctx context.Context, job *hwcResourceReport, reportErr error) error {
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	order, err := findDocument(ctx, tx, resourceOrderFamily, job.order, "id", job.app, false)
	if err != nil {
		return err
	}
	task, err := findDocument(ctx, tx, resourceTaskFamily, job.task, "taskId", job.app, false)
	if err != nil {
		return err
	}
	paused := order.string("status") == "stop" && order.string("stopScope") == "scheduler" &&
		order.string("pausedPhase") == "requires-report"
	if order.string("providerPhase") != "requires-report" || (!paused && order.string("status") != "running") ||
		task.string("reportAttempt") != job.attempt || task.string("reportKey") != job.key {
		return nil
	}
	delete(task, "reportAttempt")
	delete(task, "reportLeaseUntil")
	if paused {
		delete(task, "stopScope")
		delete(task, "pausedStatus")
	}
	now := time.Now().Format(timeFormat)
	task["endTime"], order["endTime"] = now, now
	if reportErr != nil {
		task["status"], order["status"] = "fail", "fail"
		updateHWCComputeStage(order, task, "report-failed", "订购中心未确认开通结果，可从资源栈重试回传")
	} else {
		status, detail := "success", "1"
		if order.string("deploymentResult") != "success" && order.string("deploymentResult") != "" {
			status, detail = "fail", "2"
		}
		attrs := objectField(objectField(order, "subScription"), "attributes")
		attrs["status"] = detail
		task["status"], order["status"] = "success", status
		task["execResult"] = document{"code": "200", "acknowledged": true}
		updateHWCComputeStage(order, task, "finished", "订购中心已确认开通结果")
	}
	if paused {
		order["providerStatus"] = order["status"]
		order["status"] = "stop"
		if reportErr == nil {
			order["pausedPhase"] = "report-confirmed"
		} else {
			order["pausedPhase"] = "report-failed"
		}
	}
	if err := persistHWCResourceDeployment(ctx, tx, order, task); err != nil {
		return err
	}
	return tx.Commit()
}
