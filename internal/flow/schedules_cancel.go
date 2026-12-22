package flow

import (
	"context"
	"net/http"

	"hiops/internal/audit"
	"hiops/internal/httpx"
)

// ScheduleCancelSchema lets a schedule end for good (页面设计 7.14 “取消”).
// A cancelled schedule keeps its trigger history, the runs it started and its
// notification bindings, so runs still in flight report as before. It leaves
// the list, and its name can be used by a new schedule. The constraint names
// come from v11; the v140 table rename kept them (see WeeklyScheduleSchema).
const ScheduleCancelSchema = `
ALTER TABLE flow_schedules
 DROP CONSTRAINT project_schedules_state_check,
 ADD CONSTRAINT project_schedules_state_check CHECK (state IN ('active','paused','completed','cancelled')),
 DROP CONSTRAINT project_schedules_check,
 ADD CONSTRAINT project_schedules_check CHECK ((state IN ('completed','cancelled')) = (next_run_at IS NULL)),
 DROP CONSTRAINT IF EXISTS project_schedules_project_id_name_key;
CREATE UNIQUE INDEX IF NOT EXISTS flow_schedules_live_name ON flow_schedules(project_id,name) WHERE state<>'cancelled';
`

// ScheduleLineageSchema ties an edited schedule to the one it replaced. An edit
// cancels the old schedule and creates a new one (R-08), so each new one gets a
// row here with the first schedule's id as lineage_id. The overlap guard (R-09)
// looks at runs of the whole lineage, so a run the old schedule started and that
// is still going also holds back the new schedule. A schedule with no row was
// never edited and counts as its own lineage. The rows live beside
// flow_schedules so its frozen definitions and history stay as they were.
const ScheduleLineageSchema = `
CREATE TABLE IF NOT EXISTS flow_schedule_lineage (
 project_id text NOT NULL, schedule_id text NOT NULL, lineage_id text NOT NULL,
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY(project_id,schedule_id),
 FOREIGN KEY(project_id,schedule_id) REFERENCES flow_schedules(project_id,id)
);
CREATE INDEX IF NOT EXISTS flow_schedule_lineage_root ON flow_schedule_lineage(project_id,lineage_id);
`

func scheduleCancelled() error { return httpx.ReleaseConflict("定时任务已取消") }

func (s *Service) cancelSchedule(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	result, err := s.CancelSchedule(r.Context(), r.PathValue("project"), r.PathValue("schedule"), actor.ID)
	if err != nil {
		httpx.InventoryError(w, err)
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
WHERE project_id=$1 AND id=$2 RETURNING updated_at`, project, id).Scan(&schedule.UpdatedAt)
	if err != nil {
		return schedule, err
	}
	schedule.State, schedule.NextRunAt = "cancelled", nil
	if err := audit.Record(ctx, tx, project, actor, "schedule.cancel", id); err != nil {
		return schedule, err
	}
	return schedule, tx.Commit()
}
