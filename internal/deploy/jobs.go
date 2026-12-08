package deploy

import (
	"context"
	"database/sql"
	"errors"
	"hiops/internal/httpx"
	"net/http"
	"strings"
	"time"

	"github.com/lib/pq"
	"hiops/internal/store"
)

const DeployPrefix = ServicePrefix + "/deploy"

const (
	taskFamily    = "dp_appmodel_task_t"
	taskLogFamily = "dp_appmodel_tasklog_t"
	jobLogFamily  = "dp_appmodel_joblog_t"
)

func (s service) registerJobs(mux *http.ServeMux, access func(http.Handler) http.Handler) {
	mux.Handle("POST "+DeployPrefix+"/deployApp", access(s.handle(s.deployApp)))
	mux.Handle("POST "+DeployPrefix+"/deleteJobs", access(s.handle(s.deleteJobs)))
	mux.Handle("POST "+DeployPrefix+"/modifyJobStatus", access(s.handle(s.modifyJobStatus)))
}

func (s service) deleteJobs(r *http.Request, in document) (reply, error) {
	raw, _ := in["jobIds"].([]any)
	if len(raw) == 0 {
		return reply{}, modelError("需要删除的jobIds列表不能为空!")
	}
	ids, err := documentIDs(raw)
	if err != nil {
		return reply{}, err
	}
	ctx, app := r.Context(), appID(r)
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()
	for _, id := range ids {
		if _, err = findDocument(ctx, tx, modelJobFamily, id, "jobId", app, false); errors.Is(err, sql.ErrNoRows) {
			return reply{}, modelError("对应的任务不存在或不可访问")
		} else if err != nil {
			return reply{}, err
		}
	}
	const related = `WITH RECURSIVE related(id,payload) AS (
   SELECT id,payload FROM ` + store.LegacyTablePrefix + `deployment_doc
    WHERE family='dp_appmodel_job_t' AND payload->>'appId'=$1 AND id=ANY($2)
   UNION
   SELECT d.id,d.payload FROM ` + store.LegacyTablePrefix + `deployment_doc d JOIN related r ON d.payload->>'parentId'=r.id
    WHERE d.family='dp_appmodel_job_t' AND d.payload->>'appId'=$1
)`
	var active, hasRuntime bool
	if err = tx.QueryRowContext(ctx, related+`SELECT
 EXISTS(SELECT 1 FROM related WHERE lower(payload->>'status') IN('create','running','pending')
  OR (payload->>'executor'='iac-package-v2' AND EXISTS(SELECT 1 FROM `+store.LegacyTablePrefix+`deployment_doc j
      WHERE j.family='iac_job_t' AND j.id=related.id AND j.payload->>'appid'=$1 AND j.payload->>'hostRegistrationState'='active'))
  OR (payload->>'runtimeGlobalWork' IS DISTINCT FROM 'true' AND payload->>'stopScope'='scheduler'
   AND coalesce(payload->>'providerStatus','') IN ('create','running','dispatching','script-dispatch','pending','unconfirmed'))),
 EXISTS(SELECT 1 FROM related WHERE payload->>'runtimeGlobalWork'='true')`, app, pq.Array(ids)).Scan(&active, &hasRuntime); err != nil {
		return reply{}, err
	}
	if active {
		return reply{}, modelError("请先停止仍在运行的任务")
	}
	if hasRuntime {
		if err := checkRuntimeDeploymentDeletion(ctx, tx, app, ids, related); err != nil {
			return reply{}, err
		}
	}
	_, err = tx.ExecContext(ctx, related+`, linked_tasks AS (
 SELECT id FROM `+store.LegacyTablePrefix+`deployment_doc d WHERE family='dp_appmodel_task_t'
   AND (d.payload->>'appId' IS NULL OR d.payload->>'appId'=$1) AND d.payload->>'jobId' IN(SELECT id FROM related)
)
DELETE FROM `+store.LegacyTablePrefix+`deployment_doc d WHERE
 (d.family='dp_appmodel_job_t' AND d.id IN(SELECT id FROM related)) OR
 (d.family='dp_appmodel_task_t' AND d.id IN(SELECT id FROM linked_tasks)) OR
 ((d.payload->>'appId' IS NULL OR d.payload->>'appId'=$1) AND
 ((d.family='dp_appmodel_joblog_t' AND d.payload->>'jobId' IN(SELECT id FROM related)) OR
  (d.family='dp_appmodel_tasklog_t' AND d.payload->>'taskId' IN(SELECT id FROM linked_tasks))))`, app, pq.Array(ids))
	if err != nil {
		return reply{}, err
	}
	if err = tx.Commit(); err != nil {
		return reply{}, err
	}
	s.record(r, "job.delete", strings.Join(ids, ","))
	return reply{Code: "200"}, nil
}

func checkRuntimeDeploymentDeletion(ctx context.Context, tx *sql.Tx, app string, ids []string, related string) error {
	var pending, referenced bool
	err := tx.QueryRowContext(ctx, related+`, ancestors(id,payload) AS (
 SELECT id,payload FROM related
 UNION
 SELECT p.id,p.payload FROM `+store.LegacyTablePrefix+`deployment_doc p JOIN ancestors c ON p.id=c.payload->>'parentId'
 WHERE p.family='dp_appmodel_job_t' AND p.payload->>'appId'=$1
 AND EXISTS (SELECT 1 FROM jsonb_array_elements(CASE WHEN jsonb_typeof(p.payload->'taskList')='array'
    THEN p.payload->'taskList' ELSE '[]'::jsonb END) ref
  WHERE lower(ref->>'taskType') IN ('app','common') AND ref->>'taskId'=c.id)
), runtime_runs(id,payload,members) AS (
 SELECT DISTINCT r.id,r.payload,members.refs
 FROM `+store.LegacyTablePrefix+`deployment_doc r JOIN ancestors a ON r.id=a.payload->>'groupId'
 CROSS JOIN LATERAL (SELECT CASE WHEN jsonb_typeof(r.payload->'groupMembers')='array'
    THEN r.payload->'groupMembers' ELSE '[]'::jsonb END AS refs) members
 WHERE r.family='dp_appmodelgroupjob_t' AND r.payload->>'appId'=$1
 AND coalesce(a.payload->>'parentId','')='' AND a.payload->>'runtimeGlobalWork'='true'
 AND EXISTS (SELECT 1 FROM jsonb_array_elements(members.refs) member WHERE member->>'jobId'=a.id)
)
SELECT
 EXISTS (SELECT 1 FROM related r JOIN `+store.LegacyTablePrefix+`appmodel_runtime_work work ON work.job_id=r.id
   WHERE work.app_id=$1 AND (work.pending_task IS NOT NULL OR r.payload->>'modelFileQueued'=r.payload->>'modelFilePending')),
 EXISTS (SELECT 1 FROM ancestors a WHERE NOT EXISTS (SELECT 1 FROM related r WHERE r.id=a.id)
   AND lower(coalesce(a.payload->>'status','')) NOT IN ('success','fail','timeout'))
 OR EXISTS (SELECT 1 FROM ancestors a JOIN `+store.LegacyTablePrefix+`deployment_doc o ON o.family='op_service_t' AND o.id=a.payload->>'opsId' AND o.payload->>'appId'=$1
    WHERE o.payload->>'executor'='`+httpx.LegacyOrderExecutor+`' AND o.payload->>'`+httpx.LegacyOrderDeployTaskID+`'=a.payload->>'`+httpx.LegacyOrderDeployTaskID+`')
 OR EXISTS (SELECT 1 FROM runtime_runs run
   WHERE lower(coalesce(run.payload->>'status','')) NOT IN ('success','fail','timeout','stop')
      OR (lower(run.payload->>'status')='stop' AND EXISTS (
       SELECT 1 FROM jsonb_array_elements(run.members) member
       WHERE NOT EXISTS (SELECT 1 FROM related r WHERE r.id=member->>'jobId'))))`,
		app, pq.Array(ids)).Scan(&pending, &referenced)
	if err != nil {
		return err
	}
	if pending {
		return modelError("运行作业仍有等待确认的部署请求")
	}
	if referenced {
		return modelError("作业仍由活动或可续跑的部署图引用")
	}
	return nil
}

func (s service) modifyJobStatus(r *http.Request, in document) (reply, error) {
	id, next := in.string("jobId"), strings.ToLower(in.string("newStatus"))
	if id == "" || next == "" {
		return reply{}, modelError("传入参数jobId和newStatus不能为空!")
	}
	switch next {
	case "stop", "fail", "success", "running":
	default:
		return reply{}, modelError("不支持该任务状态")
	}
	ctx, app := r.Context(), appID(r)
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()
	job, err := findDocument(ctx, tx, modelJobFamily, id, "jobId", app, false)
	if errors.Is(err, sql.ErrNoRows) {
		return reply{}, modelError("对应的任务不存在或不可访问")
	}
	if err != nil {
		return reply{}, err
	}
	if next == "running" {
		var resumeErr error
		now := time.Now().Format(timeFormat)
		switch {
		case job["runtimeGlobalWork"] == true:
			_, resumeErr = s.resumeRuntimeDeployment(ctx, tx, app, job, now)
		case job.string("groupId") != "":
			_, resumeErr = resumeLocalGroup(ctx, tx, app, job, now)
		default:
			resumeErr = resumeLocalModelJob(ctx, tx, app, job, now, map[string]bool{})
		}
		if resumeErr != nil {
			return reply{}, resumeErr
		}
		if err := tx.Commit(); err != nil {
			return reply{}, err
		}
		s.record(r, "job.resume", id)
		return reply{Code: "200"}, nil
	}
	if (externallyDispatchedJob(job) || job["runtimeGlobalWork"] == true) && next != "stop" {
		return reply{}, modelError("外部部署作业需要提供方确认终态")
	}
	if terminalJob(job.string("status")) {
		return reply{}, modelError("当前任务已经结束,不能修改状态!currJobStatus=" + job.string("status"))
	}
	now := time.Now().Format(timeFormat)
	if err = terminateJobGraph(ctx, tx, app, job, next, now, make(map[string]bool)); err != nil {
		return reply{}, err
	}
	if _, err = updateRunFromMember(ctx, tx, app, job, now); err != nil {
		return reply{}, err
	}
	if err = tx.Commit(); err != nil {
		return reply{}, err
	}
	s.record(r, "job.status", id+" "+next)
	return reply{Code: "200"}, nil
}

func terminalJob(state string) bool {
	switch strings.ToLower(state) {
	case "fail", "success", "timeout", "stop":
		return true
	}
	return false
}

func terminateJobGraph(ctx context.Context, tx *sql.Tx, app string, job document, next, now string, visited map[string]bool) error {
	id := job.string("jobId")
	if visited[id] || terminalJob(job.string("status")) {
		return nil
	}
	if len(visited) >= 1000 {
		return modelError("部署任务关联数超过限制")
	}
	visited[id] = true
	if externallyDispatchedJob(job) || job["runtimeGlobalWork"] == true {
		if next != "stop" {
			return modelError("外部部署作业需要提供方确认终态")
		}
		if job["runtimeGlobalWork"] == true {
			// Stop and the pre-send fence both hold the model write lock.
			// Only this exact unsent attempt may be released without a readback.
			if _, err := tx.ExecContext(ctx, `UPDATE `+store.LegacyTablePrefix+`appmodel_runtime_work w
 SET pending_task=NULL,pending_item=NULL,pending_attempt=NULL,pending_request=NULL
 FROM `+store.LegacyTablePrefix+`deployment_doc t
 WHERE w.job_id=$1 AND w.app_id=$2 AND w.actor=$3
 AND t.family=$4 AND t.id=w.pending_task AND t.payload->>'jobId'=$1 AND t.payload->>'appId'=$2
 AND t.payload->>'configPhase'='preparing'`, id, app, job.string("createBy"), taskFamily); err != nil {
				return err
			}
			delete(job, "providerStatus")
		} else {
			job["providerStatus"] = fieldAlias(job, "providerStatus", "status")
		}
		job["stopScope"] = "scheduler"
	}
	job["status"], job["endDate"] = next, now
	if err := saveDocument(ctx, tx, modelJobFamily, id, job); err != nil {
		return err
	}
	for _, task := range job.objects("taskList") {
		taskID, kind := task.string("taskId"), strings.ToLower(task.string("taskType"))
		if taskID == "" {
			continue
		}
		if kind == "app" || kind == "common" {
			child, err := findDocument(ctx, tx, modelJobFamily, taskID, "jobId", app, false)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return err
			}
			if child.string("parentId") == id {
				if err = terminateJobGraph(ctx, tx, app, child, next, now, visited); err != nil {
					return err
				}
			}
			continue
		}
		if _, err := tx.ExecContext(ctx, `
UPDATE `+store.LegacyTablePrefix+`deployment_doc SET payload=payload || jsonb_build_object(
 'status',$5::text,'endDate',$6::text,'startDate',CASE WHEN coalesce(payload->>'startDate','-')='-' THEN $6::text ELSE payload->>'startDate' END)
WHERE family=$1 AND id=$2 AND payload->>'jobId'=$3 AND (payload->>'appId' IS NULL OR payload->>'appId'=$4)
 AND lower(coalesce(payload->>'status','')) NOT IN ('fail','success','timeout','stop')`, taskFamily, taskID, id, app, next, now); err != nil {
			return err
		}
	}
	return nil
}

func externallyDispatchedJob(job document) bool {
	return job.string("executor") == "salt-application" || job.string("providerJobId") != ""
}

// StopLocalDeployment cancels an in-flight local application deployment job or
// group run inside an existing transaction (e.g., engineering batch cancel).
// Externally dispatched or already-terminal jobs are left untouched.
func StopLocalDeployment(ctx context.Context, tx *sql.Tx, app, family, id string) (bool, error) {
	if app == "" || id == "" {
		return false, nil
	}
	if err := lockModelWrites(ctx, tx); err != nil {
		return false, err
	}
	now := time.Now().Format(timeFormat)
	switch family {
	case modelJobFamily:
		job, err := findDocument(ctx, tx, modelJobFamily, id, "jobId", app, false)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if externallyDispatchedJob(job) || job.string("executor") != "" || terminalJob(job.string("status")) {
			return false, nil
		}
		if err := terminateJobGraph(ctx, tx, app, job, "stop", now, make(map[string]bool)); err != nil {
			return false, err
		}
		if _, err := updateRunFromMember(ctx, tx, app, job, now); err != nil {
			return false, err
		}
		return true, nil
	case modelGroupJobFamily:
		run, err := findDocument(ctx, tx, modelGroupJobFamily, id, "id", app, false)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if run.string("executor") != "" || run.string("providerJobId") != "" || terminalJob(run.string("status")) {
			return false, nil
		}
		stopped := false
		for _, member := range run.objects("groupMembers") {
			memberID := member.string("jobId")
			if memberID == "" {
				continue
			}
			job, err := findDocument(ctx, tx, modelJobFamily, memberID, "jobId", app, false)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return false, err
			}
			if externallyDispatchedJob(job) || job.string("executor") != "" || terminalJob(job.string("status")) {
				continue
			}
			if err := terminateJobGraph(ctx, tx, app, job, "stop", now, make(map[string]bool)); err != nil {
				return false, err
			}
			stopped = true
		}
		if stopped {
			run["status"], run["endDate"] = "stop", now
			if err := saveDocument(ctx, tx, modelGroupJobFamily, id, run); err != nil {
				return false, err
			}
		}
		return stopped, nil
	default:
		return false, nil
	}
}
