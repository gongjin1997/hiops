package legacyappmodel

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"liveops/internal/legacyobject"
)

const runtimeWriteTimeout = 30 * time.Second
const runtimeConfirmDelay = 15 * time.Second

type deploymentStepCall struct {
	modelFile                *ModelFileOrder
	modelSendAPI             *pendingModelSendAPI
	modelResource            *pendingModelResource
	modelEC2                 *pendingModelEC2
	modelEC2Binding          string
	app, job, actor, binding string
	task, attempt            string
	item                     int
	request                  RuntimeGlobalParameter
	master                   *pendingMasterReport
	masterBinding            string
	stack                    *pendingStackDeployment
	stackBinding             string
	elbCreate                *pendingELBCreate
	elbCreateBinding         string
	observe                  bool
}

func runtimeConfigValue(input document) (*string, error) {
	if input.string("type") == "string" {
		if input["value"] == nil {
			return nil, modelError("配置同步的字符串来源没有值")
		}
		value, err := controlText(input["value"])
		return &value, err
	}
	if input["value"] == nil || input.string("value") == "null" {
		return nil, nil
	}
	hosts, err := controlHosts(input)
	if err != nil {
		return nil, modelError("配置同步的来源主机列表无效")
	}
	if len(hosts) == 0 {
		return nil, nil
	}
	names := make([]string, 0, len(hosts))
	for _, host := range hosts {
		if host == nil {
			return nil, modelError("配置同步的来源主机条目为空")
		}
		name, err := controlText(host["hostName"])
		if err != nil {
			return nil, err
		}
		names = append(names, name)
	}
	value := strings.Join(names, ",")
	return &value, nil
}

func runtimeConfigRequest(config document, inputs map[string]document) (RuntimeGlobalParameter, error) {
	in := RuntimeGlobalParameter{Key: config.string("key")}
	source, exists := inputs[config.string("inputParam")]
	if !exists {
		return in, modelError("获取不到参数：" + config.string("inputParam"))
	}
	if description, ok := config["description"].(string); ok {
		in.Description = &description
	}
	if encrypt, ok := config["encrypt"].(bool); ok {
		in.Encrypt = &encrypt
	}
	value, err := runtimeConfigValue(source)
	in.Value = value
	return in, err
}

// Claim exactly one config item in the same transaction as its position in the
// task. An orphaned write intent is eligible for observation only.
func (s service) claimRuntimeConfig(ctx context.Context, tx *sql.Tx, app, id string, job, task document, now time.Time) (string, *deploymentStepCall, error) {
	record := func(state, message string) (string, *deploymentStepCall, error) {
		if job.string("status") == "stop" {
			state = "stop"
		}
		next, err := finishControlStep(ctx, tx, app, id, task, state, message, "syncIacConfigs", now)
		return next, nil, err
	}
	body, err := readResourceExecution(task)
	if err != nil || body["configs"] == nil {
		return record("fail", "配置同步步骤的 configs 无效")
	}
	if _, ok := body["configs"].([]any); !ok {
		return record("fail", "配置同步步骤的 configs 须为数组")
	}
	configs := body.objects("configs")
	index := 0
	if task["configNext"] != nil {
		index, err = strconv.Atoi(task.string("configNext"))
		if err != nil || index < 0 || index > len(configs) {
			return record("fail", "配置同步的回执位置无效")
		}
	}
	jobID, actor := job.string("jobId"), job.string("createBy")
	var binding, action string
	err = tx.QueryRowContext(ctx, `SELECT binding,action FROM liveops_appmodel_runtime_work
 WHERE job_id=$1 AND app_id=$2 AND actor=$3`, jobID, app, actor).Scan(&binding, &action)
	if errors.Is(err, sql.ErrNoRows) {
		return record("fail", "配置同步作业缺少匹配的本地受理记录")
	}
	if err != nil {
		return "", nil, err
	}
	if len(configs) == 0 && job.string("status") != "stop" {
		return record("success", "没有待同步的全局配置")
	}
	if s.authorizeRuntimeWrite != nil {
		allowed, err := s.authorizeRuntimeWrite(ctx, tx, actor, action)
		if err != nil {
			return "", nil, err
		}
		if !allowed {
			return record("running", "配置同步等待操作账号恢复本环境的写入权限")
		}
	}
	if !s.parameterBindingAvailable(app, binding) {
		return record("running", "配置同步等待受理时登记的 Runtime 目标")
	}
	work, found, err := s.readRuntimeWork(ctx, tx, jobID, app)
	if err != nil {
		return "", nil, err
	}
	if !found || work.actor != actor {
		return record("fail", "配置同步作业的归属无效")
	}
	call := &deploymentStepCall{app: app, job: jobID, actor: actor, binding: binding, task: id, item: index}
	if work.pendingTask.Valid {
		if isEnvironmentParameterBinding(binding) {
			return record("fail", "本地配置项存在无法归属的外部请求")
		}
		if work.pendingTask.String != id || work.pendingItem.Int64 != int64(index) || index >= len(configs) {
			return record("running", "配置同步的在途记录与当前步骤不一致，等待对账")
		}
		if task.string("configCheckAfter") > workerTimestamp(now) {
			return "running", nil, nil
		}
		if task.string("configPhase") == "preparing" {
			// No transport could have written before committing the final
			// sending fence. Drop the expired prepare; its old sender will
			// fail that fence even if its token exchange finishes later.
			_, err := tx.ExecContext(ctx, `UPDATE liveops_appmodel_runtime_work SET pending_task=NULL,
 pending_item=NULL,pending_attempt=NULL,pending_request=NULL WHERE job_id=$1 AND pending_attempt=$2`,
				jobID, work.pendingAttempt.String)
			if err != nil {
				return "", nil, err
			}
			delete(task, "configCheckAfter")
			task["configPhase"] = "ready"
			return record("running", "上次配置准备未交给发送端，重新等候领取")
		}
		call.attempt, call.observe = work.pendingAttempt.String, true
		raw, e := legacyobject.OpenWorkInput(ctx, tx, s.credentialKey, work.requestBinding(id, index, call.attempt), work.pendingRequest)
		if e != nil || json.Unmarshal([]byte(raw), &call.request) != nil || call.request.Key != configs[index].string("key") {
			return record("running", "无法核对当前配置项的受理记录")
		}
		task["configPhase"], task["configCheckAfter"] = "unconfirmed", workerTimestamp(now.Add(runtimeConfirmDelay))
		if err := saveDocument(ctx, tx, taskFamily, id, task); err != nil {
			return "", nil, err
		}
		return "running", call, nil
	}
	if job.string("status") == "stop" {
		return "stop", nil, nil
	}
	if work.protectedDefaults {
		allowed, err := s.canDecryptDeploymentDefaults(ctx, tx, actor)
		if err != nil {
			return "", nil, err
		}
		if !allowed {
			return record("running", "配置同步等待操作人恢复本环境全局默认值解密权限")
		}
	}
	if index == len(configs) {
		return record("success", "配置同步已完成")
	}
	if controlTimedOut(task, now) {
		return record("timeout", "配置同步在下一项派发前超时")
	}
	config := configs[index]
	if config == nil || config.string("key") == "" || config.string("inputParam") == "" || !s.parameterTargetAllowed(app, binding, config.string("appid")) {
		return record("fail", "配置项或目标应用不属于当前受理范围")
	}
	call.request, err = runtimeConfigRequest(config, work.inputs)
	if err != nil {
		return record("fail", err.Error())
	}
	if isEnvironmentParameterBinding(binding) {
		result, err := s.storeEnvironmentParameter(ctx, tx, app, actor, call.request)
		if err != nil {
			return "", nil, err
		}
		if result != "" {
			return record("fail", result)
		}
		task["configNext"], task["configPhase"] = index+1, "stored"
		state := "running"
		if index+1 == len(configs) {
			state = "success"
		}
		return record(state, fmt.Sprintf("第 %d 项配置 %s 已保存到本环境参数库", index+1, call.request.Key))
	}
	if err := s.prepareDeploymentAttempt(ctx, tx, work, call, call.request, task, now); err != nil {
		return "", nil, err
	}
	state, err := finishControlStep(ctx, tx, app, id, task, "running", fmt.Sprintf("已登记第 %d 项配置写入 %s", index+1, call.request.Key), "syncIacConfigs", now)
	if err != nil {
		return "", nil, err
	}
	return state, call, nil
}

func (s service) sealDeploymentRequest(ctx context.Context, tx *sql.Tx, work runtimeWork, call deploymentStepCall, value any) ([]byte, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	key, err := legacyobject.SelectWorkInputKey(ctx, tx, s.credentialKey)
	if err != nil {
		return nil, err
	}
	return key.Seal(work.requestBinding(call.task, call.item, call.attempt), string(raw))
}

func (s service) prepareDeploymentAttempt(ctx context.Context, tx *sql.Tx, work runtimeWork, call *deploymentStepCall, value any, task document, now time.Time) error {
	call.attempt = uuid()
	sealed, err := s.sealDeploymentRequest(ctx, tx, work, *call, value)
	if err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `UPDATE liveops_appmodel_runtime_work SET pending_task=$2,pending_item=$3,pending_attempt=$4,pending_request=$5
 WHERE job_id=$1 AND app_id=$6 AND actor=$7 AND binding=$8 AND pending_task IS NULL`, call.job, call.task, call.item, call.attempt, sealed, call.app, call.actor, call.binding)
	if err = requireRuntimeWorkRow(res, err); err != nil {
		return err
	}
	task["configPhase"], task["configCheckAfter"] = "preparing", workerTimestamp(now.Add(runtimeWriteTimeout+runtimeConfirmDelay))
	return nil
}

// No SQL transaction or model lock is held while waiting on either the write
// or a readback. The attempt id fences a late or duplicated acknowledgement.
func (s service) sendDeploymentStep(ctx context.Context, call deploymentStepCall) error {
	if call.modelFile != nil {
		return s.sendModelFileStage(ctx, call)
	}
	if call.modelSendAPI != nil {
		return s.sendModelAPI(ctx, call)
	}
	if call.modelResource != nil {
		return s.sendModelResourceStep(ctx, call)
	}
	if call.modelEC2 != nil {
		return s.sendModelEC2(ctx, call)
	}
	if call.elbCreate != nil {
		return s.sendELBCreate(ctx, call)
	}
	if call.stack != nil {
		return s.sendCSBStack(ctx, call)
	}
	if call.master != nil {
		return s.sendMasterReport(ctx, call)
	}
	netCtx, cancel := context.WithTimeout(ctx, runtimeWriteTimeout)
	outcome := RuntimeWriteUnknown
	if call.observe {
		match, err := s.provider.ConfirmRuntimeGlobalParameter(netCtx, call.app, call.binding, call.request)
		if err == nil && match {
			outcome = RuntimeWriteSuccess
		}
	} else {
		outcome, _ = s.provider.setRuntimeGlobalParameter(netCtx, call.app, call.binding, call.request, func(ctx context.Context) (bool, error) {
			return s.permitDeploymentWrite(ctx, call)
		})
	}
	cancel()
	persist, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer stop()
	return s.finishRuntimeConfig(persist, call, outcome, time.Now())
}

const runtimeAttemptOwner = ` WHERE job_id=$1 AND app_id=$2 AND actor=$3 AND binding=$4 AND pending_task=$5 AND pending_item=$6 AND pending_attempt=$7`

func (call deploymentStepCall) ownerArgs() []any {
	return []any{call.job, call.app, call.actor, call.binding, call.task, call.item, call.attempt}
}

// Commit the transport handoff after any authentication round trip. Only
// this transition permits the connector to send a modifying request.
func (s service) permitDeploymentWrite(ctx context.Context, call deploymentStepCall) (bool, error) {
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var action string
	err = tx.QueryRowContext(ctx, "SELECT action FROM liveops_appmodel_runtime_work"+runtimeAttemptOwner, call.ownerArgs()...).Scan(&action)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	job, err := findDocument(ctx, tx, modelJobFamily, call.job, "jobId", call.app, false)
	if err != nil {
		return false, err
	}
	if job["runtimeGlobalWork"] != true || job.string("createBy") != call.actor || job.string("status") != "running" {
		return false, nil
	}
	run, owned, err := s.controlRun(ctx, tx, call.app, job, true)
	if err != nil || !owned || run != nil && terminalJob(run.string("status")) {
		return false, err
	}
	task, err := readResourceJobTask(ctx, tx, call.app, call.job, call.task)
	if err != nil {
		return false, err
	}
	now := time.Now()
	if task.string("status") != "running" || task.string("configPhase") != "preparing" || task.string("configCheckAfter") <= workerTimestamp(now) {
		return false, nil
	}
	work, found, err := s.readRuntimeWork(ctx, tx, call.job, call.app)
	if err != nil || !found || work.actor != call.actor {
		return false, err
	}
	if call.modelEC2 != nil {
		if !modelEC2Kind(task.string("taskType")) || !supportsModelEC2(deploymentDriver(job)) || work.modelEC2Binding != call.modelEC2Binding {
			return false, nil
		}
		if allowed, err := s.canDeployStack(ctx, tx, call.actor, action, true); err != nil || !allowed {
			return false, err
		}
	} else if call.elbCreate != nil {
		if task.string("taskType") != elbCreateStepType || !supportsELBCreate(deploymentDriver(job)) || work.elbCreateBinding != call.elbCreateBinding ||
			!s.currentELBCreateBinding(call.app, work.elbCreateBinding) {
			return false, nil
		}
		allowed, err := s.canDeployStack(ctx, tx, call.actor, action, true)
		if err != nil || !allowed {
			return false, err
		}
	} else if call.stack != nil {
		if task.string("taskType") != call.stack.Input.stepType() || work.bindingForStack(task.string("taskType")) != call.stackBinding || !s.stackBindingCurrent(call.app, call.stackBinding, task.string("taskType")) {
			return false, nil
		}
		if m := call.stack.Input.ECS; m != nil {
			site, ok := s.currentECSSite(call.app, work, m)
			if !ok || site.scope() != call.stack.ReceiptScope {
				return false, nil
			}
		}
		if m := call.stack.Input.EKS; m != nil {
			site, ok := s.currentEKSSite(call.app, work, m)
			if !ok || site.clusterScope(m.Plan) != call.stack.ReceiptScope {
				return false, nil
			}
		}
		if call.stack.Input.Component != nil && !s.currentComponentCall(call) {
			return false, nil
		}
		if call.stack.Input.ECR != nil && !s.currentECRCall(call) {
			return false, nil
		}
		if kind := call.stack.Input.stepType(); scopedStackKind(kind) {
			step, owned := work.stackSteps[call.task]
			if !owned || step.Input.stepType() != kind || step.Result != "" || step.deadlineElapsed(now) || !scopedStackMember(work, job, call.task, kind) {
				return false, nil
			}
		}
		allowed, err := s.canDeployStack(ctx, tx, call.actor, action, true)
		if err != nil || !allowed {
			return false, err
		}
	} else if call.master != nil {
		if task.string("taskType") != "reportMaster" || work.masterBinding != call.masterBinding || s.provider.MasterReportBinding(call.app) != work.masterBinding {
			return false, nil
		}
		allowed, err := s.canReportMaster(ctx, tx, call.actor, action)
		if err != nil || !allowed {
			return false, err
		}
	} else {
		if task.string("taskType") != "syncIacConfigs" || s.provider.RuntimeGlobalParameterBinding(call.app) != call.binding {
			return false, nil
		}
		if s.authorizeRuntimeWrite != nil {
			allowed, err := s.authorizeRuntimeWrite(ctx, tx, call.actor, action)
			if err != nil || !allowed {
				return false, err
			}
		}
	}
	if work.protectedDefaults {
		allowed, err := s.canDecryptDeploymentDefaults(ctx, tx, call.actor)
		if err != nil || !allowed {
			return false, err
		}
	}
	if call.modelEC2 != nil {
		if allowed, err := s.markModelEC2Sent(ctx, tx, work, call); err != nil || !allowed {
			return false, err
		}
	}
	if call.elbCreate != nil {
		allowed, err := s.markELBCreateSent(ctx, tx, work, call)
		if err != nil || !allowed {
			return false, err
		}
	}
	if call.stack != nil {
		if kind := call.stack.Input.stepType(); kind == cloudELBStep || kind == ecrStepType || kind == componentStepType || kind == eksStepType || kind == ecsStepType {
			allowed, err := s.checkResourceFunctionReads(ctx, tx, work, kind, call.stack.Input.FunctionReads)
			if err != nil || !allowed {
				return false, err
			}
		}
		if err := s.checkResourceNodes(ctx, tx, call.app, call.stack.Input.Directory); err != nil {
			return false, err
		}
		owned, err := s.reserveCSBStack(ctx, tx, call)
		if err != nil || !owned {
			return false, err
		}
	}
	task["configPhase"], task["configCheckAfter"] = "sending", workerTimestamp(now.Add(runtimeWriteTimeout+runtimeConfirmDelay))
	if err := saveDocument(ctx, tx, taskFamily, call.task, task); err != nil {
		return false, err
	}
	job["runtimeAwaitingReceipt"] = true
	if err := saveDocument(ctx, tx, modelJobFamily, call.job, job); err != nil {
		return false, err
	}
	err = tx.Commit()
	return err == nil, err
}

func (s service) finishRuntimeConfig(ctx context.Context, call deploymentStepCall, outcome RuntimeWriteOutcome, now time.Time) error {
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	args := call.ownerArgs()
	var present bool
	err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM liveops_appmodel_runtime_work"+runtimeAttemptOwner+")", args...).Scan(&present)
	if err != nil || !present {
		return err
	}
	job, err := findDocument(ctx, tx, modelJobFamily, call.job, "jobId", call.app, false)
	if err != nil {
		return err
	}
	task, err := readResourceJobTask(ctx, tx, call.app, call.job, call.task)
	if err != nil {
		return err
	}
	if job.string("createBy") != call.actor || task.string("taskType") != "syncIacConfigs" {
		return modelError("配置同步回执的作业归属不一致")
	}
	if outcome == RuntimeWriteNotSent && task.string("configPhase") != "preparing" {
		// Another sender owns a committed handoff or its confirmation.
		return nil
	}
	// Both a write acknowledgement and a conclusive readback advance this
	// exact item once. An inconclusive result retains the sealed request.
	if outcome != RuntimeWriteUnknown {
		res, err := tx.ExecContext(ctx, "UPDATE liveops_appmodel_runtime_work SET pending_task=NULL,pending_item=NULL,pending_attempt=NULL,pending_request=NULL"+runtimeAttemptOwner, args...)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil || n == 0 {
			return err
		}
	}
	state, phase, detail := "running", "unconfirmed", "写入结果未确认，等待目标查询回执"
	switch outcome {
	case RuntimeWriteSuccess:
		phase, detail = "acknowledged", "目标已确认写入"
		if call.observe {
			phase, detail = "observed", "已读回匹配的目标配置"
		}
		task["configNext"] = call.item + 1
		body, err := readResourceExecution(task)
		if err != nil {
			return err
		}
		if call.item+1 == len(body.objects("configs")) {
			state = "success"
		}
	case RuntimeWriteRejected:
		state, phase, detail = "fail", "rejected", "目标未受理配置写入"
	case RuntimeWriteNotSent:
		phase, detail = "ready", "发送前检查未通过，本次未发出写入"
	}
	task["configPhase"] = phase
	if outcome == RuntimeWriteUnknown {
		task["configCheckAfter"] = workerTimestamp(now.Add(runtimeConfirmDelay))
	} else {
		delete(task, "configCheckAfter")
	}
	if terminalJob(job.string("status")) || task.string("status") == "stop" {
		state = task.string("status")
	}
	if outcome != RuntimeWriteUnknown {
		delete(job, "runtimeAwaitingReceipt")
		if !terminalJob(job.string("status")) && outcome != RuntimeWriteNotSent {
			delete(job, "controlCheckedAt")
		}
		if err := saveDocument(ctx, tx, modelJobFamily, call.job, job); err != nil {
			return err
		}
	}
	message := fmt.Sprintf("第 %d 项配置 %s：%s", call.item+1, call.request.Key, detail)
	if _, err = finishControlStep(ctx, tx, call.app, call.task, task, state, message, "syncIacConfigs", now); err != nil {
		return err
	}
	return tx.Commit()
}
