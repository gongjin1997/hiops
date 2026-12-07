package legacyappmodel

import (
	"context"
	"database/sql"
	"errors"
	"net/netip"
)

func (s service) refreshTenantResourceAgents(ctx context.Context, app, id string) error {
	if s.resourceAgent == nil {
		return nil
	}
	var raw []byte
	err := s.db.QueryRowContext(ctx, `SELECT payload FROM liveops_deployment_doc
WHERE family=$1 AND id=$2 AND payload->>'appId'=$3 AND payload->>'executor' IN ($4,$5)
 AND payload->>'status'='running' AND payload->>'providerPhase' IN ('requires-initialization','requires-initialization-check')`,
		resourceOrderFamily, id, app, tenantResourceExecutor, environmentResourceExecutor).Scan(&raw)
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
	phase := order.string("providerPhase")
	kind, nextPhase, startOnly := "initEnv", "requires-master-registration", false
	if order.string("executor") == tenantResourceExecutor {
		kind, nextPhase, startOnly = "intstall_initEnv", "requires-initialization-check", true
		if phase == "requires-initialization-check" {
			kind, nextPhase, startOnly = "check_InitEnv", "requires-master-registration", false
		}
	}
	var taskID string
	err = s.db.QueryRowContext(ctx, `SELECT id,payload FROM liveops_deployment_doc
WHERE family=$1 AND payload->>'appId'=$2 AND payload->>'opsId'=$3 AND payload->>'executor'=$4
 AND payload->>'taskType'=$5 AND payload->>'status' IN ('create','running') ORDER BY seq LIMIT 1`,
		resourceTaskFamily, app, id, order.string("executor"), kind).Scan(&taskID, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	task, err := decodeDocument(raw)
	if err != nil {
		return err
	}
	task["taskId"] = taskID
	var nodes []resourceAgentNode
	if task["agentNodes"] != nil {
		nodes, err = resourceAgentNodes(task, nil, nil)
	} else {
		nodes, err = s.readTenantResourceAgentNodes(ctx, app, id, order.string("executor"), kind)
	}
	if err != nil || len(nodes) == 0 {
		return err
	}
	if order.string("historicalResourceOrder") == "true" {
		for i := range nodes {
			if nodes[i].Phase == "start" {
				nodes[i].Phase = "verify"
				nodes[i].Check = 1
			}
		}
	}
	if order.string("historicalResourceOrder") == "true" && kind == "initEnv" {
		var waiting bool
		if err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM liveops_deployment_doc
 WHERE family=$1 AND payload->>'appId'=$2 AND payload->>'opsId'=$3 AND payload->>'taskType'=$4)`, resourceTaskFamily, app, id, e4xConfigTask).Scan(&waiting); err != nil {
			return err
		}
		if waiting {
			nextPhase = e4xConfigPhase
		}
	}
	return s.reconcileResourceAgentNodes(ctx, app, id, phase, nextPhase, order, task, raw, nodes, startOnly)
}

func (s service) readTenantResourceAgentNodes(ctx context.Context, app, id, executor, kind string) ([]resourceAgentNode, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,payload FROM liveops_deployment_doc
WHERE family=$1 AND payload->>'appId'=$2 AND payload->>'opsId'=$3 AND payload->>'executor'=$4
 AND payload->>'status'='success' AND payload->>'taskType' IN ('createHedsEC2','resouce_apply_E4x','resouce_apply_Master','intstall_initEnv')
 ORDER BY seq LIMIT 101`, resourceTaskFamily, app, id, executor)
	if err != nil {
		return nil, err
	}
	tasks, err := readDocuments(rows, "taskId")
	if err != nil {
		return nil, err
	}
	if len(tasks) > 100 {
		return nil, modelError("云资源初始化任务数量超过限制")
	}
	var installed document
	for _, task := range tasks {
		if task.string("taskType") == "intstall_initEnv" {
			installed = task
		}
	}
	nodes := make([]resourceAgentNode, 0, len(tasks))
	seen := map[string]bool{}
	for _, task := range tasks {
		computeKind := task.string("taskType")
		if computeKind == "intstall_initEnv" || (kind == "check_InitEnv" && computeKind != "resouce_apply_E4x") {
			continue
		}
		resources := task.objects("resources")
		if len(resources) == 0 {
			return nil, nil
		}
		for _, instance := range resources {
			instanceID, host, addr := instance.string("id"), instance.string("host_name"), instance.string("ip_address")
			ip, parseErr := netip.ParseAddr(addr)
			if instance.string("providerPhase") != "ready" || !validCloudComputeID(instanceID) || host == "" || parseErr != nil || seen[instanceID] || len(nodes) >= 100 {
				return nil, modelError("云资源缺少唯一且已确认的实例详情")
			}
			seen[instanceID] = true
			node := resourceAgentNode{Instance: instanceID, Host: host, Address: ip.String(), Phase: "start", Attempt: 1}
			if kind == "check_InitEnv" {
				for _, ready := range installed.objects("agentNodes") {
					if ready.string("instanceId") == instanceID && ready.string("phase") == "ready" {
						node.Node = ready.string("nodeId")
						node.Actor = ready.string("actor")
					}
				}
				if installed.string("providerPhase") != "agent-confirmed" || node.Node == "" || node.Actor == "" {
					return nil, modelError("E4X 资源没有所属 Agent 启动成功回执")
				}
				node.Phase, node.Check = "verify", 1
			}
			nodes = append(nodes, node)
		}
	}
	return nodes, nil
}

func (s service) retryTenantResourceAgent(ctx context.Context, tx *sql.Tx, app, actor, role, requestedTask string, order document) (reply, error) {
	if actor == "" || role != "admin" || s.resourceAgent == nil {
		return reply{}, modelError("资源初始化重试需要当前环境管理员与已配置的资源节点操作")
	}
	if order.string("status") != "fail" || order.string("providerPhase") != "agent-failed" {
		return reply{}, modelError("资源栈当前阶段需由云提供方处理")
	}
	var raw []byte
	var taskID string
	err := tx.QueryRowContext(ctx, `SELECT id,payload FROM liveops_deployment_doc
WHERE family=$1 AND payload->>'appId'=$2 AND payload->>'opsId'=$3 AND payload->>'executor'=$4
 AND payload->>'status'='fail' AND payload->>'providerPhase'='agent-failed' AND ($5='' OR id=$5)
 AND payload->>'taskType' IN ('initEnv','intstall_initEnv','check_InitEnv') ORDER BY seq LIMIT 1`,
		resourceTaskFamily, app, order.string("id"), order.string("executor"), requestedTask).Scan(&taskID, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return reply{}, modelError("当前资源栈没有失败的初始化任务")
	}
	if err != nil {
		return reply{}, err
	}
	task, err := decodeDocument(raw)
	if err != nil {
		return reply{}, err
	}
	task["taskId"] = taskID
	verifyOnly := task.string("taskType") == "check_InitEnv"
	if err := retryResourceAgentNodes(task, actor, verifyOnly); err != nil {
		return reply{}, err
	}
	phase := "requires-initialization"
	if verifyOnly {
		phase = "requires-initialization-check"
	}
	delete(order, "endTime")
	delete(task, "endTime")
	order["status"], task["status"] = "running", "create"
	order["lastUpdateBy"], task["lastUpdateBy"] = actor, actor
	updateHWCComputeStage(order, task, phase, "已重试资源初始化步骤")
	if err := persistHWCResourceDeployment(ctx, tx, order, task); err != nil {
		return reply{}, err
	}
	return reply{Code: "200"}, nil
}

func (s service) approveResourceAgent(ctx context.Context, tx *sql.Tx, app, actor, role, requestedTask string, order document) (reply, error) {
	var kind string
	switch order.string("executor") {
	case hwcResourceExecutor:
		if order.string("providerPhase") == "requires-agent" {
			kind = "initAgent"
		}
	case environmentResourceExecutor:
		if order.string("providerPhase") == "requires-initialization" {
			kind = "initEnv"
		}
	case tenantResourceExecutor:
		switch order.string("providerPhase") {
		case "requires-initialization":
			kind = "intstall_initEnv"
		case "requires-initialization-check":
			kind = "check_InitEnv"
		}
	}
	if kind == "" {
		return reply{}, modelError("资源栈当前状态不能重试")
	}
	if actor == "" || role != "admin" || s.resourceAgent == nil || order.string("status") != "running" {
		return reply{}, modelError("资源初始化接管需要当前环境管理员")
	}
	var taskID string
	var raw []byte
	err := tx.QueryRowContext(ctx, `SELECT id,payload FROM liveops_deployment_doc
WHERE family=$1 AND payload->>'appId'=$2 AND payload->>'opsId'=$3 AND payload->>'taskType'=$4
 AND ($5='' OR id=$5) AND payload->>'status' IN ('create','running') ORDER BY seq LIMIT 1`,
		resourceTaskFamily, app, order.string("id"), kind, requestedTask).Scan(&taskID, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return reply{}, modelError("资源栈没有待接管的初始化任务")
	}
	if err != nil {
		return reply{}, err
	}
	task, err := decodeDocument(raw)
	if err != nil {
		return reply{}, err
	}
	nodes, err := resourceAgentNodes(task, nil, nil)
	if err != nil {
		return reply{}, err
	}
	owned := false
	for i := range nodes {
		node := &nodes[i]
		if node.Status != "waiting-approval" || node.Work != "" {
			continue
		}
		// A revoked creator may have completed a preceding attempt. A new
		// action id prevents attachment to a lease created under that identity.
		if node.Attempt >= 100 {
			return reply{}, modelError("资源初始化接管超过次数限制")
		}
		node.Actor, node.Status = actor, "approved"
		if node.Phase == "verify" {
			node.Check++
		}
		node.Attempt++
		owned = true
	}
	if !owned {
		return reply{}, modelError("资源栈没有待管理员接管的节点")
	}
	task["taskId"], task["agentNodes"], task["lastUpdateBy"] = taskID, nodes, actor
	order["lastUpdateBy"] = actor
	updateHWCComputeStage(order, task, order.string("providerPhase"), "管理员已接管资源初始化操作")
	if err := persistHWCResourceDeployment(ctx, tx, order, task); err != nil {
		return reply{}, err
	}
	return reply{Code: "200"}, nil
}
