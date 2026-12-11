package executions

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"hiops/internal/execution"
	"hiops/internal/httpx"

	"hiops/internal/iam/perm"
	"hiops/internal/release"
)

// Service provides unified execution record listing and detail views across all five execution engines (方案 6.7).
type Service struct {
	DB                *sql.DB
	Routes            *httpx.RouteRegistry
	LegacyAPIV1Prefix string
	ProjectAuth       func(w http.ResponseWriter, r *http.Request, minRole string) (httpx.Actor, bool)
	OpenEnvDB         func(ctx context.Context, project string) (*sql.DB, func(), error)
	ReadReleaseDetail func(ctx context.Context, project, id string) (release.ReleaseRecord, error)
	KernelEvents      func(w http.ResponseWriter, r *http.Request, project, runID string)
}

const (
	ExecTypeOpsJob         = "ops_job"
	ExecTypeDeployStack    = "deploy_stack"
	ExecTypeRelease        = "release"
	ExecTypeEngineeringRun = "engineering_run"
	ExecTypeWorkflowRun    = "workflow_run"
)

var validExecutionTypes = map[string]string{
	ExecTypeOpsJob:         "运维作业",
	ExecTypeDeployStack:    "部署堆栈",
	ExecTypeRelease:        "发布记录",
	ExecTypeEngineeringRun: "交付工程执行",
	ExecTypeWorkflowRun:    "编排运行",
}

// ExecutionStatusEntry defines one canonical status in the platform-wide status dictionary (方案 6.7).
type ExecutionStatusEntry struct {
	Code  string `json:"code"`
	Label string `json:"label"`
	Tone  string `json:"tone"` // info, warning, success, danger, neutral
}

var executionStatusDictionary = []ExecutionStatusEntry{
	{Code: "queued", Label: "待执行", Tone: "neutral"},
	{Code: "pending", Label: "待执行", Tone: "neutral"},
	{Code: "running", Label: "执行中", Tone: "info"},
	{Code: "paused", Label: "已暂停", Tone: "warning"},
	{Code: "unconfirmed", Label: "待核对", Tone: "warning"},
	{Code: "manual_intervention", Label: "需人工处理", Tone: "danger"},
	{Code: "succeeded", Label: "已成功", Tone: "success"},
	{Code: "succeeded_with_warnings", Label: "有告警的成功", Tone: "warning"},
	{Code: "failed", Label: "已失败", Tone: "danger"},
	{Code: "skipped", Label: "已跳过", Tone: "neutral"},
	{Code: "cancelled", Label: "已取消", Tone: "neutral"},
}

var validExecutionStatuses = map[string]bool{
	"queued":                  true,
	"pending":                 true,
	"running":                 true,
	"paused":                  true,
	"unconfirmed":             true,
	"manual_intervention":     true,
	"succeeded":               true,
	"succeeded_with_warnings": true,
	"failed":                  true,
	"skipped":                 true,
	"cancelled":               true,
}

// NormalizeExecutionStatus maps legacy/domain-specific execution states onto the single platform status dictionary.
func NormalizeExecutionStatus(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "queued", "create", "created", "pending", "waiting", "inplan", "init":
		return "queued"
	case "running", "run", "dispatch", "watch", "executing", "cancelling", "in_progress":
		return "running"
	case "paused", "held", "suspend", "suspended", "wait":
		return "paused"
	case "unconfirmed", "reconcile", "uncertain", "result_uncertain", "awaiting_reconcile":
		return "unconfirmed"
	case "manual_intervention", "manual":
		return "manual_intervention"
	case "succeeded_with_warnings":
		return "succeeded_with_warnings"
	case "succeeded", "success", "done", "completed", "finished", "pass":
		return "succeeded"
	case "skipped", "skip":
		return "skipped"
	case "failed", "fail", "error", "timeout", "timed_out":
		return "failed"
	case "cancelled", "canceled", "cancel", "stopped", "aborted":
		return "cancelled"
	default:
		return "queued"
	}
}

// ExecutionRecordView represents one unified execution record across all 5 platform execution engines (方案 6.7).
type ExecutionRecordView struct {
	ID          string     `json:"id"`
	Type        string     `json:"type"`
	TypeLabel   string     `json:"typeLabel"`
	Name        string     `json:"name"`
	Object      string     `json:"object"`
	Environment string     `json:"environment,omitempty"`
	Status      string     `json:"status"`
	RawStatus   string     `json:"rawStatus"`
	Actor       string     `json:"actor"`
	Summary     string     `json:"summary,omitempty"`
	DetailPath  string     `json:"detailPath"`
	StartedAt   time.Time  `json:"startedAt"`
	FinishedAt  *time.Time `json:"finishedAt,omitempty"`
}

func parseExecutionTime(raw string) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05",
		"2006-01-02",
	} {
		if t, err := time.Parse(layout, raw); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

func (s Service) RegisterRoutes(m *http.ServeMux) {
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{
		Method:     http.MethodGet,
		Pattern:    "/environments/{project}/executions",
		Permission: perm.PermOpsRecordRead,
		Scope:      httpx.ScopeEnvironment,
		EnvParam:   "project",
	}, s.listUnifiedExecutions)
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{
		Method:     http.MethodGet,
		Pattern:    "/environments/{project}/executions/{type}/{id}",
		Permission: perm.PermOpsRecordRead,
		Scope:      httpx.ScopeEnvironment,
		EnvParam:   "project",
	}, s.getUnifiedExecutionDetail)
}

func (s Service) listUnifiedExecutions(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	ctx := r.Context()
	project := r.PathValue("project")
	q := r.URL.Query()

	selectedTypes := map[string]bool{}
	if rawTypes := strings.TrimSpace(q.Get("type")); rawTypes != "" {
		for _, tok := range strings.Split(rawTypes, ",") {
			tok = strings.TrimSpace(tok)
			if tok == "" {
				continue
			}
			if _, ok := validExecutionTypes[tok]; !ok {
				httpx.Fail(w, http.StatusBadRequest, "不支持的执行记录类型："+tok)
				return
			}
			selectedTypes[tok] = true
		}
	} else {
		for k := range validExecutionTypes {
			selectedTypes[k] = true
		}
	}

	selectedStatuses := map[string]bool{}
	if rawStatuses := strings.TrimSpace(q.Get("status")); rawStatuses != "" {
		for _, tok := range strings.Split(rawStatuses, ",") {
			tok = strings.ToLower(strings.TrimSpace(tok))
			if tok == "" {
				continue
			}
			if !validExecutionStatuses[tok] {
				httpx.Fail(w, http.StatusBadRequest, "不支持的执行状态："+tok)
				return
			}
			selectedStatuses[tok] = true
		}
	}

	var fromTime, toTime *time.Time
	if rawFrom := strings.TrimSpace(q.Get("from")); rawFrom != "" {
		t, ok := parseExecutionTime(rawFrom)
		if !ok {
			httpx.Fail(w, http.StatusBadRequest, "开始时间格式无效")
			return
		}
		fromTime = &t
	}
	if rawTo := strings.TrimSpace(q.Get("to")); rawTo != "" {
		t, ok := parseExecutionTime(rawTo)
		if !ok {
			httpx.Fail(w, http.StatusBadRequest, "结束时间格式无效")
			return
		}
		if len(rawTo) == len("2006-01-02") {
			t = t.Add(24*time.Hour - time.Nanosecond)
		}
		toTime = &t
	}

	objectFilter := strings.ToLower(strings.TrimSpace(q.Get("object")))
	if objectFilter == "" {
		objectFilter = strings.ToLower(strings.TrimSpace(q.Get("target")))
	}
	keyword := strings.ToLower(strings.TrimSpace(q.Get("q")))

	limit := 50
	if rawLimit := strings.TrimSpace(q.Get("limit")); rawLimit != "" {
		n, err := strconv.Atoi(rawLimit)
		if err != nil || n < 1 || n > 200 {
			httpx.Fail(w, http.StatusBadRequest, "limit 须在 1 到 200 之间")
			return
		}
		limit = n
	}
	offset := 0
	if rawOffset := strings.TrimSpace(q.Get("offset")); rawOffset != "" {
		n, err := strconv.Atoi(rawOffset)
		if err != nil || n < 0 {
			httpx.Fail(w, http.StatusBadRequest, "offset 不能为负数")
			return
		}
		offset = n
	}

	all := make([]ExecutionRecordView, 0, 64)

	// Control-plane sources: release & workflow_run.
	if selectedTypes[ExecTypeRelease] {
		rows, err := s.DB.QueryContext(ctx, `SELECT id, name, application, artifact_version, environment,
 CASE WHEN status IN ('queued','running') AND EXISTS(SELECT 1 FROM release_tasks t WHERE t.release_id=release_records.id AND t.result_uncertain) THEN 'unconfirmed' ELSE status END,
 operation, requested_by, created_at,
 CASE WHEN status IN ('succeeded','failed','cancelled') THEN updated_at ELSE NULL END
 FROM release_records WHERE project_id=$1 ORDER BY created_at DESC, id DESC LIMIT 500`, project)
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		for rows.Next() {
			var id, name, appName, ver, envSlug, rawStatus, op, actor string
			var started time.Time
			var ended sql.NullTime
			if err := rows.Scan(&id, &name, &appName, &ver, &envSlug, &rawStatus, &op, &actor, &started, &ended); err != nil {
				rows.Close()
				httpx.InternalError(w, err)
				return
			}
			var fin *time.Time
			if ended.Valid {
				t := ended.Time.UTC()
				fin = &t
			}
			obj := appName
			if ver != "" {
				obj = appName + "@" + ver
			}
			all = append(all, ExecutionRecordView{
				ID:          id,
				Type:        ExecTypeRelease,
				TypeLabel:   validExecutionTypes[ExecTypeRelease],
				Name:        name,
				Object:      obj,
				Environment: envSlug,
				Status:      NormalizeExecutionStatus(rawStatus),
				RawStatus:   rawStatus,
				Actor:       actor,
				Summary:     op + " -> " + envSlug,
				DetailPath:  "/api/v1/environments/" + project + "/releases/" + id,
				StartedAt:   started.UTC(),
				FinishedAt:  fin,
			})
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			httpx.InternalError(w, err)
			return
		}
		rows.Close()
	}

	if selectedTypes[ExecTypeWorkflowRun] {
		rows, err := s.DB.QueryContext(ctx, `SELECT r.id, r.template, coalesce(t.name, r.template), r.revision, r.state, r.owner_id, r.created_at, r.ended_at
 FROM flow_runs r
 LEFT JOIN flow_templates t ON t.project_id=r.project_id AND t.id=r.template
 WHERE r.project_id=$1 ORDER BY r.created_at DESC, r.id DESC LIMIT 500`, project)
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		for rows.Next() {
			var id, tplID, tplName, rawStatus, actor string
			var rev int
			var started time.Time
			var ended sql.NullTime
			if err := rows.Scan(&id, &tplID, &tplName, &rev, &rawStatus, &actor, &started, &ended); err != nil {
				rows.Close()
				httpx.InternalError(w, err)
				return
			}
			var fin *time.Time
			if ended.Valid {
				t := ended.Time.UTC()
				fin = &t
			}
			all = append(all, ExecutionRecordView{
				ID:         id,
				Type:       ExecTypeWorkflowRun,
				TypeLabel:  validExecutionTypes[ExecTypeWorkflowRun],
				Name:       tplName + " #r" + strconv.Itoa(rev),
				Object:     tplID,
				Status:     NormalizeExecutionStatus(rawStatus),
				RawStatus:  rawStatus,
				Actor:      actor,
				Summary:    "编排版本 r" + strconv.Itoa(rev),
				DetailPath: "/api/v1/environments/" + project + "/flows/runs/" + id,
				StartedAt:  started.UTC(),
				FinishedAt: fin,
			})
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			httpx.InternalError(w, err)
			return
		}
		rows.Close()
	}

	// Environment-scoped sources: ops_job, deploy_stack, engineering_run.
	if selectedTypes[ExecTypeOpsJob] || selectedTypes[ExecTypeDeployStack] || selectedTypes[ExecTypeEngineeringRun] {
		envDB, cleanup, err := s.OpenEnvDB(ctx, project)
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		defer cleanup()

		if selectedTypes[ExecTypeOpsJob] {
			rows, err := envDB.QueryContext(ctx, `SELECT job_oid, coalesce(job_name,''), coalesce(appid,''), coalesce(job_group,''), coalesce(status,''), coalesce(created_by,''), coalesce(start_time, created_date, now()),
 CASE WHEN lower(coalesce(status,'')) IN ('success','succeeded','fail','failed','cancel','cancelled') THEN last_updated_date ELSE NULL END
 FROM ops_jobs ORDER BY coalesce(start_time, created_date) DESC NULLS LAST, job_oid DESC LIMIT 500`)
			if err != nil {
				httpx.InternalError(w, err)
				return
			}
			for rows.Next() {
				var id, name, appID, group, rawStatus, actor string
				var started time.Time
				var ended sql.NullTime
				if err := rows.Scan(&id, &name, &appID, &group, &rawStatus, &actor, &started, &ended); err != nil {
					rows.Close()
					httpx.InternalError(w, err)
					return
				}
				var fin *time.Time
				if ended.Valid {
					t := ended.Time.UTC()
					fin = &t
				}
				obj := appID
				if group != "" {
					if obj != "" {
						obj += "/" + group
					} else {
						obj = group
					}
				}
				all = append(all, ExecutionRecordView{
					ID:         id,
					Type:       ExecTypeOpsJob,
					TypeLabel:  validExecutionTypes[ExecTypeOpsJob],
					Name:       name,
					Object:     obj,
					Status:     NormalizeExecutionStatus(rawStatus),
					RawStatus:  rawStatus,
					Actor:      actor,
					Summary:    group,
					DetailPath: "/api/v1/environments/" + project + "/executions/ops_job/" + id,
					StartedAt:  started.UTC(),
					FinishedAt: fin,
				})
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				httpx.InternalError(w, err)
				return
			}
			rows.Close()
		}

		if selectedTypes[ExecTypeDeployStack] {
			rows, err := envDB.QueryContext(ctx, `SELECT id, family, name, obj, target_env, status, actor, start_str, end_str, change_id FROM (
 SELECT id, family,
  coalesce(payload->>'jobName', payload->>'amName', payload->>'groupName', id) AS name,
  coalesce(payload->>'amName', payload->>'groupName', payload->>'appId', '') AS obj,
  coalesce(payload->>'targetEnvironment', '') AS target_env,
  CASE WHEN coalesce(payload->>'manualIntervention','')='true' THEN 'manual_intervention' ELSE coalesce(payload->>'status', '') END AS status,
  coalesce(payload->>'createBy', '') AS actor,
  coalesce(payload->>'createDate', payload->>'createTime', '') AS start_str,
  coalesce(payload->>'endDate', payload->>'endTime', '') AS end_str,
  coalesce(payload->>'changePlanId', '') AS change_id,
  seq
 FROM deploy_stacks
 WHERE family = 'dp_appmodel_job_t'
 UNION ALL
 SELECT id, 'dp_appmodelgroupjob_t' AS family,
  coalesce(payload->>'jobName', payload->>'amName', payload->>'groupName', id) AS name,
  coalesce(payload->>'amName', payload->>'groupName', payload->>'appId', '') AS obj,
  coalesce(payload->>'targetEnvironment', '') AS target_env,
  CASE WHEN coalesce(payload->>'manualIntervention','')='true' THEN 'manual_intervention' ELSE coalesce(payload->>'status', '') END AS status,
  coalesce(payload->>'createBy', '') AS actor,
  coalesce(payload->>'createDate', payload->>'createTime', '') AS start_str,
  coalesce(payload->>'endDate', payload->>'endTime', '') AS end_str,
  coalesce(payload->>'changePlanId', '') AS change_id,
  seq
 FROM deploy_run_group_stacks
) t ORDER BY seq DESC LIMIT 500`)
			if err != nil {
				httpx.InternalError(w, err)
				return
			}
			for rows.Next() {
				var id, family, name, obj, targetEnv, rawStatus, actor, startStr, endStr, changeID string
				if err := rows.Scan(&id, &family, &name, &obj, &targetEnv, &rawStatus, &actor, &startStr, &endStr, &changeID); err != nil {
					rows.Close()
					httpx.InternalError(w, err)
					return
				}
				started, ok := parseExecutionTime(startStr)
				if !ok {
					started = time.Unix(0, 0).UTC()
				}
				var fin *time.Time
				if t, ok := parseExecutionTime(endStr); ok {
					fin = &t
				}
				summary := "单模板堆栈"
				if family == "dp_appmodelgroupjob_t" {
					summary = "运行组堆栈"
				}
				if changeID != "" {
					summary += " (变更 " + changeID + ")"
				}
				all = append(all, ExecutionRecordView{
					ID:          id,
					Type:        ExecTypeDeployStack,
					TypeLabel:   validExecutionTypes[ExecTypeDeployStack],
					Name:        name,
					Object:      obj,
					Environment: targetEnv,
					Status:      NormalizeExecutionStatus(rawStatus),
					RawStatus:   rawStatus,
					Actor:       actor,
					Summary:     summary,
					DetailPath:  "/api/v1/environments/" + project + "/executions/deploy_stack/" + id,
					StartedAt:   started,
					FinishedAt:  fin,
				})
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				httpx.InternalError(w, err)
				return
			}
			rows.Close()
		}

		if selectedTypes[ExecTypeEngineeringRun] {
			rows, err := envDB.QueryContext(ctx, `SELECT r.id, r.project, coalesce(p.name, r.project), r.stage, r.level,
 CASE WHEN r.ended IS NULL AND EXISTS(SELECT 1 FROM delivery_engineering_items i WHERE i.run_id=r.id AND i.state='unconfirmed') THEN 'unconfirmed' ELSE r.state END,
 r.actor, r.started, r.ended
 FROM delivery_engineering_runs r
 LEFT JOIN delivery_projects p ON p.id=r.project
 ORDER BY r.started DESC, r.id DESC LIMIT 500`)
			if err != nil {
				httpx.InternalError(w, err)
				return
			}
			for rows.Next() {
				var id, projID, projName, stage, level, rawStatus, actor string
				var started time.Time
				var ended sql.NullTime
				if err := rows.Scan(&id, &projID, &projName, &stage, &level, &rawStatus, &actor, &started, &ended); err != nil {
					rows.Close()
					httpx.InternalError(w, err)
					return
				}
				var fin *time.Time
				if ended.Valid {
					t := ended.Time.UTC()
					fin = &t
				}
				all = append(all, ExecutionRecordView{
					ID:         id,
					Type:       ExecTypeEngineeringRun,
					TypeLabel:  validExecutionTypes[ExecTypeEngineeringRun],
					Name:       projName + " (" + stage + "/" + level + ")",
					Object:     projID,
					Status:     NormalizeExecutionStatus(rawStatus),
					RawStatus:  rawStatus,
					Actor:      actor,
					Summary:    "阶段 " + stage + " · 层级 " + level,
					DetailPath: "/api/v1/environments/" + project + "/executions/engineering_run/" + id,
					StartedAt:  started.UTC(),
					FinishedAt: fin,
				})
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				httpx.InternalError(w, err)
				return
			}
			rows.Close()
		}
	}

	// Filter in-memory across all unified fields for exact cross-engine consistency.
	// Include unified execution kernel runs (P5-15) mapped into the unified execution view.
	if kRows, kErr := execution.ListKernelRows(ctx, s.DB, project, 300); kErr == nil {
		for _, kr := range kRows {
			recType := mapKernelKindToExecType(kr.Kind)
			if len(selectedTypes) > 0 && !selectedTypes[recType] {
				continue
			}
			started := kr.CreatedAt
			if kr.StartedAt != nil {
				started = *kr.StartedAt
			}
			obj := kr.ServiceName
			if obj == "" {
				obj = kr.Name
			}
			all = append(all, ExecutionRecordView{
				ID:         kr.ID,
				Type:       recType,
				TypeLabel:  validExecutionTypes[recType],
				Name:       kr.Name,
				Object:     obj,
				Status:     NormalizeExecutionStatus(kr.Status),
				RawStatus:  kr.Status,
				Actor:      kr.Actor,
				Summary:    kr.Summary,
				DetailPath: "/api/v1/environments/" + project + "/executions/" + kr.ID,
				StartedAt:  started,
				FinishedAt: kr.FinishedAt,
			})
		}
	}

	filtered := make([]ExecutionRecordView, 0, len(all))
	countsByType := map[string]int{
		ExecTypeOpsJob:         0,
		ExecTypeDeployStack:    0,
		ExecTypeRelease:        0,
		ExecTypeEngineeringRun: 0,
		ExecTypeWorkflowRun:    0,
	}
	for _, it := range all {
		if len(selectedStatuses) > 0 && !selectedStatuses[it.Status] {
			continue
		}
		if fromTime != nil && it.StartedAt.Before(*fromTime) {
			continue
		}
		if toTime != nil && it.StartedAt.After(*toTime) {
			continue
		}
		if objectFilter != "" {
			if !strings.Contains(strings.ToLower(it.Object), objectFilter) &&
				!strings.Contains(strings.ToLower(it.Name), objectFilter) &&
				!strings.Contains(strings.ToLower(it.Environment), objectFilter) &&
				!strings.Contains(strings.ToLower(it.ID), objectFilter) {
				continue
			}
		}
		if keyword != "" {
			if !strings.Contains(strings.ToLower(it.ID), keyword) &&
				!strings.Contains(strings.ToLower(it.Name), keyword) &&
				!strings.Contains(strings.ToLower(it.Object), keyword) &&
				!strings.Contains(strings.ToLower(it.Actor), keyword) &&
				!strings.Contains(strings.ToLower(it.Summary), keyword) {
				continue
			}
		}
		countsByType[it.Type]++
		filtered = append(filtered, it)
	}

	sort.Slice(filtered, func(i, j int) bool {
		if !filtered[i].StartedAt.Equal(filtered[j].StartedAt) {
			return filtered[i].StartedAt.After(filtered[j].StartedAt)
		}
		return filtered[i].ID > filtered[j].ID
	})

	total := len(filtered)
	start := offset
	if start > total {
		start = total
	}
	end := start + limit
	if end > total {
		end = total
	}
	page := filtered[start:end]

	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"items":            page,
		"total":            total,
		"limit":            limit,
		"offset":           offset,
		"countsByType":     countsByType,
		"statusDictionary": executionStatusDictionary,
	})
}

func mapKernelKindToExecType(kind string) string {
	switch kind {
	case execution.KindTemplate, execution.KindContainerDeploy:
		return ExecTypeDeployStack
	case execution.KindDeliveryPlan:
		return ExecTypeEngineeringRun
	case execution.KindRelease:
		return ExecTypeRelease
	case execution.KindWorkflow:
		return ExecTypeWorkflowRun
	default:
		return ExecTypeOpsJob
	}
}

func (s Service) getUnifiedExecutionDetail(w http.ResponseWriter, r *http.Request) {
	if strings.TrimSpace(r.PathValue("id")) == "events" && s.KernelEvents != nil {
		s.KernelEvents(w, r, r.PathValue("project"), strings.TrimSpace(r.PathValue("type")))
		return
	}
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	ctx := r.Context()
	project := r.PathValue("project")
	execType := strings.TrimSpace(r.PathValue("type"))
	id := strings.TrimSpace(r.PathValue("id"))
	if _, ok := validExecutionTypes[execType]; !ok {
		httpx.Fail(w, http.StatusBadRequest, "不支持的执行记录类型")
		return
	}
	if id == "" {
		httpx.Fail(w, http.StatusBadRequest, "缺少执行记录编号")
		return
	}

	switch execType {
	case ExecTypeRelease:
		detail, err := s.ReadReleaseDetail(ctx, project, id)
		if errors.Is(err, sql.ErrNoRows) {
			httpx.Fail(w, http.StatusNotFound, "发布执行记录不存在")
			return
		}
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{
			"type":   ExecTypeRelease,
			"id":     id,
			"status": NormalizeExecutionStatus(detail.Status),
			"detail": detail,
		})
	case ExecTypeWorkflowRun:
		var tpl, state, owner string
		var rev int
		var started time.Time
		var ended sql.NullTime
		err := s.DB.QueryRowContext(ctx, `SELECT template, revision, state, owner_id, created_at, ended_at FROM flow_runs WHERE project_id=$1 AND id=$2`, project, id).
			Scan(&tpl, &rev, &state, &owner, &started, &ended)
		if errors.Is(err, sql.ErrNoRows) {
			httpx.Fail(w, http.StatusNotFound, "编排运行记录不存在")
			return
		}
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		rows, err := s.DB.QueryContext(ctx, `SELECT key, kind, state, coalesce(release_id,''), coalesce(change_id,''), reason FROM flow_steps WHERE project_id=$1 AND run_id=$2 ORDER BY key`, project, id)
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		defer rows.Close()
		steps := []map[string]any{}
		for rows.Next() {
			var key, kind, st, relID, chID, reason string
			if err := rows.Scan(&key, &kind, &st, &relID, &chID, &reason); err != nil {
				httpx.InternalError(w, err)
				return
			}
			steps = append(steps, map[string]any{
				"key": key, "kind": kind, "status": NormalizeExecutionStatus(st), "rawStatus": st,
				"releaseId": relID, "changeId": chID, "reason": reason,
			})
		}
		if err := rows.Err(); err != nil {
			httpx.InternalError(w, err)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{
			"type": ExecTypeWorkflowRun, "id": id, "status": NormalizeExecutionStatus(state), "rawStatus": state,
			"detail": map[string]any{
				"template": tpl, "revision": rev, "owner": owner, "startedAt": started, "endedAt": ended.Time, "steps": steps,
			},
		})
	case ExecTypeOpsJob:
		envDB, cleanup, err := s.OpenEnvDB(ctx, project)
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		defer cleanup()
		var name, appID, group, rawStatus, actor, content string
		var started time.Time
		var ended sql.NullTime
		err = envDB.QueryRowContext(ctx, `SELECT coalesce(job_name,''), coalesce(appid,''), coalesce(job_group,''), coalesce(status,''), coalesce(created_by,''), coalesce(content,''), coalesce(start_time, created_date, now()),
 CASE WHEN lower(coalesce(status,'')) IN ('success','succeeded','fail','failed','cancel','cancelled') THEN last_updated_date ELSE NULL END
 FROM ops_jobs WHERE job_oid=$1`, id).
			Scan(&name, &appID, &group, &rawStatus, &actor, &content, &started, &ended)
		if errors.Is(err, sql.ErrNoRows) {
			httpx.Fail(w, http.StatusNotFound, "运维作业记录不存在")
			return
		}
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		var runLog string
		_ = envDB.QueryRowContext(ctx, `SELECT coalesce(running_log,'') FROM ops_job_logs WHERE job_oid=$1 ORDER BY created_date DESC LIMIT 1`, id).Scan(&runLog)
		httpx.WriteJSON(w, http.StatusOK, map[string]any{
			"type": ExecTypeOpsJob, "id": id, "status": NormalizeExecutionStatus(rawStatus), "rawStatus": rawStatus,
			"detail": map[string]any{
				"name": name, "appId": appID, "jobGroup": group, "actor": actor,
				"startedAt": started, "endedAt": ended.Time, "content": content, "runningLog": runLog,
			},
		})
	case ExecTypeDeployStack:
		envDB, cleanup, err := s.OpenEnvDB(ctx, project)
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		defer cleanup()
		var family string
		var raw json.RawMessage
		err = envDB.QueryRowContext(ctx, `SELECT family, payload FROM (
 SELECT family, payload FROM deploy_stacks WHERE family='dp_appmodel_job_t' AND id=$1
 UNION ALL
 SELECT 'dp_appmodelgroupjob_t' AS family, payload FROM deploy_run_group_stacks WHERE id=$1
) t LIMIT 1`, id).Scan(&family, &raw)
		if errors.Is(err, sql.ErrNoRows) {
			httpx.Fail(w, http.StatusNotFound, "部署堆栈执行记录不存在")
			return
		}
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		var doc map[string]any
		_ = json.Unmarshal(raw, &doc)
		rawStatus, _ := doc["status"].(string)
		if mi, ok := doc["manualIntervention"].(bool); ok && mi {
			rawStatus = "manual_intervention"
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{
			"type": ExecTypeDeployStack, "id": id, "status": NormalizeExecutionStatus(rawStatus), "rawStatus": rawStatus,
			"family": family, "detail": doc,
		})
	case ExecTypeEngineeringRun:
		envDB, cleanup, err := s.OpenEnvDB(ctx, project)
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		defer cleanup()
		var projID, stage, level, rawStatus, actor string
		var started time.Time
		var ended sql.NullTime
		err = envDB.QueryRowContext(ctx, `SELECT project, stage, level, state, actor, started, ended FROM delivery_engineering_runs WHERE id=$1`, id).
			Scan(&projID, &stage, &level, &rawStatus, &actor, &started, &ended)
		if errors.Is(err, sql.ErrNoRows) {
			httpx.Fail(w, http.StatusNotFound, "交付工程执行记录不存在")
			return
		}
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		rows, err := envDB.QueryContext(ctx, `SELECT service, position, state, detail, receipt FROM delivery_engineering_items WHERE run_id=$1 ORDER BY position`, id)
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		defer rows.Close()
		items := []map[string]any{}
		var hasUnconfirmed bool
		for rows.Next() {
			var svc, st, det string
			var pos int
			var receipt json.RawMessage
			if err := rows.Scan(&svc, &pos, &st, &det, &receipt); err != nil {
				httpx.InternalError(w, err)
				return
			}
			if st == "unconfirmed" {
				hasUnconfirmed = true
			}
			items = append(items, map[string]any{
				"serviceId": svc, "position": pos, "status": NormalizeExecutionStatus(st), "rawStatus": st,
				"detail": det, "receipt": receipt,
			})
		}
		if err := rows.Err(); err != nil {
			httpx.InternalError(w, err)
			return
		}
		if !ended.Valid && hasUnconfirmed {
			rawStatus = "unconfirmed"
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{
			"type": ExecTypeEngineeringRun, "id": id, "status": NormalizeExecutionStatus(rawStatus), "rawStatus": rawStatus,
			"detail": map[string]any{
				"projectId": projID, "stage": stage, "level": level, "actor": actor,
				"startedAt": started, "endedAt": ended.Time, "items": items,
			},
		})
	}
}
