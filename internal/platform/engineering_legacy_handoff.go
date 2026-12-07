package platform

import (
	"context"
	"database/sql"
	"errors"
)

// The completed startup and the dependent test intent are written together.
// Dispatch takes the project lock in a fresh transaction, in the same order
// as other queue operations.
const historicalStageCandidates = `SELECT l.project_id,l.id,r.id,r.actor,l.app_id,coalesce(l.deploy_level,''),l.stage
 FROM legacy_deploy_service_log l
 JOIN liveops_engineering_items i ON i.service=l.id AND i.state='success'
 JOIN liveops_engineering_runs r ON r.id=i.run_id
   AND r.project=l.project_id AND r.state='success' AND r.ended IS NOT NULL
 WHERE l.status='create' AND (
  l.stage='test' AND r.stage='start' AND i.receipt->>'pendingTestFromStartup'=md5(l.start_result)
  OR l.stage='start' AND r.stage='deploy' AND i.receipt->>'pendingStartFromDeploy'=md5(l.deploy_result))
 AND NOT EXISTS(SELECT 1 FROM legacy_deploy_schedule e WHERE e.project_id=l.project_id AND e.run_type LIKE 'paused/%')
 AND NOT EXISTS(SELECT 1 FROM liveops_engineering_items active
   WHERE active.service=l.id AND active.state IN ('waiting','dispatch','watch','held'))`

func (s *Server) scheduleHistoricalFollowup(ctx context.Context) (bool, error) {
	var project, service, predecessor, actor, app, level, stage string
	err := s.DB.QueryRowContext(ctx, historicalStageCandidates+" ORDER BY r.ended,l.id LIMIT 1").
		Scan(&project, &service, &predecessor, &actor, &app, &level, &stage)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if err = lockEngineeringProject(ctx, tx, project); errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	// The predecessor and service must still match the durable intent under
	// lock. A manual resume, cancellation, or queue claim may have won.
	err = tx.QueryRowContext(ctx, historicalStageCandidates+" AND l.project_id=$1 AND l.id=$2 AND r.id=$3 FOR UPDATE OF l", project, service, predecessor).
		Scan(&project, &service, &predecessor, &actor, &app, &level, &stage)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if _, err = tx.ExecContext(ctx, "SAVEPOINT historical_followup"); err != nil {
		return false, err
	}
	history := engineeringHistory{project: project, stage: stage, app: app}
	_, err = s.queueEngineeringTx(ctx, tx, engineeringRunInput{
		project: project, stage: stage, level: level, kind: "single", services: []string{service}, imported: &history,
	}, actor)
	if err != nil {
		var denied *releaseError
		if !errors.As(err, &denied) {
			return false, err
		}
		if _, err = tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT historical_followup"); err != nil {
			return false, err
		}
		if err = writeEngineeringLog(ctx, tx, service, stage, "fail", denied.message, actor, nil); err != nil {
			return false, err
		}
	}
	if err = clearHistoricalFollowup(ctx, tx, service); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

func clearHistoricalFollowup(ctx context.Context, tx *sql.Tx, service string) error {
	_, err := tx.ExecContext(ctx, `UPDATE liveops_engineering_items
 SET receipt=receipt-'pendingTestFromStartup'-'pendingStartFromDeploy'
 WHERE service=$1 AND state='success' AND (receipt ? 'pendingTestFromStartup' OR receipt ? 'pendingStartFromDeploy')`, service)
	return err
}
