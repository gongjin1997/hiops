package legacyappmodel

import (
	"context"
	"database/sql"
	"slices"
	"time"

	"liveops/internal/legacycmdb"
)

func (s service) sendECS(ctx context.Context, call deploymentStepCall) error {
	site := s.ecsCallSite(call)
	if site == nil {
		return nil
	}
	m := call.stack.Input.ECS
	netctx, cancel := context.WithTimeout(ctx, runtimeWriteTimeout)
	defer cancel()
	id := call.stack.remoteID
	var receipt CSBStackReceipt
	var hosts []ECSHost
	var nodes []resourceAgentNode
	var confirmedFailure bool
	if call.stack.recoverECS {
		result, _, err := site.observe(netctx, m.Plan, call.actor, call.attempt, "")
		receipt.Outcome = CSBStackUnknown
		if err == nil && result.ID != "" && (result.Outcome == CSBStackAccepted || result.Outcome == CSBStackWaiting || result.Outcome == CSBStackSucceeded || result.Outcome == CSBStackFailed) {
			receipt = CSBStackReceipt{ID: result.ID, Outcome: CSBStackAccepted}
		}
	} else if !call.observe {
		receipt, _ = site.submit(netctx, m.Plan, call.actor, call.attempt, func(c context.Context) (bool, error) { return s.permitDeploymentWrite(c, call) })
	} else if len(call.stack.ecsHosts) == 0 {
		receipt, hosts, _ = site.observe(netctx, m.Plan, call.actor, call.attempt, id)
		if receipt.Outcome == CSBStackFailed && receipt.Terminal {
			confirmedFailure, _ = site.confirm(netctx, m.Plan, call.actor, call.attempt, id)
		}
	} else {
		hosts = call.stack.ecsHosts
		nodes = call.stack.ecsNodes
		receipt = CSBStackReceipt{Outcome: CSBStackWaiting, ID: id, Status: ecsHostWaiting}
		if allowed, err := s.ecsNodeDispatchAllowed(netctx, call); err != nil {
			return err
		} else if allowed {
			var err error
			nodes, receipt.Outcome, err = s.observeECSNodes(netctx, call, hosts, nodes)
			if err != nil {
				return err
			}
			receipt.Terminal = receipt.Outcome == CSBStackSucceeded || receipt.Outcome == CSBStackFailed
			if receipt.Outcome == CSBStackSucceeded {
				receipt.Status = "ready"
			} else if receipt.Outcome == CSBStackFailed {
				receipt.Status = "node-failed"
			}
		}
	}
	persist, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer stop()
	if !call.observe {
		return s.finishCSBStack(persist, call, receipt, time.Now())
	}
	return s.finishECSObservation(persist, call, receipt, hosts, nodes, confirmedFailure, time.Now())
}

func (s service) ecsReceiptOwner(ctx context.Context, tx *sql.Tx, call deploymentStepCall) (*deploymentReceipt, admittedStackStep, bool, error) {
	out := admittedStackStep{}
	e, err := s.pendingDeploymentReceipt(ctx, tx, call, ecsStepType)
	if err != nil || e == nil {
		return nil, out, false, err
	}
	step, ok := e.work.stackSteps[call.task]
	if !ok || step.Disabled || !scopedStackMember(e.work, e.job, call.task, ecsStepType) {
		return nil, out, false, nil
	}
	site, ok := s.currentECSSite(call.app, e.work, step.Input.ECS)
	if !ok || site.scope() != call.stack.ReceiptScope || call.stack.Input.ECS.Site != step.Input.ECS.Site {
		return nil, out, false, nil
	}
	row, found, err := s.stackReceipt(ctx, tx, call)
	if err != nil || !found || row.state != "accepted" || row.remoteID != call.stack.remoteID || row.observation == "" || row.observation != call.stack.observation {
		return nil, out, false, err
	}
	for _, key := range []string{s.physicalStackKey(call), s.stackRemoteKey(call, row.remoteID)} {
		owned, err := s.ownsStackKey(ctx, tx, call, key)
		if err != nil || !owned {
			return nil, out, false, err
		}
	}
	_, linked, err := s.controlRun(ctx, tx, call.app, e.job, false)
	if err != nil || !linked {
		return nil, out, false, err
	}
	allowed, err := s.canDeployStack(ctx, tx, call.actor, e.work.action, true)
	if err != nil {
		return nil, out, false, err
	}
	if allowed {
		allowed, err = s.checkResourceFunctionReads(ctx, tx, e.work, ecsStepType, step.Input.FunctionReads)
		if err != nil {
			return nil, out, false, err
		}
	}
	if allowed && e.work.protectedDefaults {
		allowed, err = s.canDecryptDeploymentDefaults(ctx, tx, call.actor)
		if err != nil {
			return nil, out, false, err
		}
	}
	return e, step, allowed, nil
}

func (s service) ecsNodeDispatchAllowed(ctx context.Context, call deploymentStepCall) (bool, error) {
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	entry, step, allowed, err := s.ecsReceiptOwner(ctx, tx, call)
	if err != nil || entry == nil || !allowed || step.Result != "" || step.deadlineElapsed(time.Now()) || entry.job.string("status") != "running" || entry.task.string("status") != "running" {
		return false, err
	}
	run, graph, err := s.controlRun(ctx, tx, call.app, entry.job, true)
	if err != nil || !graph || run != nil && (run.string("status") == "stop" || terminalJob(run.string("status"))) {
		return false, err
	}
	return slices.Equal(step.ECSHosts, call.stack.ecsHosts), nil
}

// Poll the enrolled agent's fixed status action. The cloud receipt alone
// cannot certify a host. Keep identities and the cohort order across restarts.
func (s service) observeECSNodes(ctx context.Context, call deploymentStepCall, hosts []ECSHost, previous []resourceAgentNode) ([]resourceAgentNode, CSBStackOutcome, error) {
	nodes := slices.Clone(previous)
	if len(nodes) == 0 {
		for _, host := range hosts {
			nodes = append(nodes, resourceAgentNode{Instance: host.ID, Host: host.Name, Address: host.IP, Phase: "verify", Actor: call.actor, Check: 1, Attempt: 1})
		}
	}
	if len(nodes) != len(hosts) || len(nodes) == 0 {
		return nil, CSBStackFailed, nil
	}
	if s.resourceAgent == nil {
		return nodes, CSBStackWaiting, nil
	}
	ready := 0
	identities := map[string]bool{}
	for i := range nodes {
		node := &nodes[i]
		host := hosts[i]
		if node.Instance != host.ID || node.Host != host.Name || node.Address != host.IP || node.Check < 1 || node.Actor != call.actor {
			return nodes, CSBStackFailed, nil
		}
		if node.Phase != "ready" {
			allowed, err := s.ecsNodeDispatchAllowed(ctx, call)
			if err != nil || !allowed {
				return nodes, CSBStackWaiting, err
			}
			work, err := s.resourceAgent(ctx, ResourceAgentWork{AppID: call.app, Actor: call.actor, OrderID: call.job, TaskID: call.task, InstanceID: host.ID, HostName: host.Name, Address: host.IP, ExpectedNodeID: node.Node, Attempt: node.Check, Action: "status"})
			if err != nil {
				return nodes, CSBStackWaiting, err
			}
			if work.NodeID != "" {
				if node.Node != "" && node.Node != work.NodeID {
					return nodes, CSBStackFailed, nil
				}
				node.Node = work.NodeID
			}
			if work.WorkID != "" && (work.HostName != host.Name || work.Address != host.IP || node.Work != "" && work.WorkID != node.Work) {
				return nodes, CSBStackFailed, nil
			}
			node.Status, node.State = work.Status, work.State
			if work.WorkID != "" {
				node.Work = work.WorkID
			}
			switch work.Status {
			case "succeeded":
				if work.WorkID == "" || work.NodeID == "" {
					return nodes, CSBStackFailed, nil
				}
				if work.State == "active" {
					node.Phase = "ready"
				} else {
					node.Check++
					node.Work = ""
				}
			case "binding-changed", "failed":
				node.Phase = "fail"
				return nodes, CSBStackFailed, nil
			case "expired", "unknown":
				node.Check++
				node.Work = ""
			}
		}
		if node.Node != "" {
			if identities[node.Node] {
				return nodes, CSBStackFailed, nil
			}
			identities[node.Node] = true
		}
		if node.Phase == "ready" {
			ready++
		}
	}
	if ready == len(hosts) {
		return nodes, CSBStackSucceeded, nil
	}
	return nodes, CSBStackWaiting, nil
}

func (s service) finishECSObservation(ctx context.Context, call deploymentStepCall, receipt CSBStackReceipt, hosts []ECSHost, nodes []resourceAgentNode, confirmedFailure bool, now time.Time) error {
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	e, step, allowed, err := s.ecsReceiptOwner(ctx, tx, call)
	if err != nil || e == nil {
		return err
	}
	if receipt.ID != "" && receipt.ID != call.stack.remoteID {
		return nil
	}
	m := step.Input.ECS
	state := "accepted"
	if step.Result == "" && step.deadlineElapsed(now) {
		step.Result = "timeout"
	}
	if step.Result == "" && (!allowed || e.job.string("status") == "fail") {
		step.Result = "fail"
	}
	stopped := e.job.string("status") == "stop" || e.task.string("status") == "stop"
	progress := deploymentReceiptProgress{phase: "accepted", state: "running", kind: "checkJob", message: "等待云主机部署回执", nextRead: now.Add(csbPollDelay)}
	e.body["deployId"], e.body["stackName"] = call.stack.remoteID, m.Plan.SourceName
	if receipt.Status != "" {
		e.body["ecsStatus"] = receipt.Status
	}
	if len(receipt.ResourceCounts) > 0 {
		e.body["resourceCounts"] = receipt.ResourceCounts
	}
	switch {
	case receipt.Outcome == CSBStackRejected:
		if step.Result == "" {
			step.Result = "fail"
		}
		progress.message = "云站点拒绝查询，保留已派发的作业编号"
		progress.nextRead = now.Add(runtimeConfirmDelay)
	case receipt.Outcome == CSBStackFailed && receipt.Terminal:
		if len(nodes) > 0 {
			step.ECSNodes = nodes
		}
		if confirmedFailure || len(step.ECSHosts) > 0 {
			state = "fail"
		} else {
			progress.nextRead = now.Add(runtimeConfirmDelay)
		}
		if step.Result != "timeout" {
			step.Result = "fail"
		}
		progress.message = "云部署或节点状态核验失败"
	case len(hosts) > 0:
		if len(hosts) != m.Plan.Count || len(step.ECSHosts) > 0 && !slices.Equal(step.ECSHosts, hosts) {
			return errECSSiteSelection
		}
		if len(step.ECSHosts) == 0 {
			if receipt.Outcome != CSBStackSucceeded || !receipt.Terminal {
				return nil
			}
			step.ECSHosts = slices.Clone(hosts)
		}
		if !stopped && allowed && step.Result == "" && !step.ECSDelivered {
			if err = e.work.publishECSHosts(m.Output, step.ECSHosts); err != nil {
				return err
			}
			step.ECSDelivered = true
		}
		if len(nodes) > 0 {
			step.ECSNodes = nodes
		}
		progress.phase, progress.message = "waitingNodes", "云主机清单已就绪，正在核对本环境节点"
		if step.Result != "" {
			// A completed cloud request can be retired after timeout or revocation
			// without issuing a new node action or unblocking the original graph.
			state = "success"
			progress.message = "已核对云端结果，原步骤保持终止"
		} else if len(nodes) > 0 && receipt.Outcome == CSBStackSucceeded && receipt.Terminal && !stopped {
			if len(nodes) != len(hosts) {
				return errECSSiteSelection
			}
			for i, n := range nodes {
				if n.Phase != "ready" || n.Node == "" || n.Work == "" || n.Instance != hosts[i].ID || n.Host != hosts[i].Name || n.Address != hosts[i].IP {
					return errECSSiteSelection
				}
			}
			verified, err := s.verifyECSNodeReceipts(ctx, tx, call, nodes)
			if err != nil {
				return err
			}
			if !verified {
				state, step.Result, progress.message = "fail", "fail", "节点登记在最终核验前发生变化"
				break
			}
			state, step.Result = "success", "success"
			progress.message = "全部云主机已由本环境节点确认"
			// Like the original reporting call, an inventory failure is tracked
			// separately from the already established VM and node terminal state.
			cohort := make([]legacycmdb.DeploymentHost, 0, len(nodes))
			for _, n := range nodes {
				cohort = append(cohort, legacycmdb.DeploymentHost{Name: n.Host, Address: n.Address, NodeBinding: n.Node})
			}
			reported, reportErr := legacycmdb.ReportECSDeploymentHosts(ctx, tx, call.app, call.actor, cohort)
			if reportErr != nil {
				return reportErr
			}
			if reported {
				e.body["cmdbReport"] = "success"
			} else {
				e.body["cmdbReport"] = "unconfirmed"
			}
		}
	}
	if len(step.ECSHosts) > 0 && (allowed || len(step.ECSNodes) > 0) {
		if err = s.recordECSTargetLogs(ctx, tx, call, step, now); err != nil {
			return err
		}
	}
	if state != "accepted" {
		if err = s.releasePhysicalStack(ctx, tx, call); err != nil {
			return err
		}
		progress.nextRead = time.Time{}
		progress.phase, progress.kind = "verified", "endLog"
		if step.Result == "fail" || step.Result == "timeout" {
			progress.kind = "taskFail"
		}
	}
	if step.Result != "" {
		progress.state = step.Result
	}
	e.work.stackSteps[call.task] = step
	if err = s.writeControlInputs(ctx, tx, e.job, &e.work, e.work.inputs); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `UPDATE liveops_appmodel_csb_stack_receipt SET state=$4,provider_status=coalesce(nullif($5,''),provider_status),observation=NULL,observed_at=clock_timestamp()
 WHERE job_id=$1 AND task_id=$2 AND attempt=$3 AND remote_id=$6 AND observation=$7 AND state='accepted'`, call.job, call.task, call.attempt, state, receipt.Status, call.stack.remoteID, call.stack.observation)
	if err = requireRuntimeWorkRow(res, err); err != nil {
		return err
	}
	if err = storeDeploymentReceipt(ctx, tx, call, e, progress, now, true); err != nil {
		return err
	}
	return tx.Commit()
}
