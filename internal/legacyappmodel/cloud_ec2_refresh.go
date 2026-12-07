package legacyappmodel

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net"
	"time"
)

const ec2PollTimeout = 30 * time.Minute

func (s service) refreshCloudEC2Task(ctx context.Context, app, id string) error {
	var pending bool
	if err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM liveops_deployment_doc WHERE family=$1 AND id=$2 AND payload->>'appId'=$3 AND payload->>'esImportState'=$4)",
		ec2TaskFamily, id, app, esImportPending).Scan(&pending); err != nil || pending {
		return err
	}
	if err := s.advanceEC2Submission(ctx, app, id); err != nil {
		return err
	}
	if err := s.recoverHistoricalEC2(ctx, app, id); err != nil {
		return err
	}
	if err := s.refreshCloudEC2Provision(ctx, app, id); err != nil {
		return err
	}
	var linked bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM liveops_deployment_doc WHERE family=$1 AND id=$2
	 AND payload->>'appId'=$3 AND payload->>'orderLinked'='true')`, ec2TaskFamily, id, app).Scan(&linked); err != nil || linked {
		return err
	}
	if err := s.refreshStandaloneEC2Agent(ctx, app, id); err != nil {
		return err
	}
	return s.reportStandaloneEC2(ctx, app, id)
}

func (s service) refreshCloudEC2Provision(ctx context.Context, app, id string) error {
	if s.provider == nil || s.provider.cloudRuntime == nil || app == "" {
		return nil
	}
	cloud := s.provider.cloudRuntime
	if cloud.catalog.EC2JobKey == "" || cloud.catalog.EC2DetailKey == "" {
		return nil
	}
	var raw []byte
	err := s.db.QueryRowContext(ctx, `
SELECT payload FROM liveops_deployment_doc WHERE family=$1 AND id=$2 AND payload->>'appId'=$3
 AND payload->>'executor'=$4 AND (
  (payload->>'status'='running' AND payload->>'providerPhase'='provision') OR
  (payload->>'status'='unconfirmed' AND payload->>'providerPhase'='partial-receipt'))`,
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
	if allowed, err := s.ec2ActorAllowed(ctx, fieldAlias(task, "createdBy", "userId")); err != nil || !allowed {
		return err
	}
	check, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	account, err := s.scopedEC2Account(check, app, task)
	if err != nil || account == nil {
		return nil
	}
	token, err := s.cloudTokenForAccount(check, app, account)
	if err != nil {
		return nil
	}
	instances := task.objects("ec2List")
	partial := task.string("providerPhase") == "partial-receipt"
	pending, changed := false, false
	now := time.Now()
	for _, row := range instances {
		if row.string("first_query") == "" {
			row["first_query"] = now.Format(timeFormat)
			changed = true
		}
		first, valid := ec2ObservedTime(row.string("first_query"))
		if valid && now.Sub(first) >= ec2PollTimeout && row.string("providerPhase") != "ready" && row.string("providerPhase") != "fail" {
			row["providerPhase"], row["status"] = "poll-timeout", "fail"
			if !partial {
				task["status"], task["providerPhase"] = "fail", "poll-timeout"
			}
			changed = true
			continue
		}
		state, updated := cloud.refreshComputeInstance(check, task, row, token)
		changed = changed || updated
		switch state {
		case "fail":
			if !partial {
				task["status"], task["providerPhase"] = "fail", "provision-failed"
			}
		case "ready":
		default:
			pending = true
		}
	}
	if !partial && len(instances) > 0 && !pending && task.string("status") != "fail" {
		task["providerPhase"] = "provisioned"
		changed = true
	}
	if partial && !pending && task.string("providerPhase") != "known-receipts-reviewed" {
		task["providerPhase"] = "known-receipts-reviewed"
		changed = true
	}
	if !changed {
		return nil
	}
	task["lastUpdatedDate"] = time.Now().Format(timeFormat)
	next, err := json.Marshal(task)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `
UPDATE liveops_deployment_doc SET payload=$4 WHERE family=$1 AND id=$2 AND payload->>'appId'=$3 AND payload=$5::jsonb`,
		ec2TaskFamily, id, app, next, raw)
	return err
}

func (c *CloudRuntime) refreshComputeInstance(ctx context.Context, task, instance document, token string) (string, bool) {
	if phase := instance.string("providerPhase"); phase == "ready" || phase == "fail" {
		return phase, false
	} else if phase == "poll-timeout" {
		return "fail", false
	}
	id, job := instance.string("id"), instance.string("job_id")
	if !validCloudComputeID(id) || !validCloudComputeID(job) {
		return "pending", false
	}
	if instance.string("providerStatus") != "3" {
		state := readCloudComputeAttributes(c.computeRuntimeRequest(ctx, task, token, c.catalog.EC2JobKey,
			document{}, map[string]string{"jobid": job})).string("status")
		switch state {
		case "4":
			instance["status"], instance["providerStatus"], instance["providerPhase"] = "fail", "4", "fail"
			return "fail", true
		case "3":
			instance["providerStatus"] = "3"
		default:
			changed := state != "" && state != instance.string("providerStatus")
			if changed {
				instance["providerStatus"] = state
			}
			return "pending", changed
		}
	}
	detail := readCloudComputeAttributes(c.computeRuntimeRequest(ctx, task, token, c.catalog.EC2DetailKey,
		document{}, map[string]string{"instance-id": id}))
	host, ip := detail.string("name"), detail.string("ip_address")
	if len(host) == 0 || len(host) > 255 || net.ParseIP(ip) == nil {
		return "pending", true
	}
	instance["host_name"], instance["ip_address"] = host, ip
	instance["status"], instance["providerPhase"] = detail.string("status"), "ready"
	return "ready", true
}

func readCloudComputeAttributes(response document, err error) document {
	if err != nil {
		return nil
	}
	if code := response.string("code"); code != "" && code != "200" {
		return nil
	}
	data := objectField(response, "data")
	if nested := objectField(data, "data"); nested != nil {
		data = nested
	}
	return objectField(data, "attributes")
}
