package legacyappmodel

import (
	"context"
	"time"
)

func (s service) sendComponent(ctx context.Context, call deploymentStepCall) CSBStackReceipt {
	m := call.stack.Input.Component
	site := s.provider.preparedComponentSite(call.app, m)
	if site == nil || !s.currentComponentCall(call) {
		return CSBStackReceipt{Outcome: CSBStackNotSent}
	}
	if call.stack.recoverComponent {
		if site.kube != nil {
			id, ok, _ := site.kube.recover(ctx, m.Spec, call.attempt)
			if ok {
				return CSBStackReceipt{Outcome: CSBStackAccepted, ID: id}
			}
		}
		return CSBStackReceipt{Outcome: CSBStackUnknown}
	}
	before := func(ctx context.Context) (bool, error) { return s.permitDeploymentWrite(ctx, call) }
	var result CSBStackReceipt
	if site.kube != nil {
		if call.observe {
			result, _ = site.kube.observe(ctx, m.Spec, call.attempt, call.stack.remoteID, call.stack.knownServices, func(ctx context.Context, name string) (bool, error) { return s.permitComponentService(ctx, call, name) })
		} else {
			result, _ = site.kube.submit(ctx, m.Spec, call.attempt, before)
		}
	} else if call.observe {
		result, _ = site.queryRuntime(ctx, call.actor, call.attempt, call.stack.remoteID, m, false)
	} else {
		result, _ = site.submitRuntime(ctx, call.actor, call.attempt, m, before)
	}
	return result
}

// Persist a separate, one-shot dispatch marker for each Service. A crash
// between this commit and the API response leaves only GET available.
func (s service) permitComponentService(ctx context.Context, call deploymentStepCall, name string) (bool, error) {
	if !call.observe || !s.currentComponentCall(call) {
		return false, nil
	}
	m := call.stack.Input.Component
	site := s.provider.preparedComponentSite(call.app, m)
	if site == nil || site.kube == nil {
		return false, nil
	}
	eligible := false
	for _, service := range site.kube.services(m.Spec, call.attempt) {
		if name == service.name {
			eligible = true
			break
		}
	}
	if !eligible {
		return false, nil
	}
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	entry, err := s.pendingDeploymentReceipt(ctx, tx, call, componentStepType)
	if err != nil || entry == nil {
		return false, err
	}
	now := time.Now()
	step, owned := entry.work.stackSteps[call.task]
	if !owned || step.Result != "" || step.Disabled || step.deadlineElapsed(now) || step.Input.Component == nil || step.Input.Component.Target != m.Target ||
		!entry.work.componentAdmitted(m) || entry.job.string("status") != "running" || entry.task.string("status") != "running" ||
		!scopedStackMember(entry.work, entry.job, call.task, componentStepType) || step.ComponentServiceWrites[name] || step.ComponentServices[name] != "" {
		return false, nil
	}
	run, graph, err := s.controlRun(ctx, tx, call.app, entry.job, true)
	if err != nil || !graph || run != nil && terminalJob(run.string("status")) {
		return false, err
	}
	allowed, err := s.canDeployStack(ctx, tx, call.actor, entry.work.action, true)
	if err != nil || !allowed {
		return false, err
	}
	allowed, err = s.checkResourceFunctionReads(ctx, tx, entry.work, componentStepType, step.Input.FunctionReads)
	if err != nil || !allowed {
		return false, err
	}
	if entry.work.protectedDefaults {
		allowed, err = s.canDecryptDeploymentDefaults(ctx, tx, call.actor)
		if err != nil || !allowed {
			return false, err
		}
	}
	row, found, err := s.stackReceipt(ctx, tx, call)
	if err != nil || !found || row.state != "accepted" || row.remoteID != call.stack.remoteID || row.observation == "" || row.observation != call.stack.observation {
		return false, err
	}
	for _, key := range []string{s.physicalStackKey(call), s.stackRemoteKey(call, row.remoteID)} {
		owns, err := s.ownsStackKey(ctx, tx, call, key)
		if err != nil || !owns {
			return false, err
		}
	}
	if step.ComponentServiceWrites == nil {
		step.ComponentServiceWrites = map[string]bool{}
	}
	step.ComponentServiceWrites[name] = true
	if err = s.saveStackStep(ctx, tx, entry.work, call.task, step); err != nil {
		return false, err
	}
	err = tx.Commit()
	return err == nil, err
}

func (step *admittedStackStep) recordComponentServices(receipt CSBStackReceipt) (bool, error) {
	changed := false
	for name, id := range receipt.ComponentServices {
		if step.Input.Component == nil || !componentUID.MatchString(id) {
			return false, errComponentReceipt
		}
		spec := step.Input.Component.Spec
		if !(name == spec.Name && spec.ServiceStatus == "enable" || name == spec.Name+"-headless" && spec.Type == "statefulSet") {
			return false, errComponentReceipt
		}
		old := step.ComponentServices[name]
		if old != "" && old != id {
			return false, errComponentReceipt
		}
		if old == "" {
			if step.ComponentServices == nil {
				step.ComponentServices = map[string]string{}
			}
			step.ComponentServices[name] = id
			changed = true
		}
	}
	return changed, nil
}
