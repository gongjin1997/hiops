package flow

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/release"
	"hiops/internal/store"
)

// FlowScheduleCreateRequest is the request payload for POST /environments/{environment}/schedules (G01).
type FlowScheduleCreateRequest struct {
	Name         string                         `json:"name" label:"定时任务名称" required:"true" minLength:"1" maxLength:"150"`
	TemplateID   string                         `json:"templateId" label:"编排模板编号" required:"true" minLength:"1" maxLength:"128"`
	Revision     int                            `json:"revision" label:"编排模板修订号" required:"true" minimum:"1"`
	Kind         string                         `json:"kind" label:"调度频率类型" required:"true" enum:"once,daily,weekly"`
	Timezone     string                         `json:"timezone" label:"IANA 时区" required:"true" minLength:"1" maxLength:"100" desc:"明确 IANA 时区名称，例如 Asia/Shanghai，不能为 Local"`
	LocalStart   string                         `json:"localStart" label:"首次当地执行时间" required:"true" pattern:"^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}$" desc:"精确到分钟的当地时间，格式 YYYY-MM-DDTHH:MM"`
	MissedPolicy string                         `json:"missedPolicy" label:"错过触发处理策略" required:"true" enum:"skip,latest"`
	Bindings     map[string]FlowScheduleBinding `json:"bindings" present:"true" label:"部署步骤参数覆盖绑定" desc:"按部署步骤标识覆盖制品、配置版本或目标节点，可选"`
}

type ScheduleRecord struct {
	FlowScheduleCreateRequest
	ID            string     `json:"id"`
	ProjectID     string     `json:"projectId"`
	OwnerID       string     `json:"ownerId"`
	TemplateName  string     `json:"templateName"`
	State         string     `json:"state" enum:"active,paused,completed,cancelled"`
	NextRunAt     *time.Time `json:"nextRunAt" present:"true" nullable:"true"`
	CreatedAt     time.Time  `json:"createdAt"`
	UpdatedAt     time.Time  `json:"updatedAt"`
	executionSpec []byte
	fingerprint   string
}

type ScheduleOccurrence struct {
	ID             string     `json:"id"`
	ScheduleID     string     `json:"scheduleId"`
	RequestedBy    string     `json:"requestedBy"`
	Trigger        string     `json:"trigger" enum:"scheduled,manual"`
	ScheduledAt    *time.Time `json:"scheduledAt" present:"true" nullable:"true"`
	SkippedThrough *time.Time `json:"skippedThrough,omitempty"`
	State          string     `json:"state" enum:"started,skipped,blocked"`
	WorkflowRunID  string     `json:"workflowRunId,omitempty"`
	RunState       string     `json:"runState,omitempty" label:"编排执行结果"`
	Reason         string     `json:"reason"`
	BlockedReason  string     `json:"blockedReason,omitempty"`
	CreatedAt      time.Time  `json:"createdAt"`
	UpdatedAt      time.Time  `json:"updatedAt"`
	// ownerBlocked marks a slot blocked because the plan's owner may no longer run it.
	ownerBlocked bool
}

type ScheduleDetailPage struct {
	PreviousScheduleID string               `json:"previousScheduleId,omitempty" label:"上一版计划编号"`
	Schedule           ScheduleRecord       `json:"schedule"`
	Occurrences        []ScheduleOccurrence `json:"occurrences" present:"true"`
	NextCursor         string               `json:"nextCursor,omitempty"`
}

func (s *Service) RegisterSchedules(m *http.ServeMux) {
	path := "/environments/{environment}/schedules"
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Method: "GET", Pattern: path, Response: SchedulePage{}, Permission: perm.PermFlowWorkflowRead, Scope: httpx.ScopeEnvironment, Summary: "查询定时任务列表"}, s.listSchedules)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Method: "POST", Pattern: path, Response: ScheduleRecord{}, Permission: perm.PermFlowScheduleWrite, Scope: httpx.ScopeEnvironment, Summary: "创建编排定时任务", Request: FlowScheduleCreateRequest{}}, s.createSchedule)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Method: "GET", Pattern: path + "/{schedule}", Response: ScheduleDetailPage{}, Permission: perm.PermFlowWorkflowRead, Scope: httpx.ScopeEnvironment, Summary: "获取定时任务详情与触发记录"}, s.getSchedule)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Method: "PUT", Pattern: path + "/{schedule}", Response: ScheduleRecord{}, Permission: perm.PermFlowScheduleWrite, Scope: httpx.ScopeEnvironment, Summary: "修改定时任务（按新定义建立计划，保留旧配置及触发记录）", Request: FlowScheduleCreateRequest{}}, s.updateSchedule)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{NoRequestBody: true, Method: "POST", Pattern: path + "/{schedule}/pause", Response: ScheduleRecord{}, Permission: perm.PermFlowScheduleWrite, Scope: httpx.ScopeEnvironment, Summary: "暂停定时任务"}, s.scheduleAction("paused", "schedule.pause"))
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{NoRequestBody: true, Method: "POST", Pattern: path + "/{schedule}/resume", Response: ScheduleRecord{}, Permission: perm.PermFlowScheduleWrite, Scope: httpx.ScopeEnvironment, Summary: "恢复定时任务"}, s.scheduleAction("active", "schedule.resume"))
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{NoRequestBody: true, Method: "POST", Pattern: path + "/{schedule}/cancel", Response: ScheduleRecord{}, Permission: perm.PermFlowScheduleWrite, Scope: httpx.ScopeEnvironment, Summary: "取消定时任务（不再触发，已触发的运行和记录保留）"}, s.scheduleAction("cancelled", "schedule.cancel"))
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Request: ScheduleTriggerRequest{}, RequestOptional: true, Method: "POST", Pattern: path + "/{schedule}/runs", Response: ScheduleOccurrence{}, Permission: perm.PermFlowWorkflowExecute, Scope: httpx.ScopeEnvironment, Summary: "手动触发一次定时任务"}, s.manuallyRunSchedule)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Request: ScheduleTriggerRequest{}, RequestOptional: true, Method: "POST", Pattern: path + "/{schedule}/runs/{occurrence}/replay", Response: ScheduleOccurrence{}, Permission: perm.PermFlowWorkflowExecute, Scope: httpx.ScopeEnvironment, Summary: "重放被阻塞的定时任务触发记录"}, s.replaySchedule)
}

const schedulePublicFields = `s.id,s.environment_id,s.owner_id,s.name,s.template_id,t.name AS template_name,s.revision,s.kind,s.timezone,s.local_start,s.missed_policy,
s.state,s.next_run_at,s.bindings,s.created_at,s.updated_at`

const scheduleFields = schedulePublicFields + `,s.execution_spec,s.fingerprint`

const scheduleJoin = ` FROM flow_schedules s JOIN flow_templates t ON (t.environment_id,t.id)=(s.environment_id,s.template_id)`

const occurrenceFields = `id,schedule_id,requested_by,trigger_kind,scheduled_at,skipped_through,state,COALESCE(workflow_run_id,''),reason,blocked_reason,created_at,updated_at`

func scanScheduleFields(row interface{ Scan(...any) error }, x *ScheduleRecord, extra ...any) error {
	var bindings []byte
	dest := []any{&x.ID, &x.ProjectID, &x.OwnerID, &x.Name, &x.TemplateID, &x.TemplateName, &x.Revision, &x.Kind, &x.Timezone,
		&x.LocalStart, &x.MissedPolicy, &x.State, &x.NextRunAt, &bindings, &x.CreatedAt, &x.UpdatedAt}
	if err := row.Scan(append(dest, extra...)...); err != nil {
		return err
	}
	return json.Unmarshal(bindings, &x.Bindings)
}

func scanScheduleRecord(row *sql.Row) (ScheduleRecord, error) {
	var x ScheduleRecord
	err := scanScheduleFields(row, &x, &x.executionSpec, &x.fingerprint)
	return x, err
}

func occurrenceDest(x *ScheduleOccurrence) []any {
	return []any{&x.ID, &x.ScheduleID, &x.RequestedBy, &x.Trigger, &x.ScheduledAt, &x.SkippedThrough, &x.State, &x.WorkflowRunID,
		&x.Reason, &x.BlockedReason, &x.CreatedAt, &x.UpdatedAt}
}

func scanScheduleOccurrence(row *sql.Row) (ScheduleOccurrence, error) {
	var x ScheduleOccurrence
	err := row.Scan(occurrenceDest(&x)...)
	return x, err
}

func (s *Service) getSchedule(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, perm.LevelRead); !ok {
		return
	}
	window, ok := readHistoryWindow(w, r)
	if !ok {
		return
	}
	ctx, project, id := r.Context(), r.PathValue("environment"), r.PathValue("schedule")
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		httpx.StoreError(w, err)
		return
	}
	defer tx.Rollback()
	var page ScheduleDetailPage
	row := tx.QueryRowContext(ctx, `SELECT `+schedulePublicFields+`,COALESCE(l.previous_id,'')`+scheduleJoin+`
 LEFT JOIN flow_schedule_lineage l ON (l.environment_id,l.schedule_id)=(s.environment_id,s.id)
 WHERE s.environment_id=$1 AND s.id=$2`, project, id)
	err = scanScheduleFields(row, &page.Schedule, &page.PreviousScheduleID)
	if err != nil {
		httpx.StoreError(w, err)
		return
	}
	occurrences, err := listScheduleOccurrences(ctx, tx, project, id, window)
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		httpx.StoreError(w, err)
		return
	}
	page.Occurrences = occurrences
	if len(occurrences) > window.limit {
		page.Occurrences = occurrences[:window.limit]
		last := page.Occurrences[window.limit-1]
		page.NextCursor = window.next(last.CreatedAt, last.ID)
	}
	httpx.WriteJSON(w, http.StatusOK, page)
}

func listScheduleOccurrences(ctx context.Context, tx *sql.Tx, env, id string, p historyWindow) ([]ScheduleOccurrence, error) {
	query := `SELECT o.id,o.schedule_id,o.requested_by,o.trigger_kind,o.scheduled_at,o.skipped_through,
 o.state,COALESCE(o.workflow_run_id,''),o.reason,o.blocked_reason,o.created_at,o.updated_at,COALESCE(r.state,'')
 FROM flow_schedule_occurrences o
 LEFT JOIN flow_runs r ON r.environment_id=o.environment_id AND r.id=o.workflow_run_id
 WHERE o.environment_id=$1 AND o.schedule_id=$2`
	args := []any{env, id, p.limit + 1}
	if p.before.ID != "" {
		query += ` AND (o.created_at,o.id)<($4,$5)`
		args = append(args, p.before.CreatedAt, p.before.ID)
	}
	rows, err := tx.QueryContext(ctx, query+` ORDER BY o.created_at DESC,o.id DESC LIMIT $3`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	occurrences := make([]ScheduleOccurrence, 0, p.limit)
	for rows.Next() {
		var x ScheduleOccurrence
		if err := rows.Scan(append(occurrenceDest(&x), &x.RunState)...); err != nil {
			return nil, err
		}
		occurrences = append(occurrences, x)
	}
	return occurrences, rows.Err()
}

func normalizeSchedule(in *FlowScheduleCreateRequest) (ScheduleCalendar, error) {
	in.Name = strings.TrimSpace(in.Name)
	var fe httpx.FieldErrors
	if !release.ValidReleaseText(in.Name, 150) {
		fe.Add("name", "请输入有效的计划名称（不超过 150 字节）")
	}
	if !release.ValidReleaseText(in.TemplateID, 128) {
		fe.Add("templateId", "请选择有效的编排模板")
	}
	if in.Revision < 1 {
		fe.Add("revision", "请选择有效的编排模板修订号")
	}
	if in.MissedPolicy != "latest" && in.MissedPolicy != "skip" {
		fe.Add("missedPolicy", "请选择错过时的处理方式")
	}
	if in.Bindings == nil {
		in.Bindings = map[string]FlowScheduleBinding{}
	}
	normalizeBindings(&fe, in.Bindings)
	cal := parseScheduleCalendar(in.Kind, in.Timezone, in.LocalStart, &fe)
	if fe.Any() {
		return ScheduleCalendar{}, fe.ReleaseError()
	}
	return cal, nil
}

// normalizeBindings trims and checks deploy step overrides, for a schedule and for a
// workflow started by hand (R-08), and reports problems under bindings.<step>.
func normalizeBindings(fe *httpx.FieldErrors, bindings map[string]FlowScheduleBinding) {
	if len(bindings) > 100 {
		fe.Add("bindings", "参数绑定数量不能超过 100 项")
	} else {
		keys := make([]string, 0, len(bindings))
		for key := range bindings {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			if !release.ApplicationSlug.MatchString(key) {
				fe.Add("bindings", "绑定需要有效的部署步骤标识")
				continue
			}
			v := bindings[key]
			prefix := "bindings." + key
			if v.ArtifactID == nil && v.ConfigVersionID == nil && v.NodeIDs == nil {
				fe.Add(prefix, "绑定需要部署步骤和至少一个覆盖值")
				continue
			}
			if v.ArtifactID != nil {
				trimmed := strings.TrimSpace(*v.ArtifactID)
				*v.ArtifactID = trimmed
				if !release.ValidReleaseText(trimmed, 128) {
					fe.Add(prefix+".artifactId", "请选择要发布的制品")
				}
			}
			if v.ConfigVersionID != nil {
				trimmed := strings.TrimSpace(*v.ConfigVersionID)
				*v.ConfigVersionID = trimmed
				if !release.ValidReleaseText(trimmed, 128) {
					fe.Add(prefix+".configVersionId", "请选择配置版本")
				}
			}
			if v.NodeIDs != nil {
				nodes := make([]string, 0, len(v.NodeIDs))
				for _, id := range v.NodeIDs {
					if id = strings.TrimSpace(id); id != "" {
						nodes = append(nodes, id)
					}
				}
				sort.Strings(nodes)
				nodes = slices.Compact(nodes)
				v.NodeIDs = nodes
				bindings[key] = v
				if len(nodes) == 0 || len(nodes) > release.MaxReleaseNodes {
					fe.Add(prefix+".nodeIds", "每个步骤需绑定 1 至 "+strconv.Itoa(release.MaxReleaseNodes)+" 个节点")
				} else {
					for _, id := range nodes {
						if !release.ValidReleaseText(id, 128) {
							fe.Add(prefix+".nodeIds", "节点标识无效："+id)
							break
						}
					}
				}
			}
		}
	}
}

func lockScheduleProject(ctx context.Context, tx *sql.Tx, project string) error {
	if err := store.LockReleaseProject(ctx, tx, project); err != nil {
		return err
	}
	var id string
	return tx.QueryRowContext(ctx, `SELECT id FROM env_environments WHERE id=$1 FOR KEY SHARE`, project).Scan(&id)
}

func (s *Service) createSchedule(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, perm.LevelOperate)
	if !ok {
		return
	}
	var in FlowScheduleCreateRequest
	if !httpx.Decode(w, r, &in) {
		return
	}
	calendar, err := normalizeSchedule(&in)
	if err != nil {
		httpx.StoreError(w, err)
		return
	}
	key, err := release.ReleaseRequestKey(r)
	if err != nil {
		httpx.StoreError(w, err)
		return
	}
	schedule, created, err := s.CreateScheduleInProject(r.Context(), r.PathValue("environment"), actor.ID, key, in, calendar)
	if err != nil {
		httpx.StoreError(w, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	httpx.WriteJSON(w, status, schedule)
}

func (s *Service) CreateScheduleInProject(ctx context.Context, project, actor, key string, in FlowScheduleCreateRequest, calendar ScheduleCalendar) (ScheduleRecord, bool, error) {
	var empty ScheduleRecord
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return empty, false, err
	}
	defer tx.Rollback()
	if err := lockScheduleProject(ctx, tx, project); err != nil {
		return empty, false, err
	}
	if err := release.AuthorizeChange(ctx, tx, project, actor, perm.LevelOperate); err != nil {
		return empty, false, err
	}
	body, _ := json.Marshal(in)
	fingerprint := release.ReleaseHash(body)
	if key != "" {
		prior, err := scanScheduleRecord(tx.QueryRowContext(ctx, `SELECT `+scheduleFields+scheduleJoin+` WHERE s.environment_id=$1 AND s.owner_id=$2 AND s.request_key=$3`, project, actor, key))
		if err == nil {
			if prior.fingerprint != fingerprint {
				return empty, false, httpx.ReleaseConflict("幂等键已用于不同的计划请求")
			}
			return prior, false, tx.Commit()
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return empty, false, err
		}
	}
	created, err := s.insertScheduleTx(ctx, tx, project, actor, key, fingerprint, in, calendar, nil)
	if err != nil {
		return empty, false, err
	}
	return created, true, tx.Commit()
}

// insertScheduleTx pins the template and bindings of in and stores a new
// schedule owned by actor, inside the caller's transaction. A new schedule is
// active. When replaced is set, the new one takes its place (R-08): a paused
// plan stays paused, and it joins the old plan's lineage so the overlap guard
// still sees the runs the old plan started.
func (s *Service) insertScheduleTx(ctx context.Context, tx *sql.Tx, project, actor, key, fingerprint string, in FlowScheduleCreateRequest, calendar ScheduleCalendar, replaced *ScheduleRecord) (ScheduleRecord, error) {
	var empty ScheduleRecord
	var raw []byte
	if err := tx.QueryRowContext(ctx, `SELECT spec FROM flow_versions WHERE environment_id=$1 AND template=$2 AND revision=$3`, project, in.TemplateID, in.Revision).Scan(&raw); err != nil {
		return empty, err
	}
	spec, err := bindScheduledTemplate(raw, in.Bindings)
	if err != nil {
		return empty, err
	}
	if err := s.validateDeploySteps(ctx, tx, project, spec, true); err != nil {
		return empty, err
	}
	next := calendar.nextAfter(time.Time{})
	var now time.Time
	if err := tx.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		return empty, err
	}
	if !next.After(now) && replaced != nil && in.Kind != "once" {
		// An edited repeating plan keeps its start date and goes on from now.
		next = calendar.nextAfter(now)
	}
	if next.IsZero() || !next.After(now) {
		return empty, httpx.ReleaseField("localStart", "首次执行时间应晚于当前时间")
	}
	binding, _ := json.Marshal(in.Bindings)
	frozen, _ := json.Marshal(spec)
	id := store.UID()
	state := "active"
	if replaced != nil && replaced.State == "paused" {
		state = "paused"
	}
	if err := store.RequireOne(tx.ExecContext(ctx, `INSERT INTO flow_schedules(environment_id,id,name,owner_id,template_id,revision,bindings,execution_spec,kind,timezone,local_start,missed_policy,state,next_run_at,request_key,fingerprint)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$16,$13,NULLIF($14,''),$15)`, project, id, in.Name, actor, in.TemplateID, in.Revision,
		string(binding), string(frozen), in.Kind, in.Timezone, in.LocalStart, in.MissedPolicy, next, key, fingerprint, state)); err != nil {
		return empty, err
	}
	if replaced != nil {
		if err := store.RequireOne(tx.ExecContext(ctx, `INSERT INTO flow_schedule_lineage(environment_id,schedule_id,lineage_id,previous_id)
SELECT $1,$2,COALESCE((SELECT lineage_id FROM flow_schedule_lineage WHERE environment_id=$1 AND schedule_id=$3),$3),$3`, project, id, replaced.ID)); err != nil {
			return empty, err
		}
	}
	if err := audit.Record(ctx, tx, project, actor, "schedule.create", id); err != nil {
		return empty, err
	}
	return scanScheduleRecord(tx.QueryRowContext(ctx, `SELECT `+scheduleFields+scheduleJoin+` WHERE s.environment_id=$1 AND s.id=$2`, project, id))
}

// updateSchedule replaces a schedule's definition (R-08). A schedule's pinned
// definition never changes in place, so the edit cancels the old schedule, which
// keeps its history and runs, and creates the new one under the same name, with
// its notification binding, in one transaction. The editor becomes the owner.
// A paused schedule stays paused after the edit; resuming it is a separate act.
func (s *Service) updateSchedule(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, perm.LevelOperate)
	if !ok {
		return
	}
	var in FlowScheduleCreateRequest
	if !httpx.Decode(w, r, &in) {
		return
	}
	calendar, err := normalizeSchedule(&in)
	if err != nil {
		httpx.StoreError(w, err)
		return
	}
	updated, err := s.ReplaceSchedule(r.Context(), r.PathValue("environment"), r.PathValue("schedule"), actor.ID, in, calendar)
	if err != nil {
		httpx.StoreError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, updated)
}

func (s *Service) ReplaceSchedule(ctx context.Context, project, id, actor string, in FlowScheduleCreateRequest, calendar ScheduleCalendar) (ScheduleRecord, error) {
	var empty ScheduleRecord
	tx, old, err := s.beginScheduleChange(ctx, project, id, actor)
	if err != nil {
		return empty, err
	}
	defer tx.Rollback()
	if err := old.allowChange(); err != nil {
		return empty, err
	}
	if err := release.AuthorizeChange(ctx, tx, project, actor, perm.LevelOperate); err != nil {
		return empty, err
	}
	if err := store.RequireOne(tx.ExecContext(ctx, `UPDATE flow_schedules SET state='cancelled',next_run_at=NULL,updated_at=clock_timestamp() WHERE environment_id=$1 AND id=$2`, project, id)); err != nil {
		return empty, err
	}
	body, _ := json.Marshal(in)
	created, err := s.insertScheduleTx(ctx, tx, project, actor, "", release.ReleaseHash(body), in, calendar, &old)
	if err != nil {
		return empty, err
	}
	var copied bool
	if err := tx.QueryRowContext(ctx, `WITH prior AS (
    SELECT environment_id,purpose,channel_ids,events FROM notification_bindings
    WHERE environment_id=$1 AND purpose='task' AND source_id=$2
), copied AS (
    INSERT INTO notification_bindings(environment_id,purpose,source_id,revision,channel_ids,events)
    SELECT environment_id,purpose,$3,1,channel_ids,events FROM prior RETURNING 1
)
SELECT (SELECT count(*) FROM prior)=(SELECT count(*) FROM copied)`, project, id, created.ID).Scan(&copied); err != nil {
		return empty, err
	}
	if !copied {
		return empty, store.ErrWriteCount
	}
	if err := audit.Record(ctx, tx, project, actor, "schedule.update", created.ID); err != nil {
		return empty, err
	}
	return created, tx.Commit()
}

func lockSchedule(ctx context.Context, tx *sql.Tx, project, id string) (ScheduleRecord, error) {
	return scanScheduleRecord(tx.QueryRowContext(ctx, `SELECT `+scheduleFields+scheduleJoin+` WHERE s.environment_id=$1 AND s.id=$2 FOR UPDATE OF s`, project, id))
}

// 管理操作按环境、计划的顺序加锁，锁定后再确认当前操作者的权限。
func (s *Service) beginScheduleChange(ctx context.Context, project, id, actor string) (*sql.Tx, ScheduleRecord, error) {
	var schedule ScheduleRecord
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, schedule, err
	}
	if err = lockScheduleProject(ctx, tx, project); err == nil {
		schedule, err = lockSchedule(ctx, tx, project, id)
	}
	if err == nil {
		err = authorizeScheduleManager(ctx, tx, schedule, actor)
	}
	if err != nil {
		tx.Rollback()
		return nil, ScheduleRecord{}, err
	}
	return tx, schedule, nil
}

func scheduleCancelled() error { return httpx.ReleaseConflict("定时任务已取消") }

func (schedule ScheduleRecord) allowChange() error {
	switch schedule.State {
	case "cancelled":
		return scheduleCancelled()
	case "completed":
		return httpx.ReleaseConflict("一次计划已处理，其手动执行与历史仍可使用")
	}
	return nil
}

// LockNotificationSchedule shares the same source lock and management rules
// as launching an occurrence. Readers pass an empty actor after authorization.
func LockNotificationSchedule(ctx context.Context, tx *sql.Tx, project, id, writer string) error {
	schedule, err := lockSchedule(ctx, tx, project, id)
	if err != nil || writer == "" {
		return err
	}
	if err := authorizeScheduleManager(ctx, tx, schedule, writer); err != nil {
		return err
	}
	if schedule.State == "cancelled" {
		return scheduleCancelled()
	}
	return nil
}

func authorizeScheduleManager(ctx context.Context, tx *sql.Tx, schedule ScheduleRecord, actor string) error {
	var isAdmin bool
	var raw string
	err := tx.QueryRowContext(ctx, `SELECT u.is_admin, coalesce(m.level,'')
 FROM iam_users u LEFT JOIN iam_memberships m ON m.environment_id=$1 AND m.user_id=u.id
 WHERE u.id=$2 AND u.account_status='active'`, schedule.ProjectID, actor).Scan(&isAdmin, &raw)
	required := perm.LevelManage
	if actor == schedule.OwnerID {
		required = perm.LevelOperate
	}
	level, member := perm.ParseMemberLevel(raw)
	if errors.Is(err, sql.ErrNoRows) || err == nil && !perm.Decide(isAdmin, level, member, required) {
		return &httpx.ReleaseError{Status: 403, Message: "需要计划所有人或环境管理员权限"}
	}
	return err
}
