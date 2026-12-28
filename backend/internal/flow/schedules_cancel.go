package flow

import (
	"context"
	"hiops/internal/iam/perm"
	"net/http"

	"hiops/internal/audit"
	"hiops/internal/httpx"
)

func scheduleCancelled() error { return httpx.ReleaseConflict("定时任务已取消") }

func (s *Service) cancelSchedule(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, perm.LevelOperate)
	if !ok {
		return
	}
	result, err := s.CancelSchedule(r.Context(), r.PathValue("environment"), r.PathValue("schedule"), actor.ID)
	if err != nil {
		httpx.StoreError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, result)
}

// CancelSchedule stops all later triggers. Runs it already started go on, and
// cancelling twice returns the cancelled schedule. A finished once schedule
// can be cancelled too, which only takes it off the list.
func (s *Service) CancelSchedule(ctx context.Context, project, id, actor string) (ScheduleRecord, error) {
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
		return schedule, tx.Commit()
	}
	err = tx.QueryRowContext(ctx, `UPDATE flow_schedules SET state='cancelled',next_run_at=NULL,updated_at=clock_timestamp()
WHERE environment_id=$1 AND id=$2 RETURNING updated_at`, project, id).Scan(&schedule.UpdatedAt)
	if err != nil {
		return schedule, err
	}
	schedule.State, schedule.NextRunAt = "cancelled", nil
	if err := audit.Record(ctx, tx, project, actor, "schedule.cancel", id); err != nil {
		return schedule, err
	}
	return schedule, tx.Commit()
}
