package platform

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"net/http"
	"time"
)

func (s *Server) pauseSchedule(w http.ResponseWriter, r *http.Request) {
	s.scheduleStateAction(w, r, "paused", "schedule.pause")
}

func (s *Server) resumeSchedule(w http.ResponseWriter, r *http.Request) {
	s.scheduleStateAction(w, r, "active", "schedule.resume")
}

func (s *Server) scheduleStateAction(w http.ResponseWriter, r *http.Request, state, action string) {
	actor, ok := s.project(w, r, "operator")
	if !ok {
		return
	}
	ctx, project, id := r.Context(), r.PathValue("project"), r.PathValue("schedule")
	result, err := s.changeScheduleState(ctx, project, id, actor.ID, state, action)
	if err != nil {
		inventoryError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) changeScheduleState(ctx context.Context, project, id, actor, state, action string) (scheduleRecord, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return scheduleRecord{}, err
	}
	defer tx.Rollback()
	if err := lockScheduleProject(ctx, tx, project); err != nil {
		return scheduleRecord{}, err
	}
	schedule, err := lockSchedule(ctx, tx, project, id)
	if err != nil {
		return schedule, err
	}
	if err := authorizeScheduleManager(ctx, tx, schedule, actor); err != nil {
		return schedule, err
	}
	if schedule.State == "completed" {
		return schedule, releaseConflict("一次计划已处理，其手动执行与历史仍可使用")
	}
	if schedule.State == state {
		return schedule, tx.Commit()
	}
	if state == "active" {
		if err := checkScheduleOwner(ctx, tx, schedule); err != nil {
			return schedule, err
		}
	}
	err = tx.QueryRowContext(ctx, `UPDATE project_schedules SET state=$3,updated_at=clock_timestamp()
WHERE project_id=$1 AND id=$2 RETURNING updated_at`, project, id, state).Scan(&schedule.UpdatedAt)
	if err != nil {
		return schedule, err
	}
	schedule.State = state
	if err := audit(ctx, tx, project, actor, action, id); err != nil {
		return schedule, err
	}
	return schedule, tx.Commit()
}

func (s *Server) manuallyRunSchedule(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.project(w, r, "operator")
	if !ok {
		return
	}
	key, err := changeKey(r)
	if err != nil {
		inventoryError(w, err)
		return
	}
	x, created, err := s.runScheduleManually(r.Context(), r.PathValue("project"), r.PathValue("schedule"), actor.ID, key)
	if err != nil {
		inventoryError(w, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(w, status, x)
}

func (s *Server) runScheduleManually(ctx context.Context, project, id, actor, requestKey string) (scheduleOccurrence, bool, error) {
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
	prior, err := scanScheduleOccurrence(tx.QueryRowContext(ctx, `SELECT `+occurrenceFields+` FROM schedule_occurrences
WHERE project_id=$1 AND schedule_id=$2 AND requested_by=$3 AND request_key=$4`, project, id, actor, requestKey))
	if err == nil {
		return prior, false, tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return empty, false, err
	}
	occurrence := scheduleOccurrence{ID: uid(), ScheduleID: id, RequestedBy: actor, Trigger: "manual"}
	if err := launchScheduleOccurrence(ctx, tx, schedule, &occurrence); err != nil {
		return empty, false, err
	}
	if err := insertScheduleOccurrence(ctx, tx, project, &occurrence, requestKey); err != nil {
		return empty, false, err
	}
	return occurrence, true, tx.Commit()
}

func (s *Server) replaySchedule(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.project(w, r, "operator")
	if !ok {
		return
	}
	x, err := s.replayScheduleOccurrence(r.Context(), r.PathValue("project"), r.PathValue("schedule"), r.PathValue("occurrence"), actor.ID)
	if err != nil {
		inventoryError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, x)
}

func (s *Server) replayScheduleOccurrence(ctx context.Context, project, id, occurrence, actor string) (scheduleOccurrence, error) {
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
	x, err := scanScheduleOccurrence(tx.QueryRowContext(ctx, `SELECT `+occurrenceFields+` FROM schedule_occurrences WHERE project_id=$1 AND schedule_id=$2 AND id=$3 FOR UPDATE`, project, id, occurrence))
	if err != nil {
		return empty, err
	}
	if x.State == "started" {
		return x, tx.Commit()
	}
	if x.State == "skipped" {
		return x, releaseConflict("已跳过的时间段可另外手动执行一次")
	}
	run, err := startScheduledTemplate(ctx, tx, schedule, x.ID)
	if err != nil {
		return x, err
	}
	x.State, x.WorkflowRunID, x.Reason = "started", run, "已重新核验并受理编排"
	if err := tx.QueryRowContext(ctx, `UPDATE schedule_occurrences SET state=$3,workflow_run_id=$4,reason=$5,updated_at=clock_timestamp()
WHERE project_id=$1 AND id=$2 RETURNING updated_at`, project, x.ID, x.State, x.WorkflowRunID, x.Reason).Scan(&x.UpdatedAt); err != nil {
		return x, err
	}
	if err := audit(ctx, tx, project, actor, "schedule.replay", x.ID); err != nil {
		return x, err
	}
	return x, tx.Commit()
}

func launchScheduleOccurrence(ctx context.Context, tx *sql.Tx, schedule scheduleRecord, occurrence *scheduleOccurrence) error {
	run, err := startScheduledTemplate(ctx, tx, schedule, occurrence.ID)
	if err == nil {
		occurrence.State, occurrence.WorkflowRunID, occurrence.Reason = "started", run, "已受理编排运行"
		return nil
	}
	var blocked *releaseError
	if !errors.As(err, &blocked) || blocked.status >= 500 {
		return err
	}
	occurrence.State, occurrence.Reason, occurrence.BlockedReason = "blocked", blocked.message, blocked.message
	return nil
}

func insertScheduleOccurrence(ctx context.Context, tx *sql.Tx, project string, x *scheduleOccurrence, key string) error {
	err := tx.QueryRowContext(ctx, `INSERT INTO schedule_occurrences(project_id,id,schedule_id,requested_by,trigger_kind,scheduled_at,skipped_through,request_key,state,workflow_run_id,reason,blocked_reason)
VALUES($1,$2,$3,$4,$5,$6,$7,NULLIF($8,''),$9,NULLIF($10,''),$11,$12) RETURNING created_at,updated_at`, project, x.ID, x.ScheduleID,
		x.RequestedBy, x.Trigger, x.ScheduledAt, x.SkippedThrough, key, x.State, x.WorkflowRunID, x.Reason, x.BlockedReason).Scan(&x.CreatedAt, &x.UpdatedAt)
	if err != nil {
		return err
	}
	return audit(ctx, tx, project, x.RequestedBy, "schedule."+x.Trigger+"."+x.State, x.ID)
}

func (s *Server) RunSchedules(ctx context.Context) {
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

func (s *Server) pollSchedules(ctx context.Context) error {
	rows, err := s.DB.QueryContext(ctx, `SELECT project_id,id FROM project_schedules
WHERE state='active' AND next_run_at<=clock_timestamp() ORDER BY next_run_at,project_id,id LIMIT 200`)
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
		if err := s.executeDueSchedule(ctx, row[0], row[1], time.Time{}); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

func (s *Server) executeDueSchedule(ctx context.Context, project, id string, now time.Time) error {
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
	calendar, err := newScheduleCalendar(schedule.Kind, schedule.Timezone, schedule.LocalStart)
	if err != nil {
		return err
	}
	decision := calendar.due(*schedule.NextRunAt, now, schedule.MissedPolicy)
	if !decision.skippedThrough.IsZero() {
		x := scheduledOccurrence(schedule, *schedule.NextRunAt)
		x.State, x.SkippedThrough, x.Reason = "skipped", &decision.skippedThrough, "按错过策略合并跳过该时间段"
		if _, err := saveScheduledSlot(ctx, tx, schedule, &x); err != nil {
			return err
		}
	}
	state := "active"
	if !decision.eligible.IsZero() {
		x := scheduledOccurrence(schedule, decision.eligible)
		stateFound, err := saveScheduledSlot(ctx, tx, schedule, &x)
		if err != nil {
			return err
		}
		if stateFound == "blocked" {
			state = "paused"
		}
	}
	var next *time.Time
	if decision.next.IsZero() {
		state = "completed"
	} else {
		next = &decision.next
	}
	if _, err := tx.ExecContext(ctx, `UPDATE project_schedules SET state=$3,next_run_at=$4,updated_at=clock_timestamp() WHERE project_id=$1 AND id=$2`, project, id, state, next); err != nil {
		return err
	}
	return tx.Commit()
}

func scheduledOccurrence(schedule scheduleRecord, at time.Time) scheduleOccurrence {
	return scheduleOccurrence{ID: uid(), ScheduleID: schedule.ID, RequestedBy: schedule.OwnerID, Trigger: "scheduled", ScheduledAt: &at}
}

func saveScheduledSlot(ctx context.Context, tx *sql.Tx, schedule scheduleRecord, x *scheduleOccurrence) (string, error) {
	var existing string
	err := tx.QueryRowContext(ctx, `SELECT state FROM schedule_occurrences WHERE project_id=$1 AND schedule_id=$2 AND scheduled_at=$3`, schedule.ProjectID, schedule.ID, x.ScheduledAt).Scan(&existing)
	if err == nil {
		return existing, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if x.State != "skipped" {
		if err := launchScheduleOccurrence(ctx, tx, schedule, x); err != nil {
			return "", err
		}
	}
	return x.State, insertScheduleOccurrence(ctx, tx, schedule.ProjectID, x, "")
}
