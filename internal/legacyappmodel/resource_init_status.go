package legacyappmodel

import (
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"time"
)

func (s service) modifyInitTaskStatus(r *http.Request, in document) (reply, error) {
	id, action := strings.TrimSpace(in.string("taskId")), in.string("newStatus")
	if id == "" || len(id) > 255 || action == "" {
		return reply{}, modelError("参数taskId和newStatus不能为空或超长")
	}
	switch action {
	case "stop", "running", "create":
	default:
		return reply{}, modelError("新状态只能为启动和停止状态!")
	}
	ctx, app := r.Context(), appID(r)
	if app == "" {
		return reply{}, modelError("当前应用标识不能为空")
	}
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()
	var taskRaw, stackRaw []byte
	var stackID string
	err = tx.QueryRowContext(ctx, `SELECT task.payload, stack.id, stack.payload
FROM liveops_deployment_doc task
JOIN liveops_deployment_doc stack ON stack.family='op_service_t' AND stack.id=task.payload->>'opsId'
WHERE task.family='op_service_task_t' AND task.id=$1 AND stack.payload->>'appId'=$2
 AND (task.payload->>'appId' IS NULL OR task.payload->>'appId'=$2)
FOR UPDATE OF stack, task`, id, app).Scan(&taskRaw, &stackID, &stackRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return reply{}, modelError("没有查询到当前应用的任务")
	}
	if err != nil {
		return reply{}, err
	}
	task, err := decodeDocument(taskRaw)
	if err != nil {
		return reply{}, err
	}
	stack, err := decodeDocument(stackRaw)
	if err != nil {
		return reply{}, err
	}
	if stack.string("esImportState") == esImportPending {
		return reply{}, modelError("历史资源订单等待核对")
	}
	switch task.string("taskType") {
	case "createHedsEC2", "initEnv", "reportMaster", "deployApp":
	default:
		return reply{}, modelError("Task类型异常!")
	}
	switch task.string("status") {
	case "create", "running":
		if action != "stop" && stack.string("executor") == environmentResourceExecutor && task.string("taskType") == "initEnv" {
			stack["id"] = stackID
			out, err := s.approveResourceAgent(ctx, tx, app, r.Header.Get("userid"), r.Header.Get("LiveOps-Role"), id, stack)
			if err != nil {
				return reply{}, err
			}
			if err := tx.Commit(); err != nil {
				return reply{}, err
			}
			s.record(r, "resource.init.task.approve", id)
			return out, nil
		}
		return reply{}, modelError("create或running状态中的任务不能修改状态!")
	case "stop":
		if action == "stop" {
			return reply{Code: "200"}, nil
		}
	}
	exec, err := readResourceExecution(task)
	if err != nil {
		return reply{}, err
	}
	if action != "stop" {
		var out reply
		switch {
		case stack.string("executor") == environmentResourceExecutor && task.string("taskType") == "initEnv":
			stack["id"] = stackID
			out, err = s.retryTenantResourceAgent(ctx, tx, app, r.Header.Get("userid"), r.Header.Get("LiveOps-Role"), id, stack)
		case stack.string("executor") == environmentResourceExecutor && task.string("taskType") == "deployApp":
			out, err = retryEnvironmentDeployment(ctx, tx, app, r.Header.Get("userid"), id, stackID, task, stack, exec)
		default:
			out, err = s.retryLocalInitDeployment(modelDeploymentContext(r), tx, app, r.Header.Get("userid"), ResourceStackPrefix+"/modifyTaskStatusByInitToEnv", id, stackID, task, stack, exec)
		}
		if err != nil {
			return reply{}, err
		}
		if err := tx.Commit(); err != nil {
			return reply{}, err
		}
		s.record(r, "resource.init.task.retry", id)
		return out, nil
	}
	if task.string("providerJobId") != "" || stack.string("providerJobId") != "" ||
		fieldAlias(exec, "job_id", "jobId") != "" ||
		stack.string("status") == "running" && stack.string("executor") != "local-control" {
		return reply{}, modelError("初始化任务正在由外部执行，需由提供方确认停止")
	}
	if task.string("status") == "success" || stack.string("status") == "success" {
		return reply{}, modelError("已完成的初始化任务不能停止")
	}
	now, actor := time.Now().Format(timeFormat), r.Header.Get("userid")
	task["taskId"], task["status"], task["endTime"] = id, "stop", now
	task["lastUpdateBy"], task["lastUpdateTime"] = actor, now
	stack["id"], stack["status"], stack["endTime"] = stackID, "stop", now
	stack["lastUpdateBy"], stack["lastUpdateTime"] = actor, now
	if err := saveDocument(ctx, tx, "op_service_task_t", id, task); err != nil {
		return reply{}, err
	}
	if err := saveDocument(ctx, tx, "op_service_t", stackID, stack); err != nil {
		return reply{}, err
	}
	if err := tx.Commit(); err != nil {
		return reply{}, err
	}
	s.record(r, "resource.init.task.stop", id)
	return reply{Code: "200"}, nil
}
