package legacyappmodel

import (
	"context"
	"database/sql"
	"errors"
	"net/netip"
	"time"
)

func (s service) modelEC2ReportBinding(app string) string {
	site := s.provider.modelEC2Site(app)
	if site == nil || site.cloud == nil || site.cloud.catalog.EC2ReportKey == "" {
		return ""
	}
	return site.binding
}

func (s service) reportModelEC2(ctx context.Context, app, id string) error {
	binding := s.modelEC2ReportBinding(app)
	if binding == "" {
		return nil
	}
	scoped, ok := s.modelEC2Cloud(app, binding)
	if !ok {
		return nil
	}
	actor, attempt, records, err := s.claimModelEC2Report(ctx, app, id, binding)
	if err != nil || attempt == "" {
		return err
	}
	report, phase := scoped.provider.cloudRuntime.submitEC2Report(ctx, actor, records)
	persist, cancel := context.WithTimeout(context.WithoutCancel(ctx), 4*time.Second)
	defer cancel()
	_, err = s.db.ExecContext(persist, `
UPDATE liveops_deployment_doc SET payload=(payload-'reportAttempt') ||
 jsonb_build_object('report',$5::text,'modelReportPhase',$6::text)
WHERE family=$1 AND id=$2 AND payload->>'appId'=$3 AND payload->>'reportAttempt'=$4
 AND payload->>'executor'=$7 AND payload->>'modelBinding'=$8 AND payload->>'report'='dispatching'`,
		ec2TaskFamily, id, app, attempt, report, phase, modelEC2Executor, binding)
	return err
}

func (s service) claimModelEC2Report(ctx context.Context, app, id, binding string) (actor, attempt string, records []document, err error) {
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return "", "", nil, err
	}
	defer tx.Rollback()
	var raw []byte
	err = tx.QueryRowContext(ctx, `
SELECT payload FROM liveops_deployment_doc
 WHERE family=$1 AND id=$2 AND payload->>'appId'=$3 AND payload->>'executor'=$4 AND payload->>'modelBinding'=$5
 AND payload->>'modelReportReady'='true' AND payload->>'report' IN ('false','dispatching') FOR UPDATE`,
		ec2TaskFamily, id, app, modelEC2Executor, binding).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", nil, nil
	}
	if err != nil {
		return "", "", nil, err
	}
	task, err := decodeDocument(raw)
	if err != nil {
		return "", "", nil, err
	}
	jobID, taskID, actor := task.string("modelJobId"), task.string("taskId"), task.string("createdBy")
	if task.string("id") != id || !validHistoricalEC2ID(jobID) || !validHistoricalEC2ID(taskID) || actor == "" {
		return "", "", nil, nil
	}
	work, found, err := s.readRuntimeWork(ctx, tx, jobID, app)
	if err != nil || !found || work.actor != actor || work.modelEC2Binding != binding {
		return "", "", nil, err
	}
	step, exists := work.modelEC2Steps[taskID]
	if !exists || step.ReceiptID != id || !modelEC2Kind(step.Spec.string("stepType")) {
		return "", "", nil, nil
	}
	task, err = readModelEC2Receipt(ctx, tx, work, taskID, step)
	if err != nil {
		var invalid modelError
		if errors.As(err, &invalid) || errors.Is(err, sql.ErrNoRows) {
			return "", "", nil, nil
		}
		return "", "", nil, err
	}
	if task.string("report") == "dispatching" {
		started, present := ec2ObservedTime(task.string("reportStartedAt"))
		if !present || time.Since(started) < ec2DispatchTimeout {
			return "", "", nil, nil
		}
		_, err = tx.ExecContext(ctx, `UPDATE liveops_deployment_doc SET payload=(payload-'reportAttempt') ||
 jsonb_build_object('report','fail','modelReportPhase','ec2-report-unconfirmed') WHERE family=$1 AND id=$2`, ec2TaskFamily, id)
		if err == nil {
			err = tx.Commit()
		}
		return "", "", nil, err
	}
	job, err := findDocument(ctx, tx, modelJobFamily, jobID, "jobId", app, false)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", nil, nil
	}
	if err != nil || job.string("createBy") != actor || job.string("subscribeId") != task.string("subscribeId") ||
		job.string("subSubscribeId") != task.string("subSubscribeId") {
		return "", "", nil, err
	}
	if job.string("status") == "stop" {
		return "", "", nil, nil
	}
	run, owned, err := s.controlRun(ctx, tx, app, job, true)
	if err != nil || !owned || run != nil && run.string("status") == "stop" {
		return "", "", nil, err
	}
	allowed, err := s.canDeployStack(ctx, tx, actor, work.action, true)
	if err != nil || !allowed {
		return "", "", nil, err
	}
	if _, err := s.modelEC2Account(ctx, tx, app, task); err != nil {
		var invalid modelError
		if errors.As(err, &invalid) {
			return "", "", nil, nil
		}
		return "", "", nil, err
	}
	if _, err := modelEC2Hosts(task); err != nil {
		return "", "", nil, nil
	}
	project, err := ec2ReportProject(ctx, tx, app, task, true)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", nil, nil
	}
	if err != nil {
		return "", "", nil, err
	}
	site := s.provider.modelEC2Site(app)
	records, err = ec2ReportRows(task, site.cloud.catalog.EC2ReportEnterprise, project, nil)
	if err != nil {
		return "", "", nil, err
	}
	// Commit the handoff before sending. Other workers can reconcile an
	// ambiguous handoff after the deadline without repeating it.
	attempt = resourceNetworkID("model-ec2-report-v1", app, jobID, taskID, id)
	_, err = tx.ExecContext(ctx, `UPDATE liveops_deployment_doc SET payload=payload ||
 jsonb_build_object('report','dispatching','reportAttempt',$3::text,'reportStartedAt',$4::text,'modelReportPhase','dispatching')
 WHERE family=$1 AND id=$2`, ec2TaskFamily, id, attempt, workerTimestamp(time.Now()))
	if err == nil {
		err = tx.Commit()
	}
	return actor, attempt, records, err
}

func ec2ReportProject(ctx context.Context, tx *sql.Tx, app string, task document, checkOrder bool) (string, error) {
	project := task.string("appid")
	if leaf := task.string("subSubscribeId"); leaf != "" {
		var raw []byte
		err := tx.QueryRowContext(ctx, `SELECT payload FROM liveops_deployment_doc
 WHERE family=$1 AND payload->>'appId'=$2 AND payload->>'subSubscriptionId'=$3
 ORDER BY seq DESC LIMIT 1`, subscriptionFamily, app, leaf).Scan(&raw)
		if err != nil {
			return "", err
		}
		subscription, err := decodeDocument(raw)
		if err != nil {
			return "", err
		}
		if checkOrder {
			if order := task.string("subscribeId"); order != "" && order != subscription.string("subscriptionId") {
				return "", sql.ErrNoRows
			}
		}
		project = fieldAlias(objectField(subscription, "attributes"), "service_project_id", "serviceProjectId")
	}
	if !validCloudComputeID(project) {
		return "", modelError("独立云主机缺少所属服务项目")
	}
	return project, nil
}

func ec2ReportRows(task document, enterprise, app string, verifyInstance func(document, netip.Addr) bool) ([]document, error) {
	instances := task.objects("ec2List")
	if len(instances) == 0 {
		return nil, modelError("独立云主机上报缺少有效实例")
	}
	rows := make([]document, 0, len(instances))
	for _, instance := range instances {
		ip, err := netip.ParseAddr(instance.string("ip_address"))
		if err != nil || verifyInstance != nil && !verifyInstance(instance, ip) {
			return nil, modelError("独立云主机上报缺少同一实例的认证 Agent 回执")
		}
		rows = append(rows, document{"host_innerip": ip.String(), "host_name": instance["host_name"], "appid": app, "enterprise": enterprise,
			"region_code": task["region"], "security_area": task["securityArea"], "mode_type": task["modeType"], "master_id": task["masterId"],
			"master_ip": task["masterIp"], "pip": task["masterId"], "task_id": task["taskId"], "ec2_task_id": task["id"], "status": "true"})
	}
	return rows, nil
}

func (c *CloudRuntime) submitEC2Report(ctx context.Context, actor string, records []document) (string, string) {
	receipt, err := c.saltOperation(ctx, c.catalog.EC2ReportAppID, actor, c.catalog.EC2ReportKey, document{"data": records}, 8*time.Second)
	var rejected runtimeOperationRejected
	if errors.As(err, &rejected) {
		return "fail", "ec2-report-rejected"
	}
	if err == nil {
		switch receipt.string("status") {
		case "200":
			return "true", "finished"
		case "":
		default:
			return "fail", "ec2-report-rejected"
		}
	}
	return "fail", "ec2-report-unconfirmed"
}
