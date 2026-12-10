package install

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/runconfig"
	"hiops/internal/httpx"
	"hiops/internal/keyring"
	"hiops/internal/store"
)

// AdvanceModelInstall advances a model installMinion step within the graph transaction.
func (s Service) AdvanceModelInstall(ctx context.Context, tx *sql.Tx, app, id string, job, task, run contract.Document, now time.Time) (string, error) {
	record := func(state, message, kind string) (string, error) {
		return runconfig.FinishControlStep(ctx, tx, app, id, task, state, message, kind, now)
	}
	rc := runconfig.New(s.Service)
	work, found, err := rc.ReadRuntimeWork(ctx, tx, job.String("jobId"), app)
	if err != nil {
		return "", err
	}
	step, exists := work.MinionSteps[id]
	if !found || !exists || work.Actor != job.String("createBy") || work.MinionBinding != ModelInstallBinding(s.ParameterEnvironment, app) || !runconfig.ModelTaskMember(job, id, "installMinion") {
		return record("fail", "节点安装缺少本环境模型受理记录", "checkInput")
	}
	if step.Disabled {
		if task.String("status") == "success" {
			return "success", nil
		}
		return record("success", "受理时已禁用节点安装，跳过", "endLog")
	}
	if step.Result != "" {
		if task.String("status") == step.Result {
			return step.Result, nil
		}
		return record(step.Result, "已读取本次模型节点安装的终态", "endLog")
	}
	if task.String("status") == "success" {
		task["status"] = "create"
		delete(task, "endDate")
	}
	if work.PendingTask.Valid {
		if work.PendingTask.String != id || !work.PendingItem.Valid || work.PendingItem.Int64 != 0 {
			return record("running", "等待原先已受理的步骤回执", "checkMinion")
		}
		return s.observeModelInstall(ctx, tx, work, id, job, task, step, now, false)
	}
	if contract.TerminalJob(job.String("status")) || contract.TerminalJob(task.String("status")) {
		return task.String("status"), nil
	}
	permitted, err := s.CanInstallModelNode(ctx, tx, app, work.Actor, work.Action)
	if err != nil {
		return "", err
	}
	if !permitted {
		return record("fail", "原申请人已无权在当前环境安装节点", "checkInput")
	}
	if runconfig.ControlTimedOut(task, now) {
		return record("timeout", "模型节点安装已超时", "TimeOut")
	}
	resolved := step.Spec
	fields := []*string{&resolved.Master, &resolved.Name, &resolved.Address}
	if err = rc.ResolveDeploymentFields(ctx, tx, app, job, run, work.Inputs, fields, 512); err == nil {
		err = ValidateInstallTarget(resolved, false)
	}
	if err != nil {
		if InstallBusinessFailure(err) {
			return record("fail", "模型节点安装的名称、地址或主控参数无法解析", "checkInput")
		}
		return "", err
	}
	start := now
	if at, e := time.ParseInLocation(contract.TimeFormat, task.String("startDate"), now.Location()); e == nil && at.Before(start) {
		start = at
	}
	duration := ModelInstallDuration(step.Spec, job)
	receipt := modelInstallReceipt{Job: contract.ModelInstallJobPrefix + contract.UUID(),
		Order:  contract.IACInstallOrder{Project: s.ParameterEnvironment, App: app, Actor: work.Actor, Agent: "go", Action: work.Action, ModelJob: work.JobID, ModelTask: id, MasterIP: resolved.Master, Deadline: start.Add(duration).UTC()},
		Target: contract.IACInstallTarget{ID: contract.ModelInstallIDPrefix + contract.UUID(), Name: resolved.Name, Address: resolved.Address}}
	if _, err = tx.ExecContext(ctx, "SAVEPOINT model_minion_admission"); err != nil {
		return "", err
	}
	binding, err := s.IACInstallMinion.AdmitModel(ctx, tx, receipt.Order, []contract.IACInstallTarget{receipt.Target})
	if err != nil {
		if !InstallBusinessFailure(err) {
			return "", err
		}
		if _, e := tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT model_minion_admission"); e != nil {
			return "", e
		}
		return record("fail", err.Error(), "installMinionFail")
	}
	if _, err = tx.ExecContext(ctx, "RELEASE SAVEPOINT model_minion_admission"); err != nil {
		return "", err
	}
	asset, ok := binding.Assets[receipt.Target.ID]
	if binding.Master == "" || !ok {
		return "", errors.New("模型节点安装队列缺少主控或资产登记回执")
	}
	receipt.Order.MasterBinding, receipt.Target.AssetID = binding.Master, asset
	call := contract.DeploymentStepCall{App: app, Job: work.JobID, Actor: work.Actor, Binding: work.Binding, Task: id, Attempt: receipt.fingerprint()}
	sealed, err := rc.SealDeploymentRequest(ctx, tx, work, call, receipt)
	if err != nil {
		return "", err
	}
	result, err := tx.ExecContext(ctx, `UPDATE `+store.LegacyTablePrefix+`appmodel_runtime_work SET pending_task=$5,pending_item=0,pending_attempt=$6,pending_request=$7
 WHERE job_id=$1 AND app_id=$2 AND actor=$3 AND binding=$4 AND pending_task IS NULL`, work.JobID, app, work.Actor, work.Binding, id, call.Attempt, sealed)
	if err = runconfig.RequireRuntimeWorkRow(result, err); err != nil {
		return "", err
	}
	if err = SaveIACInstallJobs(ctx, tx, receipt.Job, now.Format(contract.TimeFormat), int(duration/time.Second), receipt.Order, []contract.IACInstallTarget{receipt.Target}, binding); err != nil {
		return "", err
	}
	body := contract.Document{"stepType": "installMinion", "stepName": task["taskName"], "bussinessType": "check_minion", "installJobId": receipt.Job, "installTargetId": receipt.Target.ID, "outParam": step.Spec.Output}
	if err = runconfig.StoreControlBody(task, body); err != nil {
		return "", err
	}
	task["hostInfos"] = []contract.Document{{"hostName": receipt.Target.Name, "ip": receipt.Target.Address}}
	task["configPhase"] = "model-minion-await"
	job["runtimeAwaitingReceipt"] = true
	return record("running", "固定节点安装已入队，等待监督器领取", "installMinion")
}

// RetireRevokedModelInstall closes only an already accepted install when
// environment access is lost.
func (s Service) RetireRevokedModelInstall(ctx context.Context, tx *sql.Tx, app string, job contract.Document, now time.Time) error {
	work, found, err := runconfig.New(s.Service).ReadRuntimeWork(ctx, tx, job.String("jobId"), app)
	if err != nil || !found || work.Actor != job.String("createBy") {
		return err
	}
	var state string
	if !work.PendingTask.Valid {
		return nil
	}
	id := work.PendingTask.String
	step, ok := work.MinionSteps[id]
	if !ok || !runconfig.ModelTaskMember(job, id, "installMinion") {
		return nil
	}
	task, e := runconfig.ReadResourceJobTask(ctx, tx, app, work.JobID, id)
	if e != nil {
		return e
	}
	state, err = s.observeModelInstall(ctx, tx, work, id, job, task, step, now, true)
	if err == nil && !contract.TerminalJob(job.String("status")) && contract.TerminalJob(state) {
		job["status"], job["endDate"] = contract.ControlJobOutcome(state), now.Format(contract.TimeFormat)
		_, err = runconfig.UpdateRunFromMember(ctx, tx, app, job, now.Format(contract.TimeFormat))
	}
	return err
}

func (s Service) observeModelInstall(ctx context.Context, tx *sql.Tx, work runconfig.RuntimeWork, id string, job, task contract.Document, step contract.AdmittedInstallStep, now time.Time, revoked bool) (string, error) {
	pending := work.PendingAttempt.String
	raw, err := keyring.OpenWorkInput(ctx, tx, s.CredentialKey, work.RequestBinding(id, 0, pending), work.PendingRequest)
	if err != nil {
		return "", err
	}
	var receipt modelInstallReceipt
	if json.Unmarshal([]byte(raw), &receipt) != nil || receipt.fingerprint() != pending || receipt.Order.Project != s.ParameterEnvironment || receipt.Order.App != work.AppID ||
		receipt.Order.ModelJob != work.JobID || receipt.Order.ModelTask != id || receipt.Order.Action != work.Action || receipt.Order.Actor != work.Actor {
		return "", contract.ModelError("模型节点安装私有回执归属无效")
	}
	original, sub, err := readModelInstallProjection(ctx, tx, work.AppID, receipt.Target.ID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) && !InstallBusinessFailure(err) {
		return "", err
	}
	owned := err == nil && original.fingerprint() == pending
	closed := contract.TerminalJob(job.String("status")) || contract.TerminalJob(task.String("status"))
	permitted, err := s.CanInstallModelNode(ctx, tx, work.AppID, work.Actor, work.Action)
	if err != nil {
		return "", err
	}
	var phase string
	switch {
	case !now.Before(receipt.Order.Deadline):
		phase = "timeout"
	case revoked || !owned || !permitted || job.String("status") == "fail" || task.String("status") == "fail":
		phase = "invalid_binding"
	case closed:
		return task.String("status"), nil
	default:
		phase, err = s.IACInstallMinion.Observe(ctx, tx, receipt.Order, receipt.Target)
		if err != nil {
			return "", err
		}
	}
	if phase == "timeout" || phase == "invalid_binding" {
		if s.IACInstallMinion.ExpireModel != nil {
			if err := s.IACInstallMinion.ExpireModel(ctx, tx, receipt.Order, receipt.Target); err != nil {
				return "", err
			}
		}
	}
	if owned && sub.String("step") != phase {
		if err := RecordIACInstallObservation(sub, phase); err != nil {
			return "", err
		}
		if phase == "timeout" {
			sub["status"] = "timeout"
		}
		if err := contract.SaveDocument(ctx, tx, contract.IACSubJobFamily, receipt.Target.ID, sub); err != nil {
			return "", err
		}
		if err := UpdateIACJobAggregate(ctx, tx, work.AppID, receipt.Job); err != nil {
			return "", err
		}
	}
	body, err := runconfig.ReadResourceExecution(task)
	if err != nil {
		return "", err
	}
	body["installJobId"], body["installTargetId"] = receipt.Job, receipt.Target.ID
	state, message, kind := "running", "", ""
	switch phase {
	case "queued":
		if task.String("status") != "running" {
			return runconfig.FinishControlStep(ctx, tx, work.AppID, id, task, "running", "等待原节点安装回执", "checkMinion", now)
		}
		return "running", nil
	case "check_minion":
		body["bussinessType"], message, kind = "check_minion", "监督器已领取本次节点安装", "checkMinion"
	case "minion_ok":
		body["bussinessType"], message, kind = "minion_ok", "已收到可信安装和新进程启动回执，等待心跳", httpx.LegacyInstallKindPing
	case "minion_reported":
		body["bussinessType"], state, message, kind = "minion_reported", "success", "已确认节点心跳、主控关联及本应用资产", "saveMinionOk"
		work.PublishModelInstallOutput(work.Inputs, step.Spec.Output, contract.VerifiedInstallHost{Name: receipt.Target.Name, Address: receipt.Target.Address})
	case "timeout":
		state, message, kind = "timeout", "等待节点安装及健康回执超时", "TimeOut"
	case "failed":
		state, message, kind = "fail", "节点监督器未完成本次安装", "installMinionFail"
	case "invalid_binding":
		state, message, kind = "fail", "节点、主控、资产或原操作授权已变更", "reportMinionFail"
	default:
		return "", contract.ModelError("未识别的模型节点安装回执")
	}
	if contract.TerminalJob(state) {
		step.Result = state
		work.MinionSteps[id] = step
		if err := runconfig.New(s.Service).WriteControlInputs(ctx, tx, job, &work, work.Inputs); err != nil {
			return "", err
		}
		call := contract.DeploymentStepCall{App: work.AppID, Job: work.JobID, Actor: work.Actor, Binding: work.Binding, Task: id, Attempt: pending}
		if err := runconfig.ClearDeploymentAttempt(ctx, tx, call); err != nil {
			return "", err
		}
		delete(job, "runtimeAwaitingReceipt")
		switch state {
		case "success":
			task["configPhase"] = "verified"
		case "timeout":
			task["configPhase"] = "expired"
		default:
			task["configPhase"] = "rejected"
		}
		if closed && task.String("status") == "stop" {
			state = "stop"
		}
	}
	if err = runconfig.StoreControlBody(task, body); err != nil {
		return "", err
	}
	return runconfig.FinishControlStep(ctx, tx, work.AppID, id, task, state, message, kind, now)
}
