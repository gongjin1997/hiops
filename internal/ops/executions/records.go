package executions

import (
	"container/heap"
	"context"
	"database/sql"
	"errors"
	"hiops/internal/openapi"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"hiops/internal/environment"
	"hiops/internal/execution"
	"hiops/internal/flow"
	"hiops/internal/httpx"

	"hiops/internal/iam/perm"
	"hiops/internal/release"
)

// Service provides unified execution record listing and detail views across all five execution engines (方案 6.7).
type Service struct {
	Trends TrendService
	DB     *sql.DB
	Routes *httpx.RouteRegistry

	ProjectAuth           func(w http.ResponseWriter, r *http.Request, minRole string) (httpx.Actor, bool)
	ReadJobDetail         func(context.Context, *sql.Tx, string) (execution.RecordDetail, error)
	ReadStackDetail       func(context.Context, *sql.Tx, string) (execution.RecordDetail, error)
	ReadEngineeringDetail func(context.Context, *sql.Tx, string, func(string) string) (execution.RecordDetail, error)
	ReadReleaseDetail     func(ctx context.Context, project, id string) (release.ReleaseRecord, error)
	KernelEvents          func(w http.ResponseWriter, r *http.Request, project, runID string)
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
	case "succeeded", "success", "done", "completed", "finished", "pass", "passed":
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

func isBareDate(raw string) bool {
	return len(raw) == len("2006-01-02") && raw[4] == '-' && raw[7] == '-'
}

func resolveExecutionTimezone(ctx context.Context, db *sql.DB, raw string) (*time.Location, bool, error) {
	raw = strings.TrimSpace(raw)
	if raw != "" {
		if len(raw) > 128 {
			return nil, true, nil
		}
		loc, err := time.LoadLocation(raw)
		if err != nil {
			return nil, true, nil
		}
		return loc, false, nil
	}
	if db != nil {
		site, err := environment.LoadSiteSettings(ctx, db)
		if err != nil {
			return nil, false, err
		}
		zone := strings.TrimSpace(site.Timezone)
		if zone != "" && len(zone) <= 128 {
			if loc, loadErr := time.LoadLocation(zone); loadErr == nil {
				return loc, false, nil
			}
		}
	}
	loc, err := time.LoadLocation(environment.DefaultSiteTimezone)
	if err != nil {
		return nil, false, err
	}
	return loc, false, nil
}

// parseExecutionQueryTime parses HTTP query bounds (from/to). Bare YYYY-MM-DD
// dates align to the resolved site (or explicit timezone) calendar day,
// including 23h/25h DST transitions; RFC3339 with offset and legacy timestamps
// keep their exact parsing behavior.
func parseExecutionQueryTime(raw string, endOfDay bool, loc *time.Location) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, false
	}
	if isBareDate(raw) {
		d, err := time.Parse("2006-01-02", raw)
		if err != nil {
			return time.Time{}, false
		}
		if loc == nil {
			loc = time.UTC
		}
		if endOfDay {
			return time.Date(d.Year(), d.Month(), d.Day()+1, 0, 0, 0, 0, loc).Add(-time.Nanosecond).UTC(), true
		}
		return time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, loc).UTC(), true
	}
	return parseExecutionTime(raw)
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
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{
		Method:  http.MethodGet,
		Pattern: "/environments/{project}/executions", Response: struct {
			Items            []ExecutionRecordView  `json:"items"`
			Total            int                    `json:"total"`
			Limit            int                    `json:"limit"`
			Offset           int                    `json:"offset"`
			CountsByType     map[string]int         `json:"countsByType"`
			StatusDictionary []ExecutionStatusEntry `json:"statusDictionary"`
		}{},
		Permission: perm.PermOpsRecordRead,
		Scope:      httpx.ScopeEnvironment,
		EnvParam:   "project",
		Tag:        "ops",
		Summary:    "查询统一执行记录列表",
	}, s.listUnifiedExecutions)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{
		Method:  http.MethodGet,
		Pattern: "/environments/{project}/executions/{type}/{id}", Response: struct {
			Type      string         `json:"type"`
			Id        string         `json:"id"`
			Status    string         `json:"status"`
			RawStatus string         `json:"rawStatus,omitempty"`
			Family    string         `json:"family,omitempty"`
			Detail    map[string]any `json:"detail"`
		}{},
		Permission: perm.PermOpsRecordRead,
		Scope:      httpx.ScopeEnvironment,
		EnvParam:   "project",
		Tag:        "ops",
		Summary:    "查询统一执行记录详情",
	}, s.getUnifiedExecutionDetail)
}

// Keep only the newest offset+limit rows. Counts still see every independent
// execution. DetailPath breaks ties between distinct sources with the same ID.
type executionPage []ExecutionRecordView

func (p executionPage) Len() int      { return len(p) }
func (p executionPage) Swap(i, j int) { p[i], p[j] = p[j], p[i] }
func (p executionPage) Less(i, j int) bool {
	if !p[i].StartedAt.Equal(p[j].StartedAt) {
		return p[i].StartedAt.Before(p[j].StartedAt)
	}
	if p[i].ID != p[j].ID {
		return p[i].ID < p[j].ID
	}
	return p[i].DetailPath < p[j].DetailPath
}
func (p *executionPage) Push(value any) { *p = append(*p, value.(ExecutionRecordView)) }
func (p *executionPage) Pop() any {
	i := len(*p) - 1
	row := (*p)[i]
	(*p)[i] = ExecutionRecordView{}
	*p = (*p)[:i]
	return row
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

	rawFrom := strings.TrimSpace(q.Get("from"))
	rawTo := strings.TrimSpace(q.Get("to"))
	rawZone := strings.TrimSpace(q.Get("timezone"))
	var dateLoc *time.Location
	if rawZone != "" || isBareDate(rawFrom) || isBareDate(rawTo) {
		loc, invalidZone, err := resolveExecutionTimezone(ctx, s.DB, rawZone)
		if invalidZone {
			httpx.Fail(w, http.StatusBadRequest, "时区无效")
			return
		}
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		dateLoc = loc
	}

	var fromTime, toTime *time.Time
	if rawFrom != "" {
		t, ok := parseExecutionQueryTime(rawFrom, false, dateLoc)
		if !ok {
			httpx.Fail(w, http.StatusBadRequest, "开始时间格式无效")
			return
		}
		fromTime = &t
	}
	if rawTo != "" {
		t, ok := parseExecutionQueryTime(rawTo, true, dateLoc)
		if !ok {
			httpx.Fail(w, http.StatusBadRequest, "结束时间格式无效")
			return
		}
		toTime = &t
	}

	objectFilter := strings.ToLower(strings.TrimSpace(q.Get("object")))
	if objectFilter == "" {
		objectFilter = strings.ToLower(strings.TrimSpace(q.Get("target")))
	}
	keyword := strings.ToLower(strings.TrimSpace(q.Get("q")))
	host := strings.TrimSpace(q.Get("host"))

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

	// PostgreSQL timestamps have microsecond precision. Broaden the SQL bounds
	// to whole microseconds and apply the exact inclusive instants below.
	window := execution.TrendWindow{EnvID: project, WithDetails: true, IncludeUndated: fromTime == nil && toTime == nil, Until: time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)}
	if fromTime != nil {
		window.From = fromTime.Truncate(time.Microsecond)
	}
	if toTime != nil {
		window.Until = toTime.Truncate(time.Microsecond).Add(time.Microsecond)
	}
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()

	var onHost map[string]bool
	if host != "" {
		var found bool
		if onHost, found, err = s.Trends.hostRuns(ctx, tx, project, host); err != nil {
			httpx.InternalError(w, err)
			return
		} else if !found {
			httpx.Fail(w, http.StatusNotFound, "主机不存在或已被删除")
			return
		}
		// 编排里的发布平时并在编排那一条里；按主机查时要列出真正在这台主机上做的那次发布
		window.KeepChildren = true
	}

	filtered := make(executionPage, 0, limit)
	total := 0
	countsByType := map[string]int{
		ExecTypeOpsJob:         0,
		ExecTypeDeployStack:    0,
		ExecTypeRelease:        0,
		ExecTypeEngineeringRun: 0,
		ExecTypeWorkflowRun:    0,
	}
	_, _, err = s.Trends.visitIndependent(ctx, tx, window, func(it ExecutionRecordView) {
		if !selectedTypes[it.Type] || (host != "" && !onHost[it.ID]) {
			return
		}
		if len(selectedStatuses) > 0 && !selectedStatuses[it.Status] {
			return
		}
		if fromTime != nil && it.StartedAt.Before(*fromTime) {
			return
		}
		if toTime != nil && it.StartedAt.After(*toTime) {
			return
		}
		if objectFilter != "" {
			if !strings.Contains(strings.ToLower(it.Object), objectFilter) &&
				!strings.Contains(strings.ToLower(it.Name), objectFilter) &&
				!strings.Contains(strings.ToLower(it.Environment), objectFilter) &&
				!strings.Contains(strings.ToLower(it.ID), objectFilter) {
				return
			}
		}
		if keyword != "" {
			if !strings.Contains(strings.ToLower(it.ID), keyword) &&
				!strings.Contains(strings.ToLower(it.Name), keyword) &&
				!strings.Contains(strings.ToLower(it.Object), keyword) &&
				!strings.Contains(strings.ToLower(it.Actor), keyword) &&
				!strings.Contains(strings.ToLower(it.Summary), keyword) {
				return
			}
		}
		countsByType[it.Type]++
		total++
		heap.Push(&filtered, it)
		// Subtract to avoid overflowing for an extremely large offset.
		if len(filtered)-offset > limit {
			heap.Pop(&filtered)
		}
	})
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}

	sort.Sort(sort.Reverse(filtered))
	page := filtered[min(offset, len(filtered)):]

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

	if execType == ExecTypeRelease {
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
		return
	}

	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	var detail execution.RecordDetail
	if execType == ExecTypeWorkflowRun {
		detail, err = flow.ReadExecutionDetailTx(ctx, tx, project, id, NormalizeExecutionStatus)
	} else {
		err = s.Trends.InEnvironment(ctx, tx, project, func() error {
			var readErr error
			switch execType {
			case ExecTypeOpsJob:
				detail, readErr = s.ReadJobDetail(ctx, tx, id)
			case ExecTypeDeployStack:
				detail, readErr = s.ReadStackDetail(ctx, tx, id)
			case ExecTypeEngineeringRun:
				detail, readErr = s.ReadEngineeringDetail(ctx, tx, id, NormalizeExecutionStatus)
			}
			return readErr
		})
	}
	if errors.Is(err, sql.ErrNoRows) {
		msg := map[string]string{ExecTypeWorkflowRun: "编排运行记录不存在", ExecTypeOpsJob: "运维作业记录不存在", ExecTypeDeployStack: "部署堆栈执行记录不存在", ExecTypeEngineeringRun: "交付工程执行记录不存在"}
		httpx.Fail(w, http.StatusNotFound, msg[execType])
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	out := map[string]any{"type": execType, "id": id, "status": NormalizeExecutionStatus(detail.Status), "rawStatus": detail.Status, "detail": detail.Fields}
	if detail.Family != "" {
		out["family"] = detail.Family
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func init() {
	openapi.RegisterFragment(openapi.Fragment{Name: "execution_records", Operations: map[string]openapi.OperationOverride{
		"GET /environments/{project}/executions/{type}/{id}": {
			Description:       "按类型和编号查询记录。订阅时改用 /executions/{运行编号}/events，返回事件流。",
			SuccessMediaTypes: []string{"application/json", "text/event-stream"},
			QueryParameters: []map[string]any{
				openapi.StringParameter("header", "Last-Event-ID", "事件流续读编号", false),
				openapi.StringParameter("query", "afterSeq", "事件流续读序号", false),
				openapi.StringParameter("query", "follow", "为 false 时读取现有事件后关闭连接", false),
			},
		},
		"GET /environments/{project}/executions": {QueryParameters: []map[string]any{
			openapi.StringParameter("query", "type", "执行类型", false),
			openapi.StringParameter("query", "status", "执行状态", false),
			openapi.StringParameter("query", "q", "检索词", false),
			openapi.StringParameter("query", "host", "主机资产编号，只列在这台主机上执行过的记录", false),
			openapi.StringParameter("query", "limit", "返回条数", false),
			openapi.StringParameter("query", "offset", "偏移量", false),
		}},
	}})
}
