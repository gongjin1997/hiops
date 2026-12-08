package deploy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"hiops/internal/store"
	"strconv"
	"time"
)

// Catalog creation is local. The worker holds the model write lock and commits
// all successful members, the per-host outcomes and the durable step result
// together. A rejected member must not prevent later members from being saved.
func (s service) advanceCatalogStep(ctx context.Context, tx *sql.Tx, app, id string, job, task document, now time.Time) (string, error) {
	work, found, err := s.readRuntimeWork(ctx, tx, job.string("jobId"), app)
	if err != nil {
		return "", err
	}
	step, admitted := work.catalogSteps[id]
	if !found || !admitted || work.actor != job.string("createBy") || step.ModelID != job.string("amId") ||
		!modelTaskMember(job, id, catalogStepType) {
		return "", nil
	}
	if step.Result != "" {
		if task.string("status") == step.Result {
			return step.Result, nil
		}
		return writeCatalogTask(ctx, tx, id, task, step.Result, step.GroupID, now)
	}
	finish := func(status string) (string, error) {
		step.Result = status
		work.catalogSteps[id] = step
		if err := s.updateRuntimeWorkInputs(ctx, tx, work, work.inputs); err != nil {
			return "", err
		}
		return writeCatalogTask(ctx, tx, id, task, status, step.GroupID, now)
	}
	if step.Disabled {
		if _, err := finishControlStep(ctx, tx, app, id, task, "success", "步骤已禁用，跳过", "endLog", now); err != nil {
			return "", err
		}
		return finish("success")
	}
	if work.catalogBinding == "" || work.catalogBinding != s.catalogBindingFor(app) || step.Spec == nil {
		return "", nil
	}
	if controlTimedOut(task, now) {
		if _, err := finishControlStep(ctx, tx, app, id, task, "timeout", "运维堆栈登记超时", "TimeOut", now); err != nil {
			return "", err
		}
		return finish("timeout")
	}
	allowed, err := s.canRecordStack(ctx, tx, app, work.actor, work.action, true)
	if err != nil {
		return "", err
	}
	if !allowed {
		return writeCatalogTask(ctx, tx, id, task, "running", "", now)
	}
	origin := modelStackOrigin{App: app, Actor: work.actor, Job: work.jobID, Task: id, Model: step.ModelID}
	group, groupErr := saveModelStackGroup(ctx, tx, origin, step.Spec.string("groupName"), now)
	var invalid modelError
	if groupErr != nil && !errors.As(groupErr, &invalid) {
		return "", groupErr
	}
	status := "success"
	step.GroupID = group.string("groupId")
	memberError := groupErr
	if memberError == nil {
		memberError = checkCatalogScriptRules(ctx, tx, step.Spec)
		if memberError != nil && !errors.As(memberError, &invalid) {
			return "", memberError
		}
	}
	for i, entry := range catalogStepHosts(step.Spec, work.inputs) {
		host := modelStackHost{
			LogID: resourceNetworkID("model-stack-host-log", app, work.jobID, id, strconv.Itoa(i)),
			Name:  entry.string("hostName"), Address: entry.string("ip"),
		}
		var member string
		itemErr := memberError
		if itemErr == nil {
			member, itemErr = saveModelStackHost(ctx, tx, origin, step.GroupID, step.Spec, host, now)
		}
		state := "success"
		message := "已登记运维堆栈成员 " + member
		if itemErr != nil {
			if !errors.As(itemErr, &invalid) {
				return "", itemErr
			}
			status, state, message = "fail", "fail", invalid.Error()
		}
		if err := saveCatalogHostLog(ctx, tx, origin, host, member, state, message, now); err != nil {
			return "", err
		}
	}
	return finish(status)
}

func writeCatalogTask(ctx context.Context, tx *sql.Tx, id string, task document, state, group string, now time.Time) (string, error) {
	stamp := now.Format(timeFormat)
	if task.string("startDate") == "" || task.string("startDate") == "-" {
		task["startDate"] = stamp
	}
	task["status"] = state
	if group != "" {
		task["stackGroupId"] = group
	} else {
		delete(task, "stackGroupId")
	}
	if terminalJob(state) {
		task["endDate"] = stamp
	} else {
		delete(task, "endDate")
	}
	return state, saveDocument(ctx, tx, taskFamily, id, task)
}

func saveCatalogHostLog(ctx context.Context, tx *sql.Tx, origin modelStackOrigin, host modelStackHost, member, state, message string, now time.Time) error {
	stamp := now.Format(timeFormat)
	log := document{
		"logId": host.LogID, "appId": origin.App, "jobId": origin.Job, "taskId": origin.Task, "taskType": catalogStepType,
		"hostName": host.Name, "hostIp": host.Address, "status": state, "jid": "-", "filePath": "-",
		"startDate": stamp, "endDate": stamp,
		"execResult": []document{
			{"time": stamp, "message": "开始登记运维堆栈", "msg": "开始登记运维堆栈", "status": "running", "logType": "beginLog"},
			{"time": stamp, "message": message, "msg": message, "status": state, "logType": "endLog"},
		},
	}
	if member != "" {
		log["stackId"] = member
	}
	raw, err := json.Marshal(log)
	if err != nil {
		return err
	}
	// Imported records can supply their own document IDs. A collision cannot
	// replace a log belonging to another application, task or model job.
	result, err := tx.ExecContext(ctx, `INSERT INTO `+store.LegacyTablePrefix+`deployment_doc AS d(family,id,payload)
VALUES($1,$2,$3) ON CONFLICT(family,id) DO UPDATE SET payload=EXCLUDED.payload
WHERE d.payload->>'appId'=$4 AND d.payload->>'jobId'=$5 AND d.payload->>'taskId'=$6`,
		taskLogFamily, host.LogID, raw, origin.App, origin.Job, origin.Task)
	return requireRuntimeWorkRow(result, err)
}
