package legacyappmodel

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"time"
)

func (s service) submitPendingHWCInstances(ctx context.Context, app, id string) error {
	if s.provider == nil || s.provider.cloudRuntime == nil || s.provider.cloudRuntime.catalog.HWCECSKey == "" {
		return nil
	}
	var pending bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM liveops_deployment_doc
WHERE family=$1 AND id=$2 AND payload->>'appId'=$3 AND payload->>'executor'=$4 AND payload->>'status'='running'
 AND payload->>'providerPhase'='requires-ecs')`, resourceOrderFamily, id, app, hwcResourceExecutor).Scan(&pending); err != nil || !pending {
		return err
	}
	cloud := s.provider.cloudRuntime
	account, err := s.readOwnedCloudConnection(ctx, app, cloud.catalog.OrderAccountID)
	if err != nil {
		return err
	}
	// Authentication is read-only and can safely precede the durable write
	// reservation. A crash before the reservation leaves ECS ready to submit.
	token, err := s.cloudTokenForAccount(ctx, app, account)
	if err != nil {
		return nil
	}
	order, task, err := s.claimPendingHWCInstances(ctx, app, id, account.string("id"))
	if err != nil || task == nil {
		return err
	}
	return s.submitHWCInstances(ctx, order, task, account, token)
}

func (s service) claimPendingHWCInstances(ctx context.Context, app, id, account string) (document, document, error) {
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback()
	order, err := findDocument(ctx, tx, resourceOrderFamily, id, "id", app, false)
	if err != nil {
		return nil, nil, err
	}
	if order.string("status") != "running" || order.string("providerPhase") != "requires-ecs" || order.string("executor") != hwcResourceExecutor {
		return nil, nil, nil
	}
	if configured := order.string("cloudAccountId"); configured != "" && configured != account {
		return nil, nil, modelError("开通服务的云操作账号设置已变化")
	}
	taskID := resourceNetworkID(id, "createEC2")
	task, err := findDocument(ctx, tx, resourceTaskFamily, taskID, "taskId", app, false)
	if err != nil {
		return nil, nil, err
	}
	if len(id) < 10 || task.string("status") != "running" || task.string("opsId") != id || task.string("taskType") != "createEC2" || task.string("providerPhase") != "requires-ecs" {
		return nil, nil, modelError("资源订单的 ECS 申请任务状态不一致")
	}
	updateHWCComputeStage(order, task, "ecs-dispatching", "正在提交华为云 ECS 请求")
	if err := persistHWCResourceDeployment(ctx, tx, order, task); err != nil {
		return nil, nil, err
	}
	return order, task, tx.Commit()
}

func (s service) submitHWCInstances(ctx context.Context, order, task, account document, token string) error {
	cloud := s.provider.cloudRuntime
	spec := order
	disk, _ := strconv.ParseInt(order.string("volumeSize"), 10, 32)
	id := order.string("id")
	server := document{
		"name": order.string("macAliasName") + "-" + id[:10], "availability_zone": spec["availabilityZone"],
		"imageRef": spec["imageRef"], "root_volume": document{"volumetype": "SSD"},
		"data_volumes": []document{{"volumetype": "SSD", "size": disk}}, "flavorRef": spec["flavorRef"],
		"vpcid": spec["hwVpcId"], "nics": []document{{"subnet_id": spec["hwSubNetId"]}},
		"count": spec.string("macNum"), "adminPass": cloud.catalog.HWCAdminPassword,
	}

	reply, err := cloud.hwcRequest(ctx, account, token, cloud.catalog.HWCECSKey, order, document{"server": server})
	jobID := reply.string("job_id")
	if err != nil || !validCloudComputeID(jobID) {
		order["status"], task["status"] = "unconfirmed", "unconfirmed"
		return s.saveHWCComputeStage(ctx, order, task, "ecs-unconfirmed", "未收到有效的 ECS 作业标识")
	}
	body, _ := task["execBody"].(document)
	if body == nil {
		body = objectField(task, "execBody")
	}
	body["createECS_job"] = jobID
	serverIDs := []string{}
	if ids, ok := reply["serverIds"].([]any); ok {
		for _, item := range ids {
			if id, ok := item.(string); ok && validCloudComputeID(id) {
				serverIDs = append(serverIDs, id)
			}
		}
	}
	body["ECS_IDs"], task["execBody"], task["providerJobId"] = serverIDs, body, jobID
	order["providerJobId"] = jobID
	return s.saveHWCComputeStage(ctx, order, task, "ecs-poll", "已确认华为云 ECS 作业")
}

func (s service) refreshHWCResourceStack(ctx context.Context, app, id string) error {
	if s.provider == nil || s.provider.cloudRuntime == nil || s.provider.cloudRuntime.catalog.HWCJobKey == "" {
		return nil
	}
	cloud := s.provider.cloudRuntime
	if err := s.submitPendingHWCInstances(ctx, app, id); err != nil {
		return err
	}
	var raw []byte
	err := s.db.QueryRowContext(ctx,
		"SELECT payload FROM liveops_deployment_doc WHERE family=$1 AND id=$2 AND payload->>'appId'=$3"+
			" AND payload->>'executor'=$4 AND payload->>'providerPhase'='ecs-poll'"+
			" AND (payload->>'status'='running' OR (payload->>'status'='stop' AND payload->>'stopScope'='scheduler'))",
		resourceOrderFamily, id, app, hwcResourceExecutor).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	order, err := decodeDocument(raw)
	if err != nil {
		return err
	}
	account, err := s.readOwnedCloudConnection(ctx, app, cloud.catalog.OrderAccountID)
	if err != nil {
		return nil
	}
	jobID := order.string("providerJobId")
	if !validCloudComputeID(jobID) {
		return modelError("云资源订单的提供方作业标识无效")
	}
	check, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	token, err := s.cloudTokenForAccount(check, app, account)
	if err != nil {
		return nil
	}
	receipt, err := cloud.hwcRequest(check, account, token, cloud.catalog.HWCJobKey, order, document{}, jobID)
	if err != nil {
		return nil
	}
	status := strings.ToLower(receipt.string("status"))
	if status != "success" && status != "fail" && status != "failed" {
		return nil
	}

	tx, err := s.lockWrites(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	current, err := findDocument(ctx, tx, resourceOrderFamily, id, "id", app, false)
	if err != nil {
		return err
	}
	if current.string("providerPhase") != "ecs-poll" || current.string("providerJobId") != jobID {
		return nil
	}
	taskID := resourceNetworkID(id, "createEC2")
	task, err := findDocument(ctx, tx, resourceTaskFamily, taskID, "taskId", app, false)
	if err != nil {
		return err
	}
	if task.string("opsId") != id || task.string("providerJobId") != jobID {
		return modelError("资源订单的云主机阶段记录不一致")
	}
	stamp := time.Now().Format(timeFormat)
	task["endTime"] = stamp
	stopped := current.string("status") == "stop" && current.string("stopScope") == "scheduler"
	if status == "success" {
		task["status"] = "success"
		updateHWCComputeStage(current, task, "requires-agent", "华为云 ECS 作业已成功，待初始化 Agent")
		if stopped {
			current["pausedPhase"] = "requires-agent"
		}
	} else {
		task["status"] = "fail"
		if stopped {
			current["pausedPhase"] = "ecs-failed"
		} else {
			current["status"] = "fail"
		}
		updateHWCComputeStage(current, task, "ecs-failed", "华为云 ECS 作业失败")
	}
	if err := saveDocument(ctx, tx, resourceTaskFamily, taskID, task); err != nil {
		return err
	}
	if err := saveDocument(ctx, tx, resourceOrderFamily, id, current); err != nil {
		return err
	}
	return tx.Commit()
}

func (s service) saveHWCComputeStage(ctx context.Context, order, task document, phase, message string) error {
	updateHWCComputeStage(order, task, phase, message)
	persist, cancel := context.WithTimeout(context.WithoutCancel(ctx), 4*time.Second)
	defer cancel()
	tx, err := s.lockWrites(persist)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	current, err := findDocument(persist, tx, resourceOrderFamily, order.string("id"), "id", order.string("appId"), false)
	if err != nil {
		return err
	}
	if current.string("providerPhase") != "ecs-dispatching" {
		return nil
	}
	if current.string("status") == "stop" && current.string("stopScope") == "scheduler" {
		order["status"], order["stopScope"], order["pausedPhase"], order["endTime"] = "stop", "scheduler", phase, current["endTime"]
		order["lastUpdateBy"] = current["lastUpdateBy"]
	}
	if stamp := current.string("workerCheckedAt"); stamp != "" {
		order["workerCheckedAt"] = stamp
	}
	if err := saveDocument(persist, tx, resourceTaskFamily, task.string("taskId"), task); err != nil {
		return err
	}
	if err := saveDocument(persist, tx, resourceOrderFamily, order.string("id"), order); err != nil {
		return err
	}
	return tx.Commit()
}

func updateHWCComputeStage(order, task document, phase, message string) {
	stamp := time.Now().Format(timeFormat)
	order["providerPhase"], task["providerPhase"] = phase, phase
	order["lastUpdateTime"], task["lastUpdateTime"] = stamp, stamp
	logs, ok := order["execLogs"].([]document)
	if !ok {
		logs = order.objects("execLogs")
	}
	order["execLogs"] = append(logs, document{"name": phase, "time": stamp, "msg": message})
}
