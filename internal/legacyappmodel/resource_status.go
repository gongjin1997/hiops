package legacyappmodel

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"time"
)

func (s service) modifyResourceStackStatus(r *http.Request, in document) (reply, error) {
	id, next := in.string("stackId"), strings.ToLower(in.string("newStatus"))
	if strings.TrimSpace(id) == "" || len(id) > 255 || next == "" {
		return reply{}, modelError("请求参数中的stackId/newStatus参数不能为空或超长!")
	}
	if next != "stop" && next != "running" {
		return reply{}, modelError("请求参数中的newStatus是无效的取值!")
	}
	ctx, app := r.Context(), appID(r)
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()
	stack, err := findDocument(ctx, tx, "op_service_t", id, "id", app, false)
	if errors.Is(err, sql.ErrNoRows) {
		return reply{}, modelError("请求参数中的stackId是无效的取值!")
	}
	if err != nil {
		return reply{}, err
	}
	handled, out, err := s.modifyCSBResourceOrder(r, tx, app, next, stack)
	if err != nil {
		return reply{}, err
	}
	if handled {
		if err := tx.Commit(); err != nil {
			return reply{}, err
		}
		s.record(r, "resource.stack.csb."+next, id)
		return out, nil
	}
	if stack.string("esImportState") == esImportPending {
		return reply{}, modelError("历史资源订单等待核对")
	}
	status := strings.ToLower(stack.string("status"))
	if next == "running" {
		if status == "running" {
			out, err := s.approveResourceAgent(ctx, tx, app, r.Header.Get("userid"), r.Header.Get("LiveOps-Role"), "", stack)
			if err != nil {
				return reply{}, err
			}
			if err := tx.Commit(); err != nil {
				return reply{}, err
			}
			s.record(r, "resource.stack.agent.approve", id)
			return out, nil
		}
		switch status {
		case "fail", "timeout", "stop":
		default:
			return reply{}, modelError("资源栈当前状态不能重试")
		}
		var out reply
		switch {
		case status == "stop" && stack.string("stopScope") == "scheduler" && stack.string("pausedPhase") == "cmdb-rejected":
			delete(stack, "stopScope")
			delete(stack, "pausedPhase")
			delete(stack, "providerStatus")
			stack["status"] = "fail"
			err = saveDocument(ctx, tx, resourceOrderFamily, id, stack)
			out = reply{Code: "200"}
		case status == "stop" && stack.string("stopScope") == "scheduler" && stack.string("pausedPhase") == "report-failed":
			delete(stack, "stopScope")
			delete(stack, "pausedPhase")
			delete(stack, "providerStatus")
			out, err = s.retryHWCResourceStack(ctx, tx, app, r.Header.Get("userid"), r.Header.Get("LiveOps-Role"), stack)
		case status == "stop" && stack.string("stopScope") == "scheduler":
			err = resumeResourceScheduling(ctx, tx, app, r.Header.Get("userid"), stack)
			out = reply{Code: "200"}
		case stack.string("executor") == hwcResourceExecutor:
			out, err = s.retryHWCResourceStack(ctx, tx, app, r.Header.Get("userid"), r.Header.Get("LiveOps-Role"), stack)
		case stack.string("executor") == tenantResourceExecutor || stack.string("executor") == environmentResourceExecutor:
			out, err = s.retryTenantResourceAgent(ctx, tx, app, r.Header.Get("userid"), r.Header.Get("LiveOps-Role"), "", stack)
		default:
			out, err = s.retryLocalResourceStack(modelDeploymentContext(r), tx, app, r.Header.Get("userid"), id, stack)
		}
		if err != nil {
			return reply{}, err
		}
		if err := tx.Commit(); err != nil {
			return reply{}, err
		}
		s.record(r, "resource.stack.retry", id)
		return out, nil
	}
	if status == "stop" {
		return reply{Code: "200"}, nil
	}
	if status != "running" && status != "create" && status != "pending" {
		return reply{}, modelError("资源栈任务已结束，无法停止")
	}
	if status == "running" && stack.string("executor") != "local-control" {
		if err := pauseResourceScheduling(ctx, tx, app, r.Header.Get("userid"), stack); err != nil {
			return reply{}, err
		}
		if err := tx.Commit(); err != nil {
			return reply{}, err
		}
		s.record(r, "resource.stack.stop", id)
		return reply{Code: "200"}, nil
	}
	// Old stacks can still be running under an external resource provider.
	// Only record a local stop when every unfinished step is local or queued
	// without any provider acknowledgement.
	external, err := resourceStackHasExternalWork(ctx, tx, app, id)
	if err != nil {
		return reply{}, err
	}
	if external || stack.string("providerJobId") != "" || status == "running" && stack.string("executor") != "local-control" {
		return reply{}, modelError("资源栈正在由外部执行，需由提供方确认停止")
	}
	now := time.Now().Format(timeFormat)
	if _, err := tx.ExecContext(ctx, `
UPDATE liveops_deployment_doc SET payload=payload || jsonb_build_object(
 'status','stop','endTime',$3::text,'lastUpdateBy',$4::text,'lastUpdateTime',$3::text)
WHERE family='op_service_task_t' AND payload->>'opsId'=$1
 AND (payload->>'appId' IS NULL OR payload->>'appId'=$2)
 AND lower(coalesce(payload->>'status','')) NOT IN ('success','fail','timeout','stop')`, id, app, now, r.Header.Get("userid")); err != nil {
		return reply{}, err
	}
	stack["status"], stack["endTime"] = "stop", now
	stack["lastUpdateBy"], stack["lastUpdateTime"] = r.Header.Get("userid"), now
	if err := saveDocument(ctx, tx, "op_service_t", id, stack); err != nil {
		return reply{}, err
	}
	if err := tx.Commit(); err != nil {
		return reply{}, err
	}
	s.record(r, "resource.stack.stop", id)
	return reply{Code: "200"}, nil
}

// The original stop operation pauses scheduling and leaves createEC2 in
// flight. Keep any accepted provider job visible and reattach it on resume.
func pauseResourceScheduling(ctx context.Context, tx *sql.Tx, app, actor string, stack document) error {
	id := stack.string("id")
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM (SELECT 1 FROM liveops_deployment_doc
WHERE family=$1 AND payload->>'opsId'=$2 AND (payload->>'appId' IS NULL OR payload->>'appId'=$3) LIMIT 1001) items`,
		resourceTaskFamily, id, app).Scan(&count); err != nil {
		return err
	}
	if count == 0 || count > 1000 {
		return modelError("资源栈没有可检查的所属任务")
	}
	now := time.Now().Format(timeFormat)
	if _, err := tx.ExecContext(ctx, `UPDATE liveops_deployment_doc SET payload=payload || jsonb_build_object(
 'pausedStatus',payload->>'status','status','stop','stopScope','scheduler','endTime',$4::text,'lastUpdateBy',$5::text,'lastUpdateTime',$4::text)
WHERE family=$1 AND payload->>'opsId'=$2 AND (payload->>'appId' IS NULL OR payload->>'appId'=$3)
 AND payload->>'taskType'<>'createEC2' AND payload->>'status' IN ('create','running','dispatching')`,
		resourceTaskFamily, id, app, now, actor); err != nil {
		return err
	}
	phase := stack.string("providerPhase")
	if phase == "" && stack.string("executor") == "" {
		var historical bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM liveops_deployment_doc
 WHERE family=$1 AND payload->>'opsId'=$2 AND coalesce(nullif(payload->>'appId',''),$3)=$3
 AND payload->>'taskType' IN ('resouce_apply_E4x','resouce_apply_Master','createHedsEC2'))`,
			resourceTaskFamily, id, app).Scan(&historical); err != nil {
			return err
		}
		if historical {
			phase = "historical-pending-adoption"
		}
	}
	stack["pausedPhase"], stack["stopScope"] = phase, "scheduler"
	stack["status"], stack["endTime"], stack["lastUpdateBy"], stack["lastUpdateTime"] = "stop", now, actor, now
	return saveDocument(ctx, tx, resourceOrderFamily, id, stack)
}

func resumeResourceScheduling(ctx context.Context, tx *sql.Tx, app, actor string, stack document) error {
	phase := stack.string("pausedPhase")
	if phase == "report-confirmed" && stack.string("executor") == hwcResourceExecutor {
		resolved := stack.string("providerStatus")
		if resolved != "success" && resolved != "fail" {
			return modelError("资源栈需要先核对已确认的回传")
		}
		delete(stack, "pausedPhase")
		delete(stack, "stopScope")
		delete(stack, "providerStatus")
		stack["status"], stack["lastUpdateBy"], stack["lastUpdateTime"] = resolved, actor, time.Now().Format(timeFormat)
		return saveDocument(ctx, tx, resourceOrderFamily, stack.string("id"), stack)
	}
	switch phase {
	case "network", "requires-ecs", "ecs-poll", "requires-agent", "requires-deployment", "deployment-poll", "requires-report",
		"provision", "requires-initialization", "requires-initialization-check", "requires-master-registration",
		"requires-cmdb-report", "requires-service-open", "requires-environment-deployment", "historical-receipt", "historical-config-receipt", "historical-pending-adoption":
	default:
		return modelError("资源栈需要先核对已发出的操作")
	}
	if _, err := tx.ExecContext(ctx, `UPDATE liveops_deployment_doc
SET payload=(payload-'pausedStatus'-'stopScope'-'endTime') || jsonb_build_object('status',payload->>'pausedStatus')
WHERE family=$1 AND payload->>'opsId'=$2 AND (payload->>'appId' IS NULL OR payload->>'appId'=$3)
 AND payload->>'status'='stop' AND payload->>'stopScope'='scheduler' AND payload->>'pausedStatus' IN ('create','running','dispatching')`,
		resourceTaskFamily, stack.string("id"), app); err != nil {
		return err
	}
	delete(stack, "pausedPhase")
	delete(stack, "stopScope")
	delete(stack, "endTime")
	stack["status"], stack["providerPhase"], stack["lastUpdateBy"], stack["lastUpdateTime"] = "running", phase, actor, time.Now().Format(timeFormat)
	if phase == "historical-pending-adoption" && stack.string("executor") == "" {
		delete(stack, "providerPhase")
	}
	return saveDocument(ctx, tx, resourceOrderFamily, stack.string("id"), stack)
}

// Older orders used either a JSON object or a JSON-encoded string for the
// execution body. Examine both encodings before changing any local states.
func resourceStackHasExternalWork(ctx context.Context, tx *sql.Tx, app, id string) (bool, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id,payload FROM liveops_deployment_doc
WHERE family='op_service_task_t' AND payload->>'opsId'=$1
 AND (payload->>'appId' IS NULL OR payload->>'appId'=$2)
 AND lower(coalesce(payload->>'status','')) NOT IN ('success','fail','timeout','stop')
 LIMIT 1001`, id, app)
	if err != nil {
		return false, err
	}
	tasks, err := readDocuments(rows, "taskId")
	if err != nil {
		return false, err
	}
	if len(tasks) > 1000 {
		return false, modelError("资源栈任务超过检查限制")
	}
	for _, task := range tasks {
		if task.string("providerJobId") != "" ||
			strings.EqualFold(task.string("status"), "running") && task.string("executor") != "local-control" {
			return true, nil
		}
		body, err := readResourceExecution(task)
		if err != nil {
			return false, err
		}
		if fieldAlias(body, "job_id", "jobId") != "" {
			return true, nil
		}
	}
	return false, nil
}
