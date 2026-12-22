package group

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"hiops/internal/recordformat"

	"net/http"
	"strings"
	"time"

	"github.com/lib/pq"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/runconfig"
)

type Service struct {
	contract.Service
}

func New(base contract.Service) Service {
	return Service{Service: base}
}

func (s Service) RegisterJobs(mux *http.ServeMux, access func(http.Handler) http.Handler) {
	mux.Handle("POST "+contract.DeployPrefix+"/deployApp", access(s.Handle(s.deployApp)))
	mux.Handle("POST "+contract.DeployPrefix+"/deleteJobs", access(s.Handle(s.deleteJobs)))
	mux.Handle("POST "+contract.DeployPrefix+"/modifyJobStatus", access(s.Handle(s.modifyJobStatus)))
}

func (s Service) deleteJobs(r *http.Request, in contract.Document) (contract.Reply, error) {
	raw, _ := in["jobIds"].([]any)
	if len(raw) == 0 {
		return contract.Reply{}, contract.ModelError("需要删除的jobIds列表不能为空!")
	}
	ids, err := contract.DocumentIDs(raw)
	if err != nil {
		return contract.Reply{}, err
	}
	ctx, app := r.Context(), contract.AppID(r)
	tx, err := s.LockWrites(ctx)
	if err != nil {
		return contract.Reply{}, err
	}
	defer tx.Rollback()
	for _, id := range ids {
		if _, err = contract.FindDocument(ctx, tx, contract.ModelJobFamily, id, "jobId", app, false); errors.Is(err, sql.ErrNoRows) {
			return contract.Reply{}, contract.ModelError("对应的任务不存在或不可访问")
		} else if err != nil {
			return contract.Reply{}, err
		}
	}
	const related = `WITH RECURSIVE related(id,payload) AS (
   SELECT id,payload FROM deploy_stacks
    WHERE family='dp_appmodel_job_t' AND payload->>'appId'=$1 AND id=ANY($2)
   UNION
   SELECT d.id,d.payload FROM deploy_stacks d JOIN related r ON d.payload->>'parentId'=r.id
    WHERE d.family='dp_appmodel_job_t' AND d.payload->>'appId'=$1
)`
	var active, hasRuntime bool
	if err = tx.QueryRowContext(ctx, related+`SELECT
 EXISTS(SELECT 1 FROM related WHERE lower(payload->>'status') IN('create','running','pending')
  OR (payload->>'executor'='iac-package-v2' AND EXISTS(SELECT 1 FROM deploy_stacks j
      WHERE j.family='iac_job_t' AND j.id=related.id AND j.payload->>'appid'=$1 AND j.payload->>'hostRegistrationState'='active'))
  OR (payload->>'runtimeGlobalWork' IS DISTINCT FROM 'true' AND payload->>'stopScope'='scheduler'
   AND coalesce(payload->>'providerStatus','') IN ('create','running','dispatching','script-dispatch','pending','unconfirmed'))),
 EXISTS(SELECT 1 FROM related WHERE payload->>'runtimeGlobalWork'='true')`, app, pq.Array(ids)).Scan(&active, &hasRuntime); err != nil {
		return contract.Reply{}, err
	}
	if active {
		return contract.Reply{}, contract.ModelError("请先停止仍在运行的任务")
	}
	if hasRuntime {
		if err := checkRuntimeDeploymentDeletion(ctx, tx, app, ids, related); err != nil {
			return contract.Reply{}, err
		}
	}
	// D60: the run, its tasks and logs keep their rows; a deleted family hides
	// them from every reader, and deletedAt/deletedBy say who removed them.
	mark, err := json.Marshal(map[string]string{"deletedAt": time.Now().Format(contract.TimeFormat), "deletedBy": r.Header.Get("userid")})
	if err != nil {
		return contract.Reply{}, err
	}
	_, err = tx.ExecContext(ctx, related+`, linked_tasks AS (
 SELECT id FROM deploy_stack_tasks d WHERE d.family='dp_appmodel_task_t'
   AND (d.payload->>'appId' IS NULL OR d.payload->>'appId'=$1) AND d.payload->>'jobId' IN(SELECT id FROM related)
), hide_logs AS (
 UPDATE deploy_stack_logs d SET family=CASE d.family WHEN 'dp_appmodel_joblog_t' THEN $4 ELSE $5 END, payload=d.payload||$3::jsonb
 WHERE (d.payload->>'appId' IS NULL OR d.payload->>'appId'=$1) AND
  ((d.family='dp_appmodel_joblog_t' AND d.payload->>'jobId' IN(SELECT id FROM related)) OR
   (d.family='dp_appmodel_tasklog_t' AND d.payload->>'taskId' IN(SELECT id FROM linked_tasks)))
), hide_tasks AS (
 UPDATE deploy_stack_tasks d SET family=$6, payload=d.payload||$3::jsonb
 WHERE d.family='dp_appmodel_task_t' AND d.id IN(SELECT id FROM linked_tasks)
)
UPDATE deploy_stacks d SET family=$7, payload=d.payload||$3::jsonb
 WHERE d.family='dp_appmodel_job_t' AND d.id IN(SELECT id FROM related)`, app, pq.Array(ids), string(mark),
		contract.DeletedJobLogFamily, contract.DeletedTaskLogFamily, contract.DeletedTaskFamily, contract.DeletedModelJobFamily)
	if err != nil {
		return contract.Reply{}, err
	}
	if err = tx.Commit(); err != nil {
		return contract.Reply{}, err
	}
	s.Record(r, "job.delete", strings.Join(ids, ","))
	return contract.Reply{Code: "200"}, nil
}

func checkRuntimeDeploymentDeletion(ctx context.Context, tx *sql.Tx, app string, ids []string, related string) error {
	var pending, referenced bool
	err := tx.QueryRowContext(ctx, related+`, ancestors(id,payload) AS (
 SELECT id,payload FROM related
 UNION
 SELECT p.id,p.payload FROM deploy_stacks p JOIN ancestors c ON p.id=c.payload->>'parentId'
 WHERE p.family='dp_appmodel_job_t' AND p.payload->>'appId'=$1
 AND EXISTS (SELECT 1 FROM jsonb_array_elements(CASE WHEN jsonb_typeof(p.payload->'taskList')='array'
    THEN p.payload->'taskList' ELSE '[]'::jsonb END) ref
  WHERE lower(ref->>'taskType') IN ('app','common') AND ref->>'taskId'=c.id)
), runtime_runs(id,payload,members) AS (
 SELECT DISTINCT r.id,r.payload,members.refs
 FROM deploy_run_group_stacks r JOIN ancestors a ON r.id=a.payload->>'groupId'
 CROSS JOIN LATERAL (SELECT CASE WHEN jsonb_typeof(r.payload->'groupMembers')='array'
    THEN r.payload->'groupMembers' ELSE '[]'::jsonb END AS refs) members
 WHERE r.payload->>'appId'=$1
 AND coalesce(a.payload->>'parentId','')='' AND a.payload->>'runtimeGlobalWork'='true'
 AND EXISTS (SELECT 1 FROM jsonb_array_elements(members.refs) member WHERE member->>'jobId'=a.id)
)
SELECT
 EXISTS (SELECT 1 FROM related r JOIN deploy_runtime_works work ON work.job_id=r.id
   WHERE work.app_id=$1 AND (work.pending_task IS NOT NULL OR r.payload->>'modelFileQueued'=r.payload->>'modelFilePending')),
 EXISTS (SELECT 1 FROM ancestors a WHERE NOT EXISTS (SELECT 1 FROM related r WHERE r.id=a.id)
   AND lower(coalesce(a.payload->>'status','')) NOT IN ('success','fail','timeout'))
 OR EXISTS (SELECT 1 FROM ancestors a JOIN deploy_stacks o ON o.family='op_service_t' AND o.id=a.payload->>'opsId' AND o.payload->>'appId'=$1
    WHERE o.payload->>'executor'='`+recordformat.V1().Execution.Executor+`' AND o.payload->>'`+recordformat.V1().Execution.TaskID+`'=a.payload->>'`+recordformat.V1().Execution.TaskID+`')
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
		return contract.ModelError("运行作业仍有等待确认的部署请求")
	}
	if referenced {
		return contract.ModelError("作业仍由活动或可续跑的部署图引用")
	}
	return nil
}

func (s Service) modifyJobStatus(r *http.Request, in contract.Document) (contract.Reply, error) {
	id, next := in.String("jobId"), strings.ToLower(in.String("newStatus"))
	if id == "" || next == "" {
		return contract.Reply{}, contract.ModelError("传入参数jobId和newStatus不能为空!")
	}
	switch next {
	case "stop", "fail", "success", "running":
	default:
		return contract.Reply{}, contract.ModelError("不支持该任务状态")
	}
	ctx, app := r.Context(), contract.AppID(r)
	tx, err := s.LockWrites(ctx)
	if err != nil {
		return contract.Reply{}, err
	}
	defer tx.Rollback()
	job, err := contract.FindDocument(ctx, tx, contract.ModelJobFamily, id, "jobId", app, false)
	if errors.Is(err, sql.ErrNoRows) {
		return contract.Reply{}, contract.ModelError("对应的任务不存在或不可访问")
	}
	if err != nil {
		return contract.Reply{}, err
	}
	if next == "running" {
		var resumeErr error
		now := time.Now().Format(contract.TimeFormat)
		switch {
		case job["runtimeGlobalWork"] == true:
			_, resumeErr = s.resumeRuntimeDeployment(ctx, tx, app, job, now)
		case job.String("groupId") != "":
			_, resumeErr = resumeLocalGroup(ctx, tx, app, job, now)
		default:
			resumeErr = resumeLocalModelJob(ctx, tx, app, job, now, map[string]bool{})
		}
		if resumeErr != nil {
			return contract.Reply{}, resumeErr
		}
		if err := tx.Commit(); err != nil {
			return contract.Reply{}, err
		}
		s.Record(r, "job.resume", id)
		return contract.Reply{Code: "200"}, nil
	}
	if (contract.ExternallyDispatchedJob(job) || job["runtimeGlobalWork"] == true) && next != "stop" {
		return contract.Reply{}, contract.ModelError("外部部署作业需要提供方确认终态")
	}
	if contract.TerminalJob(job.String("status")) {
		return contract.Reply{}, contract.ModelError("当前任务已经结束,不能修改状态!currJobStatus=" + job.String("status"))
	}
	now := time.Now().Format(contract.TimeFormat)
	if err = terminateJobGraph(ctx, tx, app, job, next, now, make(map[string]bool)); err != nil {
		return contract.Reply{}, err
	}
	if _, err = runconfig.UpdateRunFromMember(ctx, tx, app, job, now); err != nil {
		return contract.Reply{}, err
	}
	if err = tx.Commit(); err != nil {
		return contract.Reply{}, err
	}
	s.Record(r, "job.status", id+" "+next)
	return contract.Reply{Code: "200"}, nil
}

func terminateJobGraph(ctx context.Context, tx *sql.Tx, app string, job contract.Document, next, now string, visited map[string]bool) error {
	id := job.String("jobId")
	if visited[id] || contract.TerminalJob(job.String("status")) {
		return nil
	}
	if len(visited) >= 1000 {
		return contract.ModelError("部署任务关联数超过限制")
	}
	visited[id] = true
	if contract.ExternallyDispatchedJob(job) || job["runtimeGlobalWork"] == true {
		if next != "stop" {
			return contract.ModelError("外部部署作业需要提供方确认终态")
		}
		if job["runtimeGlobalWork"] == true {
			// Stop and the pre-send fence both hold the model write lock.
			// Only this exact unsent attempt may be released without a readback.
			if _, err := tx.ExecContext(ctx, `UPDATE deploy_runtime_works w
 SET pending_task=NULL,pending_item=NULL,pending_attempt=NULL,pending_request=NULL
 FROM deploy_stack_tasks t
 WHERE w.job_id=$1 AND w.app_id=$2 AND w.actor=$3
 AND t.family=$4 AND t.id=w.pending_task AND t.payload->>'jobId'=$1 AND t.payload->>'appId'=$2
 AND t.payload->>'configPhase'='preparing'`, id, app, job.String("createBy"), contract.TaskFamily); err != nil {
				return err
			}
			delete(job, "providerStatus")
		} else {
			job["providerStatus"] = contract.FieldAlias(job, "providerStatus", "status")
		}
		job["stopScope"] = "scheduler"
	}
	job["status"], job["endDate"] = next, now
	if err := contract.SaveDocument(ctx, tx, contract.ModelJobFamily, id, job); err != nil {
		return err
	}
	for _, task := range job.Objects("taskList") {
		taskID, kind := task.String("taskId"), strings.ToLower(task.String("taskType"))
		if taskID == "" {
			continue
		}
		if kind == "app" || kind == "common" {
			child, err := contract.FindDocument(ctx, tx, contract.ModelJobFamily, taskID, "jobId", app, false)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return err
			}
			if child.String("parentId") == id {
				if err = terminateJobGraph(ctx, tx, app, child, next, now, visited); err != nil {
					return err
				}
			}
			continue
		}
		if _, err := tx.ExecContext(ctx, `
UPDATE deploy_stack_tasks SET payload=payload || jsonb_build_object(
 'status',$5::text,'endDate',$6::text,'startDate',CASE WHEN coalesce(payload->>'startDate','-')='-' THEN $6::text ELSE payload->>'startDate' END)
WHERE family=$1 AND id=$2 AND payload->>'jobId'=$3 AND (payload->>'appId' IS NULL OR payload->>'appId'=$4)
 AND lower(coalesce(payload->>'status','')) NOT IN ('fail','success','timeout','stop')`, contract.TaskFamily, taskID, id, app, next, now); err != nil {
			return err
		}
	}
	return nil
}

// StopLocalDeployment cancels an in-flight local application deployment job or
// group run inside an existing transaction (e.g., engineering batch cancel).
// Externally dispatched or already-terminal jobs are left untouched.
func StopLocalDeployment(ctx context.Context, tx *sql.Tx, app, family, id string) (bool, error) {
	if app == "" || id == "" {
		return false, nil
	}
	if err := contract.LockModelWrites(ctx, tx); err != nil {
		return false, err
	}
	now := time.Now().Format(contract.TimeFormat)
	switch family {
	case contract.ModelJobFamily:
		job, err := contract.FindDocument(ctx, tx, contract.ModelJobFamily, id, "jobId", app, false)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if contract.ExternallyDispatchedJob(job) || job.String("executor") != "" || contract.TerminalJob(job.String("status")) {
			return false, nil
		}
		if err := terminateJobGraph(ctx, tx, app, job, "stop", now, make(map[string]bool)); err != nil {
			return false, err
		}
		if _, err := runconfig.UpdateRunFromMember(ctx, tx, app, job, now); err != nil {
			return false, err
		}
		return true, nil
	case contract.ModelGroupJobFamily:
		run, err := contract.FindDocument(ctx, tx, contract.ModelGroupJobFamily, id, "id", app, false)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if run.String("executor") != "" || run.String("providerJobId") != "" || contract.TerminalJob(run.String("status")) {
			return false, nil
		}
		stopped := false
		for _, member := range run.Objects("groupMembers") {
			memberID := member.String("jobId")
			if memberID == "" {
				continue
			}
			job, err := contract.FindDocument(ctx, tx, contract.ModelJobFamily, memberID, "jobId", app, false)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return false, err
			}
			if contract.ExternallyDispatchedJob(job) || job.String("executor") != "" || contract.TerminalJob(job.String("status")) {
				continue
			}
			if err := terminateJobGraph(ctx, tx, app, job, "stop", now, make(map[string]bool)); err != nil {
				return false, err
			}
			stopped = true
		}
		if stopped {
			run["status"], run["endDate"] = "stop", now
			if err := contract.SaveDocument(ctx, tx, contract.ModelGroupJobFamily, id, run); err != nil {
				return false, err
			}
		}
		return stopped, nil
	default:
		return false, nil
	}
}
