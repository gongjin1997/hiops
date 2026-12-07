package legacyappmodel

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

func (s service) refreshEnvironmentDeployments(ctx context.Context, app, id string) error {
	var pending bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM liveops_deployment_doc
WHERE family=$1 AND id=$2 AND payload->>'appId'=$3 AND payload->>'status'='running'
 AND payload->>'executor'=$4 AND payload->>'providerPhase'='requires-environment-deployment')`,
		resourceOrderFamily, id, app, environmentResourceExecutor).Scan(&pending); err != nil || !pending {
		return err
	}
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	order, err := findDocument(ctx, tx, resourceOrderFamily, id, "id", app, false)
	if err != nil {
		return err
	}
	if order.string("executor") != environmentResourceExecutor || order.string("status") != "running" || order.string("providerPhase") != "requires-environment-deployment" {
		return nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,payload FROM liveops_deployment_doc
WHERE family=$1 AND payload->>'appId'=$2 AND payload->>'opsId'=$3 AND payload->>'executor'=$4
 AND payload->>'taskType' IN ('initEnv','reportMaster','deployApp') ORDER BY seq LIMIT 1003`, resourceTaskFamily, app, id, environmentResourceExecutor)
	if err != nil {
		return err
	}
	tasks, err := readDocuments(rows, "taskId")
	if err != nil {
		return err
	}
	var init, master document
	for _, task := range tasks {
		switch task.string("taskType") {
		case "initEnv":
			init = task
		case "reportMaster":
			master = task
		}
	}
	if init.string("providerPhase") != "agent-confirmed" || master.string("providerPhase") != "master-confirmed" || len(tasks) > 1002 {
		return modelError("环境部署缺少必要的初始化与 Master 回执")
	}
	failed, active := false, false
	deployments := 0
	for _, task := range tasks {
		if task.string("taskType") != "deployApp" {
			continue
		}
		deployments++
		switch {
		case order.string("historicalResourceOrder") == "true":
			if err := readHistoricalEnvironmentDeployment(ctx, tx, app, order, task); err != nil {
				return err
			}
		case task.string("status") == "create":
			if err := s.runEnvironmentDeployment(ctx, tx, app, order, task, init); err != nil {
				return err
			}
		case task.string("status") == "running":
			if err := refreshLocalEnvironmentDeployment(ctx, tx, app, order, task); err != nil {
				return err
			}
		}
		switch task.string("status") {
		case "success":
		case "fail", "timeout", "stop":
			failed = true
		default:
			active = true
		}
	}
	if !active && (deployments > 0 || order.string("historicalResourceOrder") != "true") {
		state, phase := "success", "finished"
		if failed {
			state, phase = "fail", "deployment-blocked"
		}
		now := time.Now().Format(timeFormat)
		order["status"], order["providerPhase"], order["endTime"], order["lastUpdateTime"] = state, phase, now, now
		if err := saveDocument(ctx, tx, resourceOrderFamily, id, order); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func readHistoricalEnvironmentDeployment(ctx context.Context, tx *sql.Tx, app string, order, task document) error {
	body, err := readResourceExecution(task)
	if err != nil {
		return err
	}
	execResult := objectField(task, "execResult")
	jobID := fieldAlias(execResult, "jobId", "job_id")
	if jobID == "" {
		jobID = fieldAlias(body, "job_id", "jobId")
	}
	templateID := fieldAlias(body, "appModuleId", "amId")
	originalApp := body.string("appid")
	if !validHistoricalEC2ID(jobID) || templateID == "" || (originalApp != "" && originalApp != app) {
		task["status"] = "running"
		return nil
	}
	job, err := findDocument(ctx, tx, modelJobFamily, jobID, "jobId", app, false)
	if errors.Is(err, sql.ErrNoRows) {
		task["status"] = "running"
		return nil
	}
	if err != nil {
		return err
	}
	if job.string("opsId") != order.string("id") || job.string("amId") != templateID ||
		job.string("parentId") != "" ||
		!terminalJob(job.string("status")) || job.string("stopScope") == "scheduler" {
		task["status"] = "running"
		return nil
	}
	if group := job.string("groupId"); group != "" {
		// Original DeployAppModel reused the order ID as groupId, without a
		// separate run. Confirm the explicit source shape and exclude actual
		// run membership in this environment before accepting its receipt.
		if group != order.string("id") || originalApp != app ||
			body.string("appModuleId") != templateID || body.string("job_id") != jobID {
			task["status"] = "running"
			return nil
		}
		var independentRun bool
		err := tx.QueryRowContext(ctx, `
SELECT EXISTS(SELECT 1 FROM liveops_deployment_doc
 WHERE family=$1 AND payload->>'appId'=$2
 AND (id=$3 OR ((payload->>'jobName'=$3 OR payload->>'groupId'=$3)
  AND EXISTS (SELECT 1 FROM jsonb_array_elements(CASE WHEN jsonb_typeof(payload->'groupMembers')='array'
   THEN payload->'groupMembers' ELSE '[]'::jsonb END) member
   WHERE member->>'jobId'=$4 OR (coalesce(member->>'jobId','')='' AND $5<>'' AND member->>'jobName'=$5)))))`,
			modelGroupJobFamily, app, group, jobID, job.string("jobName")).Scan(&independentRun)
		if err != nil {
			return err
		}
		if independentRun {
			task["status"] = "running"
			return nil
		}
	}
	if terminalJob(task.string("status")) && !strings.EqualFold(task.string("status"), job.string("status")) {
		task["status"] = "running"
		return nil
	}
	return saveEnvironmentDeployment(ctx, tx, task, job.string("status"), "已核对迁入部署作业的终态")
}

func refreshLocalEnvironmentDeployment(ctx context.Context, tx *sql.Tx, app string, order, task document) error {
	exec, err := readResourceExecution(task)
	if err != nil {
		return err
	}
	jobID := fieldAlias(exec, "job_id", "jobId")
	if jobID == "" {
		return nil
	}
	job, err := findDocument(ctx, tx, modelJobFamily, jobID, "jobId", app, false)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if job.string("opsId") != order.string("id") || !terminalJob(job.string("status")) {
		return nil
	}
	return saveEnvironmentDeployment(ctx, tx, task, job.string("status"), "环境部署作业已完成")
}

func (s service) runEnvironmentDeployment(ctx context.Context, tx *sql.Tx, app string, order, task, init document) error {
	exec, err := readResourceExecution(task)
	if err != nil {
		return err
	}
	if fieldAlias(exec, "job_id", "jobId") != "" {
		return modelError("环境部署正在核对已关联的作业")
	}
	model, err := findDocument(ctx, tx, modelFamily, exec.string("appModuleId"), "amId", app, true)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if model == nil {
		return saveEnvironmentDeployment(ctx, tx, task, "fail", "没有可访问的关联部署模板")
	}
	configuration := fieldAlias(model, "defaultFlageId", "defaultFlagId")
	input := map[string]document{}
	if configuration != "" {
		input, err = readResourceConfigurationInputs(ctx, tx, app, configuration, init)
		if err != nil {
			var business modelError
			if errors.As(err, &business) {
				return saveEnvironmentDeployment(ctx, tx, task, "fail", business.Error())
			}
			return err
		}
	}
	args := document{"jobName": task["taskName"], "regions": configuration, "timeOut": task["timeOut"], "opsId": order["id"]}
	plan, err := s.submitDeploymentModel(ctx, tx, app, order.string("createBy"), ResourceStackPrefix+"/initToenv", exec.string("appModuleId"), args, input)
	if err != nil {
		var business modelError
		if errors.As(err, &business) {
			return saveEnvironmentDeployment(ctx, tx, task, "fail", business.Error())
		}
		return err
	}
	exec["job_id"] = plan.job["jobId"]
	task["execBody"] = exec
	state, note := plan.job.string("status"), "环境部署作业已完成"
	if !terminalJob(state) {
		state, note = "running", "环境部署作业已提交，等待执行回执"
	}
	return saveEnvironmentDeployment(ctx, tx, task, state, note)
}

func saveEnvironmentDeployment(ctx context.Context, tx *sql.Tx, task document, state, note string) error {
	now := time.Now().Format(timeFormat)
	task["status"], task["message"], task["lastUpdateTime"] = state, note, now
	if terminalJob(state) {
		task["endTime"] = now
	} else {
		delete(task, "endTime")
	}
	return saveDocument(ctx, tx, resourceTaskFamily, task.string("taskId"), task)
}
