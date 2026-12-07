package legacyappmodel

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"time"
)

const ec2DispatchTimeout = 2 * time.Minute

func (s service) advanceEC2Submission(ctx context.Context, app, id string) error {
	if s.provider == nil || s.provider.cloudRuntime == nil || s.provider.cloudRuntime.catalog.EC2CreateKey == "" {
		return nil
	}
	var raw []byte
	err := s.db.QueryRowContext(ctx, `SELECT payload FROM liveops_deployment_doc
WHERE family=$1 AND id=$2 AND payload->>'appId'=$3 AND payload->>'executor'=$4
 AND payload->>'managedLifecycle'='true' AND (payload->>'providerPhase'='awaiting-submit' OR payload->>'status'='dispatching')`,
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
	if task.string("status") == "dispatching" {
		started, ok := ec2ObservedTime(fieldAlias(task, "dispatchedAt", "lastUpdatedDate"))
		if !ok || time.Since(started) < ec2DispatchTimeout {
			return nil
		}
		task["status"], task["providerPhase"] = "unconfirmed", "submit-unconfirmed"
		task["lastUpdatedDate"] = time.Now().Format(timeFormat)
		_, err := compareEC2Task(ctx, s.db, app, id, task, raw)
		return err
	}
	if allowed, err := s.ec2ActorAllowed(ctx, task.string("createdBy")); err != nil || !allowed {
		return err
	}
	account, err := s.scopedEC2Account(ctx, app, task)
	if err != nil || account == nil {
		return err
	}
	if err := s.selectEC2Master(ctx, task); err != nil {
		// No cloud write has occurred. Leave a transient dependency recoverable.
		return nil
	}
	token, err := s.cloudTokenForAccount(ctx, app, account)
	if err != nil {
		return nil
	}
	if allowed, err := s.ec2ActorAllowed(ctx, task.string("createdBy")); err != nil || !allowed {
		return err
	}
	task["status"], task["dispatchedAt"] = "dispatching", time.Now().UTC().Format(time.RFC3339Nano)
	if claimed, err := compareEC2Task(ctx, s.db, app, id, task, raw); err != nil || !claimed {
		return err
	}
	instances, status, _ := s.provider.cloudRuntime.requestCompute(ctx, task, token)
	task["status"], task["lastUpdatedDate"] = status, time.Now().Format(timeFormat)
	task["ec2List"] = instances
	switch {
	case status == "running":
		task["providerPhase"] = "provision"
	case status == "fail":
		task["providerPhase"] = "submit-rejected"
	case len(instances) != 0:
		task["providerPhase"] = "partial-receipt"
	default:
		task["providerPhase"] = "submit-unconfirmed"
	}
	persist, cancel := context.WithTimeout(context.WithoutCancel(ctx), 4*time.Second)
	defer cancel()
	return updateCloudEC2Task(persist, s.db, app, "dispatching", task)
}

func (s service) ec2ActorAllowed(ctx context.Context, actor string) (bool, error) {
	if !validCloudComputeID(actor) {
		return false, nil
	}
	if s.authorizeWork == nil {
		return true, nil
	}
	return s.authorizeWork(ctx, actor)
}

func (s service) scopedEC2Account(ctx context.Context, app string, task document) (document, error) {
	if id := task.string("cloudAccountId"); id != "" {
		account, err := s.readOwnedCloudConnection(ctx, app, id)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		if err != nil || account.string("project") != task.string("appid") ||
			account.string("enterprise") != task.string("enterprise") || account.string("account") != task.string("account") {
			return nil, err
		}
		return account, nil
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	return resolveEC2CloudAccount(ctx, tx, app, task)
}

func compareEC2Task(ctx context.Context, db *sql.DB, app, id string, task document, raw []byte) (bool, error) {
	next, err := json.Marshal(task)
	if err != nil {
		return false, err
	}
	out, err := db.ExecContext(ctx, `UPDATE liveops_deployment_doc SET payload=$4
WHERE family=$1 AND id=$2 AND coalesce(nullif(payload->>'appId',''),payload->>'appid')=$3 AND payload=$5::jsonb`,
		ec2TaskFamily, id, app, next, raw)
	if err != nil {
		return false, err
	}
	count, err := out.RowsAffected()
	return count == 1, err
}

func ec2ObservedTime(value string) (time.Time, bool) {
	if result, err := time.Parse(time.RFC3339Nano, value); err == nil {
		return result, true
	}
	result, err := time.ParseInLocation(timeFormat, value, time.Local)
	return result, err == nil
}

// A historical row can resume read-only provider polling only when it already
// records accepted instance/job identifiers and its cloud account still belongs
// to this application. A placeholder or interrupted submission is never sent.
func (s service) recoverHistoricalEC2(ctx context.Context, app, id string) error {
	if s.provider == nil || s.provider.cloudRuntime == nil {
		return nil
	}
	var raw []byte
	err := s.db.QueryRowContext(ctx, `SELECT payload FROM liveops_deployment_doc
WHERE family=$1 AND id=$2 AND coalesce(nullif(payload->>'appId',''),payload->>'appid')=$3
 AND coalesce(payload->>'executor','')='' AND coalesce(payload->>'providerPhase','')=''
 AND (payload->>'status' IN ('create','running') OR (payload->>'status'='success' AND coalesce(payload->>'report','false')='false'))`,
		ec2TaskFamily, id, app).Scan(&raw)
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
	actor := fieldAlias(task, "createdBy", "userId")
	if allowed, err := s.ec2ActorAllowed(ctx, actor); err != nil || !allowed {
		return err
	}
	account, err := s.scopedEC2Account(ctx, app, task)
	if err != nil || account == nil {
		var invalid modelError
		if errors.As(err, &invalid) {
			return nil
		}
		return err
	}
	task["executor"], task["cloudAccountId"], task["managedLifecycle"] = ec2RuntimeExecutor, account.string("id"), true
	task["appId"], task["id"], task["createdBy"], task["account"] = app, id, actor, account.string("account")
	count, _ := strconv.Atoi(task.string("number"))
	instances := []document{}
	seen := map[string]bool{}
	for _, instance := range task.objects("ec2List") {
		key, job := instance.string("id"), instance.string("job_id")
		if key == "default" || job == "default" || !validCloudComputeID(key) || !validCloudComputeID(job) || seen[key] {
			continue
		}
		seen[key] = true
		clean := document{"id": key, "job_id": job, "security_area": task["securityArea"], "status": "create"}
		if timestamp := instance.string("first_query"); timestamp != "" {
			clean["first_query"] = timestamp
		}
		instances = append(instances, clean)
	}
	task["ec2List"] = instances
	switch {
	case len(instances) == 0:
		task["status"], task["providerPhase"] = "unconfirmed", "submit-unconfirmed"
	case count < 1 || count > 100 || count != len(instances):
		task["status"], task["providerPhase"] = "unconfirmed", "partial-receipt"
	default:
		task["status"], task["providerPhase"] = "running", "provision"
	}
	task["lastUpdatedDate"] = time.Now().Format(timeFormat)
	_, err = compareEC2Task(ctx, s.db, app, id, task, raw)
	return err
}
