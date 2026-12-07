package legacyappmodel

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"liveops/internal/legacyobject"
)

const elbCreateStepType = "elbCreate"
const elbCreatePlugin = "local-elb-create"
const elbCreatePollDelay = 5 * time.Second
const elbCreateUnconfirmedPhase = "elbUnconfirmed"

// The admission owns Spec. The worker freezes resolved inputs before the first
// send, then records the accepted IDs and VIP under the same authenticated key.
type runtimeELBCreateStep struct {
	Spec      document                 `json:"spec"`
	Input     *ELBCreateInput          `json:"input,omitempty"`
	Cloud     ELBCreateCloudScope      `json:"cloud"`
	Directory []elbCreateHostBinding   `json:"directory,omitempty"`
	Progress  runtimeELBCreateProgress `json:"progress"`
	Result    string                   `json:"result,omitempty"`
}

type runtimeELBCreateProgress struct {
	LoadBalancerID string                     `json:"loadBalancerId,omitempty"`
	Listeners      []runtimeELBCreateListener `json:"listeners,omitempty"`
	VIP            string                     `json:"vip,omitempty"`
	SentAttempt    string                     `json:"sentAttempt,omitempty"`
}

type runtimeELBCreateListener struct {
	ID      string `json:"id"`
	GroupID string `json:"groupId,omitempty"`
}

type pendingELBCreate struct {
	Operation ELBCreateOperation  `json:"operation"`
	Progress  ELBCreateProgress   `json:"progress"`
	Cloud     ELBCreateCloudScope `json:"cloud"`
	Input     ELBCreateInput      `json:"input"`
}

// Items identify immutable operations. VIP is the only operation that may be
// repeated, and only after the first listener and its group were accepted.
func (step runtimeELBCreateStep) next() (pendingELBCreate, int, bool) {
	if step.Input == nil {
		return pendingELBCreate{}, 0, false
	}
	request := pendingELBCreate{Cloud: step.Cloud, Input: *step.Input,
		Progress: ELBCreateProgress{LoadBalancerID: step.Progress.LoadBalancerID}}
	if step.Progress.LoadBalancerID == "" {
		request.Operation = ELBCreateLoadBalancer
		return request, 0, true
	}
	for i, listener := range step.Progress.Listeners {
		request.Progress.ListenerIndex, request.Progress.ListenerID = i, listener.ID
		if listener.GroupID == "" {
			request.Operation = ELBCreateServerGroup
			return request, 2*i + 2, true
		}
		if i == 0 && step.Progress.VIP == "" {
			request.Operation = ELBCreateGetVIP
			return request, 2*len(step.Input.Listeners) + 1, true
		}
	}
	index := len(step.Progress.Listeners)
	if index >= len(step.Input.Listeners) {
		return pendingELBCreate{}, 0, false
	}
	request.Operation = ELBCreateListenerOperation
	request.Progress.ListenerIndex, request.Progress.ListenerID = index, ""
	return request, 2*index + 1, true
}

func (step *runtimeELBCreateStep) accept(request pendingELBCreate, receipt ELBCreateReceipt) bool {
	if request.Operation == ELBCreateGetVIP {
		if !validELBCreateVIP(receipt.VIP) {
			return false
		}
		step.Progress.VIP = receipt.VIP
		return true
	}
	if !validHistoricalEC2ID(receipt.ID) {
		return false
	}
	switch request.Operation {
	case ELBCreateLoadBalancer:
		step.Progress.LoadBalancerID = receipt.ID
	case ELBCreateListenerOperation:
		for _, prior := range step.Progress.Listeners {
			if prior.ID == receipt.ID {
				return false
			}
		}
		step.Progress.Listeners = append(step.Progress.Listeners, runtimeELBCreateListener{ID: receipt.ID})
	case ELBCreateServerGroup:
		for _, prior := range step.Progress.Listeners {
			if prior.GroupID == receipt.ID {
				return false
			}
		}
		step.Progress.Listeners[request.Progress.ListenerIndex].GroupID = receipt.ID
	default:
		return false
	}
	return true
}

// The release reuses a listener by (load balancer, port) and its group by
// listener ID. Preserve later entries in the sealed plan, including their names.
func (step *runtimeELBCreateStep) reuseListenerPorts() {
	if step.Progress.VIP == "" || len(step.Progress.Listeners) >= len(step.Input.Listeners) {
		return
	}
	completed := make(map[int]runtimeELBCreateListener, len(step.Progress.Listeners))
	for i, listener := range step.Progress.Listeners {
		if listener.GroupID != "" {
			completed[step.Input.Listeners[i].ListenerPort] = listener
		}
	}
	for i := len(step.Progress.Listeners); i < len(step.Input.Listeners); i++ {
		prior, ok := completed[step.Input.Listeners[i].ListenerPort]
		if !ok {
			break
		}
		step.Progress.Listeners = append(step.Progress.Listeners, prior)
	}
}

func supportsELBCreate(plugin string) bool {
	return plugin == elbCreatePlugin || supportsModelEC2(plugin)
}

func (s service) currentELBCreateBinding(app, binding string) bool {
	// A nil/unregistered provider has no approved binding.
	return binding != "" && s.provider.ELBCreateBinding(app) == binding
}

func (s service) claimELBCreate(ctx context.Context, tx *sql.Tx, app, id string, job, task, run document, now time.Time) (string, *deploymentStepCall, error) {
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
	step, owned := work.elbCreateSteps[id]
	if !found || !owned || work.actor != job.string("createBy") || work.elbCreateBinding == "" || !supportsELBCreate(deploymentDriver(job)) {
		return record("fail", "负载均衡步骤缺少可信受理记录", "start")
	}
	if !s.currentELBCreateBinding(app, work.elbCreateBinding) {
		return record("running", "等待恢复受理时登记的负载均衡服务", "query")
	}
	allowed, err := s.canDeployStack(ctx, tx, work.actor, work.action, false)
	if err != nil {
		return "", nil, err
	}
	if !allowed {
		return record("running", "等待原账号恢复负载均衡部署权限", "query")
	}
	call := &deploymentStepCall{app: app, job: work.jobID, task: id, actor: work.actor,
		binding: work.binding, elbCreateBinding: work.elbCreateBinding}
	expired := !terminalJob(job.string("status")) && controlTimedOut(task, now)
	if work.pendingTask.Valid {
		if work.pendingTask.String != id || !work.pendingItem.Valid {
			return "", nil, modelError("负载均衡步骤与已登记的发送操作不一致")
		}
		call.item, call.attempt = int(work.pendingItem.Int64), work.pendingAttempt.String
		pending, err := s.readELBCreateAttempt(ctx, tx, work, *call, step)
		if err != nil {
			return "", nil, err
		}
		call.elbCreate = &pending
		if !expired && task.string("configCheckAfter") > workerTimestamp(now) {
			return task.string("status"), nil, nil
		}
		if pending.Operation == ELBCreateGetVIP {
			if expired {
				task["configPhase"] = "checkingVIP"
				return record("timeout", "等待负载均衡 VIP 超时，原申请仍可查询", "TimeOut")
			}
			// Fence an older read before reclaiming the same read-only operation.
			if err := clearDeploymentAttempt(ctx, tx, *call); err != nil {
				return "", nil, err
			}
			return s.prepareELBCreateCall(ctx, tx, work, call, task, now)
		}
		if step.Progress.SentAttempt != "" {
			if step.Progress.SentAttempt != call.attempt {
				return "", nil, modelError("负载均衡已发送操作与在途尝试不一致")
			}
			// The four original operations provide no lookup by stable request
			// identity for a lost write receipt. Retain the fenced write, including
			// when a local deadline passes or the caller stops the graph.
			task["configPhase"] = elbCreateUnconfirmedPhase
			delete(task, "configCheckAfter")
			delete(job, "runtimeAwaitingReceipt")
			return record("fail", "负载均衡写入结果未确认，等待原回执核对", "query")
		}
		if err := clearDeploymentAttempt(ctx, tx, *call); err != nil {
			return "", nil, err
		}
		task["configPhase"] = "ready"
		delete(task, "configCheckAfter")
		delete(job, "runtimeAwaitingReceipt")
		if expired {
			return record("timeout", "负载均衡在发送前超时", "TimeOut")
		}
		return record("running", "上次尚未发送，等待重新领取", "start")
	}
	if step.Progress.SentAttempt != "" {
		return "", nil, modelError("负载均衡已发送操作缺少封存请求")
	}
	if step.Result == "success" {
		return record("success", "负载均衡步骤已完成", "Endlog")
	}
	if terminalJob(job.string("status")) {
		return job.string("status"), nil, nil
	}
	if step.Result == "fail" || expired {
		return record("fail", "负载均衡步骤已经失败或超时", "end")
	}
	if step.Input == nil {
		cloud, input, directory, err := s.resolveELBCreateStep(ctx, tx, app, job, run, work, step.Spec)
		if err == nil {
			input.TaskID = id
			err = s.provider.PrepareELBCreate(app, work.elbCreateBinding, cloud, input)
		}
		if err != nil {
			var invalid modelError
			if errors.As(err, &invalid) {
				return record("fail", "负载均衡输入或后端主机登记无法核实", "start")
			}
			return "", nil, err
		}
		step.Input, step.Cloud, step.Directory = &input, cloud, directory
		work.elbCreateSteps[id] = step
		if err := s.updateRuntimeWorkInputs(ctx, tx, work, work.inputs); err != nil {
			return "", nil, err
		}
	}
	request, item, exists := step.next()
	if !exists {
		return record("fail", "负载均衡步骤缺少可执行阶段", "end")
	}
	call.elbCreate, call.item = &request, item
	if request.Operation == ELBCreateGetVIP {
		job["runtimeAwaitingReceipt"] = true
	}
	return s.prepareELBCreateCall(ctx, tx, work, call, task, now)
}

func (s service) prepareELBCreateCall(ctx context.Context, tx *sql.Tx, work runtimeWork, call *deploymentStepCall, task document, now time.Time) (string, *deploymentStepCall, error) {
	call.observe = call.elbCreate.Operation == ELBCreateGetVIP
	if err := s.prepareDeploymentAttempt(ctx, tx, work, call, call.elbCreate, task, now); err != nil {
		return "", nil, err
	}
	message, kind := "负载均衡写入已准备", "start"
	if call.observe {
		task["configPhase"] = "checkingVIP"
		message, kind = "查询已登记负载均衡的 VIP", "startPolling"
	}
	state := task.string("status")
	if !terminalJob(state) {
		state = "running"
	}
	state, err := finishControlStep(ctx, tx, call.app, call.task, task, state, message, kind, now)
	return state, call, err
}

func (s service) readELBCreateAttempt(ctx context.Context, tx *sql.Tx, work runtimeWork, call deploymentStepCall, step runtimeELBCreateStep) (pendingELBCreate, error) {
	var pending pendingELBCreate
	raw, err := legacyobject.OpenWorkInput(ctx, tx, s.credentialKey, work.requestBinding(call.task, call.item, call.attempt), work.pendingRequest)
	if err != nil || json.Unmarshal([]byte(raw), &pending) != nil {
		return pending, modelError("负载均衡封存请求无法核对")
	}
	expected, item, exists := step.next()
	if !exists || item != call.item || pending.Operation != expected.Operation || pending.Progress != expected.Progress ||
		pending.Cloud != expected.Cloud || pending.Input.TaskID != call.task {
		return pending, modelError("负载均衡封存请求与当前阶段不一致")
	}
	return pending, nil
}

func (s service) markELBCreateSent(ctx context.Context, tx *sql.Tx, work runtimeWork, call deploymentStepCall) (bool, error) {
	step, found := work.elbCreateSteps[call.task]
	if !found || call.observe || step.Progress.SentAttempt != "" {
		return false, nil
	}
	pending, err := s.readELBCreateAttempt(ctx, tx, work, call, step)
	if err != nil || pending.Operation == ELBCreateGetVIP || pending.Operation != call.elbCreate.Operation {
		return false, err
	}
	if err := s.checkELBCreateHosts(ctx, tx, call.app, step.Directory); err != nil {
		return false, err
	}
	step.Progress.SentAttempt = call.attempt
	work.elbCreateSteps[call.task] = step
	err = s.updateRuntimeWorkInputs(ctx, tx, work, work.inputs)
	return err == nil, err
}

func (s service) sendELBCreate(ctx context.Context, call deploymentStepCall) error {
	netCtx, cancel := context.WithTimeout(ctx, runtimeWriteTimeout)
	var permit func(context.Context) (bool, error)
	if !call.observe {
		permit = func(ctx context.Context) (bool, error) { return s.permitDeploymentWrite(ctx, call) }
	}
	request := call.elbCreate
	receipt, _ := s.provider.CallELBCreate(netCtx, call.app, call.elbCreateBinding, call.actor,
		request.Cloud, request.Input, request.Operation, request.Progress, permit)
	cancel()
	persist, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer stop()
	return s.finishELBCreate(persist, call, receipt, time.Now())
}

func (s service) finishELBCreate(ctx context.Context, call deploymentStepCall, receipt ELBCreateReceipt, now time.Time) error {
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	entry, err := s.pendingDeploymentReceipt(ctx, tx, call, elbCreateStepType)
	if err != nil || entry == nil {
		return err
	}
	step, ok := entry.work.elbCreateSteps[call.task]
	if !ok {
		return modelError("负载均衡回执未匹配已受理步骤")
	}
	request, err := s.readELBCreateAttempt(ctx, tx, entry.work, call, step)
	if err != nil {
		return err
	}
	observing := request.Operation == ELBCreateGetVIP
	if observing != call.observe || request.Operation != call.elbCreate.Operation ||
		(!observing && step.Progress.SentAttempt != "" && step.Progress.SentAttempt != call.attempt) {
		return nil
	}
	if observing {
		allowed, err := s.canDeployStack(ctx, tx, call.actor, entry.work.action, true)
		if err != nil || !allowed || !s.currentELBCreateBinding(call.app, call.elbCreateBinding) {
			return err
		}
		if entry.work.protectedDefaults {
			allowed, err = s.canDecryptDeploymentDefaults(ctx, tx, call.actor)
			if err != nil || !allowed {
				return err
			}
		}
	}
	handedOff := step.Progress.SentAttempt == call.attempt
	if handedOff && !observing && receipt.Outcome == ELBCreateAccepted && validHistoricalEC2ID(receipt.ID) {
		owned, err := s.claimELBCreateReceipt(ctx, tx, call, request, receipt.ID)
		if err != nil {
			return err
		}
		if !owned {
			receipt.Outcome = ELBCreateUnknown
		}
	}
	update := deploymentReceiptProgress{phase: "ready", state: "running", kind: "start", message: "发送围栏未通过，本次未发出写入"}
	switch {
	case observing && (receipt.Outcome != ELBCreateAccepted || !step.accept(request, receipt)):
		update.phase, update.kind, update.message = "checkingVIP", "query", "等待已登记负载均衡返回 VIP"
		update.nextRead = now.Add(elbCreatePollDelay)
	case observing:
		update.phase, update.kind, update.message = "acknowledged", "outVip", "已核对并保存负载均衡 VIP"
		applyStackOutputs(entry.work.inputs, map[string]any{request.Input.OutParam: step.Progress.VIP})
	case !handedOff:
		// Only the durable fence can distinguish an unsent request from a lost reply.
	case receipt.Outcome == ELBCreateAccepted && step.accept(request, receipt):
		step.Progress.SentAttempt = ""
		update.phase, update.kind, update.message = "acknowledged", elbCreateLogKind(request.Operation), "已保存负载均衡阶段受理回执"
	case receipt.Outcome == ELBCreateRejected:
		step.Progress.SentAttempt, step.Result = "", "fail"
		update.phase, update.state, update.kind, update.message = "rejected", "fail", "end", "提供方明确拒绝负载均衡阶段请求"
	default:
		update = deploymentReceiptProgress{phase: elbCreateUnconfirmedPhase, state: "fail", kind: "query",
			message: "负载均衡写入结果未确认，等待原回执核对"}
	}
	if update.phase == "acknowledged" {
		step.reuseListenerPorts()
		if _, _, exists := step.next(); !exists {
			step.Result = "success"
			update.state, update.kind, update.message = "success", "Endlog", "负载均衡步骤已完成"
		}
	}
	entry.work.elbCreateSteps[call.task] = step
	if err := s.writeControlInputs(ctx, tx, entry.job, &entry.work, entry.work.inputs); err != nil {
		return err
	}
	if err := storeDeploymentReceipt(ctx, tx, call, entry, update, now, handedOff || observing); err != nil {
		return err
	}
	return tx.Commit()
}

func elbCreateLogKind(op ELBCreateOperation) string {
	switch op {
	case ELBCreateListenerOperation:
		return "createListener"
	case ELBCreateServerGroup:
		return "createServerGroup"
	default:
		return "createElb"
	}
}
