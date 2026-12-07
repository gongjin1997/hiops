package legacyappmodel

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/netip"
	"time"
)

func (s service) refreshStandaloneEC2Agent(ctx context.Context, app, id string) error {
	if s.resourceAgent == nil {
		return nil
	}
	var raw []byte
	err := s.db.QueryRowContext(ctx, `SELECT payload FROM liveops_deployment_doc
WHERE family=$1 AND id=$2 AND payload->>'appId'=$3 AND payload->>'executor'=$4
 AND payload->>'status'='running' AND payload->>'providerPhase'='provisioned' AND payload->>'managedLifecycle'='true'`,
		ec2TaskFamily, id, app, ec2RuntimeExecutor).Scan(&raw)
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
	actor := task.string("createdBy")
	if s.authorizeWork != nil {
		allowed, err := s.authorizeWork(ctx, actor)
		if err != nil || !allowed {
			return err
		}
	}
	nodes, err := standaloneEC2AgentNodes(task)
	if err != nil || len(nodes) == 0 {
		return err
	}
	progress, err := s.observeResourceAgentNodes(ctx, app, id, id, actor, nodes, false)
	if err != nil || !progress.changed {
		return err
	}
	task["agentNodes"], task["lastUpdatedDate"] = nodes, time.Now().Format(timeFormat)
	switch {
	case progress.failed:
		task["status"], task["providerPhase"] = "fail", "agent-failed"
	case progress.allReady:
		task["providerPhase"] = "requires-ec2-report"
	}
	body, err := json.Marshal(task)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `UPDATE liveops_deployment_doc SET payload=$4
WHERE family=$1 AND id=$2 AND payload->>'appId'=$3 AND payload=$5::jsonb`, ec2TaskFamily, id, app, body, raw)
	return err
}

func standaloneEC2AgentNodes(task document) ([]resourceAgentNode, error) {
	if task["agentNodes"] != nil {
		return resourceAgentNodes(task, nil, nil)
	}
	instances := task.objects("ec2List")
	if len(instances) == 0 || len(instances) > 100 {
		return nil, modelError("独立云主机任务缺少可关联的提供方实例")
	}
	nodes := make([]resourceAgentNode, 0, len(instances))
	seen := map[string]bool{}
	for _, instance := range instances {
		id, host := instance.string("id"), instance.string("host_name")
		ip, err := netip.ParseAddr(instance.string("ip_address"))
		if instance.string("providerPhase") != "ready" || !validCloudComputeID(id) || seen[id] || host == "" || err != nil {
			return nil, modelError("独立云主机任务缺少唯一的实例详情")
		}
		seen[id] = true
		nodes = append(nodes, resourceAgentNode{Instance: id, Host: host, Address: ip.String(), Phase: "start", Attempt: 1})
	}
	return nodes, nil
}
