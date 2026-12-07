package legacyappmodel

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

type basementRun struct {
	s                service
	ctx              context.Context
	tx               *sql.Tx
	app, id          string
	job, task, group document
	now              time.Time
	work             runtimeWork
	step             admittedBasementStep
	req              basementRequest
}

func (s service) advanceModelBasement(ctx context.Context, tx *sql.Tx, app, id string, job, task, group document, now time.Time) (string, error) {
	work, found, err := s.readRuntimeWork(ctx, tx, job.string("jobId"), app)
	if err != nil {
		return "", err
	}
	step, ok := work.basementSteps[id]
	if !found || !ok || work.actor != job.string("createBy") || work.basementBinding != modelBasementBinding(s.parameterEnvironment, app) || !supportsBasement(deploymentDriver(job)) || !modelTaskMember(job, id, "installBasement") {
		return finishControlStep(ctx, tx, app, id, task, "fail", "基础组件步骤缺少当前环境的受理记录", "checkInput", now)
	}
	b := basementRun{s: s, ctx: ctx, tx: tx, app: app, id: id, job: job, task: task, group: group, now: now, work: work, step: step}
	if step.Disabled {
		if task.string("status") == "success" {
			return "success", nil
		}
		return finishControlStep(ctx, tx, app, id, task, "success", "受理时基础组件步骤已禁用", "endLog", now)
	}
	if step.Result != "" {
		if step.Result == task.string("status") {
			return step.Result, nil
		}
		return b.saveTask(step.Result, "已读取本次基础组件的终态")
	}
	if work.pendingTask.Valid {
		if work.pendingTask.String != id {
			return "running", nil
		}
		return b.resume(false)
	}
	if terminalJob(job.string("status")) || task.string("status") == "stop" || task.string("status") == "fail" || task.string("status") == "timeout" {
		return task.string("status"), nil
	}
	return b.admit()
}

func (s service) closeBasementPending(ctx context.Context, tx *sql.Tx, work runtimeWork, id string, job document, now time.Time) (string, error) {
	task, err := readResourceJobTask(ctx, tx, work.appID, work.jobID, id)
	if err != nil {
		return "", err
	}
	if task.string("taskType") != "installBasement" || !modelTaskMember(job, id, "installBasement") {
		return "", nil
	}
	b := basementRun{s: s, ctx: ctx, tx: tx, app: work.appID, id: id, job: job, task: task, now: now, work: work, step: work.basementSteps[id]}
	return b.resume(true)
}

func (b *basementRun) order() ModelBasementOrder {
	start := b.now
	if at, err := time.ParseInLocation(timeFormat, b.task.string("startDate"), b.now.Location()); err == nil && at.Before(start) {
		start = at
	}
	timeout := modelInstallDuration(modelInstallSpec{Timeout: b.step.Spec.Timeout}, b.job)
	return ModelBasementOrder{Project: b.s.parameterEnvironment, App: b.app, Actor: b.work.actor, Action: b.work.action, ModelJob: b.work.jobID, ModelTask: b.id,
		Role: b.step.Spec.Role, Deadline: start.Add(timeout).UTC(), Config: b.step.Spec.Config}
}

func (b *basementRun) admit() (string, error) {
	b.req.Order = b.order()
	if !b.now.Before(b.req.Order.Deadline) {
		return b.finish("timeout", "基础组件安装已超时")
	}
	ok, err := b.s.canInstallBasement(b.ctx, b.tx, b.req.Order, true)
	if err != nil {
		return "", err
	}
	if !ok {
		return b.finish("fail", "原操作账号无权安装当前环境的基础组件")
	}
	spec, hosts, err := b.s.resolveBasementStep(b.ctx, b.tx, b.app, b.job, b.group, b.work, b.step.Spec)
	if err != nil {
		if installBusinessFailure(err) {
			return b.finish("fail", err.Error())
		}
		return "", err
	}
	b.req.Order.Config = spec.Config
	b.req.Hosts = hosts
	seen := make(map[string]bool)
	var firstFailure string
	for _, h := range hosts {
		name := h.string("hostName")
		if seen[name] {
			continue
		}
		seen[name] = true
		t := ModelBasementTarget{ID: ModelBasementTargetPrefix + b.id + "-" + uuid(), Name: name, Address: h.string("ip")}
		if _, err = b.tx.ExecContext(b.ctx, "SAVEPOINT basement_target"); err != nil {
			return "", err
		}
		bound, e := b.s.iacInstallMinion.Basement.Admit(b.ctx, b.tx, b.req.Order, t)
		if e != nil {
			if !installBusinessFailure(e) {
				return "", e
			}
			if _, err = b.tx.ExecContext(b.ctx, "ROLLBACK TO SAVEPOINT basement_target"); err != nil {
				return "", err
			}
			if firstFailure == "" {
				firstFailure = e.Error()
			}
			if err = b.hostLog(t, "fail", "installRefused", e.Error()); err != nil {
				return "", err
			}
		} else {
			if bound.ID != t.ID || bound.Name != t.Name || bound.Address != t.Address || bound.NodeID == "" || bound.Binding == "" {
				return "", errors.New("基础组件执行器返回了未绑定的节点")
			}
			b.req.Targets = append(b.req.Targets, bound)
			if bound.InitiallyHealthy {
				err = b.hostLog(bound, "success", "healthy", "已确认本环境登记节点健康")
			} else if bound.Existing {
				err = b.hostLog(bound, "running", "waiting_health", "等待现有角色的当期健康回执")
			} else {
				err = b.hostLog(bound, "running", "queued", "本节点的固定安装已受理")
			}
			if err != nil {
				return "", err
			}
		}
		if _, err = b.tx.ExecContext(b.ctx, "RELEASE SAVEPOINT basement_target"); err != nil {
			return "", err
		}
	}
	b.task["hostInfos"] = basementHostIdentities(hosts)
	if firstFailure != "" {
		if err = b.expireTargets(); err != nil {
			return "", err
		}
		return b.finish("fail", firstFailure)
	}
	attempt, err := b.req.fingerprint()
	if err != nil {
		return "", err
	}
	call := deploymentStepCall{app: b.app, job: b.work.jobID, actor: b.work.actor, binding: b.work.binding, task: b.id, attempt: attempt}
	sealed, err := b.s.sealDeploymentRequest(b.ctx, b.tx, b.work, call, b.req)
	if err != nil {
		return "", err
	}
	res, err := b.tx.ExecContext(b.ctx, `UPDATE liveops_appmodel_runtime_work SET pending_task=$5,pending_item=0,pending_attempt=$6,pending_request=$7
 WHERE job_id=$1 AND app_id=$2 AND actor=$3 AND binding=$4 AND pending_task IS NULL`, b.work.jobID, b.app, b.work.actor, b.work.binding, b.id, attempt, sealed)
	if err = requireRuntimeWorkRow(res, err); err != nil {
		return "", err
	}
	b.work.pendingTask = sql.NullString{String: b.id, Valid: true}
	b.work.pendingAttempt = sql.NullString{String: attempt, Valid: true}
	b.job["runtimeAwaitingReceipt"] = true
	b.task["configPhase"] = "basement-await"
	return b.observe()
}

func (b *basementRun) resume(revoked bool) (string, error) {
	r, err := b.s.readBasementRequest(b.ctx, b.tx, b.work, b.id)
	if err != nil {
		return "", err
	}
	b.req = r
	allowed, err := b.s.canInstallBasement(b.ctx, b.tx, r.Order, true)
	if err != nil {
		return "", err
	}
	state, message := "", ""
	switch {
	case !b.now.Before(r.Order.Deadline):
		state, message = "timeout", "基础组件等待安装或当前健康回执超时"
	case revoked || !allowed:
		state, message = "fail", "原有环境、应用或动作授权已撤销"
	case b.job.string("status") == "fail" || b.task.string("status") == "fail":
		state, message = "fail", "所属部署已终止"
	case b.job.string("status") == "stop" || b.task.string("status") == "stop":
		return "stop", nil
	default:
		return b.observe()
	}
	if err = b.expireTargets(); err != nil {
		return "", err
	}
	for _, t := range r.Targets {
		if err = b.hostTerminalUnlessHealthy(t, state, message); err != nil {
			return "", err
		}
	}
	return b.finish(state, message)
}

func (b *basementRun) observe() (string, error) {
	allHealthy := true
	var failure, state string
	for _, t := range b.req.Targets {
		phase, err := b.s.iacInstallMinion.Basement.Observe(b.ctx, b.tx, b.req.Order, t)
		var message string
		if err != nil {
			if !installBusinessFailure(err) {
				return "", err
			}
			phase, message = "failed", err.Error()
		}
		status := "running"
		switch phase {
		case "healthy":
			status, message = "success", "已确认本节点和角色的当前健康回执"
		case "queued":
			message = "本节点的固定安装已受理"
		case "leased":
			message = "监督器已领取本次安装"
		case "waiting_health":
			message = "等待当前进程及所需父连接的健康回执"
		case "failed", "invalid_binding":
			status = "fail"
			if message == "" {
				message = "本节点安装失败或原登记已发生变化"
			}
		case "expired":
			status, message = "timeout", "本节点的安装或领取已过期"
		default:
			return "", errors.New("无法识别基础组件执行器的状态")
		}
		if status != "success" {
			allHealthy = false
		}
		if (status == "fail" || status == "timeout") && failure == "" {
			state, failure = status, message
		}
		if err = b.hostLog(t, status, phase, message); err != nil {
			return "", err
		}
	}
	if failure != "" {
		if err := b.expireTargets(); err != nil {
			return "", err
		}
		return b.finish(state, failure)
	}
	if !allHealthy {
		return b.saveTask("running", "等待本组节点确认健康")
	}
	if b.req.Order.Role == "agent" {
		if _, err := b.tx.ExecContext(b.ctx, "SAVEPOINT basement_report"); err != nil {
			return "", err
		}
		err := b.s.iacInstallMinion.Basement.Report(b.ctx, b.tx, b.req.Order, b.req.Targets)
		if err != nil {
			if !installBusinessFailure(err) {
				return "", err
			}
			if _, e := b.tx.ExecContext(b.ctx, "ROLLBACK TO SAVEPOINT basement_report"); e != nil {
				return "", e
			}
			for _, t := range b.req.Targets {
				if e := b.hostLog(t, "success", "reportRefused", "节点已健康，资产上报失败："+err.Error()); e != nil {
					return "", e
				}
			}
			return b.finish("fail", err.Error())
		}
		if _, err = b.tx.ExecContext(b.ctx, "RELEASE SAVEPOINT basement_report"); err != nil {
			return "", err
		}
		if output := b.step.Spec.Output; output != "" {
			b.work.publishBasementHosts(b.work.inputs, output, b.req.Hosts)
		}
	}
	return b.finish("success", "本组基础组件已就绪")
}

func (b *basementRun) expireTargets() error {
	for _, t := range b.req.Targets {
		if !t.Existing && !t.InitiallyHealthy {
			if err := b.s.iacInstallMinion.Basement.Expire(b.ctx, b.tx, b.req.Order, t); err != nil {
				return err
			}
		}
	}
	return nil
}

func (b *basementRun) finish(state, message string) (string, error) {
	b.step.Result = state
	b.work.basementSteps[b.id] = b.step
	if err := b.s.writeControlInputs(b.ctx, b.tx, b.job, &b.work, b.work.inputs); err != nil {
		return "", err
	}
	if b.work.pendingTask.Valid {
		call := deploymentStepCall{app: b.app, job: b.work.jobID, actor: b.work.actor, binding: b.work.binding, task: b.id, attempt: b.work.pendingAttempt.String}
		if err := clearDeploymentAttempt(b.ctx, b.tx, call); err != nil {
			return "", err
		}
		delete(b.job, "runtimeAwaitingReceipt")
	}
	switch state {
	case "success":
		b.task["configPhase"] = "verified"
	case "timeout":
		b.task["configPhase"] = "expired"
	default:
		b.task["configPhase"] = "rejected"
	}
	if b.task.string("status") == "stop" {
		state = "stop"
	}
	if len(b.req.Hosts) == 0 {
		return finishControlStep(b.ctx, b.tx, b.app, b.id, b.task, state, message, "checkInput", b.now)
	}
	return b.saveTask(state, message)
}
