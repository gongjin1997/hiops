package observe

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/lib/pq"

	"hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
	"hiops/internal/store"
)

func (s *Service) runner() *PlatformRunner {
	if s.CheckRunner != nil {
		return s.CheckRunner
	}
	return DefaultPlatformRunner()
}

// CreateCheck validates and persists a new service check definition.
func (s *Service) CreateCheck(ctx context.Context, project, actor string, def CheckDefinition, allowPending bool) (CheckDefinition, error) {
	def.ProjectID = project
	if err := normalizeCheckWrite(&def, allowPending); err != nil {
		return CheckDefinition{}, err
	}
	if def.ID == "" {
		def.ID = "chk_" + store.UID()[:16]
	}
	cfgRaw, err := marshalCheckConfig(def.Config)
	if err != nil {
		return CheckDefinition{}, err
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return CheckDefinition{}, err
	}
	defer tx.Rollback()
	err = tx.QueryRowContext(ctx, `INSERT INTO observe_checks(
 id,environment_id,scope_type,scope_id,stage,name,check_type,executor,status,config,
 startup_delay_seconds,attempts,interval_seconds,timeout_seconds,pass_threshold_percent,
 period_seconds,alert_after_failures,created_by,updated_by)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$18)
 RETURNING created_at,updated_at`,
		def.ID, project, def.ScopeType, def.ScopeID, def.Stage, def.Name, def.CheckType, def.Executor, def.Status, cfgRaw,
		def.StartupDelaySeconds, def.Attempts, def.IntervalSeconds, def.TimeoutSeconds, def.PassThresholdPercent,
		def.PeriodSeconds, def.AlertAfterFailures, actor).Scan(&def.CreatedAt, &def.UpdatedAt)
	if err != nil {
		return CheckDefinition{}, err
	}
	def.CreatedBy = actor
	def.UpdatedBy = actor
	if actor != "" {
		if err = audit.Record(ctx, tx, project, actor, "observe.check.create", def.ID); err != nil {
			return CheckDefinition{}, err
		}
	}
	return def, tx.Commit()
}

// UpdateCheck validates and updates an existing service check definition.
func (s *Service) UpdateCheck(ctx context.Context, project, actor, id string, def CheckDefinition, allowPending bool) (CheckDefinition, error) {
	def.ID = id
	def.ProjectID = project
	if err := normalizeCheckWrite(&def, allowPending); err != nil {
		return CheckDefinition{}, err
	}
	cfgRaw, err := marshalCheckConfig(def.Config)
	if err != nil {
		return CheckDefinition{}, err
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return CheckDefinition{}, err
	}
	defer tx.Rollback()
	err = tx.QueryRowContext(ctx, `UPDATE observe_checks SET
 scope_type=$3,scope_id=$4,stage=$5,name=$6,check_type=$7,executor=$8,status=$9,config=$10,
 startup_delay_seconds=$11,attempts=$12,interval_seconds=$13,timeout_seconds=$14,pass_threshold_percent=$15,
 period_seconds=$16,alert_after_failures=$17,updated_by=$18,updated_at=now()
 WHERE environment_id=$1 AND id=$2
 RETURNING consecutive_failures,last_verdict,last_run_at,created_by,created_at,updated_at`,
		project, id, def.ScopeType, def.ScopeID, def.Stage, def.Name, def.CheckType, def.Executor, def.Status, cfgRaw,
		def.StartupDelaySeconds, def.Attempts, def.IntervalSeconds, def.TimeoutSeconds, def.PassThresholdPercent,
		def.PeriodSeconds, def.AlertAfterFailures, actor).Scan(
		&def.ConsecutiveFailures, &def.LastVerdict, &def.LastRunAt, &def.CreatedBy, &def.CreatedAt, &def.UpdatedAt)
	if err != nil {
		return CheckDefinition{}, err
	}
	def.UpdatedBy = actor
	if actor != "" {
		if err = audit.Record(ctx, tx, project, actor, "observe.check.update", def.ID); err != nil {
			return CheckDefinition{}, err
		}
	}
	return def, tx.Commit()
}

// DeleteCheck removes a check definition by ID within project.
func (s *Service) DeleteCheck(ctx context.Context, project, actor, id string) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `DELETE FROM observe_checks WHERE environment_id=$1 AND id=$2`, project, id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return sql.ErrNoRows
	}
	if actor != "" {
		if err = audit.Record(ctx, tx, project, actor, "observe.check.delete", id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// GetCheck loads one check definition within project.
func (s *Service) GetCheck(ctx context.Context, project, id string) (CheckDefinition, error) {
	row := s.DB.QueryRowContext(ctx, `SELECT id,environment_id,scope_type,scope_id,stage,name,check_type,executor,status,config,
 startup_delay_seconds,attempts,interval_seconds,timeout_seconds,pass_threshold_percent,period_seconds,
 alert_after_failures,consecutive_failures,last_verdict,last_run_at,created_by,created_at,updated_by,updated_at
 FROM observe_checks WHERE environment_id=$1 AND id=$2`, project, id)
	return scanCheckDefinition(row)
}

// ListChecks returns service check definitions filtered by optional scopeType, scopeID, and stage.
func (s *Service) ListChecks(ctx context.Context, project, scopeType, scopeID, stage string) ([]CheckDefinition, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id,environment_id,scope_type,scope_id,stage,name,check_type,executor,status,config,
 startup_delay_seconds,attempts,interval_seconds,timeout_seconds,pass_threshold_percent,period_seconds,
 alert_after_failures,consecutive_failures,last_verdict,last_run_at,created_by,created_at,updated_by,updated_at
 FROM observe_checks
 WHERE environment_id=$1 AND ($2='' OR scope_type=$2) AND ($3='' OR scope_id=$3) AND ($4='' OR stage=$4)
 ORDER BY created_at ASC, id ASC`, project, scopeType, scopeID, stage)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []CheckDefinition{}
	for rows.Next() {
		def, err := scanCheckDefinition(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, def)
	}
	return out, rows.Err()
}

func scanCheckDefinition(scanner interface{ Scan(...any) error }) (CheckDefinition, error) {
	var def CheckDefinition
	var cfgRaw []byte
	var lastRun sql.NullTime
	err := scanner.Scan(
		&def.ID, &def.ProjectID, &def.ScopeType, &def.ScopeID, &def.Stage, &def.Name, &def.CheckType, &def.Executor, &def.Status, &cfgRaw,
		&def.StartupDelaySeconds, &def.Attempts, &def.IntervalSeconds, &def.TimeoutSeconds, &def.PassThresholdPercent, &def.PeriodSeconds,
		&def.AlertAfterFailures, &def.ConsecutiveFailures, &def.LastVerdict, &lastRun, &def.CreatedBy, &def.CreatedAt, &def.UpdatedBy, &def.UpdatedAt,
	)
	if err != nil {
		return CheckDefinition{}, err
	}
	if lastRun.Valid {
		t := lastRun.Time
		def.LastRunAt = &t
	}
	def.Config, err = unmarshalCheckConfig(cfgRaw)
	return def, err
}

// RunPlatformCheck executes one stored platform-side check definition, persists the run and
// per-attempt results, updates consecutive failure count, and opens/resolves ops_incidents.
func (s *Service) RunPlatformCheck(ctx context.Context, project, checkID, actor string) (CheckRun, error) {
	def, err := s.GetCheck(ctx, project, checkID)
	if err != nil {
		return CheckRun{}, err
	}
	started := s.runner().now()
	eval, results := s.runner().Execute(ctx, def)
	finished := s.runner().now()
	return s.RecordCheckRun(ctx, CheckRun{
		ProjectID:   project,
		CheckID:     def.ID,
		TriggerType: TriggerManual,
		Status:      eval.Verdict,
		TotalItems:  eval.TotalItems,
		PassedItems: eval.PassedItems,
		PassRate:    eval.PassRate,
		Summary:     eval.Summary,
		StartedBy:   actor,
		StartedAt:   started,
		FinishedAt:  &finished,
		Results:     results,
	}, &def)
}

// RecordCheckRun persists a completed check run and its item results, optionally updating
// the parent check's consecutive failure counter, metrics, and incident state.
func (s *Service) RecordCheckRun(ctx context.Context, run CheckRun, checkDef *CheckDefinition) (CheckRun, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return CheckRun{}, err
	}
	defer tx.Rollback()

	var defs []CheckDefinition
	if checkDef != nil && checkDef.ID != "" {
		defs = []CheckDefinition{*checkDef}
	}
	saved, err := RecordCheckRunTx(ctx, tx, run, defs)
	if err != nil {
		return CheckRun{}, err
	}
	return saved, tx.Commit()
}

func syncCheckIncident(ctx context.Context, tx *sql.Tx, def CheckDefinition, verdict string, consecutiveFailures int) error {
	const kind = "service_check"
	if verdict == VerdictPassed {
		// A closed incident stays closed. Record technical recovery once, even
		// if it occurs between sweeps, with the same timestamp and revision.
		_, err := tx.ExecContext(ctx, `WITH recovered AS (
 UPDATE observe_incidents SET state=CASE WHEN state='closed' THEN state ELSE 'resolved' END,
 source_resolved_at=now(),revision=revision+1
 WHERE environment_id=$1 AND kind=$2 AND source_id=$3 AND source_resolved_at IS NULL
 RETURNING id,revision,source_resolved_at)
 INSERT INTO observe_incident_histories(incident,revision,actor,action,reason,at)
 SELECT id,revision,'worker','resolve','服务检查已通过',source_resolved_at FROM recovered`, def.ProjectID, kind, def.ID)
		return err
	}
	if (verdict == VerdictFailed || verdict == VerdictTimeout) && consecutiveFailures >= def.AlertAfterFailures {
		_, err := tx.ExecContext(ctx, `INSERT INTO observe_incidents(environment_id,kind,source_id,name,state)
 VALUES($1,$2,$3,$4,'open')
 ON CONFLICT (environment_id,kind,source_id) WHERE source_resolved_at IS NULL
 DO UPDATE SET last_seen=now(),name=EXCLUDED.name`, def.ProjectID, kind, def.ID, "服务检查连续失败："+def.Name)
		return err
	}
	return nil
}

// ListCheckRuns returns recent check runs within project filtered by optional checkID or triggerRef.
func (s *Service) ListCheckRuns(ctx context.Context, project, checkID, triggerType, triggerRef string, limit int) ([]CheckRun, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT id,environment_id,coalesce(check_id,''),trigger_type,trigger_ref,status,
 total_items,passed_items,pass_rate,summary,started_by,started_at,finished_at
 FROM observe_check_runs
 WHERE environment_id=$1 AND ($2='' OR check_id=$2) AND ($3='' OR trigger_type=$3) AND ($4='' OR trigger_ref=$4)
 ORDER BY started_at DESC, id DESC LIMIT $5`, project, checkID, triggerType, triggerRef, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []CheckRun{}
	for rows.Next() {
		var run CheckRun
		var finished sql.NullTime
		if err = rows.Scan(&run.ID, &run.ProjectID, &run.CheckID, &run.TriggerType, &run.TriggerRef, &run.Status,
			&run.TotalItems, &run.PassedItems, &run.PassRate, &run.Summary, &run.StartedBy, &run.StartedAt, &finished); err != nil {
			return nil, err
		}
		if finished.Valid {
			t := finished.Time
			run.FinishedAt = &t
		}
		out = append(out, run)
	}
	return out, rows.Err()
}

// GetCheckRun returns one check run along with all its per-item results.
func (s *Service) GetCheckRun(ctx context.Context, project, runID string) (CheckRun, error) {
	var run CheckRun
	var finished sql.NullTime
	err := s.DB.QueryRowContext(ctx, `SELECT id,environment_id,coalesce(check_id,''),trigger_type,trigger_ref,status,
 total_items,passed_items,pass_rate,summary,started_by,started_at,finished_at
 FROM observe_check_runs WHERE environment_id=$1 AND id=$2`, project, runID).Scan(
		&run.ID, &run.ProjectID, &run.CheckID, &run.TriggerType, &run.TriggerRef, &run.Status,
		&run.TotalItems, &run.PassedItems, &run.PassRate, &run.Summary, &run.StartedBy, &run.StartedAt, &finished)
	if err != nil {
		return CheckRun{}, err
	}
	if finished.Valid {
		t := finished.Time
		run.FinishedAt = &t
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT id,run_id,check_id,check_name,check_type,executor,target_host,attempt,verdict,duration_ms,status_code,message,detail,checked_at
 FROM observe_check_results WHERE run_id=$1 ORDER BY id ASC`, run.ID)
	if err != nil {
		return CheckRun{}, err
	}
	defer rows.Close()
	run.Results = []CheckResult{}
	for rows.Next() {
		var res CheckResult
		var detailRaw []byte
		if err = rows.Scan(&res.ID, &res.RunID, &res.CheckID, &res.CheckName, &res.CheckType, &res.Executor, &res.TargetHost,
			&res.Attempt, &res.Verdict, &res.DurationMS, &res.StatusCode, &res.Message, &detailRaw, &res.CheckedAt); err != nil {
			return CheckRun{}, err
		}
		if len(detailRaw) > 0 {
			_ = json.Unmarshal(detailRaw, &res.Detail)
		}
		run.Results = append(run.Results, res)
	}
	return run, rows.Err()
}

// ObserveCheckRunRequest is the optional request payload for POST
// /environments/{environment}/checks/{checkId}/run (P5-24 G01).
type ObserveCheckRunRequest struct {
	TargetHosts []string `json:"targetHosts,omitempty" label:"目标主机列表" desc:"节点侧服务检查可选指定的目标主机列表；省略时按检查定义目标执行，平台侧检查忽略此字段"`
}

type CheckList struct {
	Items       []CheckDefinition `json:"items" label:"服务检查" required:"true"`
	ScriptNames map[string]string `json:"scriptNames,omitempty" label:"登记编号对应的脚本名称"`
}

func (s *Service) registerCheckRoutes(m *http.ServeMux) {
	p := "/environments/{environment}"
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Method: "GET", Pattern: p + "/checks", Permission: perm.PermObserveMetricRead, Scope: httpx.ScopeEnvironment, Tag: "observe", Summary: "查询服务检查列表", Response: CheckList{}}, s.handleListChecks)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{
		Method: "POST", Pattern: p + "/checks", Permission: perm.PermObserveCheckWrite,
		Scope: httpx.ScopeEnvironment, Tag: "observe", Summary: "创建服务检查",
		Request: CheckDefinition{}, Response: CheckDefinition{},
	}, s.handleCreateCheck)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{
		Method: "PUT", Pattern: p + "/checks/{checkId}", Permission: perm.PermObserveCheckWrite,
		Scope: httpx.ScopeEnvironment, Tag: "observe", Summary: "更新服务检查",
		Request: CheckDefinition{}, Response: CheckDefinition{},
	}, s.handleUpdateCheck)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Method: "DELETE", Pattern: p + "/checks/{checkId}", Permission: perm.PermObserveCheckWrite, Scope: httpx.ScopeEnvironment, Tag: "observe", Summary: "删除服务检查"}, s.handleDeleteCheck)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Method: "POST", Pattern: p + "/checks/{checkId}/run", Permission: perm.PermObserveCheckWrite, Scope: httpx.ScopeEnvironment, Tag: "observe", Summary: "手动执行服务检查", Request: ObserveCheckRunRequest{}}, s.handleRunCheck)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Method: "GET", Pattern: p + "/check-runs", Permission: perm.PermObserveMetricRead, Scope: httpx.ScopeEnvironment, Tag: "observe", Summary: "查询服务检查运行记录列表"}, s.handleListCheckRuns)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Method: "GET", Pattern: p + "/check-runs/{runId}", Permission: perm.PermObserveMetricRead, Scope: httpx.ScopeEnvironment, Tag: "observe", Summary: "查询服务检查运行记录详情"}, s.handleGetCheckRun)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Method: "GET", Pattern: p + "/check-metrics", Permission: perm.PermObserveMetricRead, Scope: httpx.ScopeEnvironment, Tag: "observe", Summary: "查询服务检查运行指标汇总"}, s.handleReadCheckMetrics)
}

func (s *Service) handleListChecks(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "viewer")
	if !ok {
		return
	}
	q := r.URL.Query()
	items, err := s.ListChecks(r.Context(), r.PathValue("environment"), q.Get("scopeType"), q.Get("scopeId"), q.Get("stage"))
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	names, err := s.checkScriptNames(r.Context(), r.PathValue("environment"), actor.ID, items)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, CheckList{Items: items, ScriptNames: names})
}

// Names are for display only. Resolve all visible registrations in one environment query.
func (s *Service) checkScriptNames(ctx context.Context, env, actor string, items []CheckDefinition) (map[string]string, error) {
	var ids []string
	for _, item := range items {
		if item.CheckType == CheckTypeScript && item.Config.ScriptID != "" {
			ids = append(ids, item.Config.ScriptID)
		}
	}
	if len(ids) == 0 || s.OpenEnvDB == nil {
		return nil, nil
	}
	access, err := iam.Evaluate(ctx, s.DB, iam.AuthzRequest{SubjectID: actor, EnvID: env, ScopeType: perm.ScopeEnvironment, Permission: perm.PermOpsRecordRead})
	if err != nil || !access.Allowed {
		return nil, err
	}
	db, err := s.OpenEnvDB(ctx, env)
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `SELECT id,script_name FROM ops_scripts WHERE appid=$1 AND id=ANY($2)`, env, pq.Array(ids))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	names := map[string]string{}
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		names[id] = name
	}
	return names, rows.Err()
}

func (s *Service) handleCreateCheck(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	var def CheckDefinition
	if !httpx.Decode(w, r, &def) {
		return
	}
	created, err := s.CreateCheck(r.Context(), r.PathValue("environment"), actor.ID, def, def.Status == CheckStatusPendingConfig)
	if err != nil {
		writeCheckDefinitionErr(w, err)
		return
	}
	httpx.WriteJSON(w, 201, created)
}

func (s *Service) handleUpdateCheck(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	var def CheckDefinition
	if !httpx.Decode(w, r, &def) {
		return
	}
	updated, err := s.UpdateCheck(r.Context(), r.PathValue("environment"), actor.ID, r.PathValue("checkId"), def, def.Status == CheckStatusPendingConfig)
	if err != nil {
		writeCheckDefinitionErr(w, err)
		return
	}
	httpx.WriteJSON(w, 200, updated)
}

func (s *Service) handleDeleteCheck(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	err := s.DeleteCheck(r.Context(), r.PathValue("environment"), actor.ID, r.PathValue("checkId"))
	if err != nil {
		writeCheckErr(w, err)
		return
	}
	httpx.WriteJSON(w, 200, map[string]any{"deleted": r.PathValue("checkId")})
}

// Only omission selects the saved hosts. An explicit but invalid override
// must not dispatch to the saved set or a partially decoded subset.
func readNodeCheckOverride(w http.ResponseWriter, r *http.Request) (ObserveCheckRunRequest, bool) {
	var body ObserveCheckRunRequest
	if r.Body == nil || r.ContentLength == 0 {
		return body, true
	}
	var raw *struct {
		TargetHosts json.RawMessage `json:"targetHosts"`
	}
	err := httpx.StrictJSON(http.MaxBytesReader(w, r.Body, 64<<10), &raw)
	if errors.Is(err, io.EOF) && r.ContentLength < 0 {
		return body, true
	}
	if err != nil || raw == nil {
		httpx.Fail(w, http.StatusBadRequest, "请求内容无效")
		return body, false
	}
	if raw.TargetHosts == nil {
		return body, true
	}
	if err := json.Unmarshal(raw.TargetHosts, &body.TargetHosts); err != nil {
		httpx.Fail(w, http.StatusBadRequest, "目标主机列表格式无效")
		return ObserveCheckRunRequest{}, false
	}
	if len(body.TargetHosts) == 0 {
		httpx.FailField(w, "targetHosts", "请至少指定一台主机，或省略目标列表以使用检查定义")
		return body, false
	}
	for i, host := range body.TargetHosts {
		if strings.TrimSpace(host) == "" || strings.ContainsRune(host, 0) {
			httpx.FailField(w, fmt.Sprintf("targetHosts[%d]", i), "主机标识不能为空或包含空字符")
			return ObserveCheckRunRequest{}, false
		}
	}
	return body, true
}

func (s *Service) handleRunCheck(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	project := r.PathValue("environment")
	checkID := r.PathValue("checkId")
	def, err := s.GetCheck(r.Context(), project, checkID)
	if err != nil {
		writeCheckErr(w, err)
		return
	}
	if def.Executor == ExecutorNode {
		body, ok := readNodeCheckOverride(w, r)
		if !ok {
			return
		}
		if s.NodeCheckRunner == nil {
			httpx.Fail(w, 422, "节点侧检查执行器未启用")
			return
		}
		run, err := s.NodeCheckRunner(r.Context(), project, actor.ID, def, body.TargetHosts, TriggerManual, "")
		if err != nil {
			writeCheckErr(w, err)
			return
		}
		httpx.WriteJSON(w, 200, run)
		return
	}
	run, err := s.RunPlatformCheck(r.Context(), project, checkID, actor.ID)
	if err != nil {
		writeCheckErr(w, err)
		return
	}
	httpx.WriteJSON(w, 200, run)
}

func (s *Service) handleListCheckRuns(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	q := r.URL.Query()
	limit, _ := strconv.Atoi(strings.TrimSpace(q.Get("limit")))
	runs, err := s.ListCheckRuns(r.Context(), r.PathValue("environment"), q.Get("checkId"), q.Get("triggerType"), q.Get("triggerRef"), limit)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, 200, map[string]any{"items": runs})
}

func (s *Service) handleGetCheckRun(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	run, err := s.GetCheckRun(r.Context(), r.PathValue("environment"), r.PathValue("runId"))
	if err != nil {
		writeCheckErr(w, err)
		return
	}
	httpx.WriteJSON(w, 200, run)
}

func writeCheckErr(w http.ResponseWriter, err error) {
	var bad *CheckValidationError
	if errors.As(err, &bad) {
		httpx.Fail(w, 422, bad.Message)
		return
	}
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, 404, "服务检查记录不存在")
		return
	}
	httpx.InternalError(w, err)
}
