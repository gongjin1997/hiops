package execution

import (
	"context"
	"database/sql"

	"github.com/lib/pq"
)

// GetRunHeader reads only the scoped execution row for callers that need
// its origin and inputs, without materializing steps, targets or attempts.
func (s *Service) GetRunHeader(ctx context.Context, envID, runID string) (Run, error) {
	return scanRun(s.DB.QueryRowContext(ctx, `SELECT `+runColumns+` FROM exec_runs WHERE id=$1 AND environment_id=$2`, runID, envID))
}

// GetRun loads a complete execution run with steps, targets, and attempts.
func (s *Service) GetRun(ctx context.Context, envID, runID string) (Run, error) {
	return s.readRun(ctx, envID, runID, runWithHistory)
}

// GetRunProgress returns a consistent server-side observation of current
// steps, attempt counters and receipts for polling and command validation.
// Like GetRunProgressTx it keeps full history for an unconfirmed run.
func (s *Service) GetRunProgress(ctx context.Context, envID, runID string) (Run, error) {
	return s.readRun(ctx, envID, runID, runWithTargets)
}

func (s *Service) readRun(ctx context.Context, envID, runID string, depth runReadDepth) (Run, error) {
	// The header, steps, targets and attempts are separate queries. A
	// concurrent transition must be visible to all of them or none of them.
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return Run{}, err
	}
	defer tx.Rollback()
	return s.readScopedRunTx(ctx, tx, envID, runID, depth)
}

// GetRunTx loads a complete execution run using an existing transaction so callers
// holding workflow row locks read the fresh committed run state on the same connection.
func (s *Service) GetRunTx(ctx context.Context, tx *sql.Tx, envID, runID string) (Run, error) {
	return s.readScopedRunTx(ctx, tx, envID, runID, runWithHistory)
}

// GetRunProgressTx reads current steps and targets for polling. Full
// attempt history is only needed for an unconfirmed run: a caller may
// still need to verify a live receipt before reporting failure.
func (s *Service) GetRunProgressTx(ctx context.Context, tx *sql.Tx, envID, runID string) (Run, error) {
	return s.readScopedRunTx(ctx, tx, envID, runID, runWithTargets)
}

func (s *Service) readScopedRunTx(ctx context.Context, tx *sql.Tx, envID, runID string, depth runReadDepth) (Run, error) {
	run, err := s.loadRunTx(ctx, tx, runID, runHeader)
	if err != nil {
		return Run{}, err
	}
	if envID != "" && run.EnvID != envID {
		return Run{}, sql.ErrNoRows
	}
	if run.Status == StatusUnconfirmed {
		depth = runWithHistory
	}
	return loadRunDetailsTx(ctx, tx, run, depth)
}

type runReadDepth uint8

const (
	runHeader runReadDepth = iota
	runWithTargets
	runWithHistory
)

func (s *Service) loadRunTx(ctx context.Context, tx *sql.Tx, runID string, depth runReadDepth) (Run, error) {
	run, err := scanRun(tx.QueryRowContext(ctx, `SELECT `+runColumns+` FROM exec_runs WHERE id=$1`, runID))
	if err != nil || depth == runHeader {
		return run, err
	}
	return loadRunDetailsTx(ctx, tx, run, depth)
}

// GetRunsTx loads a page of complete executions from the caller's snapshot.
// Unavailable and out-of-scope IDs never enter the child queries.
func (s *Service) GetRunsTx(ctx context.Context, tx *sql.Tx, envID string, runIDs []string) (map[string]*Run, error) {
	runs := make(map[string]*Run, len(runIDs))
	if len(runIDs) == 0 {
		return runs, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT `+runColumns+` FROM exec_runs WHERE id=ANY($1) AND environment_id=$2`, pq.StringArray(runIDs), envID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := make(pq.StringArray, 0, len(runIDs))
	for rows.Next() {
		run, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		runs[run.ID] = &run
		ids = append(ids, run.ID)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return runs, nil
	}
	steps, err := readRunStepsTx(ctx, tx, ids, runWithHistory)
	if err != nil {
		return nil, err
	}
	for i := range steps {
		run := runs[steps[i].RunID]
		run.Steps = append(run.Steps, steps[i])
	}
	return runs, nil
}

func loadRunDetailsTx(ctx context.Context, tx *sql.Tx, run Run, depth runReadDepth) (Run, error) {
	steps, err := readRunStepsTx(ctx, tx, pq.StringArray{run.ID}, depth)
	if err != nil {
		return Run{}, err
	}
	run.Steps = steps
	return run, nil
}

func readRunStepsTx(ctx context.Context, tx *sql.Tx, ids pq.StringArray, depth runReadDepth) ([]Step, error) {
	match := "run_id=ANY($1)"
	var arg any = ids
	if len(ids) == 1 {
		match = "run_id=$1"
		arg = ids[0]
	}
	stepRows, err := tx.QueryContext(ctx, `SELECT `+stepColumns+`
FROM exec_steps WHERE `+match+` ORDER BY position ASC, id ASC`, arg)
	if err != nil {
		return nil, err
	}
	steps, err := scanSteps(stepRows)
	if err != nil {
		return nil, err
	}

	tgtRows, err := tx.QueryContext(ctx, `SELECT `+targetColumns+`
FROM exec_targets WHERE `+match+` ORDER BY batch_index ASC, ordinal ASC, id ASC`, arg)
	if err != nil {
		return nil, err
	}
	var targetStepIdx map[string][2]int
	if depth == runWithHistory {
		targetStepIdx = make(map[string][2]int)
	}
	if err := scanTargets(tgtRows, steps, targetStepIdx); err != nil {
		return nil, err
	}

	if len(targetStepIdx) == 0 {
		return steps, nil
	}

	// Attempts are indexed by target, not by run. Use the run's indexed
	// targets to avoid scanning unrelated history on every detail read.
	attRows, err := tx.QueryContext(ctx, `SELECT
 id, run_id, step_id, target_id, attempt_no, idempotency_key, status, external_ref, message, output_json, started_at, finished_at
FROM exec_attempts WHERE `+match+`
 AND target_id IN (SELECT id FROM exec_targets WHERE `+match+` AND attempt_count>0)
ORDER BY attempt_no ASC`, arg)
	if err != nil {
		return nil, err
	}
	for attRows.Next() {
		var att Attempt
		var outRaw []byte
		var fAt sql.NullTime
		if err := attRows.Scan(
			&att.ID, &att.RunID, &att.StepID, &att.TargetID, &att.AttemptNo, &att.IdempotencyKey,
			&att.Status, &att.ExternalRef, &att.Message, &outRaw, &att.StartedAt, &fAt,
		); err != nil {
			attRows.Close()
			return nil, err
		}
		att.Output = outRaw
		if fAt.Valid {
			t := fAt.Time
			att.FinishedAt = &t
		}
		if pos, ok := targetStepIdx[att.TargetID]; ok && steps[pos[0]].RunID == att.RunID && steps[pos[0]].ID == att.StepID {
			steps[pos[0]].Targets[pos[1]].Attempts = append(steps[pos[0]].Targets[pos[1]].Attempts, att)
		}
	}
	if err := attRows.Close(); err != nil {
		return nil, err
	}
	return steps, attRows.Err()
}
