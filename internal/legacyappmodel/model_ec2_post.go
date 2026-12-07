package legacyappmodel

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"
)

// OpsTenants uses the original tenant family for both settings and hosts.
const modelEC2TenantKind = "model-ec2-host"

func saveModelEC2Tenants(ctx context.Context, tx *sql.Tx, app, actor, job, task string, receipt document, isE4x bool, now time.Time) error {
	if !modelEC2ReceiptBelongs(receipt, app, actor, task) || !validHistoricalEC2ID(job) || now.IsZero() {
		return errModelEC2Input
	}
	hosts, err := modelEC2Hosts(receipt)
	if err != nil {
		return err
	}
	instances, _ := cloudELBObjects(receipt["ec2List"])
	type tenantRow struct {
		ID      string   `json:"id"`
		Payload document `json:"payload"`
	}
	mode := "minionMode"
	if isE4x {
		mode = "e4xMode"
	}
	receiptID := receipt.string("id")
	rows := make([]tenantRow, 0, len(hosts))
	for i, host := range hosts {
		instance := instances[i]
		instanceID := instance.string("id")
		id := resourceNetworkID("model-ec2-tenant-v1", app, job, task, receiptID, instanceID)
		row := document{"tenantId": id, "appId": app, "recordKind": modelEC2TenantKind,
			"createBy": actor, "createTime": now.Format(timeFormat), "modelJobId": job, "modelTaskId": task, "ec2TaskId": receiptID,
			"enterpriseId": receipt.string("enterprise"), "hostType": mode, "hostName": host["hostName"], "hostIp": host["ip"],
			"hostObj": document{"id": instanceID, "host_name": host["hostName"], "ip_address": host["ip"], "security_area": receipt.string("securityArea")}}
		for _, key := range []string{"enterpriseName", "account", "accountName", "projectId", "projectName", "securityArea", "securityAreaName"} {
			if value := receipt.string(key); value != "" {
				row[key] = value
			}
		}
		rows = append(rows, tenantRow{ID: id, Payload: row})
	}
	data, err := json.Marshal(rows)
	if err != nil {
		return err
	}
	// Each instance keeps its first write timestamp across retries. Any other
	// change conflicts with the accepted receipt and rolls back this transition.
	result, err := tx.ExecContext(ctx, `
WITH input AS (
 SELECT id,payload FROM jsonb_to_recordset($2::jsonb) AS row(id text,payload jsonb)
), mismatch AS (
 SELECT 1 FROM input JOIN liveops_deployment_doc stored ON stored.family=$1 AND stored.id=input.id
 WHERE (stored.payload-'createTime')<>(input.payload-'createTime')
)
INSERT INTO liveops_deployment_doc AS existing(family,id,payload)
SELECT $1, input.id, input.payload FROM input WHERE NOT EXISTS (SELECT 1 FROM mismatch) ORDER BY input.id
ON CONFLICT(family,id) DO UPDATE SET payload=existing.payload
 WHERE (existing.payload-'createTime')=(EXCLUDED.payload-'createTime')`, tenantFamily, data)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != int64(len(rows)) {
		return modelError("应用模型云主机的租户记录与原回执不一致")
	}
	return nil
}

func modelEC2ReceiptBelongs(receipt document, app, actor, task string) bool {
	return app != "" && actor != "" && validHistoricalEC2ID(task) &&
		receipt.string("appId") == app && receipt.string("createdBy") == actor && receipt.string("taskId") == task
}

func (s service) observeModelEC2Nodes(ctx context.Context, app, actor, jobID, taskID string, compute document, guard func(context.Context) (bool, error)) (nodes []resourceAgentNode, ready, failed bool, err error) {
	if !modelEC2ReceiptBelongs(compute, app, actor, taskID) || !validHistoricalEC2ID(jobID) {
		return nil, false, false, errModelEC2Input
	}
	hosts, err := modelEC2Hosts(compute)
	if err != nil {
		return nil, false, false, err
	}
	instances, _ := cloudELBObjects(compute["ec2List"])
	if compute["agentNodes"] != nil {
		nodes, err = resourceAgentNodes(compute, nil, nil)
		if err != nil || len(nodes) != len(instances) {
			return nil, false, false, errModelEC2Input
		}
		for i, node := range nodes {
			if node.Instance != instances[i].string("id") || node.Host != hosts[i].string("hostName") ||
				node.Address != hosts[i].string("ip") || node.Actor != "" && node.Actor != actor || node.Attempt < 1 ||
				(node.Phase == "verify" || node.Phase == "ready") && (node.Check < 1 || node.Node == "") {
				return nil, false, false, errModelEC2Input
			}
			switch node.Phase {
			case "start", "verify", "ready", "fail":
			default:
				return nil, false, false, errModelEC2Input
			}
		}
	} else {
		nodes = make([]resourceAgentNode, 0, len(instances))
		for i, instance := range instances {
			nodes = append(nodes, resourceAgentNode{Instance: instance.string("id"), Host: hosts[i].string("hostName"),
				Address: hosts[i].string("ip"), Actor: actor, Phase: "start", Attempt: 1})
		}
	}
	if s.resourceAgent == nil || guard == nil {
		return nodes, false, false, nil
	}
	operation := s.resourceAgent
	denied := false
	// The bridge checks the original model job immediately before each fixed
	// lifecycle request. The queue also verifies its node action permission.
	s.resourceAgent = func(ctx context.Context, input ResourceAgentWork) (ResourceAgentReceipt, error) {
		if err := ctx.Err(); err != nil {
			return ResourceAgentReceipt{}, err
		}
		if !denied {
			allowed, err := guard(ctx)
			if err != nil {
				return ResourceAgentReceipt{}, err
			}
			denied = !allowed
		}
		if denied {
			return ResourceAgentReceipt{Status: "waiting-approval"}, nil
		}
		return operation(ctx, input)
	}
	progress, err := s.observeResourceAgentNodes(ctx, app, jobID, taskID, actor, nodes, false)
	return nodes, progress.allReady, progress.failed, err
}
