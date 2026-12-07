package legacyappmodel

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"liveops/internal/legacyobject"
)

const CSBStackReceiptSchema = `CREATE TABLE liveops_appmodel_csb_stack_receipt (
 job_id text NOT NULL REFERENCES liveops_appmodel_runtime_work(job_id) ON DELETE CASCADE,
 task_id text NOT NULL, app_id text NOT NULL, stack_name text NOT NULL,
 scope text NOT NULL, binding text NOT NULL, attempt text NOT NULL,
 state text NOT NULL CHECK (state IN ('sending','unknown','accepted','success','fail','rejected')),
 remote_id text, provider_status text, observation text,
 sent_at timestamptz NOT NULL DEFAULT clock_timestamp(), observed_at timestamptz,
 PRIMARY KEY(job_id,task_id),
 CHECK ((state IN ('accepted','success','fail')) = (remote_id IS NOT NULL)),
 CHECK (remote_id IS NULL OR remote_id <> ''),
 CHECK (observation IS NULL OR state='accepted')
);
CREATE UNIQUE INDEX liveops_csb_stack_active ON liveops_appmodel_csb_stack_receipt(app_id,stack_name)
 WHERE state IN ('sending','unknown','accepted');
CREATE UNIQUE INDEX liveops_csb_stack_remote_id ON liveops_appmodel_csb_stack_receipt(scope,remote_id)
 WHERE remote_id IS NOT NULL;`

const csbPollDelay = 5 * time.Second

// Input and Name are sealed with the job, task, item and attempt. Only a
// committed provider receipt can supply remoteID for a subsequent query.
type pendingStackDeployment struct {
	ReceiptScope          string        `json:"receiptScope,omitempty"`
	Input                 CSBStackInput `json:"input"`
	Name                  string        `json:"name"`
	remoteID, observation string
	ecsHosts              []ECSHost
	ecsNodes              []resourceAgentNode
	recoverECS            bool
	eksReceipt            eksSiteReceipt
	recoverComponent      bool
	knownServices         map[string]string
}

type stackReceiptRow struct {
	state, remoteID, status, observation string
}

func (s service) reserveCSBStack(ctx context.Context, tx *sql.Tx, call deploymentStepCall) (bool, error) {
	scope := s.stackHistoryScope(call)
	if scope == "" || call.stack.Name == "" {
		return false, nil
	}
	// The row and the transition from preparing to sending commit together.
	// A stopped preparation has never reserved or contacted a stack.
	res, err := tx.ExecContext(ctx, `INSERT INTO liveops_appmodel_csb_stack_receipt
 (job_id,task_id,app_id,stack_name,scope,binding,attempt,state)
 VALUES($1,$2,$3,$4,$5,$6,$7,'sending') ON CONFLICT DO NOTHING`,
		call.job, call.task, call.app, s.stackRowName(call), scope, call.stackBinding, call.attempt)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err == nil && n == 1 && scopedStackKind(call.stack.Input.stepType()) {
		return s.holdStackKey(ctx, tx, call, s.physicalStackKey(call))
	}
	return n == 1, err
}

func (s service) stackReceipt(ctx context.Context, tx *sql.Tx, call deploymentStepCall) (stackReceiptRow, bool, error) {
	var r stackReceiptRow
	err := tx.QueryRowContext(ctx, `SELECT state,coalesce(remote_id,''),coalesce(provider_status,''),coalesce(observation,'')
 FROM liveops_appmodel_csb_stack_receipt WHERE job_id=$1 AND task_id=$2 AND app_id=$3 AND attempt=$4
 AND binding=$5 AND scope=$6 AND stack_name=$7`, call.job, call.task, call.app, call.attempt,
		call.stackBinding, s.stackHistoryScope(call), s.stackRowName(call)).Scan(&r.state, &r.remoteID, &r.status, &r.observation)
	if errors.Is(err, sql.ErrNoRows) {
		return r, false, nil
	}
	return r, err == nil, err
}

func (s service) claimCSBStack(ctx context.Context, tx *sql.Tx, app, id string, job, task, run document, now time.Time) (string, *deploymentStepCall, error) {
	record := func(state, message, kind string) (string, *deploymentStepCall, error) {
		if terminalJob(job.string("status")) {
			state = task.string("status")
		}
		state, err := finishControlStep(ctx, tx, app, id, task, state, message, kind, now)
		return state, nil, err
	}
	work, found, err := s.readRuntimeWork(ctx, tx, job.string("jobId"), app)
	if err != nil {
		return "", nil, err
	}
	step, owned := work.stackSteps[id]
	kind := task.string("taskType")
	scoped := scopedStackKind(kind)
	label := stackStepLabel(kind)
	if scoped && found && owned && step.Disabled && work.actor == job.string("createBy") && scopedStackMember(work, job, id, kind) {
		if task.string("status") == "success" {
			return "success", nil, nil
		}
		return record("success", "受理时"+label+"步骤已禁用", "endLog")
	}
	binding := work.bindingForStack(kind)
	if !found || !owned || !stackPlugin(deploymentDriver(job)) || step.Input.stepType() != kind || work.actor != job.string("createBy") || binding == "" ||
		scoped && !scopedStackMember(work, job, id, kind) {
		return record("fail", "资源栈步骤缺少原作业的受理记录", "analysisTemplate")
	}
	if scoped && step.Result != "" && work.pendingTask.String != id && step.DeferredOutputs == nil {
		if step.Result == task.string("status") {
			return step.Result, nil, nil
		}
		return record(step.Result, "已核对原"+label+"步骤的最终结果", "endLog")
	}
	if scoped && step.Deadline == "" && !terminalJob(job.string("status")) {
		seconds := step.Timeout
		if seconds <= 0 {
			seconds = originalControlTimeout
		}
		step.Deadline = now.Add(time.Duration(seconds) * time.Second).UTC().Format(time.RFC3339Nano)
		if err := s.saveStackStep(ctx, tx, work, id, step); err != nil {
			return "", nil, err
		}
	}
	if scoped && !work.pendingTask.Valid && step.Result == "" && step.deadlineElapsed(now) {
		step.Result = "timeout"
		if err := s.saveStackStep(ctx, tx, work, id, step); err != nil {
			return "", nil, err
		}
		return record("timeout", label+"步骤在提交前超时", "TimeOut")
	}
	siteReady := s.stackBindingCurrent(app, binding, kind)
	if m := step.Input.ECS; m != nil && m.Site != "" {
		_, ok := s.currentECSSite(app, work, m)
		siteReady = siteReady && ok
	}
	if m := step.Input.EKS; m != nil && m.Site != "" {
		_, ok := s.currentEKSSite(app, work, m)
		siteReady = siteReady && ok
	}
	if m := step.Input.Component; m != nil && m.Target != "" {
		site := s.provider.preparedComponentSite(app, m)
		siteReady = siteReady && site != nil && site.matches(m) && work.componentAdmitted(m)
	}
	if kind == ecrStepType && step.Input.ECR.Repository != nil {
		siteReady = siteReady && s.provider.ECRReceiptScope(app, *step.Input.ECR.Repository) != ""
	}
	if scoped && work.pendingTask.String == id && step.Result == "" && step.deadlineElapsed(now) && !siteReady {
		return s.expireUnboundStack(ctx, tx, app, id, work, step, job, task, now)
	}
	if !siteReady {
		return record("running", "等待本环境恢复受理时的"+label+"登记", "checkJob")
	}
	canDeploy, err := s.canDeployStack(ctx, tx, work.actor, work.action, false)
	if err != nil {
		return "", nil, err
	}
	if !canDeploy {
		if scoped {
			_, err := s.revokeScopedStack(ctx, tx, app, kind, job, now)
			return "fail", nil, err
		}
		return record("running", "等待原账号恢复本环境的资源栈部署权限", "checkJob")
	}
	if kind == ecrStepType && step.Input.ECR.Repository != nil || kind == componentStepType && step.Input.Component.Target != "" || kind == eksStepType && step.Input.EKS.Site != "" || kind == ecsStepType && step.Input.ECS.Site != "" {
		allowed, err := s.checkResourceFunctionReads(ctx, tx, work, kind, step.Input.FunctionReads)
		if err != nil {
			return "", nil, err
		}
		if !allowed {
			return record("running", "等待原账号恢复"+label+"步骤引用的配置读取权限", "checkJob")
		}
	}
	if step.ELBResolved != nil && kind == cloudELBStep {
		ok, err := s.checkResourceFunctionReads(ctx, tx, work, kind, step.ELBResolved.FunctionReads)
		if err != nil {
			return "", nil, err
		}
		if !ok {
			return record("running", "等待原账号恢复负载均衡部署函数的读取权限", "checkJob")
		}
	}
	if scoped && step.Result == "success" && step.DeferredOutputs != nil {
		if terminalJob(job.string("status")) {
			return task.string("status"), nil, nil
		}
		if kind == eksStepType {
			if err := s.publishEKSCluster(ctx, tx, &work, step, step.DeferredOutputs); err != nil {
				return "", nil, err
			}
		} else if kind == ecrStepType {
			if err := work.publishAcceptedECR(step); err != nil {
				return "", nil, err
			}
		} else {
			work.publishXACOutputs(work.inputs, step.DeferredOutputs)
		}
		step.DeferredOutputs = nil
		work.stackSteps[id] = step
		if err := s.writeControlInputs(ctx, tx, job, &work, work.inputs); err != nil {
			return "", nil, err
		}
		return record("success", "已确认"+label+"完成并交付作业输出", "taskSuccess")
	}
	call := &deploymentStepCall{app: app, job: work.jobID, task: id, actor: work.actor, binding: work.binding, stackBinding: binding, stack: &pendingStackDeployment{Input: step.Input}}
	if work.pendingTask.Valid {
		if work.pendingTask.String != id || !work.pendingItem.Valid || work.pendingItem.Int64 != 0 {
			return record("running", "资源栈步骤与在途尝试不一致", "checkJob")
		}
		call.attempt = work.pendingAttempt.String
		raw, err := legacyobject.OpenWorkInput(ctx, tx, s.credentialKey, work.requestBinding(id, 0, call.attempt), work.pendingRequest)
		if err != nil || json.Unmarshal([]byte(raw), call.stack) != nil || call.stack.Name == "" || call.stack.Input.stepType() != task.string("taskType") {
			return record("running", "资源栈的原请求无法核对", "checkJob")
		}
		if kind == ecsStepType && s.ecsCallSite(*call) == nil {
			return record("running", "等待恢复原云主机执行站点", "checkJob")
		}
		if kind == componentStepType && !s.currentComponentCall(*call) {
			return record("running", "等待恢复原容器组件执行目标", "checkJob")
		}
		row, sent, err := s.stackReceipt(ctx, tx, *call)
		if err != nil {
			return "", nil, err
		}
		expired := !terminalJob(job.string("status")) && controlTimedOut(task, now)
		if (kind == ecrStepType || kind == componentStepType || kind == eksStepType || kind == ecsStepType) && step.Result == "fail" && !terminalJob(job.string("status")) {
			return record("fail", label+"查询已被明确拒绝", "taskFail")
		}
		if scoped {
			expired = step.deadlineElapsed(now) && step.Result != "timeout" && step.Result != "fail"
			if step.Result == "fail" && row.remoteID == "" && kind != eksStepType && kind != ecsStepType {
				return "fail", nil, nil
			}
		}
		if !expired && task.string("configCheckAfter") > workerTimestamp(now) {
			return task.string("status"), nil, nil
		}
		if !sent {
			if err := clearDeploymentAttempt(ctx, tx, *call); err != nil {
				return "", nil, err
			}
			task["configPhase"] = "ready"
			delete(task, "configCheckAfter")
			delete(job, "runtimeAwaitingReceipt")
			if expired {
				if scoped {
					step.Result = "timeout"
					if err := s.saveStackStep(ctx, tx, work, id, step); err != nil {
						return "", nil, err
					}
				}
				return record("timeout", label+"在提交前超时", "TimeOut")
			}
			return record("running", "前次准备未发送，等待重新领取", "deploy")
		}
		if expired {
			if scoped {
				step.Result = "timeout"
				if err := s.saveStackStep(ctx, tx, work, id, step); err != nil {
					return "", nil, err
				}
			}
			// A local deadline stops the graph. Only a real provider terminal
			// receipt can release the stack for another modifying request.
			task["configPhase"] = "expired"
			if row.remoteID == "" && kind != eksStepType && kind != ecsStepType {
				delete(job, "runtimeAwaitingReceipt")
			}
			return record("timeout", label+"步骤超时，已提交的请求仍待核对", "TimeOut")
		}
		if kind == eksStepType {
			return s.claimEKSObservation(ctx, tx, call, work, step, task, now)
		}
		if row.remoteID == "" && (kind == ecsStepType || kind == componentStepType && s.provider.preparedComponentSite(app, step.Input.Component).kube != nil) {
			owns, err := s.ownsStackKey(ctx, tx, *call, s.physicalStackKey(*call))
			if err != nil || !owns {
				return "", nil, err
			}
			task["configCheckAfter"] = workerTimestamp(now.Add(runtimeWriteTimeout + csbPollDelay))
			if err := saveDocument(ctx, tx, taskFamily, id, task); err != nil {
				return "", nil, err
			}
			call.stack.recoverComponent = kind == componentStepType
			call.stack.recoverECS = kind == ecsStepType
			return "running", call, nil
		}
		if row.remoteID == "" {
			task["configPhase"], task["configCheckAfter"] = "unconfirmed", workerTimestamp(now.Add(runtimeConfirmDelay))
			if terminalJob(job.string("status")) {
				delete(job, "runtimeAwaitingReceipt")
			}
			return record("running", label+"创建结果未确认，缺少可查询的编号", "checkJob")
		}
		if scoped {
			ok, err := s.ownsStackKey(ctx, tx, *call, s.stackRemoteKey(*call, row.remoteID))
			if err != nil {
				return "", nil, err
			}
			if !ok {
				return record("fail", label+"回执编号不属于本次受理", "taskFail")
			}
		}
		call.stack.ecsHosts, call.stack.ecsNodes = step.ECSHosts, step.ECSNodes
		call.stack.knownServices = step.ComponentServices
		call.stack.remoteID, call.stack.observation, call.observe = row.remoteID, uuid(), true
		res, err := tx.ExecContext(ctx, `UPDATE liveops_appmodel_csb_stack_receipt SET observation=$4
 WHERE job_id=$1 AND task_id=$2 AND attempt=$3 AND state='accepted'`, call.job, id, call.attempt, call.stack.observation)
		if err = requireRuntimeWorkRow(res, err); err != nil {
			return "", nil, err
		}
		task["configCheckAfter"] = workerTimestamp(now.Add(runtimeWriteTimeout + csbPollDelay))
		if err = saveDocument(ctx, tx, taskFamily, id, task); err != nil {
			return "", nil, err
		}
		return "running", call, nil
	}
	if terminalJob(job.string("status")) {
		return job.string("status"), nil, nil
	}
	switch step.Result {
	case "success":
		return record("success", "资源栈部署已确认完成", "taskSuccess")
	case "fail", "timeout":
		return record(step.Result, "原资源栈步骤已结束", "taskFail")
	}
	if !scoped && controlTimedOut(task, now) {
		return record("timeout", label+"在提交前超时", "TimeOut")
	}
	input, name, err := s.resolveOwnedStackInput(ctx, tx, app, id, job, run, work, step)
	if err != nil {
		var invalid modelError
		if errors.As(err, &invalid) || errors.Is(err, errCSBStackTarget) {
			return record("fail", label+"输入、应用或执行目标登记不匹配", "analysisTemplate")
		}
		return "", nil, err
	}
	call.stack.Input, call.stack.Name = input, name
	if m := input.ECS; m != nil {
		site, ok := s.currentECSSite(app, work, m)
		if !ok {
			return record("fail", "受理的云主机站点已撤销", "taskFail")
		}
		call.stack.ReceiptScope = site.scope()
	}
	if m := input.EKS; m != nil {
		site, ok := s.currentEKSSite(app, work, m)
		if !ok {
			return record("fail", "受理的建群范围已撤销", "taskFail")
		}
		call.stack.ReceiptScope = site.clusterScope(m.Plan)
	}
	if m := input.Component; m != nil {
		if site := s.provider.preparedComponentSite(app, m); site != nil {
			call.stack.ReceiptScope = site.scope(m)
		}
		if call.stack.ReceiptScope == "" {
			return record("fail", "容器组件执行目标已撤销", "taskFail")
		}
	}
	if input.ECR != nil {
		call.stack.ReceiptScope = s.provider.ECRReceiptScope(app, *input.ECR.Repository)
		if call.stack.ReceiptScope == "" {
			return record("fail", "镜像仓库云范围已撤销", "taskFail")
		}
	}
	var busy bool
	if scoped {
		err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM liveops_elb_resource_owner WHERE resource_key=$1)", s.physicalStackKey(*call)).Scan(&busy)
	} else {
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM liveops_appmodel_csb_stack_receipt
 WHERE app_id=$1 AND stack_name=$2 AND state IN ('sending','unknown','accepted'))`, app, name).Scan(&busy)
	}
	if err != nil {
		return "", nil, err
	}
	if busy {
		return record("running", "等待同一"+label+"的上一次请求得到确认", "waitingLastDeploy")
	}
	if err := s.prepareDeploymentAttempt(ctx, tx, work, call, call.stack, task, now); err != nil {
		return "", nil, err
	}
	state, err := finishControlStep(ctx, tx, app, id, task, "running", "已准备"+label+"部署", "deploy", now)
	return state, call, err
}

func (s service) sendCSBStack(ctx context.Context, call deploymentStepCall) error {
	if call.stack.Input.ECS != nil {
		return s.sendECS(ctx, call)
	}
	if call.stack.Input.EKS != nil {
		return s.sendEKS(ctx, call)
	}
	netCtx, cancel := context.WithTimeout(ctx, runtimeWriteTimeout)
	var result CSBStackReceipt
	if call.stack.Input.Component != nil {
		result = s.sendComponent(netCtx, call)
	} else if spec := call.stack.Input.ECR; spec != nil && spec.Repository != nil {
		if call.observe {
			result, _ = s.provider.queryECR(netCtx, call.app, call.stackBinding, call.actor, call.stack.remoteID, *spec.Repository)
		} else {
			result, _ = s.provider.submitECR(netCtx, call.app, call.stackBinding, call.actor, call.attempt, *spec.Repository, func(ctx context.Context) (bool, error) { return s.permitDeploymentWrite(ctx, call) })
		}
	} else if xac := call.stack.Input.XAC; xac != nil {
		if call.observe {
			result, _ = s.provider.queryXAC(netCtx, call.app, call.stackBinding, call.actor, call.stack.remoteID, *xac)
		} else {
			result, _ = s.provider.submitXAC(netCtx, call.app, call.stackBinding, call.actor, *xac, func(ctx context.Context) (bool, error) { return s.permitDeploymentWrite(ctx, call) }, call.attempt)
		}
	} else if call.observe {
		result, _ = s.provider.CheckCSBStack(netCtx, call.app, call.stackBinding, call.actor, call.stack.remoteID, call.stack.Input)
	} else {
		var err error
		result, err = s.provider.SubmitCSBStack(netCtx, call.app, call.stackBinding, call.actor, call.stack.Input,
			func(ctx context.Context) (bool, error) { return s.permitDeploymentWrite(ctx, call) })
		if errors.Is(err, errResourceNodeSelection) {
			result.Outcome = csbNodeChanged
		}
	}
	cancel()
	persist, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer stop()
	return s.finishCSBStack(persist, call, result, time.Now())
}

func applyStackOutputs(inputs map[string]document, outputs map[string]any) {
	for key, existing := range inputs {
		if _, shadowed := outputs[existing.string("name")]; shadowed {
			delete(inputs, key)
		}
	}
	for key, value := range outputs {
		inputs[key] = document{"key": key, "type": "string", "value": value, "mapped": true}
	}
}

func (s service) finishCSBStack(ctx context.Context, call deploymentStepCall, result CSBStackReceipt, now time.Time) error {
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	entry, err := s.pendingDeploymentReceipt(ctx, tx, call, call.stack.Input.stepType())
	if err != nil || entry == nil {
		return err
	}
	// Keep the ID of a modifying request already handed off. Publishing a
	// query result and its downstream outputs requires the current grant.
	kind := call.stack.Input.stepType()
	scoped := scopedStackKind(kind)
	if call.observe {
		if scoped {
			if kind == componentStepType && !s.currentComponentCall(call) {
				return nil
			}
			if kind == ecrStepType && !s.currentECRCall(call) {
				return nil
			}
			if !scopedStackMember(entry.work, entry.job, call.task, kind) {
				return nil
			}
			executing := !terminalJob(entry.job.string("status"))
			run, graph, err := s.controlRun(ctx, tx, call.app, entry.job, executing)
			if err != nil || !graph || executing && run != nil && terminalJob(run.string("status")) {
				return err
			}
		}
		allowed, err := s.canDeployStack(ctx, tx, call.actor, entry.work.action, true)
		if err != nil || !allowed {
			return err
		}
		if kind == cloudELBStep || kind == ecrStepType || kind == componentStepType {
			allowed, err = s.checkResourceFunctionReads(ctx, tx, entry.work, kind, call.stack.Input.FunctionReads)
			if err != nil || !allowed {
				return err
			}
		}
		if entry.work.protectedDefaults {
			allowed, err = s.canDecryptDeploymentDefaults(ctx, tx, call.actor)
			if err != nil || !allowed {
				return err
			}
		}
	}
	row, sent, err := s.stackReceipt(ctx, tx, call)
	if err != nil {
		return err
	}
	isXAC := call.stack.Input.XAC != nil
	if !sent {
		if !call.observe && (isXAC || kind == ecsStepType) && result.Outcome == CSBStackRejected && entry.task.string("configPhase") == "preparing" {
			step := entry.work.stackSteps[call.task]
			step.Result = "fail"
			if err := s.saveStackStep(ctx, tx, entry.work, call.task, step); err != nil {
				return err
			}
			update := deploymentReceiptProgress{phase: "rejected", state: "fail", kind: "taskFail", message: stackStepLabel(kind) + "已明确拒绝请求校验"}
			if err := storeDeploymentReceipt(ctx, tx, call, entry, update, now, false); err != nil {
				return err
			}
			return tx.Commit()
		}
		if call.observe || (result.Outcome != CSBStackNotSent && result.Outcome != csbNodeChanged) || entry.task.string("configPhase") != "preparing" {
			return nil
		}
		update := deploymentReceiptProgress{phase: "ready", state: "running", kind: "deploy", message: "本次未提交，等待重新核验资源栈与原账号权限"}
		if result.Outcome == csbNodeChanged {
			step := entry.work.stackSteps[call.task]
			step.Result = "fail"
			entry.work.stackSteps[call.task] = step
			if err := s.updateRuntimeWorkInputs(ctx, tx, entry.work, entry.work.inputs); err != nil {
				return err
			}
			update = deploymentReceiptProgress{phase: "rejected", state: "fail", kind: "taskFail", message: "提交前登记的 ELB 后端主机已变化，请核对目录后重新部署"}
		}
		if err := storeDeploymentReceipt(ctx, tx, call, entry, update, now, false); err != nil {
			return err
		}
		return tx.Commit()
	}
	if call.observe && (row.remoteID != call.stack.remoteID || row.observation != call.stack.observation) ||
		!call.observe && row.remoteID != "" {
		return nil
	}
	update := deploymentReceiptProgress{phase: "unconfirmed", state: "running", kind: "checkJob", message: "资源栈创建结果待核对", nextRead: now.Add(csbPollDelay)}
	if kind == componentStepType {
		entry.body["componentName"] = call.stack.Name
	} else if kind == ecrStepType {
		entry.body["repoName"] = call.stack.Name
	} else {
		entry.body["stackName"] = call.stack.Name
	}
	if row.remoteID != "" {
		update.phase, update.message = "accepted", "等待已受理资源栈的状态回执"
		entry.body[call.stack.Input.receiptField()] = row.remoteID
	}
	if !call.observe && result.Outcome == CSBStackAccepted {
		var other bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM liveops_appmodel_csb_stack_receipt
 WHERE scope=$1 AND remote_id=$2 AND (job_id,task_id)<>($3,$4))`, s.stackHistoryScope(call), result.ID, call.job, call.task).Scan(&other); err != nil {
			return err
		}
		idValid := validCSBStackReceiptID(result.ID)
		if kind == componentStepType {
			idValid = validXACReceiptID(result.ID)
		} else if isXAC {
			idValid = validXACReceiptID(result.ID)
		} else if kind == ecsStepType {
			site := s.ecsCallSite(call)
			idValid = site != nil && site.validRemoteID(result.ID, call.stack.Input.ECS.Plan.AdminPass, call.attempt)
		} else if kind == ecrStepType {
			idValid = validECRID(result.ID)
		}
		if scoped && !other && idValid {
			ok, err := s.holdStackKey(ctx, tx, call, s.stackRemoteKey(call, result.ID))
			if err != nil {
				return err
			}
			other = !ok
		}
		if other || !idValid {
			result.Outcome = CSBStackUnknown
		}
	}
	step, owned := entry.work.stackSteps[call.task]
	if !owned {
		return modelError("资源栈回执缺少受理步骤")
	}
	switch {
	case !call.observe && result.Outcome == CSBStackAccepted:
		row.state, row.remoteID = "accepted", result.ID
		entry.body[call.stack.Input.receiptField()], entry.job["runtimeAwaitingReceipt"] = result.ID, true
		update.phase, update.kind, update.message, update.nextRead = "accepted", "deploy", "资源栈已受理，等待执行结果", now
		if call.stack.Input.Resource != nil || kind == ecrStepType || kind == ecsStepType {
			update.nextRead = now.Add(10 * time.Second)
		}
		if kind == componentStepType {
			update.message = "容器组件已受理，等待部署结果"
		}
		if kind == ecrStepType {
			step.RepoID = result.ID
			update.kind, update.message = "deploy", "镜像仓库已受理，等待仓库就绪"
			// Acknowledging an already sent remote write is independent of
			// permission to disclose its output or advance the original graph.
			allowed, err := s.canDeployStack(ctx, tx, call.actor, entry.work.action, true)
			if err != nil {
				return err
			}
			if allowed && s.currentECRCall(call) && step.Result == "" && !step.deadlineElapsed(now) && scopedStackMember(entry.work, entry.job, call.task, kind) && !terminalJob(entry.job.string("status")) {
				if err := entry.work.publishAcceptedECR(step); err != nil {
					return err
				}
			}
			entry.work.stackSteps[call.task] = step
			if err := s.writeControlInputs(ctx, tx, entry.job, &entry.work, entry.work.inputs); err != nil {
				return err
			}
		}
	case !call.observe && isXAC && result.Outcome == xacMissingID:
		row.state, step.Result = "unknown", "fail"
		update = deploymentReceiptProgress{phase: xacUnconfirmedPhase, state: "fail", kind: "taskFail", message: "XAC 受理回复缺少第三方编号，请核对原执行目标"}
	case !call.observe && result.Outcome == CSBStackRejected:
		row.state, step.Result = "rejected", "fail"
		update = deploymentReceiptProgress{phase: "rejected", state: "fail", kind: "taskFail", message: "管理服务拒绝创建资源栈"}
	case !call.observe:
		row.state = "unknown"
		if kind == componentStepType {
			update.message = "容器组件创建结果待核对，已保留原请求"
		}
	case (kind == ecrStepType || kind == componentStepType) && call.observe && result.ID == row.remoteID && result.Outcome == CSBStackRejected:
		// A refusal to read this repository ends the originating step. It
		// says nothing about the already accepted external create.
		if step.Result == "" {
			step.Result = "fail"
		}
		update = deploymentReceiptProgress{phase: ecrReadRefusedPhase, state: step.Result, kind: "taskFail", message: stackStepLabel(kind) + "查询被拒绝或缺少状态，已保留受理编号供对账"}
	case result.ID == row.remoteID && (result.Outcome == CSBStackWaiting || result.Outcome == CSBStackSucceeded || result.Outcome == CSBStackFailed):
		row.status = result.Status
		if kind == componentStepType {
			entry.body["componentStatus"] = result.Status
		} else if kind == ecrStepType {
			entry.body["repoStatus"] = result.Status
		} else {
			entry.body["stackStatus"] = result.Status
		}
		if len(result.ResourceCounts) > 0 {
			entry.body["resourceCounts"] = result.ResourceCounts
		} else {
			delete(entry.body, "resourceCounts")
		}
		update.message = fmt.Sprintf("%s状态 %s", stackStepLabel(kind), result.Status)
		if isXAC {
			switch result.Outcome {
			case CSBStackWaiting:
				if result.Status == "" {
					update.message = "等待 XAC 返回作业状态"
				} else {
					update.message = "等待 XAC 完成，当前状态 " + result.Status
				}
			case CSBStackSucceeded:
				update.message = "XAC 任务已完成"
			case CSBStackFailed:
				update.message = "XAC 任务返回失败或终态消息格式无效"
			}
		}
		switch result.Outcome {
		case CSBStackSucceeded:
			if scoped && (step.deadlineElapsed(now) || step.Result == "timeout") {
				step.Result = "timeout"
			}
			if scoped && (step.Result == "timeout" || step.Result == "fail" || entry.job.string("status") == "fail") {
				row.state = "success"
				if step.Result == "" {
					step.Result = "fail"
				}
				update = deploymentReceiptProgress{phase: "verified", state: step.Result, kind: "endLog", message: "已核对" + stackStepLabel(kind) + "终态，原作业已终止"}
				break
			}
			row.state, step.Result = "success", "success"
			if entry.task.string("status") != "timeout" && entry.job.string("status") != "fail" {
				if kind == ecrStepType {
					if entry.job.string("status") == "stop" || entry.task.string("status") == "stop" {
						// Persist an actual value: a non-empty deferred map survives JSON omitempty.
						step.DeferredOutputs = map[string]any{step.Input.ECR.Output: row.remoteID}
					} else if err := entry.work.publishAcceptedECR(step); err != nil {
						return err
					}
				} else if isXAC {
					if entry.job.string("status") == "stop" || entry.task.string("status") == "stop" {
						step.DeferredOutputs = result.Outputs
					} else {
						entry.work.publishXACOutputs(entry.work.inputs, result.Outputs)
					}
				} else {
					applyStackOutputs(entry.work.inputs, result.Outputs)
				}
				if call.stack.Input.stepType() == cloudELBStep {
					// CheckIacElbService writes both aliases to the original job input.
					for key := range result.Outputs {
						entry.work.inputs[key]["name"] = key
					}
				}
			}
			update.phase, update.state, update.kind, update.nextRead = "verified", "success", "taskSuccess", time.Time{}
		case CSBStackFailed:
			// DELETE_FAIL is a failure of this deployment. The released handler
			// also frees its stack reservation when this specific job fails.
			row.state = "fail"
			if !scoped || step.Result != "timeout" {
				step.Result = "fail"
			}
			update.phase, update.state, update.kind, update.nextRead = "rejected", step.Result, "taskFail", time.Time{}
		}
	}
	if scoped && (row.state == "success" || row.state == "fail" || row.state == "rejected") {
		if err := s.releasePhysicalStack(ctx, tx, call); err != nil {
			return err
		}
	}
	var diagnosticChanged bool
	if isXAC && call.observe && result.ID == row.remoteID && result.Message != "" {
		if result.Terminal {
			diagnosticChanged = step.Detail != result.Message
			step.Detail = result.Message
		} else if result.Outcome == CSBStackWaiting {
			diagnosticChanged = step.Progress != result.Message
			step.Progress = result.Message
		}
	}
	if kind == componentStepType && call.observe && row.remoteID == result.ID {
		diagnosticChanged, err = step.recordComponentServices(result)
		if err != nil {
			return err
		}
	}
	if step.Result != "" || diagnosticChanged {
		if entry.task.string("status") == "timeout" {
			step.Result = "timeout"
		}
		entry.work.stackSteps[call.task] = step
		if err := s.writeControlInputs(ctx, tx, entry.job, &entry.work, entry.work.inputs); err != nil {
			return err
		}
	}
	res, err := tx.ExecContext(ctx, `UPDATE liveops_appmodel_csb_stack_receipt
 SET state=$4,remote_id=nullif($5,''),provider_status=nullif($6,''),observation=NULL,observed_at=clock_timestamp()
 WHERE job_id=$1 AND task_id=$2 AND attempt=$3`, call.job, call.task, call.attempt, row.state, row.remoteID, row.status)
	if err = requireRuntimeWorkRow(res, err); err != nil {
		return err
	}
	if err := storeDeploymentReceipt(ctx, tx, call, entry, update, now, true); err != nil {
		return err
	}
	return tx.Commit()
}
