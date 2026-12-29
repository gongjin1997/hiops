package execution

import (
	"context"
	"database/sql"

	"hiops/internal/store"
)

const scopedRunSQL = `SELECT ` + runColumns + ` FROM exec_runs WHERE id=$1 AND environment_id=$2`

// GetRunHeader reads only the scoped execution row for callers that need
// its origin and inputs, without materializing steps, targets or attempts.
func (s *Service) GetRunHeader(ctx context.Context, envID, runID string) (Run, error) {
	return scanRun(s.DB.QueryRowContext(ctx, scopedRunSQL, runID, envID))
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

func (s *Service) readRun(ctx context.Context, envID, runID string, depth runReadDepth) (run Run, err error) {
	err = store.ReadSnapshot(ctx, s.DB, func(tx *sql.Tx) error {
		run, err = s.readScopedRunTx(ctx, tx, envID, runID, depth)
		return err
	})
	return run, err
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
	run, err := scanRun(tx.QueryRowContext(ctx, scopedRunSQL, runID, envID))
	if err != nil {
		return Run{}, err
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

func loadRunDetailsTx(ctx context.Context, tx *sql.Tx, run Run, depth runReadDepth) (Run, error) {
	steps, err := readRunStepsTx(ctx, tx, run.ID, depth)
	if err != nil {
		return Run{}, err
	}
	run.Steps = steps
	return run, nil
}

func readRunStepsTx(ctx context.Context, tx *sql.Tx, runID string, depth runReadDepth) ([]Step, error) {
	stepRows, err := tx.QueryContext(ctx, `SELECT `+stepColumns+`
FROM exec_steps WHERE run_id=$1 ORDER BY position ASC, id ASC`, runID)
	if err != nil {
		return nil, err
	}
	steps, err := scanSteps(stepRows)
	if err != nil {
		return nil, err
	}

	tgtRows, err := tx.QueryContext(ctx, `SELECT `+targetColumns+`
FROM exec_targets WHERE run_id=$1 ORDER BY batch_index ASC, ordinal ASC, id ASC`, runID)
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
	err = store.EachRow(ctx, tx, func(row *sql.Rows) error {
		var att Attempt
		if err := row.Scan(
			&att.ID, &att.RunID, &att.StepID, &att.TargetID, &att.AttemptNo, &att.IdempotencyKey,
			&att.Status, &att.ExternalRef, &att.Message, &att.Output, &att.StartedAt, &att.FinishedAt,
		); err != nil {
			return err
		}
		if pos, ok := targetStepIdx[att.TargetID]; ok && steps[pos[0]].RunID == att.RunID && steps[pos[0]].ID == att.StepID {
			target := &steps[pos[0]].Targets[pos[1]]
			target.Attempts = append(target.Attempts, att)
		}
		return nil
	}, `SELECT
 id, run_id, step_id, target_id, attempt_no, idempotency_key, status, external_ref, message, output_json, started_at, finished_at
FROM exec_attempts WHERE run_id=$1
 AND target_id IN (SELECT id FROM exec_targets WHERE run_id=$1 AND attempt_count>0)
ORDER BY attempt_no ASC`, runID)
	return steps, err
}
