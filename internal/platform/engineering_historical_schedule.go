package platform

import (
	"context"
	"database/sql"
	"errors"
)

// refreshScheduledEngineeringHistory picks up imported, already-running
// services for explicitly enabled schedules. It only observes existing work.
func (s *Server) refreshScheduledEngineeringHistory(ctx context.Context) (bool, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT l.id,q.actor,l.status FROM legacy_deploy_service_log l
 JOIN liveops_engineering_schedules q ON q.project=l.project_id
 JOIN legacy_deploy_schedule e ON e.project_id=q.project AND e.run_type='runBatch'
 WHERE l.status IN ('run','running') AND (
   l.stage='deploy' AND coalesce(nullif(l.callback_parameter,''),'{}')<>'{}'
   OR l.stage='start' AND coalesce(nullif(l.start_result,''),'{}')<>'{}'
   OR l.stage='test' AND coalesce(nullif(l.dialing_test,''),'{}')<>'{}')
 AND NOT EXISTS(SELECT 1 FROM liveops_engineering_items i JOIN liveops_engineering_runs r ON r.id=i.run_id
   WHERE i.service=l.id AND r.ended IS NULL)
 ORDER BY l.batch_id,l.id LIMIT 12`)
	if err != nil {
		return false, err
	}
	type entry struct{ id, actor, state string }
	pending := []entry{}
	for rows.Next() {
		var item entry
		if err = rows.Scan(&item.id, &item.actor, &item.state); err != nil {
			rows.Close()
			return false, err
		}
		pending = append(pending, item)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return false, err
	}
	if err = rows.Close(); err != nil {
		return false, err
	}
	advanced := false
	for _, item := range pending {
		if _, err = s.refreshEngineeringService(ctx, item.id, item.actor); err != nil {
			if ctx.Err() != nil {
				return advanced, ctx.Err()
			}
			// Unavailable providers or revoked actors do not block other
			// projects from reaching their own queue.
			continue
		}
		var state string
		err = s.DB.QueryRowContext(ctx, "SELECT status FROM legacy_deploy_service_log WHERE id=$1", item.id).Scan(&state)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return advanced, err
		}
		advanced = advanced || state != item.state
	}
	return advanced, nil
}
