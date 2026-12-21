package jobsapi

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"

	"hiops/internal/httpx"
)

// SaltJobHistory is a read-only projection of a historical basic job. It does
// not represent a managed file backup and cannot authorize a new operation.
type SaltJobHistory struct {
	EnvID  string            `json:"envId" label:"环境编号"`
	JobID  string            `json:"jobId" label:"原作业编号"`
	Kind   string            `json:"kind" label:"原作业类型"`
	Status string            `json:"status" label:"作业状态"`
	Tasks  []SaltHistoryTask `json:"tasks" label:"原任务与日志"`
}
type SaltHistoryTask struct {
	ID     string           `json:"id" label:"原任务编号"`
	Status string           `json:"status" label:"任务状态"`
	Logs   []SaltHistoryLog `json:"logs" label:"按原编号排列的日志"`
}
type SaltHistoryLog struct {
	ID        int64  `json:"id" label:"原日志编号"`
	TaskID    string `json:"taskId" label:"所属任务编号"`
	Type      string `json:"type" label:"日志事件"`
	Status    string `json:"status" label:"记录状态"`
	SaltJobID string `json:"saltJobId,omitempty" label:"已关联的 Salt 子作业号"`
	CreatedAt string `json:"createdAt,omitempty" label:"原记录本地时间"`
}

func (s *Service) saltJobHistory(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	env := r.PathValue("project")
	db, app, err := s.OpenEnvDB(r.Context(), env)
	if err != nil || db == nil {
		httpx.InternalError(w, errors.New("环境作业存储不可用"))
		return
	}
	result, err := readSaltHistory(r.Context(), db, env, app, r.PathValue("job"))
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, 404, "未找到原 Salt 作业")
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, result)
}

// Use the two parent predicates from restore-foundation-salt.sql. Once the
// parent is qualified, include native siblings, even tasks with no log yet.
// Only expose a child identifier corroborated by this task's Salt target.
// Never parse or return source, host, parameters, results or log messages.
const saltHistorySQL = `WITH salt AS (
 SELECT o.job_oid,o.status,j.kind,t.task,
  CASE WHEN j.kind='sendfile' THEN f.salt_job ELSE p.salt_jid END AS child
 FROM ops_jobs o JOIN ops_basic_jobs j ON j.job=o.job_oid
 JOIN ops_basic_targets t ON t.job=j.job AND t.transport='salt'
 LEFT JOIN node_basic_salt_targets f ON f.target=t.id AND f.app_id=o.appid AND j.kind='sendfile'
 LEFT JOIN node_basic_salt_ops p ON p.target=t.id AND p.app_id=o.appid AND j.kind IN ('runscript','pushfile')
 WHERE o.job_oid=$1 AND o.appid=$2 AND (f.target IS NOT NULL OR p.target IS NOT NULL)
 AND EXISTS (SELECT FROM env_storages WHERE environment_id=$3 AND namespace=current_schema())
), parent AS (SELECT DISTINCT job_oid,status,kind FROM salt)
SELECT coalesce(o.status,''),o.kind,k.id,k.status,l.id,l.type,l.status,
 CASE WHEN l.salt_job_oid ~ '^[A-Za-z0-9_-]{1,128}$'
  AND EXISTS (SELECT FROM salt WHERE task=k.id AND child=l.salt_job_oid) THEN l.salt_job_oid END,
 to_char(l.created_date,'YYYY-MM-DD"T"HH24:MI:SS.US')
 FROM parent o LEFT JOIN ops_tasks k ON k.job_oid=o.job_oid AND lower(k.task_type) NOT IN ('start','end')
 LEFT JOIN ops_task_logs l ON l.task_oid=k.id
 ORDER BY k.order_by_task,k.id,l.id`

func readSaltHistory(ctx context.Context, db *sql.DB, env, app, job string) (SaltJobHistory, error) {
	out := SaltJobHistory{EnvID: env, JobID: job, Tasks: []SaltHistoryTask{}}
	if job == "" || strings.ContainsRune(job, 0) {
		return out, sql.ErrNoRows
	}
	rows, err := db.QueryContext(ctx, saltHistorySQL, job, app, env)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	var task *SaltHistoryTask
	for rows.Next() {
		var parent string
		var id, state, kind, logState, child, created sql.NullString
		var logID sql.NullInt64
		if err := rows.Scan(&parent, &out.Kind, &id, &state, &logID, &kind, &logState, &child, &created); err != nil {
			return out, err
		}
		out.Status = historyStatus("", parent)
		if !id.Valid {
			continue
		}
		if task == nil || task.ID != id.String {
			out.Tasks = append(out.Tasks, SaltHistoryTask{ID: id.String, Status: historyStatus(out.Status, state.String), Logs: []SaltHistoryLog{}})
			task = &out.Tasks[len(out.Tasks)-1]
		}
		if logID.Valid {
			event := strings.ToLower(kind.String)
			switch event {
			case "restore", "sendfile", "runscript", "pushfile", "timeout", "backup", "delivery", "attributes":
			default:
				event = "record"
			}
			task.Logs = append(task.Logs, SaltHistoryLog{ID: logID.Int64, TaskID: task.ID, Status: historyStatus(out.Status, logState.String), Type: event, SaltJobID: child.String, CreatedAt: created.String})
		}
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	if out.Kind == "" {
		return out, sql.ErrNoRows
	}
	return out, nil
}

func historyStatus(parent, raw string) string {
	status := strings.ToLower(raw)
	if parent == "fail" && status == "running" {
		return "fail"
	}
	switch status {
	case "new", "queued", "running", "success", "fail", "canceled":
		return status
	default:
		return "unknown"
	}
}
