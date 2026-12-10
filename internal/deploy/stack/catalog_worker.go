package stack

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"hiops/internal/store"
	"strconv"
	"time"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/runconfig"
)

// Catalog creation is local. The worker holds the model write lock and commits
// all successful members, the per-host outcomes and the durable step result
// together. A rejected member must not prevent later members from being saved.
func (s Service) AdvanceCatalogStep(ctx context.Context, tx *sql.Tx, app, id string, job, task contract.Document, now time.Time) (string, error) {
	work, found, err := runconfig.New(s.Service).ReadRuntimeWork(ctx, tx, job.String("jobId"), app)
	if err != nil {
		return "", err
	}
	step, admitted := work.CatalogSteps[id]
	if !found || !admitted || work.Actor != job.String("createBy") || step.ModelID != job.String("amId") ||
		!runconfig.ModelTaskMember(job, id, contract.CatalogStepType) {
		return "", nil
	}
	if step.Result != "" {
		if task.String("status") == step.Result {
			return step.Result, nil
		}
		return writeCatalogTask(ctx, tx, id, task, step.Result, step.GroupID, now)
	}
	finish := func(status string) (string, error) {
		step.Result = status
		work.CatalogSteps[id] = step
		if err := runconfig.New(s.Service).UpdateRuntimeWorkInputs(ctx, tx, work, work.Inputs); err != nil {
			return "", err
		}
		return writeCatalogTask(ctx, tx, id, task, status, step.GroupID, now)
	}
	if step.Disabled {
		if _, err := runconfig.FinishControlStep(ctx, tx, app, id, task, "success", "步骤已禁用，跳过", "endLog", now); err != nil {
			return "", err
		}
		return finish("success")
	}
	if work.CatalogBinding == "" || work.CatalogBinding != s.CatalogBindingFor(app) || step.Spec == nil {
		return "", nil
	}
	if runconfig.ControlTimedOut(task, now) {
		if _, err := runconfig.FinishControlStep(ctx, tx, app, id, task, "timeout", "运维堆栈登记超时", "TimeOut", now); err != nil {
			return "", err
		}
		return finish("timeout")
	}
	allowed, err := s.CanRecordStack(ctx, tx, app, work.Actor, work.Action, true)
	if err != nil {
		return "", err
	}
	if !allowed {
		return writeCatalogTask(ctx, tx, id, task, "running", "", now)
	}
	origin := ModelStackOrigin{App: app, Actor: work.Actor, Job: work.JobID, Task: id, Model: step.ModelID}
	group, groupErr := SaveModelStackGroup(ctx, tx, origin, step.Spec.String("groupName"), now)
	var invalid contract.ModelError
	if groupErr != nil && !errors.As(groupErr, &invalid) {
		return "", groupErr
	}
	status := "success"
	step.GroupID = group.String("groupId")
	memberError := groupErr
	if memberError == nil {
		memberError = checkCatalogScriptRules(ctx, tx, step.Spec)
		if memberError != nil && !errors.As(memberError, &invalid) {
			return "", memberError
		}
	}
	for i, entry := range catalogStepHosts(step.Spec, work.Inputs) {
		host := ModelStackHost{
			LogID: contract.ResourceNetworkID("model-stack-host-log", app, work.JobID, id, strconv.Itoa(i)),
			Name:  entry.String("hostName"), Address: entry.String("ip"),
		}
		var member string
		itemErr := memberError
		if itemErr == nil {
			member, itemErr = SaveModelStackHost(ctx, tx, origin, step.GroupID, step.Spec, host, now)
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

func writeCatalogTask(ctx context.Context, tx *sql.Tx, id string, task contract.Document, state, group string, now time.Time) (string, error) {
	stamp := now.Format(contract.TimeFormat)
	if task.String("startDate") == "" || task.String("startDate") == "-" {
		task["startDate"] = stamp
	}
	task["status"] = state
	if group != "" {
		task["stackGroupId"] = group
	} else {
		delete(task, "stackGroupId")
	}
	if contract.TerminalJob(state) {
		task["endDate"] = stamp
	} else {
		delete(task, "endDate")
	}
	return state, contract.SaveDocument(ctx, tx, contract.TaskFamily, id, task)
}

func saveCatalogHostLog(ctx context.Context, tx *sql.Tx, origin ModelStackOrigin, host ModelStackHost, member, state, message string, now time.Time) error {
	stamp := now.Format(contract.TimeFormat)
	log := contract.Document{
		"logId": host.LogID, "appId": origin.App, "jobId": origin.Job, "taskId": origin.Task, "taskType": contract.CatalogStepType,
		"hostName": host.Name, "hostIp": host.Address, "status": state, "jid": "-", "filePath": "-",
		"startDate": stamp, "endDate": stamp,
		"execResult": []contract.Document{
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
		contract.TaskLogFamily, host.LogID, raw, origin.App, origin.Job, origin.Task)
	return runconfig.RequireRuntimeWorkRow(result, err)
}
