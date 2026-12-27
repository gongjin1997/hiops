package execution

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/lib/pq"
)

// Collect the blocked steps in dependency order. Updating the locked
// in-memory state as we go lets another pending step see its cancelled
// parent, and prevents duplicate cancellations at a join.
type dependencyStops struct {
	steps, reasons, targets pq.StringArray
}

func (d *dependencyStops) add(st, dep *Step, now time.Time) {
	name := strings.TrimSpace(dep.Name)
	if name == "" {
		name = dep.StepKey
	}
	cause := "失败"
	if dep.Status == StatusCancelled {
		cause = "已取消"
	}
	reason := fmt.Sprintf("前置步骤『%s』%s，未执行", name, cause)
	d.steps = append(d.steps, st.ID)
	d.reasons = append(d.reasons, reason)
	st.Status, st.ErrorMessage, st.FinishedAt = StatusCancelled, reason, &now
	for i := range st.Targets {
		t := &st.Targets[i]
		if t.Status != StatusPending {
			continue
		}
		t.Status, t.ErrorMessage, t.FinishedAt = StatusCancelled, reason, &now
		d.targets = append(d.targets, t.ID)
	}
}

// Only pending work can be cancelled by a failed prerequisite. Preserve
// any completed targets from an earlier attempt of a partially retried step.
func (d *dependencyStops) writeTx(ctx context.Context, tx *sql.Tx, runID, envID string, now time.Time) error {
	if len(d.steps) == 0 {
		return nil
	}
	var steps, targets, events int
	err := tx.QueryRowContext(ctx, `WITH stopped AS (
 UPDATE exec_steps s SET status='cancelled',error_message=c.reason,finished_at=$4,updated_at=$4
 FROM unnest($2::text[],$3::text[]) WITH ORDINALITY AS c(id,reason,ord)
 WHERE s.id=c.id AND s.run_id=$1 AND s.status='pending'
 RETURNING s.id,c.reason,c.ord
 ), closed AS (
 UPDATE exec_targets t SET status='cancelled',error_message=s.reason,finished_at=$4,updated_at=$4
 FROM stopped s WHERE t.step_id=s.id AND t.run_id=$1 AND t.status='pending'
 RETURNING 1
 ), logged AS (
 INSERT INTO exec_events(run_id,environment_id,step_id,target_id,event_type,status,message,payload_json)
 SELECT $1,$5,id,'','step.cancelled','cancelled',reason,'{}'::jsonb FROM stopped ORDER BY ord
 RETURNING 1
 ) SELECT (SELECT count(*) FROM stopped),(SELECT count(*) FROM closed),(SELECT count(*) FROM logged)`,
		runID, d.steps, d.reasons, now, envID).Scan(&steps, &targets, &events)
	if err != nil {
		return err
	}
	if steps != len(d.steps) || targets != len(d.targets) || events != len(d.steps) {
		return errors.New("未能完整登记受阻步骤、目标和事件")
	}
	return nil
}
