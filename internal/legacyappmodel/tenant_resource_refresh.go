package legacyappmodel

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

func (s service) refreshTenantResources(ctx context.Context, app, id string) error {
	if s.provider == nil || s.provider.cloudRuntime == nil || s.provider.cloudRuntime.catalog.EC2JobKey == "" || s.provider.cloudRuntime.catalog.EC2DetailKey == "" {
		return nil
	}
	var taskID, provisionID string
	err := s.db.QueryRowContext(ctx,
		"SELECT task.id,task.payload->>'providerJobId' FROM liveops_deployment_doc svc JOIN liveops_deployment_doc task"+
			" ON task.family=$2 AND task.payload->>'opsId'=svc.id AND task.payload->>'appId'=$4"+
			" WHERE svc.family=$1 AND svc.id=$3 AND svc.payload->>'appId'=$4 AND svc.payload->>'executor' IN ($5,$6)"+
			" AND svc.payload->>'status'='running' AND svc.payload->>'providerPhase'='provision'"+
			" AND task.payload->>'executor'=svc.payload->>'executor' AND task.payload->>'status'='running'"+
			" AND task.payload->>'taskType' IN ('resouce_apply_E4x','resouce_apply_Master','createHedsEC2')"+
			" AND nullif(task.payload->>'providerJobId','') IS NOT NULL ORDER BY CASE WHEN task.payload->>'orderBy' ~ '^[0-9]{1,9}$' THEN (task.payload->>'orderBy')::integer END NULLS LAST,task.seq LIMIT 1",
		resourceOrderFamily, resourceTaskFamily, id, app, tenantResourceExecutor, environmentResourceExecutor).Scan(&taskID, &provisionID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := s.refreshCloudEC2Provision(ctx, app, provisionID); err != nil {
		return err
	}
	order, next, err := s.applyTenantResourceProgress(ctx, app, id, taskID, provisionID)
	if err != nil || next == nil {
		return err
	}
	return s.submitTenantResourceTask(ctx, app, order, next)
}

type computeRecoveryKey struct{}

func isExistingComputeSubmission(ctx context.Context) bool {
	value, _ := ctx.Value(computeRecoveryKey{}).(bool)
	return value
}

func (s service) resumeTenantResourceSubmission(ctx context.Context, app, id string) error {
	if s.provider == nil || s.provider.cloudRuntime == nil || s.provider.cloudRuntime.catalog.EC2CreateKey == "" {
		return nil
	}
	var orderRaw, taskRaw []byte
	err := s.db.QueryRowContext(ctx, `SELECT svc.payload,t.payload FROM liveops_deployment_doc svc JOIN liveops_deployment_doc t
 ON t.family=$2 AND t.payload->>'opsId'=svc.id AND t.payload->>'appId'=$4 AND t.payload->>'executor'=svc.payload->>'executor'
WHERE svc.family=$1 AND svc.id=$3 AND svc.payload->>'appId'=$4 AND svc.payload->>'executor' IN ($5,$6)
 AND svc.payload->>'status'='running' AND svc.payload->>'providerPhase'='provision'
 AND coalesce(svc.payload->>'historicalResourceOrder','')<>'true' AND coalesce(t.payload->>'providerJobId','')=''
 AND t.payload->>'status'='dispatching' AND t.payload->>'taskType' IN ('resouce_apply_E4x','resouce_apply_Master','createHedsEC2')
 ORDER BY t.seq LIMIT 1`, resourceOrderFamily, resourceTaskFamily, id, app, tenantResourceExecutor, environmentResourceExecutor).Scan(&orderRaw, &taskRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	order, err := decodeDocument(orderRaw)
	if err != nil {
		return err
	}
	task, err := decodeDocument(taskRaw)
	if err != nil {
		return err
	}
	return s.submitTenantResourceTask(ctx, app, order, task)
}

func (s service) applyTenantResourceProgress(ctx context.Context, app, id, taskID, provisionID string) (document, document, error) {
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback()
	order, err := findDocument(ctx, tx, resourceOrderFamily, id, "id", app, false)
	if err != nil {
		return nil, nil, err
	}
	task, err := findDocument(ctx, tx, resourceTaskFamily, taskID, "taskId", app, false)
	if err != nil {
		return nil, nil, err
	}
	if order.string("status") != "running" || order.string("providerPhase") != "provision" || task.string("executor") != order.string("executor") ||
		task.string("status") != "running" || task.string("opsId") != id || task.string("providerJobId") != provisionID {
		return nil, nil, nil
	}
	provision, err := findDocument(ctx, tx, ec2TaskFamily, provisionID, "id", app, false)
	if err != nil {
		return nil, nil, err
	}
	if provision.string("taskId") != taskID || provision.string("executor") != ec2RuntimeExecutor ||
		order.string("historicalResourceOrder") == "true" && provision.string("resourceOrderId") != id {
		return nil, nil, modelError("资源订单关联的云主机作业不匹配")
	}
	now := time.Now().Format(timeFormat)
	var next document
	switch provision.string("providerPhase") {
	case "provision-failed", "submit-rejected", "poll-timeout":
		state := "fail"
		if provision.string("providerPhase") == "poll-timeout" {
			state = "timeout"
		}
		task["status"], order["status"] = state, state
		task["endTime"], order["endTime"] = now, now
		task["providerPhase"], order["providerPhase"] = provision["providerPhase"], provision["providerPhase"]
	case "provisioned":
		task["status"], task["providerPhase"], task["endTime"] = "success", "provisioned", now
		task["resources"] = provision["ec2List"]
		if order.string("historicalResourceOrder") == "true" {
			if err := saveDocument(ctx, tx, resourceTaskFamily, taskID, task); err != nil {
				return nil, nil, err
			}
			tasks, err := historicalResourceTasks(ctx, tx, app, id, order.string("executor"))
			if err != nil {
				return nil, nil, err
			}
			if next := setHistoricalResourcePhase(order, tasks); next != nil {
				if err := saveDocument(ctx, tx, resourceTaskFamily, next.string("taskId"), next); err != nil {
					return nil, nil, err
				}
			}
			if err := saveDocument(ctx, tx, resourceOrderFamily, id, order); err != nil {
				return nil, nil, err
			}
			return order, nil, tx.Commit()
		}
		var raw []byte
		err := tx.QueryRowContext(ctx,
			"SELECT payload FROM liveops_deployment_doc WHERE family=$1 AND payload->>'appId'=$2 AND payload->>'opsId'=$3"+
				" AND payload->>'executor'=$4 AND payload->>'taskType' IN ('resouce_apply_E4x','resouce_apply_Master','createHedsEC2')"+
				" AND payload->>'status'='create' ORDER BY CASE WHEN payload->>'orderBy' ~ '^[0-9]{1,9}$' THEN (payload->>'orderBy')::integer END NULLS LAST,seq LIMIT 1",
			resourceTaskFamily, app, id, task.string("executor")).Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			order["providerPhase"] = "requires-initialization"
		} else if err != nil {
			return nil, nil, err
		} else {
			next, err = decodeDocument(raw)
			if err != nil {
				return nil, nil, err
			}
			next["status"] = "dispatching"
			if err := saveDocument(ctx, tx, resourceTaskFamily, next.string("taskId"), next); err != nil {
				return nil, nil, err
			}
		}
	default:
		return nil, nil, nil
	}
	task["lastUpdateTime"], order["lastUpdateTime"] = now, now
	if err := saveDocument(ctx, tx, resourceTaskFamily, taskID, task); err != nil {
		return nil, nil, err
	}
	if err := saveDocument(ctx, tx, resourceOrderFamily, id, order); err != nil {
		return nil, nil, err
	}
	return order, next, tx.Commit()
}
