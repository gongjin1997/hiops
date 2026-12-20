package flow

import (
	"context"
	"database/sql"
	"errors"
	"hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/release"
	"hiops/internal/store"
	"log"
	"net/http"
	"strings"
	"time"
)

func (s *Service) pauseSchedule(w http.ResponseWriter, r *http.Request) {
	s.scheduleStateAction(w, r, "paused", "schedule.pause")
}

func (s *Service) resumeSchedule(w http.ResponseWriter, r *http.Request) {
	s.scheduleStateAction(w, r, "active", "schedule.resume")
}

func (s *Service) scheduleStateAction(w http.ResponseWriter, r *http.Request, state, action string) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	ctx, project, id := r.Context(), r.PathValue("project"), r.PathValue("schedule")
	result, err := s.ChangeScheduleState(ctx, project, id, actor.ID, state, action)
	if err != nil {
		httpx.InventoryError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, result)
}

func (s *Service) ChangeScheduleState(ctx context.Context, project, id, actor, state, action string) (ScheduleRecord, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return ScheduleRecord{}, err
	}
	defer tx.Rollback()
	if err := lockScheduleProject(ctx, tx, project); err != nil {
		return ScheduleRecord{}, err
	}
	schedule, err := lockSchedule(ctx, tx, project, id)
	if err != nil {
		return schedule, err
	}
	if err := authorizeScheduleManager(ctx, tx, schedule, actor); err != nil {
		return schedule, err
	}
	if schedule.State == "cancelled" {
		return schedule, scheduleCancelled()
	}
	if schedule.State == "completed" {
		return schedule, httpx.ReleaseConflict("一次计划已处理，其手动执行与历史仍可使用")
	}
	if schedule.State == state {
		return schedule, tx.Commit()
	}
	if state == "active" {
		if err := checkScheduleOwner(ctx, tx, schedule); err != nil {
			return schedule, err
		}
	}
	err = tx.QueryRowContext(ctx, `UPDATE flow_schedules SET state=$3,updated_at=clock_timestamp()
WHERE project_id=$1 AND id=$2 RETURNING updated_at`, project, id, state).Scan(&schedule.UpdatedAt)
	if err != nil {
		return schedule, err
	}
	schedule.State = state
	if err := audit.Record(ctx, tx, project, actor, action, id); err != nil {
		return schedule, err
	}
	return schedule, tx.Commit()
}

func (s *Service) manuallyRunSchedule(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	key, err := release.ChangeKey(r)
	if err != nil {
		httpx.InventoryError(w, err)
		return
	}
	reason, ok := scheduleTriggerReason(w, r)
	if !ok {
		return
	}
	x, created, err := s.RunScheduleManually(r.Context(), r.PathValue("project"), r.PathValue("schedule"), actor.ID, key, reason)
	if err != nil {
		httpx.InventoryError(w, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	httpx.WriteJSON(w, status, x)
}

// ScheduleTriggerRequest carries the optional reason for running or replaying
// a schedule by hand (R-18); it is kept in the started workflow run's history.
type ScheduleTriggerRequest struct {
	Reason string `json:"reason,omitempty" label:"触发原因" desc:"选填，记入编排运行的操作记录" maxLength:"2400"`
}

func scheduleTriggerReason(w http.ResponseWriter, r *http.Request) (string, bool) {
	var in ScheduleTriggerRequest
	if r.ContentLength != 0 && !httpx.DecodeLimit(w, r, &in, 16<<10) {
		return "", false
	}
	if !httpx.ChangeReason(in.Reason) {
		httpx.FailField(w, "reason", "触发原因不能超过 2400 字节，也不能含空字符")
		return "", false
	}
	return strings.TrimSpace(in.Reason), true
}

// noteTriggerReason records a hand trigger's reason on the run it started.
func noteTriggerReason(ctx context.Context, tx *sql.Tx, project, run, actor, reason string) error {
	if run == "" || reason == "" {
		return nil
	}
	return flowEvent(ctx, tx, project, run, "", "trigger", actor, reason)
}

func (s *Service) RunScheduleManually(ctx context.Context, project, id, actor, requestKey, reason string) (scheduleOccurrence, bool, error) {
	var empty scheduleOccurrence
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return empty, false, err
	}
	defer tx.Rollback()
	if err := lockScheduleProject(ctx, tx, project); err != nil {
		return empty, false, err
	}
	schedule, err := lockSchedule(ctx, tx, project, id)
	if err != nil {
		return empty, false, err
	}
	if err := authorizeScheduleManager(ctx, tx, schedule, actor); err != nil {
		return empty, false, err
	}
	prior, err := scanScheduleOccurrence(tx.QueryRowContext(ctx, `SELECT `+occurrenceFields+` FROM flow_schedule_occurrences
WHERE project_id=$1 AND schedule_id=$2 AND requested_by=$3 AND request_key=$4`, project, id, actor, requestKey))
	if err == nil {
		return prior, false, tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return empty, false, err
	}
	// A request repeated with its old key still gets its earlier result.
	if schedule.State == "cancelled" {
		return empty, false, scheduleCancelled()
	}
	occurrence := scheduleOccurrence{ID: store.UID(), ScheduleID: id, RequestedBy: actor, Trigger: "manual"}
	if err := s.launchScheduleOccurrence(ctx, tx, schedule, &occurrence); err != nil {
		return empty, false, err
	}
	if err := insertScheduleOccurrence(ctx, tx, project, &occurrence, requestKey); err != nil {
		return empty, false, err
	}
	if err := noteTriggerReason(ctx, tx, project, occurrence.WorkflowRunID, actor, reason); err != nil {
		return empty, false, err
	}
	return occurrence, true, tx.Commit()
}

func (s *Service) replaySchedule(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	reason, ok := scheduleTriggerReason(w, r)
	if !ok {
		return
	}
	x, err := s.ReplayScheduleOccurrence(r.Context(), r.PathValue("project"), r.PathValue("schedule"), r.PathValue("occurrence"), actor.ID, reason)
	if err != nil {
		httpx.InventoryError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, x)
}

func (s *Service) ReplayScheduleOccurrence(ctx context.Context, project, id, occurrence, actor, reason string) (scheduleOccurrence, error) {
	var empty scheduleOccurrence
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return empty, err
	}
	defer tx.Rollback()
	if err := lockScheduleProject(ctx, tx, project); err != nil {
		return empty, err
	}
	schedule, err := lockSchedule(ctx, tx, project, id)
	if err != nil {
		return empty, err
	}
	if err := authorizeScheduleManager(ctx, tx, schedule, actor); err != nil {
		return empty, err
	}
	if schedule.State == "cancelled" {
		return empty, scheduleCancelled()
	}
	x, err := scanScheduleOccurrence(tx.QueryRowContext(ctx, `SELECT `+occurrenceFields+` FROM flow_schedule_occurrences WHERE project_id=$1 AND schedule_id=$2 AND id=$3 FOR UPDATE`, project, id, occurrence))
	if err != nil {
		return empty, err
	}
	if x.State == "started" {
		return x, tx.Commit()
	}
	if x.State == "skipped" {
		return x, httpx.ReleaseConflict("已跳过的时间段可另外手动执行一次")
	}
	run, err := s.startScheduledTemplate(ctx, tx, schedule, x.ID)
	if err != nil {
		return x, err
	}
	x.State, x.WorkflowRunID, x.Reason = "started", run, "已重新核验并受理编排"
	if err := tx.QueryRowContext(ctx, `UPDATE flow_schedule_occurrences SET state=$3,workflow_run_id=$4,reason=$5,updated_at=clock_timestamp()
WHERE project_id=$1 AND id=$2 RETURNING updated_at`, project, x.ID, x.State, x.WorkflowRunID, x.Reason).Scan(&x.UpdatedAt); err != nil {
		return x, err
	}
	if err := audit.Record(ctx, tx, project, actor, "schedule.replay", x.ID); err != nil {
		return x, err
	}
	if err := noteTriggerReason(ctx, tx, project, x.WorkflowRunID, actor, reason); err != nil {
		return x, err
	}
	return x, tx.Commit()
}

func (s *Service) launchScheduleOccurrence(ctx context.Context, tx *sql.Tx, schedule ScheduleRecord, occurrence *scheduleOccurrence) error {
	run, err := s.startScheduledTemplate(ctx, tx, schedule, occurrence.ID)
	if err == nil {
		occurrence.State, occurrence.WorkflowRunID, occurrence.Reason = "started", run, "已受理编排运行"
		return nil
	}
	var blocked *httpx.ReleaseError
	if !errors.As(err, &blocked) || blocked.Status >= 500 {
		return err
	}
	occurrence.State, occurrence.Reason, occurrence.BlockedReason = "blocked", blocked.Message, blocked.Message
	occurrence.ownerBlocked = blocked.Status == http.StatusForbidden
	return nil
}

func insertScheduleOccurrence(ctx context.Context, tx *sql.Tx, project string, x *scheduleOccurrence, key string) error {
	err := tx.QueryRowContext(ctx, `INSERT INTO flow_schedule_occurrences(project_id,id,schedule_id,requested_by,trigger_kind,scheduled_at,skipped_through,request_key,state,workflow_run_id,reason,blocked_reason)
VALUES($1,$2,$3,$4,$5,$6,$7,NULLIF($8,''),$9,NULLIF($10,''),$11,$12) RETURNING created_at,updated_at`, project, x.ID, x.ScheduleID,
		x.RequestedBy, x.Trigger, x.ScheduledAt, x.SkippedThrough, key, x.State, x.WorkflowRunID, x.Reason, x.BlockedReason).Scan(&x.CreatedAt, &x.UpdatedAt)
	if err != nil {
		return err
	}
	return audit.Record(ctx, tx, project, x.RequestedBy, "schedule."+x.Trigger+"."+x.State, x.ID)
}

func (s *Service) RunSchedules(ctx context.Context) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for ctx.Err() == nil {
		if err := s.pollSchedules(ctx); err != nil && ctx.Err() == nil {
			log.Print("schedule worker: ", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// liveScheduleEnvironment keeps the schedules of a deleted environment (P6-15)
// from firing. They stay as they were; they are just never due again.
const liveScheduleEnvironment = `
 AND NOT EXISTS(SELECT 1 FROM env_environments gone WHERE gone.id=flow_schedules.project_id AND gone.deleted_at IS NOT NULL)`

func (s *Service) pollSchedules(ctx context.Context) error {
	rows, err := s.DB.QueryContext(ctx, `SELECT project_id,id FROM flow_schedules
WHERE state='active' AND next_run_at<=clock_timestamp()`+liveScheduleEnvironment+` ORDER BY next_run_at,project_id,id LIMIT 200`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var batch [][2]string
	for rows.Next() {
		var row [2]string
		if err := rows.Scan(&row[0], &row[1]); err != nil {
			return err
		}
		batch = append(batch, row)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	var failures []error
	for _, row := range batch {
		if err := s.ExecuteDueSchedule(ctx, row[0], row[1], time.Time{}); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

func (s *Service) ExecuteDueSchedule(ctx context.Context, project, id string, now time.Time) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := lockScheduleProject(ctx, tx, project); err != nil {
		return err
	}
	schedule, err := lockSchedule(ctx, tx, project, id)
	if err != nil {
		return err
	}
	if schedule.State != "active" || schedule.NextRunAt == nil {
		return nil
	}
	if now.IsZero() {
		if err := tx.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
			return err
		}
	}
	if schedule.NextRunAt.After(now) {
		return nil
	}
	calendar, err := NewScheduleCalendar(schedule.Kind, schedule.Timezone, schedule.LocalStart)
	if err != nil {
		return err
	}
	decision := calendar.due(*schedule.NextRunAt, now, schedule.MissedPolicy)
	if !decision.skippedThrough.IsZero() {
		x := scheduledOccurrence(schedule, *schedule.NextRunAt)
		x.State, x.SkippedThrough, x.Reason = "skipped", &decision.skippedThrough, "按错过策略合并跳过该时间段"
		if _, err := s.saveScheduledSlot(ctx, tx, schedule, &x); err != nil {
			return err
		}
	}
	state := "active"
	if !decision.eligible.IsZero() {
		// R-09: a blocked slot is kept (it can be replayed) but no longer pauses the
		// whole plan, so a node that was offline once does not stop every later run.
		// Only an owner who may no longer run the plan still pauses it, since every
		// later slot would be blocked the same way.
		x := scheduledOccurrence(schedule, decision.eligible)
		if _, err := s.saveScheduledSlot(ctx, tx, schedule, &x); err != nil {
			return err
		}
		if x.ownerBlocked {
			state = "paused"
		}
	}
	var next *time.Time
	if decision.next.IsZero() {
		state = "completed"
	} else {
		next = &decision.next
	}
	if _, err := tx.ExecContext(ctx, `UPDATE flow_schedules SET state=$3,next_run_at=$4,updated_at=clock_timestamp() WHERE project_id=$1 AND id=$2`, project, id, state, next); err != nil {
		return err
	}
	return tx.Commit()
}

func scheduledOccurrence(schedule ScheduleRecord, at time.Time) scheduleOccurrence {
	return scheduleOccurrence{ID: store.UID(), ScheduleID: schedule.ID, RequestedBy: schedule.OwnerID, Trigger: "scheduled", ScheduledAt: &at}
}

func (s *Service) saveScheduledSlot(ctx context.Context, tx *sql.Tx, schedule ScheduleRecord, x *scheduleOccurrence) (string, error) {
	var existing string
	err := tx.QueryRowContext(ctx, `SELECT state FROM flow_schedule_occurrences WHERE project_id=$1 AND schedule_id=$2 AND scheduled_at=$3`, schedule.ProjectID, schedule.ID, x.ScheduledAt).Scan(&existing)
	if err == nil {
		return existing, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if x.State != "skipped" && x.Trigger == "scheduled" {
		// R-09: while the run this plan started last time is still going, this slot
		// is skipped instead of starting a second run on the same targets. Runs of
		// the plans this one replaced by an edit count too (ScheduleLineageSchema).
		var busy bool
		if err := tx.QueryRowContext(ctx, `WITH root AS (
 SELECT COALESCE((SELECT lineage_id FROM flow_schedule_lineage WHERE project_id=$1 AND schedule_id=$2),$2) AS id)
SELECT EXISTS(SELECT 1 FROM flow_schedule_occurrences o
 JOIN flow_runs r ON r.project_id=o.project_id AND r.id=o.workflow_run_id
 LEFT JOIN flow_schedule_lineage l ON l.project_id=o.project_id AND l.schedule_id=o.schedule_id
 WHERE o.project_id=$1 AND r.state IN ('running','cancelling')
 AND COALESCE(l.lineage_id,o.schedule_id)=(SELECT id FROM root))`, schedule.ProjectID, schedule.ID).Scan(&busy); err != nil {
			return "", err
		}
		if busy {
			x.State, x.Reason = "skipped", "上一次运行尚未结束，跳过本次"
		}
	}
	if x.State != "skipped" {
		if err := s.launchScheduleOccurrence(ctx, tx, schedule, x); err != nil {
			return "", err
		}
	}
	return x.State, insertScheduleOccurrence(ctx, tx, schedule.ProjectID, x, "")
}
