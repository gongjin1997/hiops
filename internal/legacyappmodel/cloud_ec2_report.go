package legacyappmodel

import (
	"context"
	"database/sql"
	"errors"
	"net/netip"
	"time"
)

func (s service) reportStandaloneEC2(ctx context.Context, app, id string) error {
	if s.provider == nil || s.provider.cloudRuntime == nil || s.provider.cloudRuntime.catalog.EC2ReportKey == "" {
		return nil
	}
	cloud := s.provider.cloudRuntime
	var raw []byte
	err := s.db.QueryRowContext(ctx, `SELECT payload FROM liveops_deployment_doc
WHERE family=$1 AND id=$2 AND payload->>'appId'=$3 AND payload->>'executor'=$4 AND payload->>'managedLifecycle'='true'
 AND payload->>'providerPhase'='requires-ec2-report' AND payload->>'status'='running'`,
		ec2TaskFamily, id, app, ec2RuntimeExecutor).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	snapshot, err := decodeDocument(raw)
	if err != nil {
		return err
	}
	actor := snapshot.string("createdBy")
	if allowed, err := s.ec2ActorAllowed(ctx, actor); err != nil || !allowed {
		return err
	}
	if snapshot.string("report") != "dispatching" {
		if ready, err := s.verifyStandaloneEC2Registration(ctx, app, id, snapshot); err != nil || !ready {
			return err
		}
	}
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	task, err := findDocument(ctx, tx, ec2TaskFamily, id, "id", app, false)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if task.string("status") != "running" || task.string("providerPhase") != "requires-ec2-report" {
		return nil
	}
	if task.string("report") == "dispatching" {
		started, valid := ec2ObservedTime(fieldAlias(task, "reportStartedAt", "lastUpdatedDate"))
		if !valid || time.Since(started) < ec2DispatchTimeout {
			return nil
		}
		task["report"], task["providerPhase"] = "fail", "ec2-report-unconfirmed"
		delete(task, "reportAttempt")
		if err := saveDocument(ctx, tx, ec2TaskFamily, id, task); err != nil {
			return err
		}
		return tx.Commit()
	}
	if task.string("createdBy") != actor {
		return nil
	}
	targetApp, err := ec2ReportProject(ctx, tx, app, task, false)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	records, err := standaloneEC2ReportRows(task, cloud.catalog.EC2ReportEnterprise, targetApp)
	if err != nil {
		return err
	}
	attempt := uuid()
	task["report"], task["reportAttempt"], task["reportStartedAt"] = "dispatching", attempt, time.Now().UTC().Format(time.RFC3339Nano)
	if err := saveDocument(ctx, tx, ec2TaskFamily, id, task); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	report, phase := cloud.submitEC2Report(ctx, actor, records)
	persist, cancel := context.WithTimeout(context.WithoutCancel(ctx), 4*time.Second)
	defer cancel()
	status := "running"
	if report == "true" {
		status = "success"
	}
	_, err = s.db.ExecContext(persist, `UPDATE liveops_deployment_doc SET payload=(payload-'reportAttempt') ||
jsonb_build_object('status',$5::text,'report',$6::text,'providerPhase',$7::text,'lastUpdatedDate',$8::text)
WHERE family=$1 AND id=$2 AND payload->>'appId'=$3 AND payload->>'reportAttempt'=$4 AND payload->>'report'='dispatching'`,
		ec2TaskFamily, id, app, attempt, status, report, phase, time.Now().Format(timeFormat))
	return err
}

func (s service) verifyStandaloneEC2Registration(ctx context.Context, app, id string, task document) (bool, error) {
	if s.resourceAgent == nil {
		return false, nil
	}
	nodes, err := standaloneEC2AgentNodes(task)
	if err != nil || len(nodes) == 0 {
		return false, err
	}
	for _, node := range nodes {
		if node.Phase != "ready" || node.Actor == "" || node.Node == "" || node.Work == "" || node.Check < 1 {
			return false, nil
		}
		// Fetch the same completed status work. The platform rechecks the
		// current bound node, identity and authorization before returning it.
		work, err := s.resourceAgent(ctx, ResourceAgentWork{AppID: app, Actor: node.Actor, OrderID: id, TaskID: id,
			InstanceID: node.Instance, HostName: node.Host, Address: node.Address, ExpectedNodeID: node.Node,
			Attempt: node.Check, Action: "status"})
		if err != nil || work.Status != "succeeded" || work.State != "active" ||
			work.NodeID != node.Node || work.WorkID != node.Work || work.HostName != node.Host || work.Address != node.Address {
			return false, err
		}
	}
	return true, nil
}

func standaloneEC2ReportRows(task document, enterprise, app string) ([]document, error) {
	ready := map[string]document{}
	for _, node := range task.objects("agentNodes") {
		if node.string("phase") == "ready" && node.string("nodeId") != "" && node.string("workId") != "" {
			ready[node.string("instanceId")] = node
		}
	}
	rows, err := ec2ReportRows(task, enterprise, app, func(instance document, ip netip.Addr) bool {
		node := ready[instance.string("id")]
		return node.string("address") == ip.String() && node.string("hostName") == instance.string("host_name")
	})
	if err != nil {
		return nil, err
	}
	if len(rows) != len(ready) {
		return nil, modelError("独立云主机上报缺少有效实例")
	}
	return rows, nil
}
