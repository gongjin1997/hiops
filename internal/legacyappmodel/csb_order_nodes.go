package legacyappmodel

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"
)

const csbAwaitNodes = "csb-awaiting-nodes"
const csbFinished = "csb-finished"

func csbOutputText(row document, keys ...string) (string, bool) {
	var value string
	for _, key := range keys {
		raw, present := row[key]
		if !present {
			continue
		}
		text, ok := raw.(string)
		if !ok || text == "" || value != "" && value != text {
			return "", false
		}
		value = text
	}
	return value, true
}

// Whitelist the few fields needed to identify an enrolled node. CSB output
// records may also carry root-key and arbitrary template-defined values.
func csbNodeOutputs(receipt string, outputs document) []resourceAgentNode {
	if len(outputs) == 0 || len(outputs) > 100 {
		return nil
	}
	var nodes []resourceAgentNode
	ids, names, addresses := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, key := range slices.Sorted(maps.Keys(outputs)) {
		row := csbObject(outputs[key])
		host, okHost := csbOutputText(row, "hostname", "host-name", "hostName", "host_name")
		address, okAddr := csbOutputText(row, "ip", "ip_address", "ipAddress", "ip-address")
		instance, okInstance := csbOutputText(row, "id", "instanceId", "instance_id")
		ip, err := netip.ParseAddr(address)
		if !csbText(key, 512) || !okHost || !csbText(host, 255) || strings.TrimSpace(host) != host ||
			!okAddr || err != nil || ip.Zone() != "" || ip.IsUnspecified() || ip.IsMulticast() || !okInstance {
			return nil
		}
		address = ip.Unmap().String()
		if instance == "" {
			// Some on-wire templates return a named output rather than a cloud
			// instance ID. The native bridge also requires the exact host and IP.
			instance = resourceNetworkID("csb-machine-output", receipt, key, host, address)
		}
		if !validHistoricalEC2ID(instance) || ids[instance] || names[host] || addresses[address] {
			return nil
		}
		ids[instance], names[host], addresses[address] = true, true, true
		nodes = append(nodes, resourceAgentNode{Instance: instance, Host: host, Address: address, Phase: "start", Attempt: 1})
	}
	return nodes
}

func attachCSBNodes(ctx context.Context, tx *sql.Tx, app string, order, step document, nodes []resourceAgentNode, now time.Time) (bool, error) {
	count, err := strconv.Atoi(order.string("macNum"))
	if err != nil || count == 0 || len(nodes) != count || order.string("status") != "running" {
		return false, nil
	}
	id := resourceNetworkID("csb-init-agent-v1", order.string("id"), step.string("csbOrderReceipt"))
	for i := range nodes {
		nodes[i].Actor = order.string("csbActor")
	}
	body := document{"receipt": step.string("csbOrderReceipt"), "nodes": nodes}
	nodeTask := document{"taskId": id, "appId": app, "opsId": order.string("id"), "taskType": "initAgent", "taskName": "确认环境节点",
		"status": "running", "timeOut": step["timeOut"], "orderBy": 2, "createTime": now.Format(timeFormat),
		"createBy": order.string("csbActor"), "requiredNodes": count, "confirmedNodes": 0, "execBody": body}
	if err := saveDocument(ctx, tx, resourceTaskFamily, id, nodeTask); err != nil {
		return false, err
	}
	order["csbNodeTaskId"] = id
	return true, nil
}

func csbNodeExpired(order, step document, now time.Time) bool {
	start, err := time.Parse(time.RFC3339Nano, order.string("csbNodeStartedAt"))
	ticks, errTicks := strconv.Atoi(step.string("timeOut"))
	return err == nil && errTicks == nil && ticks > 0 && now.Sub(start) > time.Duration(ticks)*10*time.Second
}

func (s service) loadCSBNodeTask(ctx context.Context, tx *sql.Tx, reader *CSBOrderReader, app string, item environmentWork) (document, document, []resourceAgentNode, error) {
	order, compute, err := s.nativeCSBPair(ctx, tx, reader, app, item.id, item.actor)
	if err != nil || order == nil || order.string("status") != "running" || order.string("providerPhase") != csbAwaitNodes ||
		order.string("workerCheckedAt") != item.claimAt || compute.string("status") != "success" {
		return nil, nil, nil, err
	}
	receipt := order.string("providerJobId")
	taskID := resourceNetworkID("csb-init-agent-v1", item.id, receipt)
	if compute.string("csbOrderReceipt") != receipt || taskID != order.string("csbNodeTaskId") {
		return nil, nil, nil, nil
	}
	owned, err := csbOwnsNumber(ctx, tx, reader, s.csbOwner(app, item.id, compute.string("taskId")), receipt)
	if err != nil || !owned {
		return nil, nil, nil, err
	}
	allowed, err := s.canDeployStack(ctx, tx, item.actor, CSBOrderPath, true)
	if err != nil || !allowed {
		return nil, nil, nil, err
	}
	task, err := findDocument(ctx, tx, resourceTaskFamily, taskID, "taskId", app, false)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, nil, nil
	}
	if err != nil {
		return nil, nil, nil, err
	}
	body := objectField(task, "execBody")
	count, _ := strconv.Atoi(order.string("macNum"))
	if task.string("opsId") != item.id || task.string("taskType") != "initAgent" || task.string("createBy") != item.actor ||
		task.string("status") != "running" || body.string("receipt") != receipt || count < 1 || count > 100 {
		return nil, nil, nil, nil
	}
	raw, err := json.Marshal(body["nodes"])
	if err != nil {
		return nil, nil, nil, err
	}
	var nodes []resourceAgentNode
	if json.Unmarshal(raw, &nodes) != nil || len(nodes) != count {
		return nil, nil, nil, modelError("CSB 订单节点回执不完整")
	}
	for _, n := range nodes {
		if n.Actor != item.actor || !validHistoricalEC2ID(n.Instance) || n.Host == "" || n.Address == "" || n.Attempt != 1 ||
			(n.Phase != "start" && n.Phase != "verify" && n.Phase != "ready" && n.Phase != "fail") ||
			((n.Phase == "verify" || n.Phase == "ready") && (n.Check < 1 || n.Node == "")) {
			return nil, nil, nil, modelError("CSB 订单节点回执与原环境不一致")
		}
	}
	return order, task, nodes, nil
}

func (s service) reconcileCSBNodes(ctx context.Context, reader *CSBOrderReader, app string, item environmentWork, call csbOrderCall) error {
	if s.resourceAgent == nil {
		return nil
	}
	check := func(ctx context.Context) (document, document, []resourceAgentNode, error) {
		tx, err := s.lockWrites(ctx)
		if err != nil {
			return nil, nil, nil, err
		}
		defer tx.Rollback()
		return s.loadCSBNodeTask(ctx, tx, reader, app, item)
	}
	_, task, nodes, err := check(ctx)
	if err != nil || task == nil {
		return err
	}
	operation := s.resourceAgent
	s.resourceAgent = func(ctx context.Context, in ResourceAgentWork) (ResourceAgentReceipt, error) {
		_, current, _, err := check(ctx)
		if err != nil || current == nil {
			return ResourceAgentReceipt{Status: "waiting-approval"}, err
		}
		return operation(ctx, in)
	}
	progress, err := s.observeResourceAgentNodes(ctx, app, item.id, task.string("taskId"), call.actor, nodes, false)
	if err != nil || !progress.changed {
		return err
	}
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	order, task, _, err := s.loadCSBNodeTask(ctx, tx, reader, app, item)
	if err != nil || task == nil {
		return err
	}
	body := objectField(task, "execBody")
	body["nodes"] = nodes
	task["execBody"] = body
	confirmed := 0
	for _, n := range nodes {
		if n.Phase == "ready" {
			confirmed++
		}
	}
	task["confirmedNodes"] = confirmed
	now := time.Now().Format(timeFormat)
	order["lastUpdateTime"], task["lastUpdateTime"] = now, now
	if progress.failed || progress.allReady {
		status, phase := "success", csbFinished
		if progress.failed {
			status, phase = "fail", "csb-node-failed"
		}
		order["status"], order["providerPhase"], order["providerStatus"], order["endTime"] = status, phase, status, now
		task["status"], task["providerPhase"], task["endDate"] = status, phase, now
		if progress.allReady && !progress.failed && order.string("executor") == csbAppExecutor {
			body["computeOwnershipKey"] = csbResourceKey(reader, "order", order.string("providerJobId"))
			task["execBody"] = body
			order["status"], order["providerPhase"], order["providerStatus"] = "running", csbDeployQueued, "queued"
			delete(order, "endTime")
			delete(order, "workerCheckedAt")
		}
	}
	if err := saveCSBOrder(ctx, tx, order, task); err != nil {
		return err
	}
	return tx.Commit()
}
