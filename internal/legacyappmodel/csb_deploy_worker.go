package legacyappmodel

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"liveops/internal/legacyconfigcenter"
	"liveops/internal/legacyobject"
)

func csbDeploymentTask(ctx context.Context, tx *sql.Tx, app string, order document) (document, error) {
	id := resourceNetworkID("csb-order-deploy-v1", order.string("id"))
	if order.string("executor") != csbAppExecutor || order.string("csbDeployTaskId") != id {
		return nil, nil
	}
	step, err := findDocument(ctx, tx, resourceTaskFamily, id, "taskId", app, false)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if step.string("opsId") != order.string("id") || step.string("taskType") != "deployApp" || step.string("createBy") != order.string("csbActor") || objectField(step, "execBody").string("appModuleId") != order.string("deployAppId") {
		return nil, nil
	}
	return step, nil
}

func csbDeploymentJob(ctx context.Context, tx *sql.Tx, app string, order, step document) (document, error) {
	id := objectField(step, "execResult").string("jobId")
	if !validHistoricalEC2ID(id) || id != objectField(step, "execBody").string("jobId") {
		return nil, nil
	}
	job, err := findDocument(ctx, tx, modelJobFamily, id, "jobId", app, false)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !csbRootMatches(order, step, job) {
		return nil, nil
	}
	return job, nil
}

func csbRootMatches(order, step, job document) bool {
	return job.string("pluginType") == csbAppPlugin && job["runtimeGlobalWork"] == true &&
		job.string("jobId") == objectField(step, "execResult").string("jobId") && job.string("jobId") == objectField(step, "execBody").string("jobId") &&
		job.string("opsId") == order.string("id") && job.string("csbDeployTaskId") == step.string("taskId") &&
		job.string("createBy") == order.string("csbActor") && job.string("amId") == order.string("deployAppId") &&
		job.string("regions") == order.string("deployConfId") && job.string("jobName") == "OpenService_system" && job.string("parentId") == "" && job.string("groupId") == ""
}

func csbCompletedJobStatus(job document) string {
	state := job.string("status")
	if state == "stop" && job["csbOrderDeadline"] == true {
		return "timeout"
	}
	if !terminalJob(state) || job.string("stopScope") == "scheduler" || job["runtimeAwaitingReceipt"] == true {
		return ""
	}
	return state
}

// The saved initAgent list preserves the order used at enrollment. No host
// supplied by a browser or by another order participates in VM substitution.
func csbDeploymentHosts(order, node document) (map[string]any, bool) {
	number := order.string("providerJobId")
	count, err := strconv.Atoi(order.string("macNum"))
	if err != nil || count < 1 || count > 100 || node.string("taskId") != resourceNetworkID("csb-init-agent-v1", order.string("id"), number) ||
		node.string("taskId") != order.string("csbNodeTaskId") || node.string("opsId") != order.string("id") || node.string("createBy") != order.string("csbActor") ||
		node.string("taskType") != "initAgent" || number == "" || node.string("status") != "success" || node.string("requiredNodes") != order.string("macNum") || node.string("confirmedNodes") != order.string("macNum") {
		return nil, false
	}
	body := objectField(node, "execBody")
	if body.string("receipt") != number {
		return nil, false
	}
	var nodes []resourceAgentNode
	raw, err := json.Marshal(body["nodes"])
	if err != nil || json.Unmarshal(raw, &nodes) != nil || len(nodes) != count {
		return nil, false
	}
	hosts := make(map[string]any, count)
	names, addresses, nodeIDs, instances := map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}
	for i, n := range nodes {
		ip, err := netip.ParseAddr(n.Address)
		if err != nil || ip.IsUnspecified() || ip.IsMulticast() || ip.Zone() != "" || !csbText(n.Host, 255) || strings.TrimSpace(n.Host) != n.Host ||
			n.Actor != order.string("csbActor") || !validHistoricalEC2ID(n.Instance) || n.Phase != "ready" || n.Attempt != 1 || n.Check < 1 || n.State != "active" || n.Status != "succeeded" || n.Node == "" || n.Work == "" {
			return nil, false
		}
		address := ip.Unmap().String()
		if names[n.Host] || addresses[address] || nodeIDs[n.Node] || instances[n.Instance] {
			return nil, false
		}
		names[n.Host], addresses[address], nodeIDs[n.Node], instances[n.Instance] = true, true, true, true
		hosts["VM"+strconv.Itoa(i+1)] = map[string]any{"hostName": n.Host, "ip": address}
	}
	return hosts, true
}

func (s service) csbJobPermission(ctx context.Context, tx *sql.Tx, app string, order, step document) (bool, error) {
	if order.string("ingressScope") != "" && !s.provider.allowsQueuedIngress(s.parameterEnvironment, app, environmentWork{family: resourceOrderFamily, executor: csbAppExecutor, actor: order.string("csbActor"), ingressActor: order.string("ingressActor"), ingressScope: order.string("ingressScope"), ingressService: order.string("ingressService")}) {
		return false, nil
	}
	ok, err := s.csbDeployAccess(ctx, tx, order.string("csbActor"), true)
	if !ok || err != nil {
		return false, err
	}
	if objectField(step, "execBody")["usesPassword"] == true {
		return s.canDeployStack(ctx, tx, order.string("csbActor"), legacyconfigcenter.ManagerPrefix+"/queryConfigs", true)
	}
	return true, nil
}

func (s service) startCSBDeployment(ctx context.Context, tx *sql.Tx, app string, order, step document, hosts map[string]any, now time.Time) error {
	body := objectField(step, "execBody")
	if body.string("jobId") != "" || step["execResult"] != nil || step.string("status") != "create" {
		return nil
	}
	b, err := base64.StdEncoding.DecodeString(body.string("snapshot"))
	if err != nil {
		return modelError("订单部署快照格式无效")
	}
	raw, err := legacyobject.OpenCredential(s.credentialKey, s.csbSnapshotOwner(app, order), b)
	if err != nil {
		return modelError("无法读取本订单的部署快照")
	}
	var snap csbDeploySnapshot
	if json.Unmarshal([]byte(raw), &snap) != nil || snap.Models[order.string("deployAppId")] == nil || snap.Protected != (body["usesPassword"] == true) {
		return modelError("本订单的部署快照不完整")
	}
	plan, binding, err := s.csbDeploymentPlan(ctx, tx, app, order, &snap, hosts, false)
	if err != nil {
		return err
	}
	if err := s.saveDeploymentPlan(ctx, tx, app, plan, binding, csbDeployAction); err != nil {
		return err
	}
	job := plan.job.string("jobId")
	body["jobId"] = job
	delete(body, "snapshot")
	step["execResult"] = document{"jobId": job}
	step["status"], step["providerPhase"], step["startDate"], step["lastUpdateTime"] = "running", csbDeployRunning, now.Format(timeFormat), now.Format(timeFormat)
	body["startedAt"] = workerTimestamp(now)
	step["execBody"] = body
	order["providerPhase"], order["providerStatus"], order["lastUpdateTime"] = csbDeployRunning, "running", now.Format(timeFormat)
	return saveCSBOrder(ctx, tx, order, step)
}

func (s service) reconcileCSBDeployment(ctx context.Context, app string, item environmentWork) error {
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var scope string
	err = tx.QueryRowContext(ctx, `SELECT coalesce(payload->>'csbScope','') FROM liveops_deployment_doc WHERE family=$1 AND id=$2 AND payload->>'appId'=$3 AND payload->>'executor'=$4`, resourceOrderFamily, item.id, app, csbAppExecutor).Scan(&scope)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	order, compute, err := s.boundCSBPair(ctx, tx, scope, app, item.id, item.actor)
	if err != nil || order == nil || order.string("workerCheckedAt") != item.claimAt || order.string("status") != "running" || compute.string("status") != "success" {
		return err
	}
	number := order.string("providerJobId")
	if number != compute.string("csbOrderReceipt") {
		return nil
	}
	step, err := csbDeploymentTask(ctx, tx, app, order)
	if err != nil || step == nil {
		return err
	}
	ok, err := s.csbJobPermission(ctx, tx, app, order, step)
	if err != nil || !ok {
		return err
	}
	node, err := findDocument(ctx, tx, resourceTaskFamily, order.string("csbNodeTaskId"), "taskId", app, false)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	ledgerKey := objectField(node, "execBody").string("computeOwnershipKey")
	if ledgerKey == "" {
		return nil
	}
	owned, err := reportOwned(ctx, tx, ledgerKey, s.csbOwner(app, item.id, compute.string("taskId")))
	if err != nil || !owned {
		return err
	}
	hosts, ok := csbDeploymentHosts(order, node)
	if !ok {
		return nil
	}
	now := time.Now()
	switch order.string("providerPhase") {
	case csbDeployQueued:
		if err := s.startCSBDeployment(ctx, tx, app, order, step, hosts, now); err != nil {
			return err
		}
	case csbDeployRunning:
		if step.string("status") != "running" {
			return nil
		}
		job, err := csbDeploymentJob(ctx, tx, app, order, step)
		if err != nil || job == nil {
			return err
		}
		state := csbCompletedJobStatus(job)
		if state == "" {
			start, err := time.Parse(time.RFC3339Nano, objectField(step, "execBody").string("startedAt"))
			ticks, e := strconv.Atoi(step.string("timeOut"))
			if err != nil || e != nil || ticks < 1 || now.Sub(start) <= time.Duration(ticks)*10*time.Second || terminalJob(job.string("status")) {
				return nil
			}
			// An elapsed order deadline stops future work. A sent receipt may
			// still be observed and is never reissued after this deadline.
			if err := terminateJobGraph(ctx, tx, app, job, "stop", now.Format(timeFormat), map[string]bool{}); err != nil {
				return err
			}
			job["csbOrderDeadline"] = true
			if err := saveDocument(ctx, tx, modelJobFamily, job.string("jobId"), job); err != nil {
				return err
			}
			state = "timeout"
		}
		phase := map[string]string{"success": csbFinished, "fail": csbDeployFailed, "timeout": csbDeployTimeout, "stop": csbDeployStopped}[state]
		if phase == "" {
			return nil
		}
		stamp := now.Format(timeFormat)
		step["status"], step["providerPhase"], step["lastUpdateTime"], step["endDate"] = state, phase, stamp, stamp
		order["status"], order["providerPhase"], order["providerStatus"], order["lastUpdateTime"], order["endTime"] = state, phase, state, stamp, stamp
		if err := saveCSBOrder(ctx, tx, order, step); err != nil {
			return err
		}
	default:
		return nil
	}
	return tx.Commit()
}

func deploymentDriver(job document) string {
	if job.string("pluginType") == csbAppPlugin {
		return job.string("csbAppDriver")
	}
	return job.string("pluginType")
}

// A job still belongs to its order when paused. Readback of an already sent
// request may proceed, but a new action requires the live order and grants.
func (s service) csbControlAllowed(ctx context.Context, tx *sql.Tx, app string, job document, execute bool) (bool, error) {
	order, err := findDocument(ctx, tx, resourceOrderFamily, job.string("opsId"), "id", app, false)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	step, err := csbDeploymentTask(ctx, tx, app, order)
	if err != nil || step == nil || !csbRootMatches(order, step, job) {
		return false, err
	}
	if !execute {
		return true, nil
	}
	if order.string("status") != "running" || order.string("providerPhase") != csbDeployRunning || step.string("status") != "running" {
		return false, nil
	}
	return s.csbJobPermission(ctx, tx, app, order, step)
}

func (s service) changeCSBJobSchedule(ctx context.Context, tx *sql.Tx, order document, next string) error {
	app := order.string("appId")
	step, err := csbDeploymentTask(ctx, tx, app, order)
	if err != nil {
		return err
	}
	if step == nil {
		return modelError("订单找不到关联的应用部署步骤")
	}
	job, err := csbDeploymentJob(ctx, tx, app, order, step)
	if err != nil {
		return err
	}
	if job == nil {
		return modelError("订单找不到已受理的应用作业")
	}
	body := objectField(step, "execBody")
	now := time.Now()
	if next == "stop" && !terminalJob(job.string("status")) {
		if err := terminateJobGraph(ctx, tx, app, job, "stop", now.Format(timeFormat), map[string]bool{}); err != nil {
			return err
		}
		body["pausedByOrderAt"] = workerTimestamp(now)
	} else if next == "running" && body.string("pausedByOrderAt") != "" {
		ok, err := s.csbJobPermission(ctx, tx, app, order, step)
		if err != nil {
			return err
		}
		if !ok {
			return modelError("当前订单的原账号已失去部署权限")
		}
		if job.string("status") == "stop" && job.string("stopScope") == "scheduler" {
			if _, err := s.resumeRuntimeDeployment(ctx, tx, app, job, now.Format(timeFormat)); err != nil {
				return err
			}
		}
		paused, err := time.Parse(time.RFC3339Nano, body.string("pausedByOrderAt"))
		start, startErr := time.Parse(time.RFC3339Nano, body.string("startedAt"))
		if err == nil && startErr == nil && now.After(paused) {
			body["startedAt"] = workerTimestamp(start.Add(now.Sub(paused)))
		}
		delete(body, "pausedByOrderAt")
	} else {
		return nil
	}
	step["execBody"] = body
	return saveDocument(ctx, tx, resourceTaskFamily, step.string("taskId"), step)
}
