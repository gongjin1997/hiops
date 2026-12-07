package legacyappmodel

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"time"
)

// A model with node installation keeps its own worker-version fence while
// the per-step private admission still selects and binds each cloud operation.
func supportsModelEC2(plugin string) bool {
	return plugin == modelEC2Plugin || supportsModelMinion(plugin)
}

func (s service) claimModelEC2(ctx context.Context, tx *sql.Tx, app, id string, job, task, run document, now time.Time) (string, *deploymentStepCall, error) {
	record := func(state, message, kind string) (string, *deploymentStepCall, error) {
		if terminalJob(job.string("status")) {
			state = task.string("status")
		}
		state, err := finishControlStep(ctx, tx, app, id, task, state, message, kind, now)
		return state, nil, err
	}
	work, owned, err := s.readRuntimeWork(ctx, tx, job.string("jobId"), app)
	if err != nil {
		return "", nil, err
	}
	step, exists := work.modelEC2Steps[id]
	kind := task.string("taskType")
	if !owned || !exists || work.actor != job.string("createBy") || !supportsModelEC2(deploymentDriver(job)) || !modelEC2Kind(kind) || kind != step.Spec.string("stepType") {
		return record("fail", "云主机步骤缺少所属作业的受理记录", "createEC2")
	}
	if _, ok := s.modelEC2Cloud(app, work.modelEC2Binding); !ok {
		return record("running", "等待恢复受理时的云主机 Runtime 登记", "CheckEc2")
	}
	allowed, err := s.canDeployStack(ctx, tx, work.actor, work.action, false)
	if err != nil {
		return "", nil, err
	}
	if !allowed {
		return record("running", "等待原账号恢复本环境部署权限", "CheckEc2")
	}
	stopped := terminalJob(job.string("status"))
	var row document
	if step.ReceiptID == "" {
		if stopped {
			return job.string("status"), nil, nil
		}
		row, err = s.reserveModelEC2(ctx, tx, app, id, job, run, work, &step, now)
		if err != nil {
			var invalid modelError
			if errors.As(err, &invalid) {
				return record("fail", invalid.Error(), "createEC2")
			}
			return "", nil, err
		}
		body, err := readResourceExecution(task)
		if err != nil {
			return "", nil, err
		}
		body["ec2TempTaskid"] = step.ReceiptID
		if err = storeControlBody(task, body); err != nil {
			return "", nil, err
		}
	} else {
		row, err = readModelEC2Receipt(ctx, tx, work, id, step)
		if err != nil {
			var invalid modelError
			if errors.Is(err, sql.ErrNoRows) || errors.As(err, &invalid) {
				delete(job, "runtimeAwaitingReceipt")
				return record("fail", "无法核实云主机受理记录的原作业归属", "CheckEc2")
			}
			return "", nil, err
		}
	}
	op := row.string("providerPhase")
	if op == "done" {
		return record("success", "云主机步骤已完成", "CheckEc2")
	}
	if op == "failed" || op == "rejected" || op == "unconfirmed" {
		return record("fail", "云主机步骤缺少成功回执", "CheckEc2")
	}
	call := &deploymentStepCall{app: app, job: work.jobID, task: id, actor: work.actor, binding: work.binding, modelEC2Binding: work.modelEC2Binding}
	expired := !stopped && controlTimedOut(task, now)
	if work.pendingTask.Valid {
		if work.pendingTask.String != id || !work.pendingItem.Valid {
			return "", nil, modelError("云主机在途尝试与所属步骤不符")
		}
		call.item, call.attempt = int(work.pendingItem.Int64), work.pendingAttempt.String
		if expired && (op == "provision" || op == "partial") {
			// Record the job deadline before giving up the accepted IDs. A
			// stopped/failed parent can still observe this exact receipt.
			job["runtimeAwaitingReceipt"] = true
			task["configPhase"] = "checkingEC2"
			return record("timeout", "等待云主机详情超时，保留原编号供核对", "TimeOut")
		}
		if !expired && task.string("configCheckAfter") > workerTimestamp(now) {
			return task.string("status"), nil, nil
		}
		if op == "submitting" && step.SentAttempt != "" {
			if step.SentAttempt != call.attempt {
				return "", nil, modelError("云主机在途发送身份已变化")
			}
			row["status"], row["providerPhase"] = "unconfirmed", "unconfirmed"
			if err = saveDocument(ctx, tx, ec2TaskFamily, step.ReceiptID, row); err != nil {
				return "", nil, err
			}
			task["configPhase"] = modelEC2Unconfirmed
			delete(task, "configCheckAfter")
			delete(job, "runtimeAwaitingReceipt")
			return record("fail", "云端是否已创建主机仍待核对，保留原发送记录", "createEC2")
		}
		// Pure reads can be reclaimed. A prepared write which never passed
		// the handoff transaction did not leave the service.
		if err = clearDeploymentAttempt(ctx, tx, *call); err != nil {
			return "", nil, err
		}
	} else if op == "submitting" || step.SentAttempt != "" {
		return "", nil, modelError("已发送的云主机申请缺少原在途记录")
	}
	if stopped && op != "provision" && op != "partial" {
		delete(job, "runtimeAwaitingReceipt")
		return task.string("status"), nil, nil
	}
	if expired {
		row["providerPhase"], row["status"] = "failed", "fail"
		if err = saveDocument(ctx, tx, ec2TaskFamily, step.ReceiptID, row); err != nil {
			return "", nil, err
		}
		return record("timeout", "云主机步骤已超时", "TimeOut")
	}
	switch op {
	case "queued":
		call.item = 0
	case "provision", "partial":
		call.item = 1
	case "agent":
		call.item = 2
	default:
		return "", nil, modelError("云主机步骤阶段无效")
	}
	call.observe = call.item != 0
	call.modelEC2 = &pendingModelEC2{StepType: kind, ReceiptID: step.ReceiptID, Operation: op, profile: row}
	if err = s.prepareDeploymentAttempt(ctx, tx, work, call, call.modelEC2, task, now); err != nil {
		return "", nil, err
	}
	if call.observe {
		task["configPhase"] = "checkingEC2"
		job["runtimeAwaitingReceipt"] = true
	}
	message, logKind := "已受理本环境云主机申请", "createEC2"
	if call.observe {
		message, logKind = "核对原云主机申请的执行结果", "CheckEc2"
	}
	state := task.string("status")
	if !stopped {
		state = "running"
	}
	state, err = finishControlStep(ctx, tx, app, id, task, state, message, logKind, now)
	return state, call, err
}

func (s service) markModelEC2Sent(ctx context.Context, tx *sql.Tx, work runtimeWork, call deploymentStepCall) (bool, error) {
	if _, ok := s.modelEC2Cloud(call.app, call.modelEC2Binding); !ok {
		return false, nil
	}
	step, ok := work.modelEC2Steps[call.task]
	if !ok || step.ReceiptID != call.modelEC2.ReceiptID || step.SentAttempt != "" || call.modelEC2.Operation != "queued" {
		return false, nil
	}
	row, err := readModelEC2Receipt(ctx, tx, work, call.task, step)
	if err != nil || row.string("providerPhase") != "queued" {
		return false, err
	}
	account, err := s.modelEC2Account(ctx, tx, call.app, row)
	if err != nil || modelEC2AccountVersion(account) != call.modelEC2.accountVersion {
		return false, err
	}
	step.SentAttempt = call.attempt
	work.modelEC2Steps[call.task] = step
	row["providerPhase"] = "submitting"
	if err = saveDocument(ctx, tx, ec2TaskFamily, step.ReceiptID, row); err != nil {
		return false, err
	}
	err = s.updateRuntimeWorkInputs(ctx, tx, work, work.inputs)
	return err == nil, err
}

func (s service) allowModelEC2Read(ctx context.Context, call deploymentStepCall, active bool) (bool, error) {
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	entry, err := s.pendingDeploymentReceipt(ctx, tx, call, call.modelEC2.StepType)
	if err != nil || entry == nil {
		return false, err
	}
	if _, ok := s.modelEC2Cloud(call.app, call.modelEC2Binding); !ok {
		return false, nil
	}
	if call.modelEC2.accountVersion != "" {
		step, ok := entry.work.modelEC2Steps[call.task]
		if !ok || step.ReceiptID != call.modelEC2.ReceiptID {
			return false, nil
		}
		row, err := readModelEC2Receipt(ctx, tx, entry.work, call.task, step)
		if err != nil {
			return false, err
		}
		account, err := s.modelEC2Account(ctx, tx, call.app, row)
		if err != nil || modelEC2AccountVersion(account) != call.modelEC2.accountVersion {
			return false, err
		}
	}
	if active {
		run, owned, err := s.controlRun(ctx, tx, call.app, entry.job, true)
		if !owned || err != nil || entry.job.string("status") != "running" || run != nil && terminalJob(run.string("status")) {
			return false, err
		}
	}
	allowed, err := s.canDeployStack(ctx, tx, call.actor, entry.work.action, true)
	if err != nil || !allowed {
		return false, err
	}
	if entry.work.protectedDefaults {
		allowed, err = s.canDecryptDeploymentDefaults(ctx, tx, call.actor)
		if err != nil || !allowed {
			return false, err
		}
	}
	return true, tx.Commit()
}

func (s service) sendModelEC2(ctx context.Context, call deploymentStepCall) error {
	request := call.modelEC2
	scoped, ok := s.modelEC2Cloud(call.app, call.modelEC2Binding)
	if !ok {
		return nil
	}
	netCtx, cancel := context.WithTimeout(ctx, runtimeWriteTimeout)
	defer cancel()
	result := modelComputeResult{state: "not-sent"}
	row := request.profile
	if request.Operation == "agent" {
		nodes, ready, failed, err := s.observeModelEC2Nodes(netCtx, call.app, call.actor, call.job, call.task, row, func(c context.Context) (bool, error) { return s.allowModelEC2Read(c, call, true) })
		if err == nil {
			result.state = "agent"
			result.nodes = nodes
			if ready {
				result.state = "agent-ready"
			} else if failed {
				result.state = "failed"
			}
		}
	} else {
		account, err := scoped.scopedEC2Account(netCtx, call.app, row)
		if account != nil && err == nil {
			request.accountVersion = modelEC2AccountVersion(account)
			if request.Operation == "queued" {
				err = scoped.selectEC2Master(netCtx, row)
			}
			var token string
			if err == nil {
				token, err = scoped.cloudTokenForAccount(netCtx, call.app, account)
			}
			if err == nil {
				switch request.Operation {
				case "queued":
					if allowed, e := s.permitDeploymentWrite(netCtx, call); e == nil && allowed {
						result = scoped.provider.cloudRuntime.submitModelEC2(netCtx, row, token)
						result.masterID, result.masterIP = row.string("masterId"), row.string("masterIp")
					}
				case "provision", "partial":
					if allowed, e := s.allowModelEC2Read(netCtx, call, false); e == nil && allowed {
						result = scoped.provider.cloudRuntime.pollModelEC2(netCtx, row, token)
					}
				}
			}
		}
	}
	persist, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer stop()
	return s.finishModelEC2(persist, call, result, time.Now())
}

func (s service) finishModelEC2(ctx context.Context, call deploymentStepCall, result modelComputeResult, now time.Time) error {
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	request := call.modelEC2
	entry, err := s.pendingDeploymentReceipt(ctx, tx, call, request.StepType)
	if err != nil || entry == nil {
		return err
	}
	work := &entry.work
	step, ok := work.modelEC2Steps[call.task]
	if !ok || step.ReceiptID != request.ReceiptID {
		return modelError("云主机步骤与返回的资源记录不符")
	}
	profile, err := readModelEC2Receipt(ctx, tx, *work, call.task, step)
	if err != nil {
		return err
	}
	site := s.provider.modelEC2Site(call.app)
	if site == nil || site.binding != call.modelEC2Binding {
		return nil
	}
	if call.observe {
		allowed, err := s.canDeployStack(ctx, tx, call.actor, work.action, true)
		if err != nil || !allowed {
			return err
		}
		if work.protectedDefaults {
			if allowed, err = s.canDecryptDeploymentDefaults(ctx, tx, call.actor); err != nil || !allowed {
				return err
			}
		}
	}
	phase := profile.string("providerPhase")
	update := deploymentReceiptProgress{phase: "checkingEC2", state: "running", kind: "CheckEc2", message: "等待本环境云主机执行结果", nextRead: now.Add(modelEC2PollDelay)}
	if !call.observe {
		if step.SentAttempt != "" && step.SentAttempt != call.attempt {
			return nil
		}
		if step.SentAttempt == "" {
			if phase != "queued" {
				return nil
			}
			update.kind, update.message = "createEC2", "本次尚未送达，等待原账号及云连接"
		} else {
			if phase != "submitting" && phase != "unconfirmed" {
				return nil
			}
			if result.masterID != "" {
				profile["masterId"], profile["masterIp"] = result.masterID, result.masterIP
			}
			outcome := result.state
			if len(result.instances) > 0 {
				claimed, err := claimModelComputeIDs(ctx, tx, site, s.parameterEnvironment, *work, step, call.task, profile, result.instances)
				if err != nil {
					return err
				}
				if !claimed {
					outcome = "unconfirmed"
				} else {
					profile["ec2List"] = result.instances
				}
			}
			switch outcome {
			case "provision", "partial":
				profile["providerPhase"], profile["status"] = outcome, "running"
				entry.job["runtimeAwaitingReceipt"] = true
				step.SentAttempt = ""
				if outcome == "partial" {
					profile["status"] = "unconfirmed"
				}
				update.kind, update.message = "createEC2", "已保存云主机申请返回的实例和作业编号"
			case "rejected":
				step.SentAttempt = ""
				profile["providerPhase"], profile["status"] = "rejected", "fail"
				update = deploymentReceiptProgress{phase: "rejected", state: "fail", kind: "createEC2", message: "云端明确拒绝创建主机"}
			default:
				profile["providerPhase"], profile["status"] = "unconfirmed", "unconfirmed"
				update = deploymentReceiptProgress{phase: modelEC2Unconfirmed, state: "fail", kind: "createEC2", message: "云端是否完整创建仍待核对，不重复提交"}
			}
		}
	} else {
		if phase != request.Operation {
			return nil
		}
		if result.instances != nil {
			profile["ec2List"] = result.instances
		}
		if result.nodes != nil {
			profile["agentNodes"] = result.nodes
		}
		if phase == "partial" && (result.state == "ready" || result.state == "failed") {
			profile["providerPhase"], profile["status"] = "unconfirmed", "unconfirmed"
			update = deploymentReceiptProgress{phase: modelEC2Unconfirmed, state: "fail", kind: "CheckEc2", message: "已核对返回的部分实例，尚未确认申请的全部主机"}
		} else {
			switch result.state {
			case "failed", "unconfirmed":
				profile["providerPhase"], profile["status"] = "failed", "fail"
				update = deploymentReceiptProgress{phase: "rejected", state: "fail", kind: "CheckEc2", message: "云主机或登记节点回执未成功"}
			case "ready", "agent-ready":
				hosts, err := modelEC2Hosts(profile)
				if err != nil {
					// Conflicting instance details must never be consumed by a following step.
					profile["providerPhase"], profile["status"] = "failed", "fail"
					update = deploymentReceiptProgress{phase: "rejected", state: "fail", kind: "CheckEc2", message: "云主机返回的实例、名称或地址不一致"}
					break
				}
				if result.state == "ready" {
					if err = saveModelEC2Tenants(ctx, tx, call.app, call.actor, call.job, call.task, profile, step.IsE4x, now); err != nil {
						return err
					}
					profile["modelReportReady"] = true
					profile["status"] = "success"
				}
				if !step.NoMinion && result.state != "agent-ready" {
					profile["providerPhase"] = "agent"
					entry.body["bussinessType"] = "installMinion"
					update.message = "主机已创建，等待本环境登记节点的启动和状态回执"
					if terminalJob(entry.job.string("status")) {
						update.nextRead = time.Time{}
					}
					break
				}
				// A stopped graph can retain its completed inputs for explicit resume.
				// A failed or expired graph keeps the observation without publishing it.
				if entry.job.string("status") == "stop" || !terminalJob(entry.job.string("status")) && !controlTimedOut(entry.task, now) {
					outputs := modelEC2Outputs(step.OutParam, hosts)
					for key, param := range work.inputs {
						if outputs[param.string("name")] != nil || outputs[param.string("key")] != nil {
							delete(work.inputs, key)
						}
					}
					for _, param := range outputs {
						param["mapped"] = true
					}
					maps.Copy(work.inputs, outputs)
				}
				profile["providerPhase"], profile["status"] = "done", "success"
				update = deploymentReceiptProgress{phase: "acknowledged", state: "success", kind: "CheckEc2", message: "云主机步骤完成，主机列表已交给所属作业"}
			case "agent":
				entry.body["bussinessType"] = "checkMinion"
			}
		}
	}
	profile["lastUpdatedDate"] = now.Format(timeFormat)
	if err = saveDocument(ctx, tx, ec2TaskFamily, step.ReceiptID, profile); err != nil {
		return err
	}
	work.modelEC2Steps[call.task] = step
	if err = s.writeControlInputs(ctx, tx, entry.job, work, work.inputs); err != nil {
		return err
	}
	// A provider can acknowledge a read while the local deadline expires.
	// Retain the resource observation, but the graph must not release a successor.
	if !terminalJob(entry.job.string("status")) && controlTimedOut(entry.task, now) && update.state == "success" {
		update.state, update.kind, update.message = "timeout", "TimeOut", "云主机回执到达时步骤已超时"
	}
	if err = storeDeploymentReceipt(ctx, tx, call, entry, update, now, true); err != nil {
		return err
	}
	return tx.Commit()
}
