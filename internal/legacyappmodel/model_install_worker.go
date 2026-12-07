package legacyappmodel

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"liveops/internal/legacyobject"
)

// The graph worker owns both local queues. No outbound call or system session
// is needed while this transaction checks the step and publishes its receipt.
func (s service) advanceModelInstall(ctx context.Context, tx *sql.Tx, app, id string, job, task, run document, now time.Time) (string, error) {
	record := func(state, message, kind string) (string, error) {
		return finishControlStep(ctx, tx, app, id, task, state, message, kind, now)
	}
	work, found, err := s.readRuntimeWork(ctx, tx, job.string("jobId"), app)
	if err != nil {
		return "", err
	}
	step, exists := work.minionSteps[id]
	if !found || !exists || work.actor != job.string("createBy") || work.minionBinding != modelInstallBinding(s.parameterEnvironment, app) || !modelTaskMember(job, id, "installMinion") {
		return record("fail", "节点安装缺少本环境模型受理记录", "checkInput")
	}
	if step.Disabled {
		if task.string("status") == "success" {
			return "success", nil
		}
		return record("success", "受理时已禁用节点安装，跳过", "endLog")
	}
	if step.Result != "" {
		if task.string("status") == step.Result {
			return step.Result, nil
		}
		return record(step.Result, "已读取本次模型节点安装的终态", "endLog")
	}
	// stop and fail originate from graph control. An unverified public
	// success or disable field cannot supply a host receipt or release a successor.
	if task.string("status") == "success" {
		task["status"] = "create"
		delete(task, "endDate")
	}
	if work.pendingTask.Valid {
		if work.pendingTask.String != id || !work.pendingItem.Valid || work.pendingItem.Int64 != 0 {
			return record("running", "等待原先已受理的步骤回执", "checkMinion")
		}
		return s.observeModelInstall(ctx, tx, work, id, job, task, step, now, false)
	}
	if terminalJob(job.string("status")) || terminalJob(task.string("status")) {
		return task.string("status"), nil
	}
	permitted, err := s.canInstallModelNode(ctx, tx, app, work.actor, work.action)
	if err != nil {
		return "", err
	}
	if !permitted {
		return record("fail", "原申请人已无权在当前环境安装节点", "checkInput")
	}
	if controlTimedOut(task, now) {
		return record("timeout", "模型节点安装已超时", "TimeOut")
	}
	resolved := step.Spec
	fields := []*string{&resolved.Master, &resolved.Name, &resolved.Address}
	if err = s.resolveDeploymentFields(ctx, tx, app, job, run, work.inputs, fields, 512); err == nil {
		err = validateInstallTarget(resolved, false)
	}
	if err != nil {
		if installBusinessFailure(err) {
			return record("fail", "模型节点安装的名称、地址或主控参数无法解析", "checkInput")
		}
		return "", err
	}
	start := now
	if at, e := time.ParseInLocation(timeFormat, task.string("startDate"), now.Location()); e == nil && at.Before(start) {
		start = at
	}
	duration := modelInstallDuration(step.Spec, job)
	receipt := modelInstallReceipt{Job: modelInstallJobPrefix + uuid(),
		Order:  IACInstallOrder{Project: s.parameterEnvironment, App: app, Actor: work.actor, Agent: "go", Action: work.action, ModelJob: work.jobID, ModelTask: id, MasterIP: resolved.Master, Deadline: start.Add(duration).UTC()},
		Target: IACInstallTarget{ID: ModelInstallIDPrefix + uuid(), Name: resolved.Name, Address: resolved.Address}}
	// Business refusals are recorded on the model task. Roll back any candidate
	// or native queue changes from this attempt before writing that failure.
	if _, err = tx.ExecContext(ctx, "SAVEPOINT model_minion_admission"); err != nil {
		return "", err
	}
	binding, err := s.iacInstallMinion.AdmitModel(ctx, tx, receipt.Order, []IACInstallTarget{receipt.Target})
	if err != nil {
		if !installBusinessFailure(err) {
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
	call := deploymentStepCall{app: app, job: work.jobID, actor: work.actor, binding: work.binding, task: id, attempt: receipt.fingerprint()}
	sealed, err := s.sealDeploymentRequest(ctx, tx, work, call, receipt)
	if err != nil {
		return "", err
	}
	result, err := tx.ExecContext(ctx, `UPDATE liveops_appmodel_runtime_work SET pending_task=$5,pending_item=0,pending_attempt=$6,pending_request=$7
 WHERE job_id=$1 AND app_id=$2 AND actor=$3 AND binding=$4 AND pending_task IS NULL`, work.jobID, app, work.actor, work.binding, id, call.attempt, sealed)
	if err = requireRuntimeWorkRow(result, err); err != nil {
		return "", err
	}
	if err = saveIACInstallJobs(ctx, tx, receipt.Job, now.Format(timeFormat), int(duration/time.Second), receipt.Order, []IACInstallTarget{receipt.Target}, binding); err != nil {
		return "", err
	}
	body := document{"stepType": "installMinion", "stepName": task["taskName"], "bussinessType": "check_minion", "installJobId": receipt.Job, "installTargetId": receipt.Target.ID, "outParam": step.Spec.Output}
	if err = storeControlBody(task, body); err != nil {
		return "", err
	}
	task["hostInfos"] = []document{{"hostName": receipt.Target.Name, "ip": receipt.Target.Address}}
	task["configPhase"] = "model-minion-await"
	job["runtimeAwaitingReceipt"] = true
	return record("running", "固定节点安装已入队，等待监督器领取", "installMinion")
}

// Losing environment access closes only an already accepted install. This
// path never resolves new inputs, grants a lease, or advances a successor.
func (s service) retireRevokedModelInstall(ctx context.Context, tx *sql.Tx, app string, job document, now time.Time) error {
	work, found, err := s.readRuntimeWork(ctx, tx, job.string("jobId"), app)
	if err != nil || !found || work.actor != job.string("createBy") {
		return err
	}
	var state string
	if !work.pendingTask.Valid {
		if work.basementBinding == "" || terminalJob(job.string("status")) {
			return nil
		}
		// Revocation can occur after model admission but before a supervisor
		// target exists. Only close this private graph; never start a step.
		state = "fail"
		for _, ref := range job.objects("taskList") {
			id := ref.string("taskId")
			step, ok := work.basementSteps[id]
			if !ok || step.Disabled || step.Result != "" || ref.string("taskType") != "installBasement" {
				continue
			}
			task, e := readResourceJobTask(ctx, tx, app, work.jobID, id)
			if e != nil {
				return e
			}
			if _, e = finishControlStep(ctx, tx, app, id, task, "fail", "基础组件受理后原申请人的环境权限已撤销", "checkInput", now); e != nil {
				return e
			}
			step.Result = "fail"
			work.basementSteps[id] = step
		}
		err = s.updateRuntimeWorkInputs(ctx, tx, work, work.inputs)
	} else {
		id := work.pendingTask.String
		if _, ok := work.basementSteps[id]; ok {
			state, err = s.closeBasementPending(ctx, tx, work, id, job, now)
		} else {
			step, ok := work.minionSteps[id]
			if !ok || !modelTaskMember(job, id, "installMinion") {
				return nil
			}
			task, e := readResourceJobTask(ctx, tx, app, work.jobID, id)
			if e != nil {
				return e
			}
			state, err = s.observeModelInstall(ctx, tx, work, id, job, task, step, now, true)
		}
	}
	if err == nil && !terminalJob(job.string("status")) && terminalJob(state) {
		job["status"], job["endDate"] = controlJobOutcome(state), now.Format(timeFormat)
		_, err = updateRunFromMember(ctx, tx, app, job, now.Format(timeFormat))
	}
	return err
}

func (s service) observeModelInstall(ctx context.Context, tx *sql.Tx, work runtimeWork, id string, job, task document, step admittedInstallStep, now time.Time, revoked bool) (string, error) {
	pending := work.pendingAttempt.String
	raw, err := legacyobject.OpenWorkInput(ctx, tx, s.credentialKey, work.requestBinding(id, 0, pending), work.pendingRequest)
	if err != nil {
		return "", err
	}
	var receipt modelInstallReceipt
	if json.Unmarshal([]byte(raw), &receipt) != nil || receipt.fingerprint() != pending || receipt.Order.Project != s.parameterEnvironment || receipt.Order.App != work.appID ||
		receipt.Order.ModelJob != work.jobID || receipt.Order.ModelTask != id || receipt.Order.Action != work.action || receipt.Order.Actor != work.actor {
		return "", modelError("模型节点安装私有回执归属无效")
	}
	original, sub, err := readModelInstallProjection(ctx, tx, work.appID, receipt.Target.ID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) && !installBusinessFailure(err) {
		return "", err
	}
	owned := err == nil && original.fingerprint() == pending
	closed := terminalJob(job.string("status")) || terminalJob(task.string("status"))
	permitted, err := s.canInstallModelNode(ctx, tx, work.appID, work.actor, work.action)
	if err != nil {
		return "", err
	}
	var phase string
	switch {
	case !now.Before(receipt.Order.Deadline):
		phase = "timeout"
	case revoked || !owned || !permitted || job.string("status") == "fail" || task.string("status") == "fail":
		phase = "invalid_binding"
	case closed:
		// A paused graph can resume the same native lease. CMDB and host
		// outputs are advanced only while the model is eligible to execute.
		return task.string("status"), nil
	default:
		phase, err = s.iacInstallMinion.Observe(ctx, tx, receipt.Order, receipt.Target)
		if err != nil {
			return "", err
		}
	}
	if phase == "timeout" || phase == "invalid_binding" {
		if s.iacInstallMinion.ExpireModel != nil {
			if err := s.iacInstallMinion.ExpireModel(ctx, tx, receipt.Order, receipt.Target); err != nil {
				return "", err
			}
		}
	}
	if owned && sub.string("step") != phase {
		if err := recordIACInstallObservation(sub, phase); err != nil {
			return "", err
		}
		if phase == "timeout" {
			sub["status"] = "timeout"
		}
		if err := saveDocument(ctx, tx, iacSubJobFamily, receipt.Target.ID, sub); err != nil {
			return "", err
		}
		if err := updateIACJobAggregate(ctx, tx, work.appID, receipt.Job); err != nil {
			return "", err
		}
	}
	body, err := readResourceExecution(task)
	if err != nil {
		return "", err
	}
	body["installJobId"], body["installTargetId"] = receipt.Job, receipt.Target.ID
	state, message, kind := "running", "", ""
	switch phase {
	case "queued":
		if task.string("status") != "running" {
			return finishControlStep(ctx, tx, work.appID, id, task, "running", "等待原节点安装回执", "checkMinion", now)
		}
		return "running", nil
	case "check_minion":
		body["bussinessType"], message, kind = "check_minion", "监督器已领取本次节点安装", "checkMinion"
	case "minion_ok":
		body["bussinessType"], message, kind = "minion_ok", "已收到可信安装和新进程启动回执，等待心跳", "pingE4x"
	case "minion_reported":
		body["bussinessType"], state, message, kind = "minion_reported", "success", "已确认节点心跳、主控关联及本应用资产", "saveMinionOk"
		work.publishModelInstallOutput(work.inputs, step.Spec.Output, verifiedInstallHost{Name: receipt.Target.Name, Address: receipt.Target.Address})
	case "timeout":
		state, message, kind = "timeout", "等待节点安装及健康回执超时", "TimeOut"
	case "failed":
		state, message, kind = "fail", "节点监督器未完成本次安装", "installMinionFail"
	case "invalid_binding":
		state, message, kind = "fail", "节点、主控、资产或原操作授权已变更", "reportMinionFail"
	default:
		return "", modelError("未识别的模型节点安装回执")
	}
	if terminalJob(state) {
		step.Result = state
		work.minionSteps[id] = step
		if err := s.writeControlInputs(ctx, tx, job, &work, work.inputs); err != nil {
			return "", err
		}
		call := deploymentStepCall{app: work.appID, job: work.jobID, actor: work.actor, binding: work.binding, task: id, attempt: pending}
		if err := clearDeploymentAttempt(ctx, tx, call); err != nil {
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
		if closed && task.string("status") == "stop" {
			state = "stop"
		}
	}
	if err = storeControlBody(task, body); err != nil {
		return "", err
	}
	return finishControlStep(ctx, tx, work.appID, id, task, state, message, kind, now)
}
