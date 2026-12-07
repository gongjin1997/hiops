package platform

import (
	"context"
	"database/sql"
	"errors"
)

func registerEngineeringSingleSchedule(ctx context.Context, tx *sql.Tx, project, selected, actor string) error {
	_, err := tx.ExecContext(ctx, `WITH registered AS (
 INSERT INTO legacy_deploy_schedule(project_id,run_type)
 SELECT $1::text,'runSingle' WHERE EXISTS (
   SELECT 1 FROM legacy_deploy_service_log l WHERE l.project_id=$1::text AND l.id<>$2::text
   AND l.stage IN ('deploy','start','test') AND l.status IN ('create','run','running'))
 ON CONFLICT(project_id) DO NOTHING RETURNING project_id)
 INSERT INTO liveops_engineering_schedules(project,actor)
 SELECT project_id,$3 FROM registered
 ON CONFLICT(project) DO UPDATE SET actor=EXCLUDED.actor,registered=clock_timestamp()`, project, selected, actor)
	return err
}

func (s *Server) refreshEngineeringSingleHistory(ctx context.Context) (bool, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT l.id,q.actor,l.status
 FROM legacy_deploy_schedule e JOIN liveops_engineering_schedules q ON e.project_id=q.project
 JOIN legacy_deploy_service_log l ON l.project_id=q.project
 WHERE e.run_type='runSingle' AND l.stage IN ('deploy','start','test') AND l.status IN ('create','run','running')
 AND NOT EXISTS(SELECT 1 FROM liveops_engineering_items i JOIN liveops_engineering_runs r ON r.id=i.run_id
   WHERE i.service=l.id AND r.ended IS NULL)
 ORDER BY q.registered,l.batch_id,l.id`)
	if err != nil {
		return false, err
	}
	type entry struct{ id, actor, state string }
	var candidates []entry
	for rows.Next() {
		var candidate entry
		if err = rows.Scan(&candidate.id, &candidate.actor, &candidate.state); err != nil {
			rows.Close()
			return false, err
		}
		candidates = append(candidates, candidate)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return false, err
	}
	if err = rows.Close(); err != nil {
		return false, err
	}
	advanced := false
	for _, candidate := range candidates {
		_, err = s.refreshEngineeringServiceMode(ctx, candidate.id, candidate.actor, true, false)
		if err != nil {
			if ctx.Err() != nil {
				return advanced, ctx.Err()
			}
			continue
		}
		var state string
		var active bool
		err = s.DB.QueryRowContext(ctx, `SELECT status,EXISTS(SELECT 1 FROM liveops_engineering_items i JOIN liveops_engineering_runs r ON r.id=i.run_id
 WHERE i.service=l.id AND r.ended IS NULL) FROM legacy_deploy_service_log l WHERE id=$1`, candidate.id).Scan(&state, &active)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return advanced, err
		}
		advanced = advanced || state != candidate.state || active
	}
	_, err = s.DB.ExecContext(ctx, `WITH completed AS (
 DELETE FROM legacy_deploy_schedule e WHERE run_type='runSingle'
 AND NOT EXISTS(SELECT 1 FROM legacy_deploy_service_log l WHERE l.project_id=e.project_id AND l.status IN ('create','run','running'))
 RETURNING project_id)
 DELETE FROM liveops_engineering_schedules q USING completed c WHERE q.project=c.project_id`)
	return advanced, err
}
