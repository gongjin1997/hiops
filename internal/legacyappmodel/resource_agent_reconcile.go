package legacyappmodel

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"time"
)

type resourceAgentNode struct {
	Instance string `json:"instanceId"`
	Host     string `json:"hostName,omitempty"`
	Address  string `json:"address,omitempty"`
	Node     string `json:"nodeId,omitempty"`
	Actor    string `json:"actor,omitempty"`
	Work     string `json:"workId,omitempty"`
	State    string `json:"observedState,omitempty"`
	Status   string `json:"status"`
	Phase    string `json:"phase"`
	Attempt  int    `json:"attempt"`
	Check    int    `json:"checkAttempt"`
}

func (s service) refreshResourceAgents(ctx context.Context, app, id string) error {
	if s.resourceAgent == nil {
		return nil
	}
	var raw []byte
	err := s.db.QueryRowContext(ctx, `
SELECT payload FROM liveops_deployment_doc WHERE family=$1 AND id=$2 AND payload->>'appId'=$3
 AND payload->>'executor'=$4 AND payload->>'status'='running' AND payload->>'providerPhase'='requires-agent'`,
		resourceOrderFamily, id, app, hwcResourceExecutor).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	order, err := decodeDocument(raw)
	if err != nil {
		return err
	}
	taskID := resourceNetworkID(id, "initAgent")
	var current, compute []byte
	err = s.db.QueryRowContext(ctx, `
SELECT a.payload,h.payload FROM liveops_deployment_doc a JOIN liveops_deployment_doc h
 ON h.family=a.family AND h.id=$4 AND h.payload->>'appId'=$3 AND h.payload->>'opsId'=$5
 AND h.payload->>'taskType'='createEC2' AND h.payload->>'status'='success'
 WHERE a.family=$1 AND a.id=$2 AND a.payload->>'appId'=$3 AND a.payload->>'opsId'=$5
 AND a.payload->>'taskType'='initAgent' AND a.payload->>'status' IN ('create','running')`,
		resourceTaskFamily, taskID, app, resourceNetworkID(id, "createEC2"), id).Scan(&current, &compute)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	task, err := decodeDocument(current)
	if err != nil {
		return err
	}
	completed, err := decodeDocument(compute)
	if err != nil {
		return err
	}
	nodes, err := resourceAgentNodes(task, completed, order)
	if err != nil || len(nodes) == 0 {
		return err
	}
	task["taskId"] = taskID
	return s.reconcileResourceAgentNodes(ctx, app, id, "requires-agent", "requires-deployment", order, task, current, nodes, false)
}

func (s service) reconcileResourceAgentNodes(ctx context.Context, app, id, currentPhase, nextPhase string,
	order, task document, current []byte, nodes []resourceAgentNode, startOnly bool) error {
	taskID := task.string("taskId")
	if taskID == "" {
		return modelError("资源初始化任务缺少标识")
	}
	progress, err := s.observeResourceAgentNodes(ctx, app, id, taskID, order.string("createBy"), nodes, startOnly)
	if err != nil {
		return err
	}
	if !progress.changed {
		return nil
	}
	task["agentNodes"], task["providerPhase"] = nodes, "agent-receipts"
	if progress.dispatched {
		task["status"] = "running"
	}
	stamp := time.Now().Format(timeFormat)
	task["lastUpdateTime"] = stamp
	if progress.failed {
		task["status"], task["providerPhase"], task["endTime"] = "fail", "agent-failed", stamp
		order["status"], order["providerPhase"], order["endTime"] = "fail", "agent-failed", stamp
	} else if progress.allReady {
		task["status"], task["providerPhase"], task["endTime"] = "success", "agent-confirmed", stamp
		order["providerPhase"] = nextPhase
	}
	order["lastUpdateTime"] = stamp
	return s.saveResourceAgentReceipts(ctx, app, id, taskID, currentPhase, current, order, task)
}

type resourceAgentProgress struct {
	changed, allReady, failed, dispatched bool
}

func (s service) observeResourceAgentNodes(ctx context.Context, app, id, taskID, actor string, nodes []resourceAgentNode, startOnly bool) (resourceAgentProgress, error) {
	changed, allReady, failed, dispatched := false, true, false, false
	for i := range nodes {
		node := &nodes[i]
		if node.Phase == "ready" {
			continue
		}
		if node.Phase == "fail" {
			failed, allReady = true, false
			continue
		}
		old := *node
		action, attempt := "start", node.Attempt
		if node.Phase == "verify" {
			action, attempt = "status", node.Check
		}
		if node.Actor == "" {
			node.Actor = actor
		}
		work, err := s.resourceAgent(ctx, ResourceAgentWork{
			AppID: app, Actor: node.Actor, OrderID: id, TaskID: taskID, InstanceID: node.Instance,
			HostName: node.Host, Address: node.Address, ExpectedNodeID: node.Node, Attempt: attempt, Action: action,
		})
		if err != nil {
			return resourceAgentProgress{}, err
		}
		if node.Node != "" && work.NodeID != "" && node.Node != work.NodeID {
			work.Status = "binding-changed"
		}
		if work.NodeID != "" && node.Node == "" {
			node.Node = work.NodeID
		}
		if work.WorkID != "" {
			node.Host, node.Address = work.HostName, work.Address
		}
		node.Status, node.State, node.Work = work.Status, work.State, work.WorkID
		switch work.Status {
		case "succeeded":
			dispatched = true
			switch {
			case startOnly && node.Phase == "start" && work.State == "active":
				node.Phase = "ready"
			case node.Phase == "start" && work.State == "active":
				node.Phase = "verify"
				node.Check++
			case node.Phase == "verify" && work.State == "active":
				node.Phase = "ready"
			case node.Phase == "verify" && (work.State == "activating" || work.State == "reloading"):
				node.Check++
			default:
				node.Phase = "fail"
			}
		case "queued", "leased":
			dispatched = true
		case "failed", "expired", "unknown", "binding-changed":
			node.Phase = "fail"
		}
		failed = failed || node.Phase == "fail"
		allReady = allReady && node.Phase == "ready"
		changed = changed || old != *node
	}
	return resourceAgentProgress{changed: changed, allReady: allReady, failed: failed, dispatched: dispatched}, nil
}

func resourceAgentNodes(task, compute, order document) ([]resourceAgentNode, error) {
	if saved := task["agentNodes"]; saved != nil {
		raw, err := json.Marshal(saved)
		if err != nil {
			return nil, err
		}
		var nodes []resourceAgentNode
		if err := json.Unmarshal(raw, &nodes); err != nil {
			return nil, err
		}
		return nodes, nil
	}
	body, err := readResourceExecution(compute)
	if err != nil {
		return nil, err
	}
	if body == nil {
		return nil, nil
	}
	instanceIDs, _ := body["ECS_IDs"].([]any)
	count, _ := strconv.Atoi(order.string("macNum"))
	if count <= 0 || count > 100 || len(instanceIDs) != count {
		return nil, nil
	}
	seen := map[string]bool{}
	nodes := make([]resourceAgentNode, 0, count)
	for _, raw := range instanceIDs {
		id, _ := raw.(string)
		if !validCloudComputeID(id) || seen[id] {
			return nil, modelError("资源实例回执缺少唯一云主机标识")
		}
		seen[id] = true
		nodes = append(nodes, resourceAgentNode{Instance: id, Phase: "start", Attempt: 1})
	}
	return nodes, nil
}

func (s service) saveResourceAgentReceipts(ctx context.Context, app, id, taskID, phase string, previous []byte, order, task document) error {
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	existing, err := findDocument(ctx, tx, resourceOrderFamily, id, "id", app, false)
	if err != nil {
		return err
	}
	if existing.string("status") != "running" || existing.string("providerPhase") != phase {
		return nil
	}
	payload, err := json.Marshal(task)
	if err != nil {
		return err
	}
	updated, err := tx.ExecContext(ctx, `
UPDATE liveops_deployment_doc SET payload=$4 WHERE family=$1 AND id=$2 AND payload->>'appId'=$3 AND payload=$5::jsonb`,
		resourceTaskFamily, taskID, app, payload, previous)
	if err != nil {
		return err
	}
	count, err := updated.RowsAffected()
	if err != nil || count != 1 {
		return err
	}
	// Preserve unrelated changes made while the node was acknowledging the request.
	existing["status"], existing["providerPhase"], existing["lastUpdateTime"] = order["status"], order["providerPhase"], order["lastUpdateTime"]
	if end := order.string("endTime"); end != "" {
		existing["endTime"] = end
	}
	if err := saveDocument(ctx, tx, resourceOrderFamily, id, existing); err != nil {
		return err
	}
	return tx.Commit()
}
