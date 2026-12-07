package legacyappmodel

import (
	"context"
	"database/sql"
	"time"
)

func (s service) retryLocalInitDeployment(ctx context.Context, tx *sql.Tx, app, actor, action, taskID, stackID string, task, stack, execution document) (reply, error) {
	if stack.string("executor") != "local-control" || task.string("executor") != "local-control" ||
		task.string("taskType") != "deployApp" || task.string("providerJobId") != "" || stack.string("providerJobId") != "" {
		return reply{}, modelError("初始化任务重试需要执行提供方接受请求")
	}
	switch task.string("status") {
	case "fail", "timeout", "stop":
	default:
		return reply{}, modelError("只有失败、超时或已停止的部署任务可重试")
	}
	modelID := fieldAlias(execution, "appModuleId", "amId")
	if modelID == "" {
		return reply{}, modelError("初始化任务未关联应用模板")
	}
	if priorID := fieldAlias(execution, "job_id", "jobId"); priorID != "" {
		prior, err := findDocument(ctx, tx, modelJobFamily, priorID, "jobId", app, false)
		if err != nil || prior.string("amId") != modelID || prior.string("opsId") != stackID || !terminalJob(prior.string("status")) {
			return reply{}, modelError("无法确认旧部署作业已经结束")
		}
	}
	name := fieldAlias(task, "taskName", "name")
	if name == "" {
		name = "初始化部署"
	}
	args := document{"jobName": name, "timeOut": "1500", "regions": "global", "opsId": stackID}
	input, err := readDeploymentInputs(execution)
	if err != nil {
		return reply{}, err
	}
	job, err := s.submitDeploymentModel(ctx, tx, app, actor, action, modelID, args, input)
	if err != nil {
		return reply{}, err
	}
	// Write the new job into the same record that the resource order tree reads.
	// Keep the old job as history.
	jobID := job.job.string("jobId")
	execution["job_id"] = jobID
	delete(execution, "jobId")
	task["execBody"] = execution
	status := job.job.string("status")
	if status == "" {
		status = "success"
	} else if !terminalJob(status) {
		status = "running"
	}
	task["taskId"], task["status"] = taskID, status
	if terminalJob(status) {
		task["endTime"] = job.job["endDate"]
	} else {
		delete(task, "endTime")
	}
	now := time.Now().Format(timeFormat)
	task["lastUpdateBy"], task["lastUpdateTime"] = actor, now
	if err := saveDocument(ctx, tx, "op_service_task_t", taskID, task); err != nil {
		return reply{}, err
	}
	var pending bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM liveops_deployment_doc
WHERE family='op_service_task_t' AND payload->>'opsId'=$1
 AND (payload->>'appId' IS NULL OR payload->>'appId'=$2)
 AND coalesce(payload->>'status','')<>'success')`, stackID, app).Scan(&pending)
	if err != nil {
		return reply{}, err
	}
	stack["id"], stack["status"] = stackID, "running"
	if pending {
		delete(stack, "endTime")
	} else {
		stack["status"], stack["endTime"] = "success", now
	}
	stack["lastUpdateBy"], stack["lastUpdateTime"] = actor, now
	if err := saveDocument(ctx, tx, "op_service_t", stackID, stack); err != nil {
		return reply{}, err
	}
	return reply{Code: "200", Fields: document{"jobId": jobID}}, nil
}

// Retry only a deployment stage whose environment prerequisites are still
// confirmed. Submitted work stays attached until its terminal receipt arrives.
func retryEnvironmentDeployment(ctx context.Context, tx *sql.Tx, app, actor, taskID, stackID string, task, stack, execution document) (reply, error) {
	if actor == "" || task.string("executor") != environmentResourceExecutor || task.string("appId") != app ||
		task.string("providerJobId") != "" || stack.string("status") == "success" || stack.string("stopScope") == "scheduler" {
		return reply{}, modelError("环境部署任务当前需核对所属资源和提供方回执")
	}
	switch task.string("status") {
	case "fail", "timeout", "stop":
	default:
		return reply{}, modelError("只有失败、超时或已停止的部署任务可重试")
	}
	modelID := execution.string("appModuleId")
	if modelID == "" {
		return reply{}, modelError("环境部署任务未关联应用模板")
	}
	if priorID := fieldAlias(execution, "job_id", "jobId"); priorID != "" {
		prior, err := findDocument(ctx, tx, modelJobFamily, priorID, "jobId", app, false)
		if err != nil || prior.string("amId") != modelID || prior.string("opsId") != stackID ||
			prior.string("pluginType") != "local" || externallyDispatchedJob(prior) || !terminalJob(prior.string("status")) {
			return reply{}, modelError("无法确认原环境部署作业已经结束")
		}
		task["priorJobId"] = priorID
		delete(execution, "job_id")
		delete(execution, "jobId")
	}
	var initReady, masterReady bool
	err := tx.QueryRowContext(ctx, `SELECT
 coalesce(bool_or(payload->>'taskType'='initEnv' AND payload->>'providerPhase'='agent-confirmed'),false),
 coalesce(bool_or(payload->>'taskType'='reportMaster' AND payload->>'providerPhase'='master-confirmed'),false)
 FROM liveops_deployment_doc WHERE family=$1 AND payload->>'appId'=$2 AND payload->>'opsId'=$3
 AND payload->>'executor'=$4 AND payload->>'status'='success'`, resourceTaskFamily, app, stackID, environmentResourceExecutor).Scan(&initReady, &masterReady)
	if err != nil {
		return reply{}, err
	}
	if !initReady || !masterReady {
		return reply{}, modelError("环境部署重试缺少 Agent 与 Master 回执")
	}
	now := time.Now().Format(timeFormat)
	delete(task, "endTime")
	delete(stack, "endTime")
	task["taskId"], task["status"], task["execBody"] = taskID, "create", execution
	stack["id"], stack["status"], stack["providerPhase"] = stackID, "running", "requires-environment-deployment"
	task["lastUpdateBy"], task["lastUpdateTime"], stack["lastUpdateBy"], stack["lastUpdateTime"] = actor, now, actor, now
	if err := persistHWCResourceDeployment(ctx, tx, stack, task); err != nil {
		return reply{}, err
	}
	return reply{Code: "200"}, nil
}
