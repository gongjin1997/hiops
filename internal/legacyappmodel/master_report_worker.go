package legacyappmodel

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"liveops/internal/legacyobject"
)

const masterPollDelay = 5 * time.Second

// A stop can arrive between a healthy readback and advancing the job. Keep
// that receipt with the admitted input so resume never resends a saved Master.
type admittedMasterStep struct {
	MasterReportInput
	Verified bool `json:"verified,omitempty"`
}

// SaveAcknowledged comes only from the exact registered operation's receipt.
// Keep it authenticated with the immutable input for an ambiguous write and
// subsequent status checks. The public phase is for the original job view.
type pendingMasterReport struct {
	Input            MasterReportInput `json:"input"`
	SaveAcknowledged bool              `json:"saved"`
}

func (s service) claimMasterReport(ctx context.Context, tx *sql.Tx, app, id string, job, task, run document, now time.Time) (string, *deploymentStepCall, error) {
	record := func(state, message, phase string) (string, *deploymentStepCall, error) {
		if job.string("status") == "stop" {
			state = "stop"
		}
		state, err := finishControlStep(ctx, tx, app, id, task, state, message, phase, now)
		return state, nil, err
	}
	work, found, err := s.readRuntimeWork(ctx, tx, job.string("jobId"), app)
	if err != nil {
		return "", nil, err
	}
	spec, owned := work.masterSteps[id]
	if !found || !owned || deploymentDriver(job) != masterReportPlugin && !stackPlugin(deploymentDriver(job)) || work.actor != job.string("createBy") || work.masterBinding == "" {
		return record("fail", "主节点登记缺少原作业的受理记录", "saveMaster")
	}
	if s.provider.MasterReportBinding(app) != work.masterBinding {
		return record("running", "等待原先登记的主节点管理服务", "saveMaster")
	}
	allowed, err := s.canReportMaster(ctx, tx, work.actor, work.action)
	if err != nil {
		return "", nil, err
	}
	if !allowed {
		return record("running", "等待原账号恢复本环境的主节点管理权限", "saveMaster")
	}
	call := &deploymentStepCall{app: app, job: work.jobID, actor: work.actor, binding: work.binding, masterBinding: work.masterBinding, task: id, master: &pendingMasterReport{}}
	if work.pendingTask.Valid {
		if work.pendingTask.String != id || !work.pendingItem.Valid || work.pendingItem.Int64 != 0 {
			return record("running", "在途回执与主节点登记步骤不一致", "checkMaster")
		}
		if task.string("configCheckAfter") > workerTimestamp(now) {
			return "running", nil, nil
		}
		call.attempt = work.pendingAttempt.String
		if task.string("configPhase") == "preparing" {
			if err := clearDeploymentAttempt(ctx, tx, *call); err != nil {
				return "", nil, err
			}
			task["configPhase"] = "ready"
			delete(task, "configCheckAfter")
			return record("running", "上次准备未进入发送，等待重新领取", "saveMaster")
		}
		raw, err := legacyobject.OpenWorkInput(ctx, tx, s.credentialKey, work.requestBinding(id, 0, call.attempt), work.pendingRequest)
		if err != nil || json.Unmarshal([]byte(raw), call.master) != nil {
			return record("running", "主节点登记的旧请求无法核对", "checkMaster")
		}
		call.observe = true
		task["configCheckAfter"] = workerTimestamp(now.Add(masterPollDelay))
		if err := saveDocument(ctx, tx, taskFamily, id, task); err != nil {
			return "", nil, err
		}
		return "running", call, nil
	}
	if job.string("status") == "stop" {
		return "stop", nil, nil
	}
	if spec.Verified {
		return record("success", "Master状态正常!", "checkMaster")
	}
	if controlTimedOut(task, now) {
		return record("timeout", "主节点登记超时", "TimeOut")
	}
	input, err := s.resolveMasterReport(ctx, tx, app, job, run, spec.MasterReportInput, work)
	if err != nil {
		if masterSpecError(err) {
			return record("fail", "主节点登记参数或归属无效", "saveMaster")
		}
		return "", nil, err
	}
	call.master.Input = input
	if err := s.prepareDeploymentAttempt(ctx, tx, work, call, call.master, task, now); err != nil {
		return "", nil, err
	}
	state, err := finishControlStep(ctx, tx, app, id, task, "running", "已准备主节点登记", "saveMaster", now)
	if err != nil {
		return "", nil, err
	}
	return state, call, nil
}

func (s service) sendMasterReport(ctx context.Context, call deploymentStepCall) error {
	netCtx, cancel := context.WithTimeout(ctx, runtimeWriteTimeout)
	var outcome MasterReportOutcome
	if call.observe {
		outcome, _ = s.provider.CheckMasterReport(netCtx, call.app, call.masterBinding, call.actor, call.master.Input, call.master.SaveAcknowledged)
	} else {
		outcome, _ = s.provider.SaveMasterReport(netCtx, call.app, call.masterBinding, call.actor, call.master.Input, func(ctx context.Context) (bool, error) { return s.permitDeploymentWrite(ctx, call) })
	}
	cancel()
	persist, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer stop()
	return s.finishMasterReport(persist, call, outcome, time.Now())
}

func (s service) finishMasterReport(ctx context.Context, call deploymentStepCall, outcome MasterReportOutcome, now time.Time) error {
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	entry, err := s.pendingDeploymentReceipt(ctx, tx, call, "reportMaster")
	if err != nil || entry == nil {
		return err
	}
	work, task, job, body := entry.work, entry.task, entry.job, entry.body
	if outcome == MasterReportNotSent && !call.observe && task.string("configPhase") != "preparing" {
		return nil
	}
	clear := false
	phase, state, kind, message := "unconfirmed", "running", "checkMaster", "主节点登记等待目标状态"
	// A negative read cannot erase an acknowledged write, or establish that an
	// ambiguous write never reached the target. Only a matching healthy result
	// completes the step.
	switch {
	case !call.observe && outcome == MasterReportSaved:
		call.master.SaveAcknowledged = true
		sealed, err := s.sealDeploymentRequest(ctx, tx, work, call, call.master)
		if err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, "UPDATE liveops_appmodel_runtime_work SET pending_request=$8"+runtimeAttemptOwner, append(call.ownerArgs(), sealed)...)
		if err = requireRuntimeWorkRow(res, err); err != nil {
			return err
		}
		body["bussinessType"] = "master_reported"
		phase, kind, message = "reported", "saveMaster", "新增saltMaster信息成功!"
	case call.observe && outcome == MasterReportReady:
		step, owned := work.masterSteps[call.task]
		if !owned {
			return modelError("主节点回执缺少受理步骤")
		}
		step.Verified = true
		work.masterSteps[call.task] = step
		if err := s.updateRuntimeWorkInputs(ctx, tx, work, work.inputs); err != nil {
			return err
		}
		body["bussinessType"] = "master_ok"
		task["configNext"] = 1
		phase, state, message, clear = "verified", "success", "Master状态正常!", true
	case !call.observe && outcome == MasterReportRejected:
		phase, state, kind, message, clear = "rejected", "fail", "saveMaster", "目标未受理主节点登记", true
	case !call.observe && outcome == MasterReportNotSent:
		phase, kind, message, clear = "ready", "saveMaster", "发送前检查未通过，本次未发出登记", true
	case call.observe && call.master.SaveAcknowledged && controlTimedOut(task, now) && job.string("status") != "stop":
		phase, state, kind, message, clear = "expired", "timeout", "TimeOut", "Master 已登记，等待运行状态超时", true
	case call.observe && call.master.SaveAcknowledged && outcome == MasterReportWaiting:
		phase, message = "reported", "检查master状态..."
	case body.string("bussinessType") == "master_reported":
		phase = "reported"
	}
	var next time.Time
	if !clear {
		next = now.Add(masterPollDelay)
		if outcome == MasterReportSaved {
			next = now
		}
	}
	progress := deploymentReceiptProgress{phase, state, kind, message, next}
	if err := storeDeploymentReceipt(ctx, tx, call, entry, progress, now, outcome != MasterReportNotSent); err != nil {
		return err
	}
	return tx.Commit()
}
