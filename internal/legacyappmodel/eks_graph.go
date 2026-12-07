package legacyappmodel

import (
	"context"
	"database/sql"
	"net/url"
	"strconv"
	"time"
)

const eksPlugin = "local-model-eks"
const eksOnlyPrefix = "eks-deployment:"

type eksModelStep struct {
	Plan   EKSPlan `json:"plan"`
	Output string  `json:"output"`
	Site   string  `json:"site,omitempty"`
}

func eksGraphBinding(job document, steps []document) string {
	return deploymentGraphBinding("eks-deployment-graph-v1", job, steps)
}
func validEKSGraph(w runtimeWork, job document) bool {
	return (deploymentDriver(job) == eksPlugin || deploymentDriver(job) == ecsPlugin) && w.eksBinding != "" && w.eksGraph == eksGraphBinding(job, job.objects("taskList"))
}
func (site *eksRegisteredSite) clusterScope(plan EKSPlan) string {
	if site == nil || !site.matches(plan) {
		return ""
	}
	if site.runtime != nil {
		u, err := url.Parse(site.runtime.endpoint)
		if err != nil {
			return ""
		}
		h := plan.runtimeTenant()
		return resourceNetworkID("eks-runtime-cluster-scope-v1", csbSite(u), h.App, h.Enterprise, h.Account, h.Benefit)
	}
	return resourceNetworkID("eks-capi-cluster-scope-v1", site.capi.endpoint, site.capi.namespace)
}
func (s service) currentEKSSite(app string, w runtimeWork, m *eksModelStep) (*eksRegisteredSite, bool) {
	if m == nil || m.Site == "" || s.provider.EKSBinding(app) != w.eksBinding || w.eksBinding == "" {
		return nil, false
	}
	site, err := s.provider.selectEKSSite(app, w.eksTargets, m.Plan)
	return site, err == nil && site.binding == m.Site
}
func (s service) resolveEKS(ctx context.Context, tx *sql.Tx, id string, job, run document, w runtimeWork, step admittedStackStep) (CSBStackInput, string, error) {
	in := step.Input
	m := *in.EKS
	if m.Site != "" {
		if _, ok := s.currentEKSSite(w.appID, w, &m); !ok {
			return in, "", errEKSSiteSelection
		}
		return in, m.Plan["clusterName"], nil
	}
	values := make([]string, len(eksTemplateFields))
	fields := make([]*string, len(values))
	for i, definition := range eksTemplateFields {
		values[i] = m.Plan[definition.key]
		fields[i] = &values[i]
	}
	if err := s.resolveDeploymentFields(ctx, tx, w.appID, job, run, w.inputs, fields, maxCSBStackBody); err != nil {
		return in, "", err
	}
	scope := DeploymentFunctionScope{Environment: s.parameterEnvironment, App: w.appID, Actor: w.actor, StepType: eksStepType}
	resolver := s.resourceFunctionResolver(tx, &in.FunctionReads)
	m.Plan = make(EKSPlan, len(values))
	for i, def := range eksTemplateFields {
		v := values[i]
		if hasDeploymentFunction(v) {
			var err error
			v, err = resolveBoundedDeploymentFunctionText(ctx, v, scope, resolver, maxCSBStackBody)
			if err != nil {
				return in, "", err
			}
			in.FunctionReads.Expanded = true
		}
		m.Plan[def.key] = v
	}
	site, err := s.provider.selectEKSSite(w.appID, w.eksTargets, m.Plan)
	if err != nil {
		return in, "", err
	}
	m.Site = site.binding
	in.EKS = &m
	step.Input = in
	if err = s.saveStackStep(ctx, tx, w, id, step); err != nil {
		return in, "", err
	}
	return in, m.Plan["clusterName"], nil
}
func (w *runtimeWork) publishEKSOutputs(values map[string]any) error {
	for key, raw := range values {
		text, ok := raw.(string)
		if !ok || key == "" || text == "" {
			return modelError("集群输出缺少受理依据")
		}
		w.removeHostOutputAliases(w.inputs, key)
		if w.eksOutputs == nil {
			w.eksOutputs = map[string]string{}
		}
		w.eksOutputs[key] = xacOutputDigest(text)
		w.inputs[key] = document{"key": key, "name": key, "type": "string", "value": text, "mapped": true}
	}
	return nil
}
func (s service) claimEKSObservation(ctx context.Context, tx *sql.Tx, call *deploymentStepCall, w runtimeWork, step admittedStackStep, task document, now time.Time) (string, *deploymentStepCall, error) {
	site, valid := s.currentEKSSite(call.app, w, call.stack.Input.EKS)
	if !valid || site.clusterScope(call.stack.Input.EKS.Plan) != call.stack.ReceiptScope {
		return "running", nil, nil
	}
	owned, err := s.ownsStackKey(ctx, tx, *call, s.physicalStackKey(*call))
	if err != nil || !owned {
		return "running", nil, err
	}
	pre, err := site.pending(call.stack.Input.EKS.Plan, call.actor, call.attempt)
	if err != nil {
		return "", nil, err
	}
	if step.EKSReceipt != nil {
		pre = *step.EKSReceipt
	}
	call.stack.eksReceipt = pre
	call.stack.observation = uuid()
	call.observe = true
	step.EKSObservation = call.stack.observation
	if err = s.saveStackStep(ctx, tx, w, call.task, step); err != nil {
		return "", nil, err
	}
	task["configCheckAfter"] = workerTimestamp(now.Add(runtimeWriteTimeout + csbPollDelay))
	if err = saveDocument(ctx, tx, taskFamily, call.task, task); err != nil {
		return "", nil, err
	}
	return "running", call, nil
}
func (s service) sendEKS(ctx context.Context, call deploymentStepCall) error {
	netctx, cancel := context.WithTimeout(ctx, runtimeWriteTimeout)
	defer cancel()
	m := call.stack.Input.EKS
	if m == nil || s.provider.EKSBinding(call.app) != call.stackBinding {
		return nil
	}
	var site *eksRegisteredSite
	for _, candidate := range s.provider.eks.sites {
		if candidate.binding == m.Site && candidate.matches(m.Plan) {
			site = candidate
			break
		}
	}
	if site == nil || site.clusterScope(m.Plan) != call.stack.ReceiptScope {
		return nil
	}
	var result CSBStackReceipt
	var received eksSiteReceipt
	var outputs map[string]string
	if call.observe {
		received, result, outputs, _ = site.observe(netctx, m.Plan, m.Output, call.actor, call.attempt, call.stack.eksReceipt)
	} else {
		var action CSBStackOutcome
		received, action, _ = site.submit(netctx, m.Plan, call.actor, call.attempt, func(c context.Context) (bool, error) { return s.permitDeploymentWrite(c, call) })
		result.Outcome = action
	}
	persist, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer stop()
	return s.finishEKS(persist, call, received, result, outputs, time.Now())
}
func (s service) finishEKS(ctx context.Context, call deploymentStepCall, rec eksSiteReceipt, result CSBStackReceipt, outputs map[string]string, now time.Time) error {
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	e, err := s.pendingDeploymentReceipt(ctx, tx, call, eksStepType)
	if err != nil || e == nil {
		return err
	}
	step, owned := e.work.stackSteps[call.task]
	m := call.stack.Input.EKS
	site, ok := s.currentEKSSite(call.app, e.work, m)
	if !owned || !ok || !scopedStackMember(e.work, e.job, call.task, eksStepType) || call.stack.ReceiptScope != site.clusterScope(m.Plan) {
		return nil
	}
	row, sent, err := s.stackReceipt(ctx, tx, call)
	if err != nil {
		return err
	}
	progress := deploymentReceiptProgress{phase: "accepted", state: "running", kind: "checkJob", message: "等待已登记站点核对本次集群", nextRead: now.Add(csbPollDelay)}
	if !call.observe && result.Outcome == CSBStackAccepted {
		progress.nextRead = now.Add(10 * time.Second)
		progress.message = "建群已受理，等待首次查询"
	}
	write := func() error {
		if err := s.saveStackStep(ctx, tx, e.work, call.task, step); err != nil {
			return err
		}
		if err := storeDeploymentReceipt(ctx, tx, call, e, progress, now, sent); err != nil {
			return err
		}
		return tx.Commit()
	}
	if !sent {
		if call.observe || e.task.string("configPhase") != "preparing" {
			return nil
		}
		if result.Outcome == CSBStackRejected {
			step.Result = "fail"
			progress = deploymentReceiptProgress{phase: "rejected", state: "fail", kind: "taskFail", message: "登记范围存在同名集群或站点拒绝创建"}
			return write()
		}
		if result.Outcome != CSBStackNotSent {
			return nil
		}
		progress = deploymentReceiptProgress{phase: "ready", state: "running", kind: "checkJob", message: "尚未提交建群请求，等待完整清单和原授权"}
		return write()
	}
	if row.state != "sending" && row.state != "unknown" {
		return nil
	}
	if call.observe && (step.EKSObservation == "" || step.EKSObservation != call.stack.observation) {
		return nil
	}
	if !call.observe && step.EKSReceipt != nil && step.EKSReceipt.UID != "" && rec.UID != "" && rec.UID != step.EKSReceipt.UID {
		return nil
	}
	permitted, err := s.canDeployStack(ctx, tx, call.actor, e.work.action, true)
	if err != nil {
		return err
	}
	if call.observe {
		if !permitted {
			return nil
		}
		ok, err = s.checkResourceFunctionReads(ctx, tx, e.work, eksStepType, step.Input.FunctionReads)
		if err != nil || !ok {
			return err
		}
		if e.work.protectedDefaults {
			ok, err = s.canDecryptDeploymentDefaults(ctx, tx, call.actor)
			if err != nil || !ok {
				return err
			}
		}
		_, belongs, err := s.controlRun(ctx, tx, call.app, e.job, false)
		if err != nil || !belongs {
			return err
		}
	}
	owned, err = s.ownsStackKey(ctx, tx, call, s.physicalStackKey(call))
	if err != nil || !owned {
		return err
	}
	expected, err := site.pending(m.Plan, call.actor, call.attempt)
	if err != nil {
		return err
	}
	if rec.Site == expected.Site && rec.Plan == expected.Plan {
		// A late read begun before the create acknowledgement may only improve evidence.
		if prev := step.EKSReceipt; prev != nil {
			if prev.UID != "" && rec.UID == "" {
				rec.UID = prev.UID
			}
			if prev.Runtime != nil && prev.Runtime.Acknowledged && rec.Runtime != nil && !rec.Runtime.Acknowledged {
				rec.Runtime = prev.Runtime
			}
		}
		step.EKSReceipt = &rec
	}
	var remote, providerStatus string
	state := "unknown"
	e.body["clusterName"] = m.Plan["clusterName"]
	e.job["runtimeAwaitingReceipt"] = true
	if !call.observe && result.Outcome == CSBStackRejected {
		state = "rejected"
		step.Result = "fail"
		progress = deploymentReceiptProgress{phase: "rejected", state: "fail", kind: "taskFail", message: "站点拒绝创建集群"}
	} else if call.observe && result.Outcome == CSBStackRejected {
		if step.Result == "" {
			step.Result = "fail"
		}
		progress = deploymentReceiptProgress{phase: "unconfirmed", state: step.Result, kind: "taskFail", message: "站点拒绝查询，保留已派发的建群尝试", nextRead: now.Add(runtimeConfirmDelay)}
	} else if call.observe && result.Terminal && result.Outcome == CSBStackFailed {
		state = "rejected"
		providerStatus = result.Status
		if step.Result != "timeout" {
			step.Result = "fail"
		}
		progress = deploymentReceiptProgress{phase: "rejected", state: step.Result, kind: "taskFail", message: "站点报告集群创建失败"}
	} else if call.observe && result.Terminal && result.Outcome == CSBStackSucceeded && result.ID != "" && outputs[eksHeaderOutput] != "" && (m.Output == eksHeaderOutput && len(outputs) == 1 || len(outputs) == 2 && outputs[m.Output] == result.ID) {
		owned, err = s.holdStackKey(ctx, tx, call, s.stackRemoteKey(call, result.ID))
		if err != nil {
			return err
		}
		if owned {
			state, remote, providerStatus = "success", result.ID, result.Status
			e.body["clusterId"] = remote
			step.EKSClusterID, step.EKSOwner = remote, s.stackOwnerKey(call)
			if step.Result == "" && step.deadlineElapsed(now) {
				step.Result = "timeout"
			}
			if step.Result == "" && (e.job.string("status") == "fail" || !permitted) {
				step.Result = "fail"
			}
			if step.Result == "" {
				step.Result = "success"
				values := map[string]any{m.Output: outputs[m.Output], eksHeaderOutput: outputs[eksHeaderOutput]}
				if e.job.string("status") == "stop" || e.task.string("status") == "stop" {
					step.DeferredOutputs = values
				} else {
					if err = s.publishEKSCluster(ctx, tx, &e.work, step, values); err != nil {
						return err
					}
					e.work.stackSteps[call.task] = step
					if err = s.writeControlInputs(ctx, tx, e.job, &e.work, e.work.inputs); err != nil {
						return err
					}
				}
			}
			progress = deploymentReceiptProgress{phase: "verified", state: step.Result, kind: "endLog", message: "已核实本次集群的状态和受理编号"}
		} else {
			progress.message = "集群编号已由其他尝试认领，等待核对"
		}
	} else if call.observe && result.Outcome == CSBStackWaiting {
		providerStatus = "running"
	}
	if providerStatus != "" {
		e.body["clusterStatus"] = providerStatus
	}
	if state != "unknown" {
		if err = s.releasePhysicalStack(ctx, tx, call); err != nil {
			return err
		}
	}
	if call.observe {
		step.EKSObservation = ""
	}
	res, err := tx.ExecContext(ctx, `UPDATE liveops_appmodel_csb_stack_receipt SET state=$4,remote_id=nullif($5,''),provider_status=nullif($6,''),observed_at=clock_timestamp()
 WHERE job_id=$1 AND task_id=$2 AND attempt=$3 AND state IN ('sending','unknown')`, call.job, call.task, call.attempt, state, remote, providerStatus)
	if err = requireRuntimeWorkRow(res, err); err != nil {
		return err
	}
	return write()
}

func eksStepTimeout(point document, job document) int {
	n, _ := strconv.Atoi(point.string("timeOut"))
	return int(modelInstallDuration(modelInstallSpec{Timeout: n}, job) / time.Second)
}
