package legacyappmodel

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

func (s service) refreshHWCResourceDeployment(ctx context.Context, app, id string) error {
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
	if order.string("executor") != hwcResourceExecutor || order.string("status") != "running" || order.string("providerPhase") != "requires-deployment" {
		return nil
	}
	agent, err := findDocument(ctx, tx, resourceTaskFamily, resourceNetworkID(id, "initAgent"), "taskId", app, false)
	if err != nil {
		return err
	}
	if agent.string("opsId") != id || agent.string("status") != "success" || agent.string("providerPhase") != "agent-confirmed" {
		return modelError("资源部署缺少所属 Agent 确定回执")
	}
	deployID := resourceNetworkID(id, "deployApp")
	task, err := findDocument(ctx, tx, resourceTaskFamily, deployID, "taskId", app, false)
	if err != nil {
		return err
	}
	if task.string("status") != "create" || task.string("opsId") != id || task.string("taskType") != "deployApp" {
		return modelError("资源订单的应用部署任务状态不一致")
	}
	exec, err := readResourceExecution(task)
	if err != nil {
		return err
	}
	if exec == nil || exec.string("appModuleId") != order.string("deployAppId") || exec.string("deployConfId") != order.string("deployConfId") {
		return modelError("资源订单的模板或部署配置引用不一致")
	}
	input, err := readResourceConfigurationInputs(ctx, tx, app, exec.string("deployConfId"), agent)
	if err != nil {
		return err
	}
	args := document{"jobName": order["stackName"], "regions": exec["deployConfId"], "timeOut": "1500", "opsId": id}
	plan, err := s.submitDeploymentModel(ctx, tx, app, order.string("createBy"), ResourceStackPrefix+"/v2.0/createService", exec.string("appModuleId"), args, input)
	if err != nil {
		var business modelError
		if !errors.As(err, &business) {
			return err
		}
		task["status"], order["deploymentResult"] = "fail", "fail"
		task["endTime"] = time.Now().Format(timeFormat)
		phase := "requires-report"
		if order["subScription"] == nil {
			order["status"], order["endTime"] = "fail", task["endTime"]
			phase = "deployment-blocked"
		}
		updateHWCComputeStage(order, task, phase, business.Error())
		if err := persistHWCResourceDeployment(ctx, tx, order, task); err != nil {
			return err
		}
		return tx.Commit()
	}
	exec["job_id"] = plan.job["jobId"]
	task["execBody"], task["status"] = exec, "running"
	updateHWCComputeStage(order, task, "deployment-poll", "等待所属模板的部署结果")
	if err := persistHWCResourceDeployment(ctx, tx, order, task); err != nil {
		return err
	}
	return tx.Commit()
}

// A resource dispatch receipt identifies the completed job. It does not by
// itself establish the deployment result.
func (s service) checkHWCResourceDeployment(ctx context.Context, app, id string) error {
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
	if order.string("executor") != hwcResourceExecutor || order.string("status") != "running" || order.string("providerPhase") != "deployment-poll" {
		return nil
	}
	deployID := resourceNetworkID(id, "deployApp")
	task, err := findDocument(ctx, tx, resourceTaskFamily, deployID, "taskId", app, false)
	if err != nil {
		return err
	}
	if task.string("opsId") != id || task.string("taskType") != "deployApp" || task.string("status") != "running" {
		return modelError("资源订单的应用部署任务状态不一致")
	}
	exec, err := readResourceExecution(task)
	if err != nil {
		return err
	}
	if exec == nil || exec.string("appModuleId") != order.string("deployAppId") || exec.string("deployConfId") != order.string("deployConfId") {
		return modelError("资源订单的模板或部署配置引用不一致")
	}
	jobID := fieldAlias(exec, "job_id", "jobId")
	job, err := findDocument(ctx, tx, modelJobFamily, jobID, "jobId", app, false)
	missing := errors.Is(err, sql.ErrNoRows)
	if err != nil && !missing {
		return err
	}
	if !missing && (job.string("opsId") != id || job.string("amId") != order.string("deployAppId") ||
		job.string("parentId") != "" || job.string("groupId") != "") {
		return modelError("应用部署回执与资源订单不一致")
	}
	if !missing && (!terminalJob(job.string("status")) || job.string("stopScope") == "scheduler") {
		return nil
	}
	status, message := "fail", "未找到所属模板的部署回执"
	if !missing {
		status, message = job.string("status"), "已读取所属模板的部署结果"
	}
	now := fieldAlias(job, "endDate", "endTime")
	if now == "" {
		now = time.Now().Format(timeFormat)
	}
	task["status"], task["endTime"] = status, now
	order["deploymentResult"] = status
	updateHWCComputeStage(order, task, "requires-report", message)
	if order["subScription"] == nil {
		reportID := resourceNetworkID(id, "reportSubResult")
		report, err := findDocument(ctx, tx, resourceTaskFamily, reportID, "taskId", app, false)
		if err != nil {
			return err
		}
		if report.string("opsId") != id || report.string("taskType") != "reportSubResult" {
			return modelError("资源订单的订购回传任务不一致")
		}
		report["status"], report["providerPhase"], report["endTime"] = "success", "no-subscription", now
		report["lastUpdateTime"] = now
		if err := saveDocument(ctx, tx, resourceTaskFamily, reportID, report); err != nil {
			return err
		}
		order["status"], order["providerPhase"], order["endTime"] = status, "finished", now
	}
	if err := persistHWCResourceDeployment(ctx, tx, order, task); err != nil {
		return err
	}
	return tx.Commit()
}

func readResourceConfigurationInputs(ctx context.Context, tx *sql.Tx, app, config string, agent document) (map[string]document, error) {
	var allowed bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM legacy_config_center_docs WHERE kind='ops_configlabel_t' AND id=$1 AND payload->>'appId'=$2)", config, app).Scan(&allowed); err != nil {
		return nil, err
	}
	if !allowed {
		return nil, modelError("资源订单的配置标签不可访问")
	}
	rows, err := tx.QueryContext(ctx,
		"SELECT id,payload FROM legacy_config_center_docs WHERE kind='ops_configparams_t' AND payload->>'confId'=$1"+
			" AND (payload->>'appId' IS NULL OR payload->>'appId'=$2)", config, app)
	if err != nil {
		return nil, err
	}
	values, err := readDocuments(rows, "paramsId")
	if err != nil {
		return nil, err
	}
	hosts := []document{}
	for _, node := range agent.objects("agentNodes") {
		if node.string("phase") == "ready" && node.string("hostName") != "" && node.string("address") != "" {
			hosts = append(hosts, document{"hostName": node["hostName"], "ip": node["address"], "nodeId": node["nodeId"]})
		}
	}
	input := map[string]document{}
	for _, value := range values {
		key, kind := value.string("key"), value.string("type")
		if key == "" || kind == "pwd" || kind == "password" {
			continue
		}
		if input[key] != nil {
			return nil, modelError("资源配置参数键不唯一")
		}
		var actual any = value["value"]
		if kind == "hosts" && len(hosts) > 0 {
			actual = hosts
		}
		input[key] = document{"key": key, "type": kind, "value": actual}
	}
	return input, nil
}

func persistHWCResourceDeployment(ctx context.Context, tx *sql.Tx, order, task document) error {
	if err := saveDocument(ctx, tx, resourceTaskFamily, task.string("taskId"), task); err != nil {
		return err
	}
	return saveDocument(ctx, tx, resourceOrderFamily, order.string("id"), order)
}
