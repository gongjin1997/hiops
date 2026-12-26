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

	"hiops/internal/agentproto"
	"hiops/internal/audit"
	"hiops/internal/cmdb/hostref"
	"hiops/internal/execution"
	"hiops/internal/httpx"

	"hiops/internal/iam/perm"
	"hiops/internal/openapi"
	"hiops/internal/ops/executions"
	"hiops/internal/store"
)

const TelemetrySchema = `
CREATE TABLE IF NOT EXISTS api_minute_stats(
 project_id text NOT NULL REFERENCES projects(id),minute timestamptz NOT NULL,route text NOT NULL,
 calls bigint NOT NULL,client_errors bigint NOT NULL,server_errors bigint NOT NULL,elapsed_us bigint NOT NULL,max_us bigint NOT NULL,
 PRIMARY KEY(project_id,minute,route));
CREATE INDEX IF NOT EXISTS api_stats_retention ON api_minute_stats(minute);
CREATE TABLE IF NOT EXISTS ops_incidents(
 id bigserial PRIMARY KEY, project_id text NOT NULL REFERENCES projects(id),kind text NOT NULL,source_id text NOT NULL,name text NOT NULL,
 state text NOT NULL DEFAULT 'open' CHECK(state IN('open','acknowledged','closed','resolved')),
 first_seen timestamptz NOT NULL DEFAULT now(),last_seen timestamptz NOT NULL DEFAULT now(),source_resolved_at timestamptz,
 revision int NOT NULL DEFAULT 1);
CREATE UNIQUE INDEX IF NOT EXISTS incident_episode ON ops_incidents(project_id,kind,source_id) WHERE source_resolved_at IS NULL;
CREATE INDEX IF NOT EXISTS incidents_recent ON ops_incidents(project_id,first_seen DESC,id DESC);
CREATE TABLE IF NOT EXISTS incident_history(
 incident bigint NOT NULL REFERENCES ops_incidents(id),revision int NOT NULL,actor text NOT NULL,action text NOT NULL,
 reason text NOT NULL,at timestamptz NOT NULL DEFAULT now(),PRIMARY KEY(incident,revision));
`

// Service owns telemetry, incident tracking, service checks, and environment overview handlers.
type Service struct {
	PrecheckMaxAge func() time.Duration
	DB             *sql.DB
	Trends         executions.TrendService
	OpenEnvDB      func(ctx context.Context, envID string) (*sql.DB, error)
	Routes         *httpx.RouteRegistry

	ProjectAuth     func(http.ResponseWriter, *http.Request, string) (httpx.Actor, bool)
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
		if !strings.Contains(route, "/environments/{project}") || strings.Contains(route, "/telemetry") || strings.Contains(route, "/incidents") {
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
 ON CONFLICT(project_id,minute,route) DO UPDATE SET calls=observe_api_minute_stats.calls+1,client_errors=observe_api_minute_stats.client_errors+EXCLUDED.client_errors,
 server_errors=observe_api_minute_stats.server_errors+EXCLUDED.server_errors,elapsed_us=observe_api_minute_stats.elapsed_us+EXCLUDED.elapsed_us,max_us=GREATEST(observe_api_minute_stats.max_us,EXCLUDED.max_us)`, scope.Project, route, bad, server, micros)
		if err != nil {
			log.Printf("API observation: %v", err)
		}
	})
}

func (s *Service) RegisterRoutes(m *http.ServeMux) {
	p := "/environments/{project}"
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{
		Method:      http.MethodGet,
		Pattern:     attentionPath,
		Permission:  perm.PermObserveMetricRead,
		Scope:       httpx.ScopeEnvironment,
		EnvParam:    "project",
		Tag:         "observe",
		OperationID: "getEnvironmentOverviewAttention",
		Summary:     "查询可处理的容器清单修订和缩容下线待办",
		Response:    OverviewAttention{},
	}, s.overviewAttention)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Method: "GET", Pattern: p + "/overview", Permission: perm.PermObserveMetricRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "observe", Summary: "获取环境运维总览与业务运行维度"}, s.ProjectOverview)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Method: "GET", Pattern: p + "/metrics/business", Permission: perm.PermObserveMetricRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "observe", OperationID: "getEnvBusinessMetrics", Summary: "获取环境业务运行指标（待推进队列与等待时长、待核对、需人工处理、失败预检与现网版本分布）"}, s.handleEnvBusinessMetrics)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Method: "GET", Pattern: "/system/metrics/business", Permission: perm.PermSystemEnvironmentRead, Scope: httpx.ScopePlatform, Tag: "observe", OperationID: "getPlatformBusinessMetrics", Response: BusinessMetricsReport{}, Summary: "获取平台跨环境业务运行指标（各环境待推进队列、待核对、需人工处理、失败预检与版本分布）"}, s.handlePlatformBusinessMetrics)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Method: "GET", Pattern: p + "/telemetry", Response: struct {
		Hours        int              `json:"hours"`
		Routes       []map[string]any `json:"routes"`
		Timeline     []map[string]any `json:"timeline"`
		NodeTimeline []map[string]any `json:"nodeTimeline"`
	}{}, Permission: perm.PermObserveMetricRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "observe", Summary: "查询环境接口调用遥测统计"}, s.readTelemetry)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Method: "GET", Pattern: p + "/incidents", Response: []IncidentSummary{}, Permission: perm.PermObserveMetricRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "observe", Summary: "查询环境告警事件列表"}, s.readIncidents)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Method: "GET", Pattern: p + "/incidents/{incident}", Response: struct {
		Incident IncidentSummary  `json:"incident"`
		History  []map[string]any `json:"history"`
	}{}, Permission: perm.PermObserveMetricRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "observe", Summary: "查询环境告警事件详情"}, s.incidentDetail)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{
		Method:     "POST",
		Pattern:    p + "/incidents/{incident}/actions",
		Permission: perm.PermObserveAlertHandle,
		Scope:      httpx.ScopeEnvironment,
		EnvParam:   "project",
		Tag:        "observe",
		Summary:    "确认或关闭环境告警",
		Request:    IncidentActionRequest{},
		Response:   IncidentActionView{},
	}, s.handleIncident)
	s.registerCheckRoutes(m)
}

func (s *Service) readTelemetry(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	hours := 24
	if x := r.URL.Query().Get("hours"); x != "" {
		n, e := strconv.Atoi(x)
		if e != nil || n < 1 || n > 168 {
			httpx.Fail(w, 400, "统计周期须为 1 至 168 小时")
			return
		}
		hours = n
	}
	ctx := r.Context()
	tx, e := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	defer tx.Rollback()
	// Use the same transaction clock, bounds and weighted totals for both views.
	const totals = `SUM(calls) AS calls,SUM(client_errors) AS "clientErrors",SUM(server_errors) AS "serverErrors",
 round(SUM(elapsed_us)::numeric/GREATEST(SUM(calls),1)/1000,2) AS "averageMs",round(MAX(max_us)::numeric/1000,2) AS "maxMs"
 FROM observe_api_minute_stats WHERE project_id=$1 AND minute>date_trunc('minute',now())-($2::integer * interval '1 hour')
 AND minute<=now() `
	routes, e := store.ProjectRows(ctx, tx, `SELECT route,`+totals+`GROUP BY route ORDER BY SUM(calls) DESC,route`, r.PathValue("project"), hours)
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	timeline, e := store.ProjectRows(ctx, tx, `SELECT date_trunc('hour',minute,'UTC') AS hour,SUM(server_errors) AS errors,`+totals+`GROUP BY 1 ORDER BY 1`, r.PathValue("project"), hours)
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	nodes, e := nodeTimeline(ctx, tx, r.PathValue("project"), hours)
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	if e = tx.Commit(); e != nil {
		httpx.InternalError(w, e)
		return
	}
	httpx.WriteJSON(w, 200, map[string]any{"hours": hours, "routes": routes, "timeline": timeline, "nodeTimeline": nodes})
}

// The same snapshot determines both newly detected and recovered source episodes.
const incidentSources = `WITH sources AS MATERIALIZED (
 SELECT 'node' AS kind,id AS source_id,name FROM node_agents WHERE project_id=$1 AND disabled_at IS NULL AND retired_at IS NULL AND last_seen<now()-` + agentproto.OnlineWindowSQL + `
 AND NOT (id=ANY(coalesce($5::text[],ARRAY[]::text[])))
 UNION ALL SELECT 'job',id,name FROM unnest($2::text[],$3::text[]) AS job(id,name)
 UNION ALL SELECT 'release',id,name FROM release_records WHERE project_id=$1 AND status='failed' AND updated_at>=now()-interval '7 days'
 UNION ALL SELECT 'uncertain',t.id,n.name FROM release_tasks t JOIN release_records r ON r.id=t.release_id JOIN node_agents n ON n.id=t.node_id AND n.project_id=r.project_id WHERE r.project_id=$1 AND t.result_uncertain
 UNION ALL SELECT 'workflow',r.id,t.name FROM flow_runs r JOIN flow_templates t ON(t.project_id,t.id)=(r.project_id,r.template) WHERE r.project_id=$1 AND r.state='failed' AND r.ended_at>=now()-interval '7 days'
 UNION ALL SELECT 'api',route,route FROM observe_api_minute_stats WHERE project_id=$1 AND minute>=now()-interval '5 minutes' GROUP BY route HAVING SUM(server_errors)>=3
 UNION ALL SELECT 'service_check',id,'服务检查连续失败：'||name FROM observe_checks WHERE project_id=$1 AND status='active' AND consecutive_failures>=alert_after_failures
 ), detected AS (
 INSERT INTO observe_incidents(project_id,kind,source_id,name) SELECT $1,kind,source_id,name FROM sources
 ON CONFLICT(project_id,kind,source_id) WHERE source_resolved_at IS NULL DO UPDATE SET
 -- Service checks advance last_seen in syncCheckIncident on a new failed run.
 -- Reading the list only observes their stored counter.
 last_seen=CASE WHEN EXCLUDED.kind='service_check' THEN observe_incidents.last_seen ELSE now() END,
 name=EXCLUDED.name
 ), recovered AS (
 UPDATE observe_incidents i SET source_resolved_at=now(),state=CASE WHEN i.state='closed' THEN 'closed' ELSE 'resolved' END,revision=i.revision+1
 WHERE i.project_id=$1 AND i.source_resolved_at IS NULL AND (i.kind<>'job' OR $4::boolean)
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
	// Use the execution list's scoped job reader so transport jobs do not
	// become separate alerts. Do not resolve incidents if the read failed.
	var ids, names []string
	jobsRead := false
	if s.Trends.Jobs != nil && s.Trends.InEnvironment != nil {
		var now time.Time
		if e = tx.QueryRowContext(ctx, "SELECT now()").Scan(&now); e != nil {
			return e
		}
		window := execution.TrendWindow{EnvID: p, From: now.Add(-7 * 24 * time.Hour), Until: now}
		e = s.Trends.InEnvironment(ctx, tx, p, func() error {
			return s.Trends.Jobs(ctx, tx, window, func(r execution.TrendRecord) {
				if executions.NormalizeExecutionStatus(r.Status) == execution.StatusFailed {
					ids = append(ids, r.ID)
					names = append(names, r.Name)
				}
			})
		})
		if errors.Is(e, sql.ErrNoRows) {
			ids, names = nil, nil
		} else if e != nil {
			return e
		}
		jobsRead = e == nil
	}
	// Maintenance pauses only node disconnect incidents. Do not alter heartbeat
	// evidence, failed releases, failed jobs or service checks on the same host.
	maintenance, err := hostref.MaintenanceNodes(ctx, tx, p, nil)
	if err != nil {
		return err
	}
	if _, e = tx.ExecContext(ctx, incidentSources, p, pq.Array(ids), pq.Array(names), jobsRead, pq.Array(maintenance)); e != nil {
		return e
	}
	return tx.Commit()
}

// SweepIncidents synchronizes operational incidents across all environments and
// trims short-lived rate and API telemetry counters.
func (s *Service) SweepIncidents(ctx context.Context) error {
	return s.sweepIncidents(ctx)
}

func (s *Service) sweepIncidents(ctx context.Context) error {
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
				var hasCounters bool
				if err := envDB.QueryRowContext(ctx, `SELECT to_regclass('gateway_rate_counters') IS NOT NULL`).Scan(&hasCounters); err != nil {
					return err
				}
				if hasCounters {
					if _, err := envDB.ExecContext(ctx, "DELETE FROM gateway_rate_counters WHERE updated_at<now()-interval '2 days'"); err != nil {
						return err
					}
				}
			}
		}
	}
	if s.OpenEnvDB == nil {
		var hasCounters bool
		if e = s.DB.QueryRowContext(ctx, `SELECT to_regclass('gateway_rate_counters') IS NOT NULL`).Scan(&hasCounters); e != nil {
			return e
		}
		if hasCounters {
			if _, e = s.DB.ExecContext(ctx, "DELETE FROM gateway_rate_counters WHERE updated_at<now()-interval '2 days'"); e != nil {
				return e
			}
		}
	}
	_, e = s.DB.ExecContext(ctx, "DELETE FROM observe_api_minute_stats WHERE minute<now()-interval '8 days'")
	return e
}
func (s *Service) RunObservations(ctx context.Context) {
	t := time.NewTicker(45 * time.Second)
	defer t.Stop()
	for {
		if e := s.sweepIncidents(ctx); e != nil && ctx.Err() == nil {
			log.Printf("incident sweep: %v", e)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

type IncidentSummary struct {
	ID               string     `json:"id"`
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

const incidentSelect = `SELECT i.id,i.kind,i.source_id AS "sourceId",i.name,i.state,i.first_seen AS "firstSeen",i.last_seen AS "lastSeen",i.source_resolved_at AS "sourceResolvedAt",i.revision,
 (SELECT COALESCE(NULLIF(u.name,''),h.actor) FROM observe_incident_histories h LEFT JOIN iam_users u ON u.id=h.actor
 WHERE h.incident=i.id AND h.action IN ('ack','close') ORDER BY h.revision DESC LIMIT 1) AS handler,
 (SELECT t.release_id FROM release_tasks t JOIN release_records r ON r.id=t.release_id
 WHERE i.kind='uncertain' AND t.id=i.source_id AND r.project_id=i.project_id) AS "releaseId"
 FROM observe_incidents i WHERE i.project_id=$1 `

const (
	incidentPath = "/api/v1/environments/{project}/incidents"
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
	openapi.RegisterFragment(openapi.Fragment{
		Name: "observe_incidents",
		Operations: map[string]openapi.OperationOverride{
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

// one 取只能写一次的查询参数；写了不认识的值算无效。
func one(q url.Values, name string, allowed []string) (string, bool) {
	v := q.Get(name)
	return v, len(q[name]) <= 1 && (v == "" || slices.Contains(allowed, v))
}

func (s *Service) readIncidents(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	q := r.URL.Query()
	checkID := q.Get("checkId")
	kind, kindOK := one(q, "kind", incidentKinds)
	if !kindOK || len(q["checkId"]) > 1 || strings.ContainsRune(checkID, 0) || len(checkID) > 256 {
		httpx.Fail(w, http.StatusBadRequest, "告警筛选条件无效")
		return
	}
	state, ok := one(q, "state", incidentStates)
	if !ok {
		httpx.Fail(w, http.StatusBadRequest, "告警状态无效")
		return
	}
	limit := recentIncidents
	if slices.Contains([]string{"open", "acknowledged", "active", "unresolved"}, state) {
		limit = unresolvedIncidents
	}
	ctx, p := r.Context(), r.PathValue("project")
	if e := s.SyncIncidents(ctx, p); e != nil {
		httpx.InternalError(w, e)
		return
	}
	tx, e := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	defer tx.Rollback()
	// Apply the metric's scope before the recent-history cap. A later
	// recovery must not displace an older incident still being handled.
	out, e := store.ProjectRows(ctx, tx, incidentSelect+`
 AND ($2='' OR i.state=$2 OR ($2='active' AND i.state IN ('open','acknowledged')) OR ($2='unresolved' AND i.source_resolved_at IS NULL))
 AND ($3='' OR (i.kind='service_check' AND i.source_id=$3))
 AND ($4='' OR i.kind=$4)
 ORDER BY i.id DESC LIMIT $5`, p, state, checkID, kind, limit)
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	httpx.WriteJSON(w, 200, out)
}
func (s *Service) incidentDetail(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	ctx, p := r.Context(), r.PathValue("project")
	id, e := strconv.ParseInt(r.PathValue("incident"), 10, 64)
	if e != nil || id < 1 {
		httpx.Fail(w, 404, "告警不存在")
		return
	}
	tx, e := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	defer tx.Rollback()
	v, e := store.ProjectRows(ctx, tx, incidentSelect+"AND i.id=$2", p, id)
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	if len(v) == 0 {
		httpx.Fail(w, 404, "告警不存在")
		return
	}
	h, e := store.ProjectRows(ctx, tx, `SELECT h.revision,h.action,h.reason,h.at,COALESCE(u.name,h.actor) AS actor FROM observe_incident_histories h LEFT JOIN iam_users u ON u.id=h.actor WHERE h.incident=$1 ORDER BY h.revision`, id)
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	httpx.WriteJSON(w, 200, map[string]any{"incident": v[0], "history": h})
}
func (s *Service) handleIncident(w http.ResponseWriter, r *http.Request) {
	a, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	in, fe, skip, ok := decodeIncidentActionRequest(w, r)
	if !ok {
		return
	}
	next := validateIncidentActionRequest(&fe, &in, skip)
	if fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}
	id, e := strconv.ParseInt(r.PathValue("incident"), 10, 64)
	if e != nil || id < 1 {
		httpx.Fail(w, 404, "告警不存在")
		return
	}
	ctx, p := r.Context(), r.PathValue("project")
	tx, e := s.DB.BeginTx(ctx, nil)
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	defer tx.Rollback()
	if e = store.AuthorizeChange(ctx, tx, p, a.ID, "operator", &httpx.ReleaseError{Status: 403, Message: "无权执行当前变更操作"}); e != nil {
		httpx.ChangeHTTP(w, e)
		return
	}
	var rev int
	e = tx.QueryRowContext(ctx, "UPDATE observe_incidents SET state=$3,revision=revision+1 WHERE project_id=$1 AND id=$2 AND revision=$4 AND (state='open' OR (state='acknowledged' AND $3='closed')) RETURNING revision", p, id, next, in.Revision).Scan(&rev)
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
