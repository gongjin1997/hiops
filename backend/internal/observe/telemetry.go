// Package observe implements API telemetry, environment overview, and operational incidents.
package observe

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/lib/pq"

	"hiops/internal/audit"
	"hiops/internal/cmdb/hostref"
	"hiops/internal/httpx"

	"hiops/internal/iam/perm"
	"hiops/internal/openapi"
	"hiops/internal/ops/executions"
	"hiops/internal/store"
)

// Service owns telemetry, incident tracking, service checks, and environment overview handlers.
type Service struct {
	PrecheckMaxAge func() time.Duration
	DB             *sql.DB
	Trends         executions.TrendService
	OpenEnvDB      func(ctx context.Context, envID string) (*sql.DB, error)
	Routes         *httpx.RouteRegistry

	ProjectAuth     httpx.ProjectAuth
	ActorAuth       func(http.ResponseWriter, *http.Request) (httpx.Actor, bool)
	CheckRunner     *PlatformRunner
	NodeCheckRunner func(ctx context.Context, project, actor string, def CheckDefinition, targetHosts []string, triggerType, triggerRef string) (CheckRun, error)
}

type observedWriter struct {
	http.ResponseWriter
	code int
}

func (w *observedWriter) WriteHeader(code int) {
	if w.code != 0 {
		return
	}
	w.code = code
	w.ResponseWriter.WriteHeader(code)
}
func (w *observedWriter) Write(b []byte) (int, error) {
	if w.code == 0 {
		w.WriteHeader(200)
	}
	return w.ResponseWriter.Write(b)
}
func (w *observedWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (s *Service) Instrument(m *http.ServeMux) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, route := m.Handler(r)
		if !strings.Contains(route, "/environments/{environment}") || strings.Contains(route, "/telemetry") || strings.Contains(route, "/incidents") {
			m.ServeHTTP(w, r)
			return
		}
		scope := &httpx.ScopeObservation{}
		start := time.Now()
		rw := &observedWriter{ResponseWriter: w}
		m.ServeHTTP(rw, r.WithContext(httpx.WithProjectObserver(r.Context(), scope)))
		if scope.Project == "" {
			return
		}
		bad, server := 0, 0
		if rw.code >= 500 {
			server = 1
		} else if rw.code >= 400 {
			bad = 1
		}
		micros := time.Since(start).Microseconds()
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 1500*time.Millisecond)
		defer cancel()
		_, err := s.DB.ExecContext(ctx, `INSERT INTO observe_api_minute_stats VALUES($1,date_trunc('minute',now()),$2,1,$3,$4,$5,$5)
 ON CONFLICT(environment_id,minute,route) DO UPDATE SET calls=observe_api_minute_stats.calls+1,client_errors=observe_api_minute_stats.client_errors+EXCLUDED.client_errors,
 server_errors=observe_api_minute_stats.server_errors+EXCLUDED.server_errors,elapsed_us=observe_api_minute_stats.elapsed_us+EXCLUDED.elapsed_us,max_us=GREATEST(observe_api_minute_stats.max_us,EXCLUDED.max_us)`, scope.Project, route, bad, server, micros)
		if err != nil {
			log.Printf("API observation: %v", err)
		}
	})
}

func (s *Service) RegisterRoutes(m *http.ServeMux) {
	p := "/environments/{environment}"
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{
		Method:      http.MethodGet,
		Pattern:     attentionPath,
		Permission:  perm.PermObserveMetricRead,
		Scope:       httpx.ScopeEnvironment,
		Tag:         "observe",
		OperationID: "getEnvironmentOverviewAttention",
		Summary:     "查询可处理的容器清单修订和缩容下线待办",
		Response:    OverviewAttention{},
	}, s.overviewAttention)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Method: "GET", Pattern: p + "/overview", Response: EnvironmentOverview{}, Permission: perm.PermObserveMetricRead, Scope: httpx.ScopeEnvironment, Tag: "observe", Summary: "获取环境运维总览与业务运行维度"}, s.ProjectOverview)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Method: "GET", Pattern: p + "/metrics/business", Permission: perm.PermObserveMetricRead, Scope: httpx.ScopeEnvironment, Tag: "observe", OperationID: "getEnvBusinessMetrics", Response: BusinessMetricsReport{}, Summary: "获取环境业务运行指标（待推进队列与等待时长、待核对、需人工处理、失败预检与现网版本分布）"}, s.handleEnvBusinessMetrics)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Method: "GET", Pattern: "/system/metrics/business", Permission: perm.PermSystemEnvironmentRead, Scope: httpx.ScopePlatform, Tag: "observe", OperationID: "getPlatformBusinessMetrics", Response: BusinessMetricsReport{}, Summary: "获取平台跨环境业务运行指标（各环境待推进队列、待核对、需人工处理、失败预检与版本分布）"}, s.handlePlatformBusinessMetrics)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Method: "GET", Pattern: p + "/telemetry", Response: TelemetryReport{}, Permission: perm.PermObserveMetricRead, Scope: httpx.ScopeEnvironment, Tag: "observe", Summary: "查询环境接口调用遥测统计"}, s.readTelemetry)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Method: "GET", Pattern: p + "/incidents", Response: []IncidentSummary{}, Permission: perm.PermObserveMetricRead, Scope: httpx.ScopeEnvironment, Tag: "observe", Summary: "查询环境告警事件列表"}, s.readIncidents)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Method: "GET", Pattern: p + "/incidents/{incident}", Response: IncidentDetail{}, Permission: perm.PermObserveMetricRead, Scope: httpx.ScopeEnvironment, Tag: "observe", Summary: "查询环境告警事件详情"}, s.incidentDetail)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{
		Method:     "POST",
		Pattern:    p + "/incidents/{incident}/actions",
		Permission: perm.PermObserveAlertHandle,
		Scope:      httpx.ScopeEnvironment,
		Tag:        "observe",
		Summary:    "确认或关闭环境告警",
		Request:    IncidentActionRequest{},
		Response:   IncidentActionView{},
	}, s.handleIncident)
	s.registerCheckRoutes(m)
}

type telemetryTotals struct {
	Calls        int64   `json:"calls"`
	ClientErrors int64   `json:"clientErrors"`
	ServerErrors int64   `json:"serverErrors"`
	AverageMs    float64 `json:"averageMs"`
	MaxMs        float64 `json:"maxMs"`
}

type TelemetryRoute struct {
	Route string `json:"route"`
	telemetryTotals
}

type TelemetryPoint struct {
	Hour time.Time `json:"hour"`
	telemetryTotals
}

type TelemetryReport struct {
	Hours        int               `json:"hours"`
	Routes       []TelemetryRoute  `json:"routes" required:"true"`
	Timeline     []TelemetryPoint  `json:"timeline" required:"true"`
	NodeTimeline []NodeOnlinePoint `json:"nodeTimeline" required:"true"`
}

const metricWindow = ` WHERE environment_id=$1 AND minute>date_trunc('minute',now())-($2::integer * interval '1 hour') AND minute<=now() `

func readMetricHours(w http.ResponseWriter, q url.Values) (int, bool) {
	if !q.Has("hours") {
		return 24, true
	}
	n, err := strconv.Atoi(q.Get("hours"))
	if err != nil || n < 1 || n > 168 {
		httpx.Fail(w, http.StatusBadRequest, "统计周期须为 1 至 168 小时")
		return 0, false
	}
	return n, true
}

func (s *Service) readTelemetry(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, perm.LevelRead); !ok {
		return
	}
	q, ok := httpx.ReadSingleQuery(w, r, "hours")
	if !ok {
		return
	}
	hours, ok := readMetricHours(w, q)
	if !ok {
		return
	}
	ctx, env := r.Context(), r.PathValue("environment")
	report := TelemetryReport{Hours: hours}
	const totals = `SUM(calls),SUM(client_errors),SUM(server_errors),
 round(SUM(elapsed_us)::numeric/GREATEST(SUM(calls),1)/1000,2),round(MAX(max_us)::numeric/1000,2)
 FROM observe_api_minute_stats ` + metricWindow
	err := store.ReadSnapshot(ctx, s.DB, func(tx *sql.Tx) error {
		var err error
		report.Routes, err = store.Rows(ctx, tx, func(r *sql.Rows, m *TelemetryRoute) error {
			return r.Scan(&m.Route, &m.Calls, &m.ClientErrors, &m.ServerErrors, &m.AverageMs, &m.MaxMs)
		}, `SELECT route,`+totals+`GROUP BY route ORDER BY SUM(calls) DESC,route`, env, hours)
		if err != nil {
			return err
		}
		report.Timeline, err = store.Rows(ctx, tx, func(r *sql.Rows, m *TelemetryPoint) error {
			return r.Scan(&m.Hour, &m.Calls, &m.ClientErrors, &m.ServerErrors, &m.AverageMs, &m.MaxMs)
		}, `SELECT date_trunc('hour',minute,'UTC'),`+totals+`GROUP BY 1 ORDER BY 1`, env, hours)
		if err != nil {
			return err
		}
		report.NodeTimeline, err = nodeTimeline(ctx, tx, env, hours)
		return err
	})
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, report)
}

// The same snapshot determines both newly detected and recovered source episodes.
var incidentSources = `WITH sources AS MATERIALIZED (
 SELECT 'node' AS kind,id AS source_id,name FROM node_agents n WHERE n.environment_id=$1 AND ` + hostref.NodeStale("n") + `
 AND NOT (id=ANY(coalesce($5::text[],ARRAY[]::text[])))
 UNION ALL SELECT 'job',id,name FROM unnest($2::text[],$3::text[]) AS job(id,name)
 UNION ALL SELECT 'release',id,name FROM release_records WHERE environment_id=$1 AND status='failed' AND updated_at>=now()-interval '7 days'
 UNION ALL SELECT 'uncertain',t.id,n.name FROM release_tasks t JOIN release_records r ON r.id=t.release_id JOIN node_agents n ON n.id=t.node_id AND n.environment_id=r.environment_id WHERE r.environment_id=$1 AND t.result_uncertain
 UNION ALL SELECT 'workflow',r.id,t.name FROM flow_runs r JOIN flow_templates t ON(t.environment_id,t.id)=(r.environment_id,r.template) WHERE r.environment_id=$1 AND r.state='failed' AND r.ended_at>=now()-interval '7 days'
 UNION ALL SELECT 'api',route,route FROM observe_api_minute_stats WHERE environment_id=$1 AND minute>=now()-interval '5 minutes' GROUP BY route HAVING SUM(server_errors)>=3
 UNION ALL SELECT 'service_check',id,'服务检查连续失败：'||name FROM observe_checks WHERE environment_id=$1 AND status='active' AND consecutive_failures>=alert_after_failures
 ), detected AS (
 INSERT INTO observe_incidents(environment_id,kind,source_id,name) SELECT $1,kind,source_id,name FROM sources
 ON CONFLICT(environment_id,kind,source_id) WHERE source_resolved_at IS NULL DO UPDATE SET
 -- Service checks advance last_seen in syncCheckIncident on a new failed run.
 -- Reading the list only observes their stored counter.
 last_seen=CASE WHEN EXCLUDED.kind='service_check' THEN observe_incidents.last_seen ELSE now() END,
 name=EXCLUDED.name
 ), recovered AS (
 UPDATE observe_incidents i SET source_resolved_at=now(),state=CASE WHEN i.state='closed' THEN 'closed' ELSE 'resolved' END,revision=i.revision+1
 WHERE i.environment_id=$1 AND i.source_resolved_at IS NULL AND (i.kind<>'job' OR $4::boolean)
 AND NOT EXISTS(SELECT 1 FROM sources s WHERE s.kind=i.kind AND s.source_id=i.source_id)
 RETURNING i.id,i.revision,i.kind,i.source_id)
 INSERT INTO observe_incident_histories(incident,revision,actor,action,reason)
 SELECT id,revision,'worker','resolve',CASE WHEN kind='node' AND source_id=ANY($5::text[])
 THEN '主机进入维护，暂停节点失联告警，维护结束后重新判断' ELSE '本轮观测已无该异常' END FROM recovered`

func (s *Service) SyncIncidents(ctx context.Context, p string) error {
	tx, e := s.DB.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	if _, e = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,0))", "hiops:incident:"+p); e != nil {
		return e
	}
	ids, names, jobsRead, e := s.Trends.FailedJobsTx(ctx, tx, p)
	if e != nil {
		return e
	}
	// Maintenance pauses only node disconnect incidents. Do not alter heartbeat
	// evidence, failed releases, failed jobs or service checks on the same host.
	maintenance, err := hostref.MaintenanceNodes(ctx, tx, p, nil)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, e = tx.ExecContext(ctx, incidentSources, p, pq.Array(ids), pq.Array(names), jobsRead, pq.Array(maintenance)); e != nil {
		return incidentWriteFailure{e}
	}
	if e = tx.Commit(); e != nil {
		return incidentWriteFailure{e}
	}
	return nil
}

// A client may cancel while the incident list is still gathering inputs.
// Once synchronization starts writing, retain the failure and its request ID.
type incidentWriteFailure struct{ error }

func (f incidentWriteFailure) Unwrap() error { return f.error }

func (s *Service) SweepIncidents(ctx context.Context) error {
	if err := s.sampleOnlineNodes(ctx); err != nil {
		return err
	}
	rows, e := s.DB.QueryContext(ctx, "SELECT id FROM env_environments WHERE deleted_at IS NULL ORDER BY id")
	if e != nil {
		return e
	}
	projects := []string{}
	for rows.Next() {
		var p string
		if e = rows.Scan(&p); e != nil {
			break
		}
		projects = append(projects, p)
	}
	if e == nil {
		e = rows.Err()
	}
	rows.Close()
	if e != nil {
		return e
	}
	for _, p := range projects {
		if e = s.SyncIncidents(ctx, p); e != nil {
			return e
		}
		if s.OpenEnvDB != nil {
			envDB, err := s.OpenEnvDB(ctx, p)
			if err != nil {
				return err
			}
			if envDB != nil {
				if _, err := envDB.ExecContext(ctx, "DELETE FROM gateway_rate_counters WHERE updated_at<now()-interval '2 days'"); err != nil {
					return err
				}
			}
		}
	}
	if s.OpenEnvDB == nil {
		if _, e = s.DB.ExecContext(ctx, "DELETE FROM gateway_rate_counters WHERE updated_at<now()-interval '2 days'"); e != nil {
			return e
		}
	}
	_, e = s.DB.ExecContext(ctx, "DELETE FROM observe_api_minute_stats WHERE minute<now()-interval '8 days'")
	return e
}

type IncidentSummary struct {
	ID               int64      `json:"id"`
	Name             string     `json:"name"`
	Kind             string     `json:"kind"`
	SourceID         string     `json:"sourceId"`
	State            string     `json:"state"`
	FirstSeen        time.Time  `json:"firstSeen"`
	LastSeen         time.Time  `json:"lastSeen"`
	SourceResolvedAt *time.Time `json:"sourceResolvedAt" nullable:"true"`
	Revision         int        `json:"revision"`
	Handler          *string    `json:"handler" nullable:"true"`
	ReleaseID        *string    `json:"releaseId" nullable:"true"`
}

type IncidentHistoryItem struct {
	Revision int       `json:"revision"`
	Action   string    `json:"action"`
	Reason   string    `json:"reason"`
	At       time.Time `json:"at"`
	Actor    string    `json:"actor"`
}

type IncidentDetail struct {
	Incident IncidentSummary       `json:"incident"`
	History  []IncidentHistoryItem `json:"history" required:"true"`
}

func scanIncident(r *sql.Rows, i *IncidentSummary) error {
	return r.Scan(&i.ID, &i.Kind, &i.SourceID, &i.Name, &i.State, &i.FirstSeen, &i.LastSeen, &i.SourceResolvedAt, &i.Revision, &i.Handler, &i.ReleaseID)
}

const incidentSelect = `SELECT i.id,i.kind,i.source_id AS "sourceId",i.name,i.state,i.first_seen AS "firstSeen",i.last_seen AS "lastSeen",i.source_resolved_at AS "sourceResolvedAt",i.revision,
 (SELECT COALESCE(NULLIF(u.name,''),h.actor) FROM observe_incident_histories h LEFT JOIN iam_users u ON u.id=h.actor
 WHERE h.incident=i.id AND h.action IN ('ack','close') ORDER BY h.revision DESC LIMIT 1) AS handler,
 (SELECT t.release_id FROM release_tasks t JOIN release_records r ON r.id=t.release_id
 WHERE i.kind='uncertain' AND t.id=i.source_id AND r.environment_id=i.environment_id) AS "releaseId"
 FROM observe_incidents i WHERE i.environment_id=$1 `

const (
	incidentPath = "/api/v1/environments/{environment}/incidents"
	// 已经结束的越积越多，只看最近的；没有恢复的每个来源最多一条，全部给出，主机健康和待处理的数才准。
	recentIncidents     = 300
	unresolvedIncidents = 20000
)

var (
	incidentStates = []string{"active", "unresolved", "open", "acknowledged", "closed", "resolved"}
	incidentKinds  = []string{"node", "job", "release", "uncertain", "workflow", "api", "service_check"}
)

func init() {
	query := func(name, description string, values []string) map[string]any {
		schema := map[string]any{"type": "string"}
		if values != nil {
			schema["enum"] = values
		}
		return map[string]any{"name": name, "in": "query", "description": description, "schema": schema}
	}
	const read = "GET /api/v1/environments/{environment}/"
	hours := map[string]any{"name": "hours", "in": "query", "description": "最近的小时数", "schema": map[string]any{"type": "integer", "minimum": 1, "maximum": 168, "default": 24}}
	check := query("checkId", "服务检查编号", nil)
	openapi.RegisterFragment(openapi.Fragment{
		Name: "observe_filters",
		Operations: map[string]openapi.OperationOverride{
			read + "overview": {QueryParameters: []map[string]any{
				{"name": "days", "in": "query", "description": "按自然日统计的天数", "schema": map[string]any{"type": "integer", "enum": []int{7, 14}, "default": 7}},
				query("timezone", "时区，留空使用现场设置", nil),
			}},
			read + "checks": {QueryParameters: []map[string]any{
				query("scopeType", "检查范围", checkScopes), query("scopeId", "范围编号", nil), query("stage", "执行阶段", nil),
			}},
			read + "check-runs": {QueryParameters: []map[string]any{
				check, query("triggerType", "检查来源", checkTriggers), query("triggerRef", "触发对象", nil),
				{"name": "limit", "in": "query", "description": "最近的运行条数", "schema": map[string]any{"type": "integer", "minimum": 1, "maximum": 200, "default": 50}},
			}},
			read + "check-metrics": {QueryParameters: []map[string]any{hours, check}},
			read + "telemetry":     {QueryParameters: []map[string]any{hours}},
			"GET " + incidentPath: {
				Description: "先按条件筛选，再取最近的 300 条。只看没有恢复的（open、acknowledged、active、unresolved）时全部返回；unresolved 包括人工关闭但来源还没有恢复的。",
				QueryParameters: []map[string]any{
					query("state", "状态。active 是待处理和处理中；unresolved 是来源还没有恢复的", incidentStates),
					query("kind", "来源", incidentKinds),
					query("checkId", "服务检查编号，只看这一项检查的告警", nil),
				},
			},
		},
	})
}

func (s *Service) readIncidents(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, perm.LevelRead); !ok {
		return
	}
	q, ok := httpx.ReadSingleQuery(w, r, "state", "checkId", "kind")
	if !ok {
		return
	}
	checkID, kind, state := q.Get("checkId"), q.Get("kind"), q.Get("state")
	if kind != "" && !slices.Contains(incidentKinds, kind) || len(checkID) > 256 {
		httpx.Fail(w, http.StatusBadRequest, "告警筛选条件无效")
		return
	}
	if state != "" && !slices.Contains(incidentStates, state) {
		httpx.Fail(w, http.StatusBadRequest, "告警状态无效")
		return
	}
	limit := recentIncidents
	if slices.Contains([]string{"open", "acknowledged", "active", "unresolved"}, state) {
		limit = unresolvedIncidents
	}
	ctx, p := r.Context(), r.PathValue("environment")
	if e := s.SyncIncidents(ctx, p); e != nil {
		if _, writing := errors.AsType[incidentWriteFailure](e); writing {
			httpx.InternalError(w, e)
		} else {
			httpx.ReadError(w, r, e)
		}
		return
	}
	// Apply the metric's scope before the recent-history cap. A later
	// recovery must not displace an older incident still being handled.
	out, e := store.Rows(ctx, s.DB, scanIncident, incidentSelect+`
 AND ($2='' OR i.state=$2 OR ($2='active' AND i.state IN ('open','acknowledged')) OR ($2='unresolved' AND i.source_resolved_at IS NULL))
 AND ($3='' OR (i.kind='service_check' AND i.source_id=$3))
 AND ($4='' OR i.kind=$4)
 ORDER BY i.id DESC LIMIT $5`, p, state, checkID, kind, limit)
	if e != nil {
		httpx.ReadError(w, r, e)
		return
	}
	httpx.WriteJSON(w, 200, out)
}
func (s *Service) incidentDetail(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, perm.LevelRead); !ok {
		return
	}
	ctx, p := r.Context(), r.PathValue("environment")
	id, e := strconv.ParseInt(r.PathValue("incident"), 10, 64)
	if e != nil || id < 1 {
		httpx.Fail(w, 404, "告警不存在")
		return
	}
	var detail IncidentDetail
	e = store.ReadSnapshot(ctx, s.DB, func(tx *sql.Tx) error {
		items, err := store.Rows(ctx, tx, scanIncident, incidentSelect+"AND i.id=$2", p, id)
		if err != nil {
			return err
		}
		if len(items) == 0 {
			return sql.ErrNoRows
		}
		detail.Incident = items[0]
		detail.History, err = store.Rows(ctx, tx, func(r *sql.Rows, v *IncidentHistoryItem) error {
			return r.Scan(&v.Revision, &v.Action, &v.Reason, &v.At, &v.Actor)
		}, `SELECT h.revision,h.action,h.reason,h.at,COALESCE(u.name,h.actor) FROM observe_incident_histories h LEFT JOIN iam_users u ON u.id=h.actor WHERE h.incident=$1 ORDER BY h.revision`, id)
		return err
	})
	if errors.Is(e, sql.ErrNoRows) {
		httpx.Fail(w, 404, "告警不存在")
		return
	}
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, detail)
}

func (s *Service) handleIncident(w http.ResponseWriter, r *http.Request) {
	a, ok := s.ProjectAuth(w, r, perm.LevelOperate)
	if !ok {
		return
	}
	in, next, ok := decodeIncidentActionRequest(w, r)
	if !ok {
		return
	}
	id, e := strconv.ParseInt(r.PathValue("incident"), 10, 64)
	if e != nil || id < 1 {
		httpx.Fail(w, 404, "告警不存在")
		return
	}
	ctx, p := r.Context(), r.PathValue("environment")
	tx, e := s.DB.BeginTx(ctx, nil)
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	defer tx.Rollback()
	if e = store.AuthorizeChange(ctx, tx, p, a.ID, perm.LevelOperate, &httpx.ReleaseError{Status: 403, Message: "无权执行当前变更操作"}); e != nil {
		httpx.ChangeHTTP(w, e)
		return
	}
	var rev int
	e = tx.QueryRowContext(ctx, "UPDATE observe_incidents SET state=$3,revision=revision+1 WHERE environment_id=$1 AND id=$2 AND revision=$4 AND (state='open' OR (state='acknowledged' AND $3='closed')) RETURNING revision", p, id, next, in.Revision).Scan(&rev)
	if errors.Is(e, sql.ErrNoRows) {
		httpx.Fail(w, 409, "告警已变更，或无待处置的事项")
		return
	}
	if e == nil {
		_, e = tx.ExecContext(ctx, "INSERT INTO observe_incident_histories(incident,revision,actor,action,reason) VALUES($1,$2,$3,$4,$5)", id, rev, a.ID, in.Action, in.Reason)
	}
	if e == nil {
		e = audit.Record(ctx, tx, p, a.ID, "incident."+in.Action, r.PathValue("incident"))
	}
	if e == nil {
		e = tx.Commit()
	}
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	httpx.WriteJSON(w, 200, IncidentActionView{ID: id, State: next, Revision: rev})
}
