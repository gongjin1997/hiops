package legacyappmodel

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

type tenantCMDBWork struct {
	app, order, task, actor, attempt string
	body                             []document
}

func (s service) refreshTenantCMDBReport(ctx context.Context, app, id string) error {
	if s.provider == nil || s.provider.cloudRuntime == nil || s.provider.cloudRuntime.catalog.TenantCMDBReportKey == "" {
		return nil
	}
	var pending bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM liveops_deployment_doc
WHERE family=$1 AND id=$2 AND payload->>'appId'=$3 AND payload->>'status'='running' AND payload->>'executor'=$4
 AND payload->>'providerPhase'='requires-cmdb-report')`, resourceOrderFamily, id, app, tenantResourceExecutor).Scan(&pending); err != nil || !pending {
		return err
	}
	work, err := s.claimTenantCMDBReport(ctx, app, id)
	if err != nil || work == nil {
		return err
	}
	provider := s.provider.cloudRuntime
	response, err := provider.saltOperation(ctx, work.app, work.actor, provider.catalog.TenantCMDBReportKey, work.body, 8*time.Second)
	confirmed := err == nil && response.string("status") == "200"
	var rejected runtimeOperationRejected
	definitive := errors.As(err, &rejected) || err == nil && response.string("status") != ""
	persist, cancel := context.WithTimeout(context.WithoutCancel(ctx), 4*time.Second)
	defer cancel()
	return s.finishTenantCMDBReport(persist, work, confirmed, definitive)
}

func (s service) claimTenantCMDBReport(ctx context.Context, app, id string) (*tenantCMDBWork, error) {
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	order, err := findDocument(ctx, tx, resourceOrderFamily, id, "id", app, false)
	if err != nil {
		return nil, err
	}
	if order.string("status") != "running" || order.string("providerPhase") != "requires-cmdb-report" || order.string("executor") != tenantResourceExecutor {
		return nil, nil
	}
	actor := fieldAlias(order, "lastUpdateBy", "createBy")
	if actor == "" || len(actor) > 255 || strings.ContainsAny(actor, "\r\n\x00") {
		return nil, modelError("CMDB 上报缺少有效操作人")
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,payload FROM liveops_deployment_doc
WHERE family=$1 AND payload->>'appId'=$2 AND payload->>'opsId'=$3 AND payload->>'executor'=$4
 AND payload->>'taskType' IN ('intstall_initEnv','check_Master_Status','report_CMDB') ORDER BY seq LIMIT 4`, resourceTaskFamily, app, id, tenantResourceExecutor)
	if err != nil {
		return nil, err
	}
	tasks, err := readDocuments(rows, "taskId")
	if err != nil {
		return nil, err
	}
	var cmdb, master, init document
	for _, task := range tasks {
		switch task.string("taskType") {
		case "report_CMDB":
			cmdb = task
		case "check_Master_Status":
			master = task
		case "intstall_initEnv":
			init = task
		}
	}
	if len(tasks) != 3 || master.string("providerPhase") != "master-confirmed" || init.string("providerPhase") != "agent-confirmed" {
		return nil, modelError("CMDB 上报缺少所属 Agent 与 Master 回执")
	}
	if cmdb.string("status") != "create" || cmdb.string("cmdbAttempt") != "" {
		return nil, nil
	}
	masterIP := objectField(master, "execResult").string("masterIp")
	body, err := buildTenantCMDBBody(init, masterIP)
	if err != nil {
		return nil, err
	}
	attempt := uuid()
	cmdb["status"], cmdb["providerPhase"], cmdb["cmdbAttempt"], cmdb["execBody"] = "running", "cmdb-dispatching", attempt, body
	cmdb["lastUpdateTime"] = time.Now().Format(timeFormat)
	if err := saveDocument(ctx, tx, resourceTaskFamily, cmdb.string("taskId"), cmdb); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &tenantCMDBWork{app: app, order: id, task: cmdb.string("taskId"), actor: actor, attempt: attempt, body: body}, nil
}

func buildTenantCMDBBody(init document, masterIP string) ([]document, error) {
	var edge, master document
	for _, node := range init.objects("agentNodes") {
		host, address := node.string("hostName"), node.string("address")
		if node.string("phase") != "ready" || node.string("nodeId") == "" || node.string("workId") == "" || host == "" ||
			len(host) > 255 || address == "" || strings.ContainsAny(host, "/\r\n\x00") {
			return nil, modelError("CMDB 上报缺少明确的已登记主机信息")
		}
		item := document{"type": "host", "value": host + "/" + address}
		if address == masterIP {
			if master != nil {
				return nil, modelError("CMDB 上报缺少唯一的 Master 主机")
			}
			item["properties"] = document{"mode_type": "master_ec2", "master_id": "0"}
			master = item
		} else {
			if edge != nil {
				return nil, modelError("CMDB 上报缺少唯一的 E4X 主机")
			}
			// The original CMDB flow permits an absent Salt master ID for E4X.
			item["properties"] = document{"mode_type": "e4x_ec2", "master_id": ""}
			edge = item
		}
	}
	if edge == nil || master == nil {
		return nil, modelError("CMDB 上报缺少 Master 或 E4X 主机")
	}
	return []document{edge, master}, nil
}

func (s service) finishTenantCMDBReport(ctx context.Context, work *tenantCMDBWork, confirmed, definitive bool) error {
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	order, err := findDocument(ctx, tx, resourceOrderFamily, work.order, "id", work.app, false)
	if err != nil {
		return err
	}
	task, err := findDocument(ctx, tx, resourceTaskFamily, work.task, "taskId", work.app, false)
	if err != nil {
		return err
	}
	paused := order.string("status") == "stop" && order.string("stopScope") == "scheduler" &&
		order.string("pausedPhase") == "requires-cmdb-report"
	if (order.string("status") != "running" && !paused) || order.string("providerPhase") != "requires-cmdb-report" ||
		task.string("cmdbAttempt") != work.attempt {
		return nil
	}
	delete(task, "cmdbAttempt")
	now := time.Now().Format(timeFormat)
	delete(task, "pausedStatus")
	delete(task, "stopScope")
	delete(task, "endTime")
	switch {
	case confirmed:
		task["status"], task["execResult"], task["endTime"] = "success", document{"status": "200"}, now
		updateHWCComputeStage(order, task, "requires-service-open", "CMDB 已确认当前租户主机属性")
	case definitive:
		task["status"], order["status"], task["endTime"], order["endTime"] = "fail", "fail", now, now
		updateHWCComputeStage(order, task, "cmdb-rejected", "CMDB 已拒绝当前租户主机属性")
	default:
		task["status"], task["providerPhase"] = "running", "cmdb-unconfirmed"
		task["lastUpdateTime"] = now
		// Sending twice could change a later owner record. The original
		// operation exposes no way to prove the prior write was rolled back.
		if paused {
			task["status"], task["stopScope"], task["pausedStatus"] = "stop", "scheduler", "running"
		}
	}
	if paused {
		if definitive && !confirmed {
			order["providerStatus"] = "fail"
		}
		order["status"], order["pausedPhase"] = "stop", order["providerPhase"]
	}
	if err := persistHWCResourceDeployment(ctx, tx, order, task); err != nil {
		return err
	}
	return tx.Commit()
}

// OpenService.business only records a reserved no-op after the CMDB stage.
func (s service) finishReservedTenantServices(ctx context.Context, app, id string) error {
	var pending bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM liveops_deployment_doc
 WHERE family=$1 AND id=$2 AND payload->>'appId'=$3 AND payload->>'executor'=$4
 AND payload->>'status'='running' AND payload->>'providerPhase'='requires-service-open')`,
		resourceOrderFamily, id, app, tenantResourceExecutor).Scan(&pending); err != nil || !pending {
		return err
	}
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	order, err := findDocument(ctx, tx, resourceOrderFamily, id, "id", app, false)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if order.string("executor") != tenantResourceExecutor || order.string("status") != "running" ||
		order.string("providerPhase") != "requires-service-open" {
		return nil
	}
	tasks, err := historicalResourceTasks(ctx, tx, app, id, tenantResourceExecutor)
	if err != nil {
		return err
	}
	if !historicalTaskSequence(tenantResourceExecutor, tasks) {
		return modelError("租户服务开通的任务顺序不一致")
	}
	for _, task := range tasks {
		if task.string("taskType") == "service_openSer" {
			continue
		}
		if task.string("status") != "success" {
			return nil
		}
	}
	now := time.Now().Format(timeFormat)
	for _, task := range tasks {
		if task.string("taskType") != "service_openSer" {
			continue
		}
		switch task.string("status") {
		case "fail", "timeout", "stop":
			order["status"], order["providerPhase"], order["endTime"] = task["status"], "service-open-blocked", now
			if err := saveDocument(ctx, tx, resourceOrderFamily, id, order); err != nil {
				return err
			}
			return tx.Commit()
		case "create", "running":
		case "success":
			continue
		default:
			return nil
		}
		if task.string("stopScope") == "scheduler" || task.string("cmdbAttempt") != "" {
			return nil
		}
		task["status"], task["providerPhase"], task["message"] = "success", "reserved-noop", "原开通步骤为保留项"
		task["endTime"], task["lastUpdateTime"] = now, now
		if err := saveDocument(ctx, tx, resourceTaskFamily, task.string("taskId"), task); err != nil {
			return err
		}
	}
	order["status"], order["providerPhase"], order["endTime"], order["lastUpdateTime"] = "success", "finished", now, now
	if err := saveDocument(ctx, tx, resourceOrderFamily, id, order); err != nil {
		return err
	}
	return tx.Commit()
}
