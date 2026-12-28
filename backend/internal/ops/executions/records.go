package executions

import (
	"container/heap"
	"context"
	"database/sql"
	"errors"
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
	"hiops/internal/openapi"
)

// Service provides unified execution record listing and detail views across every execution engine (方案 6.7).
type Service struct {
	Trends TrendService
	DB     *sql.DB
	Routes *httpx.RouteRegistry

	ProjectAuth   func(w http.ResponseWriter, r *http.Request, minRole string) (httpx.Actor, bool)
	ReadJobDetail func(context.Context, *sql.Tx, string) (execution.RecordDetail, error)
	KernelEvents  func(w http.ResponseWriter, r *http.Request, project, runID string)
}

const (
	ExecTypeOpsJob       = "ops_job"
	ExecTypeDeployStack  = "deploy_stack"
	ExecTypeRelease      = "release"
	ExecTypeDeliveryPlan = "delivery_plan"
	ExecTypeWorkflowRun  = "workflow_run"
)

var validExecutionTypes = map[string]string{
	ExecTypeOpsJob:       "运维作业",
	ExecTypeDeployStack:  "部署堆栈",
	ExecTypeRelease:      "发布记录",
	ExecTypeDeliveryPlan: "交付工程执行",
	ExecTypeWorkflowRun:  "编排运行",
}

var validExecutionStatuses = map[string]bool{
	"queued":                  true,
	"pending":                 true,
	"running":                 true,
	"pending_config":          true,
	"cancelling":              true,
	"unconfirmed":             true,
	"manual_intervention":     true,
	"succeeded":               true,
	"succeeded_with_warnings": true,
	"failed":                  true,
	"skipped":                 true,
	"cancelled":               true,
}

// 运维作业和检查各有自己的结果值。排队、待执行、待配置、终止中保留各自的含义。
func NormalizeExecutionStatus(raw string) string {
	switch raw {
	case "success", "passed":
		return execution.StatusSucceeded
	case "fail", "timeout":
		return execution.StatusFailed
	}
	return raw
}

type ExecutionRecordPage struct {
	Items        []ExecutionRecordView `json:"items"`
	Total        int                   `json:"total"`
	Limit        int                   `json:"limit"`
	Offset       int                   `json:"offset"`
	CountsByType map[string]int        `json:"countsByType"`
}

type ExecutionRecordView struct {
	ID         string     `json:"id"`
	Type       string     `json:"type"`
	TypeLabel  string     `json:"typeLabel"`
	Name       string     `json:"name"`
	Object     string     `json:"object"`
	Status     string     `json:"status"`
	Actor      string     `json:"actor"`
	Summary    string     `json:"summary,omitempty"`
	DetailPath string     `json:"detailPath"`
	StartedAt  time.Time  `json:"startedAt"`
	FinishedAt *time.Time `json:"finishedAt,omitempty"`
}

func isBareDate(raw string) bool {
	return len(raw) == len(time.DateOnly) && raw[4] == '-' && raw[7] == '-'
}

// 日期按现场自然日计算，带偏移的时间戳按精确时刻计算。
func executionBound(raw string, endOfDay bool, loc *time.Location) (*time.Time, error) {
	if raw == "" {
		return nil, nil
	}
	if isBareDate(raw) {
		d, err := time.Parse(time.DateOnly, raw)
		if err != nil {
			return nil, err
		}
		y, m, day := d.Date()
		t := time.Date(y, m, day, 0, 0, 0, 0, loc)
		if endOfDay {
			t = time.Date(y, m, day+1, 0, 0, 0, 0, loc).Add(-time.Nanosecond)
		}
		return &t, nil
	}
	t, err := time.Parse(time.RFC3339, raw)
	return &t, err
}

func executionFilter[T any](raw string, choices map[string]T) (map[string]bool, bool) {
	if raw == "" {
		return nil, true
	}
	values := map[string]bool{}
	for v := range strings.SplitSeq(raw, ",") {
		v = strings.TrimSpace(v)
		if _, ok := choices[v]; !ok {
			return nil, false
		}
		values[v] = true
	}
	return values, true
}

func containsText(filter string, fields ...string) bool {
	if filter == "" {
		return true
	}
	for _, v := range fields {
		if strings.Contains(strings.ToLower(v), filter) {
			return true
		}
	}
	return false
}

func (s Service) RegisterRoutes(m *http.ServeMux) {
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{
		Method:  http.MethodGet,
		Pattern: "/environments/{environment}/executions", Response: ExecutionRecordPage{},
		Permission: perm.PermOpsRecordRead,
		Scope:      httpx.ScopeEnvironment,
		Tag:        "ops",
		Summary:    "查询统一执行记录列表",
	}, s.listUnifiedExecutions)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{
		Method:  http.MethodGet,
		Pattern: "/environments/{environment}/executions/{type}/{id}", Response: struct {
			Type   string         `json:"type"`
			Id     string         `json:"id"`
			Status string         `json:"status"`
			Family string         `json:"family,omitempty"`
			Detail map[string]any `json:"detail"`
		}{},
		Permission: perm.PermOpsRecordRead,
		Scope:      httpx.ScopeEnvironment,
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
	project := r.PathValue("environment")
	q := r.URL.Query()

	selectedTypes, ok := executionFilter(q.Get("type"), validExecutionTypes)
	if !ok {
		httpx.Fail(w, http.StatusBadRequest, "不支持的执行记录类型")
		return
	}
	selectedStatuses, ok := executionFilter(q.Get("status"), validExecutionStatuses)
	if !ok {
		httpx.Fail(w, http.StatusBadRequest, "不支持的执行状态")
		return
	}

	rawFrom := strings.TrimSpace(q.Get("from"))
	rawTo := strings.TrimSpace(q.Get("to"))
	var dateLoc *time.Location
	if q.Get("timezone") != "" || isBareDate(rawFrom) || isBareDate(rawTo) {
		dateLoc, ok = environment.QuerySiteLocation(w, r, s.DB)
		if !ok {
			return
		}
	}
	fromTime, err := executionBound(rawFrom, false, dateLoc)
	if err != nil {
		httpx.Fail(w, http.StatusBadRequest, "开始时间格式无效")
		return
	}
	toTime, err := executionBound(rawTo, true, dateLoc)
	if err != nil {
		httpx.Fail(w, http.StatusBadRequest, "结束时间格式无效")
		return
	}
	if fromTime != nil && toTime != nil && fromTime.After(*toTime) {
		httpx.Fail(w, http.StatusBadRequest, "开始时间不能晚于结束时间")
		return
	}

	objectFilter := strings.ToLower(strings.TrimSpace(q.Get("object")))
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

	// 数据库时间精确到微秒，将两端都包含的查询区间转成左闭右开。
	window := execution.TrendWindow{EnvID: project, WithDetails: true, IncludeUndated: fromTime == nil && toTime == nil, Until: time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)}
	if fromTime != nil {
		window.From = fromTime.Add(time.Microsecond - time.Nanosecond).Truncate(time.Microsecond)
	}
	if toTime != nil {
		window.Until = toTime.Truncate(time.Microsecond).Add(time.Microsecond)
	}
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		httpx.ReadError(w, r, err)
		return
	}
	defer tx.Rollback()

	var onHost map[recordRef]bool
	if host != "" {
		var found bool
		if onHost, found, err = s.Trends.hostRuns(ctx, tx, project, host); err != nil {
			httpx.ReadError(w, r, err)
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
	countsByType := make(map[string]int, len(validExecutionTypes))
	for typ := range validExecutionTypes {
		countsByType[typ] = 0
	}
	_, _, err = s.Trends.visitIndependent(ctx, tx, window, onHost, func(it ExecutionRecordView) {
		if selectedTypes != nil && !selectedTypes[it.Type] || selectedStatuses != nil && !selectedStatuses[it.Status] {
			return
		}
		if !containsText(objectFilter, it.ID, it.Name, it.Object) || !containsText(keyword, it.ID, it.Name, it.Object, it.Actor, it.Summary) {
			return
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
		httpx.ReadError(w, r, err)
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.ReadError(w, r, err)
		return
	}

	sort.Sort(sort.Reverse(filtered))
	page := filtered[min(offset, len(filtered)):]

	httpx.WriteJSON(w, http.StatusOK, ExecutionRecordPage{
		Items: page, Total: total, Limit: limit, Offset: offset, CountsByType: countsByType,
	})
}

func mapKernelKindToExecType(kind string) string {
	switch kind {
	case execution.KindTemplate, execution.KindContainerDeploy:
		return ExecTypeDeployStack
	case execution.KindDeliveryPlan:
		return ExecTypeDeliveryPlan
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
		s.KernelEvents(w, r, r.PathValue("environment"), strings.TrimSpace(r.PathValue("type")))
		return
	}
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	ctx := r.Context()
	project := r.PathValue("environment")
	execType := strings.TrimSpace(r.PathValue("type"))
	id := strings.TrimSpace(r.PathValue("id"))
	// The execution kernel serves deployments and delivery runs, and the release API serves releases.
	if execType != ExecTypeWorkflowRun && execType != ExecTypeOpsJob {
		httpx.Fail(w, http.StatusBadRequest, "不支持的执行记录类型")
		return
	}
	if id == "" {
		httpx.Fail(w, http.StatusBadRequest, "缺少执行记录编号")
		return
	}

	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		httpx.ReadError(w, r, err)
		return
	}
	defer tx.Rollback()
	var detail execution.RecordDetail
	if execType == ExecTypeWorkflowRun {
		detail, err = flow.ReadExecutionDetailTx(ctx, tx, project, id)
	} else {
		err = s.Trends.InEnvironment(ctx, tx, project, func() error {
			var readErr error
			detail, readErr = s.ReadJobDetail(ctx, tx, id)
			return readErr
		})
	}
	if errors.Is(err, sql.ErrNoRows) {
		msg := map[string]string{ExecTypeWorkflowRun: "编排运行记录不存在", ExecTypeOpsJob: "运维作业记录不存在"}
		httpx.Fail(w, http.StatusNotFound, msg[execType])
		return
	}
	if err != nil {
		httpx.ReadError(w, r, err)
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.ReadError(w, r, err)
		return
	}
	out := map[string]any{"type": execType, "id": id, "status": NormalizeExecutionStatus(detail.Status), "detail": detail.Fields}
	if detail.Family != "" {
		out["family"] = detail.Family
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func init() {
	openapi.RegisterFragment(openapi.Fragment{Name: "execution_records", Operations: map[string]openapi.OperationOverride{
		"GET /environments/{environment}/executions/{type}/{id}": {
			Description:       "按类型和编号查询记录。订阅时改用 /executions/{运行编号}/events，返回事件流。",
			SuccessMediaTypes: []string{"application/json", "text/event-stream"},
			QueryParameters: []map[string]any{
				openapi.StringParameter("header", "Last-Event-ID", "事件流续读编号", false),
				openapi.StringParameter("query", "afterSeq", "事件流续读序号", false),
				openapi.StringParameter("query", "follow", "为 false 时读取现有事件后关闭连接", false),
			},
		},
		"GET /environments/{environment}/executions": {QueryParameters: []map[string]any{
			openapi.StringParameter("query", "type", "执行类型，多个值以逗号分隔", false),
			openapi.StringParameter("query", "status", "执行状态，多个值以逗号分隔", false),
			openapi.StringParameter("query", "from", "开始日期或带时区的 RFC3339 时间，包含起点", false),
			openapi.StringParameter("query", "to", "结束日期或带时区的 RFC3339 时间，包含终点", false),
			openapi.StringParameter("query", "timezone", "日期使用的时区，默认采用站点时区", false),
			openapi.StringParameter("query", "object", "匹配执行编号、名称或目标对象", false),
			openapi.StringParameter("query", "q", "检索词", false),
			openapi.StringParameter("query", "host", "主机资产编号，只列在这台主机上执行过的记录", false),
			openapi.StringParameter("query", "limit", "返回条数", false),
			openapi.StringParameter("query", "offset", "偏移量", false),
		}},
	}})
}
