package execution

import (
	"database/sql"
	"encoding/json"
)

// Use the same database projections for freshly inserted rows and later
// reads. In both paths JSON, timestamps and defaults come from PostgreSQL.
const (
	runColumns = `id, environment_id, kind, name, service_name, source_ref, parent_run_id,
 actor, actor_type, status, policy_json, inputs_json, summary_json,
 error_message, error_count, manual_reason, idempotency_key,
 deadline, created_at, started_at, finished_at, updated_at`
	stepColumns = `id, run_id, step_key, name, executor_type, position, depends_on, input_json, policy_json,
 status, summary_json, error_message, started_at, finished_at, updated_at`
	targetColumns = `id, run_id, step_id, target_kind, target_key, service_name, batch_index, ordinal,
 status, attempt_count, max_attempts, external_ref, receipt_json, output_json,
 error_message, next_retry_at, deadline, started_at, finished_at, updated_at`
)

func scanRun(row interface{ Scan(...any) error }) (Run, error) {
	var run Run
	var policyRaw, inputsRaw, summaryRaw []byte
	var deadline, startedAt, finishedAt sql.NullTime
	err := row.Scan(
		&run.ID, &run.EnvID, &run.Kind, &run.Name, &run.ServiceName, &run.SourceRef, &run.ParentRunID,
		&run.Actor, &run.ActorType, &run.Status, &policyRaw, &inputsRaw, &summaryRaw,
		&run.ErrorMessage, &run.ErrorCount, &run.ManualReason, &run.IdempotencyKey,
		&deadline, &run.CreatedAt, &startedAt, &finishedAt, &run.UpdatedAt,
	)
	if err != nil {
		return Run{}, err
	}
	_ = json.Unmarshal(policyRaw, &run.Policy)
	run.Inputs = inputsRaw
	run.Summary = summaryRaw
	if deadline.Valid {
		t := deadline.Time
		run.Deadline = &t
	}
	if startedAt.Valid {
		t := startedAt.Time
		run.StartedAt = &t
	}
	if finishedAt.Valid {
		t := finishedAt.Time
		run.FinishedAt = &t
	}
	return run, nil
}

func scanSteps(rows *sql.Rows) ([]Step, error) {
	defer rows.Close()
	var steps []Step
	for rows.Next() {
		var st Step
		var depsRaw, inRaw, polRaw, sumRaw []byte
		var sAt, fAt sql.NullTime
		if err := rows.Scan(
			&st.ID, &st.RunID, &st.StepKey, &st.Name, &st.ExecutorType, &st.Position, &depsRaw, &inRaw, &polRaw,
			&st.Status, &sumRaw, &st.ErrorMessage, &sAt, &fAt, &st.UpdatedAt,
		); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(depsRaw, &st.DependsOn); err != nil {
			return nil, err
		}
		st.DependsOn = dependencyKeys(st.DependsOn)
		st.Input = inRaw
		_ = json.Unmarshal(polRaw, &st.Policy)
		st.Summary = sumRaw
		if sAt.Valid {
			t := sAt.Time
			st.StartedAt = &t
		}
		if fAt.Valid {
			t := fAt.Time
			st.FinishedAt = &t
		}
		steps = append(steps, st)
	}
	return steps, rows.Err()
}

// Attempt numbers never reset, even for a manual retry. A target with zero
// reservations has no attempt history and needs no index entry.
func scanTargets(rows *sql.Rows, steps []Step, attemptIndex map[string][2]int) error {
	defer rows.Close()
	stepIndex := make(map[string]int, len(steps))
	for i := range steps {
		stepIndex[steps[i].ID] = i
	}
	for rows.Next() {
		var tgt Target
		var recRaw, outRaw []byte
		var nr, dl, sAt, fAt sql.NullTime
		if err := rows.Scan(
			&tgt.ID, &tgt.RunID, &tgt.StepID, &tgt.TargetKind, &tgt.TargetKey, &tgt.ServiceName, &tgt.BatchIndex, &tgt.Ordinal,
			&tgt.Status, &tgt.AttemptCount, &tgt.MaxAttempts, &tgt.ExternalRef, &recRaw, &outRaw,
			&tgt.ErrorMessage, &nr, &dl, &sAt, &fAt, &tgt.UpdatedAt,
		); err != nil {
			return err
		}
		tgt.Receipt = recRaw
		tgt.Output = outRaw
		if nr.Valid {
			t := nr.Time
			tgt.NextRetryAt = &t
		}
		if dl.Valid {
			t := dl.Time
			tgt.Deadline = &t
		}
		if sAt.Valid {
			t := sAt.Time
			tgt.StartedAt = &t
		}
		if fAt.Valid {
			t := fAt.Time
			tgt.FinishedAt = &t
		}
		if sIdx, ok := stepIndex[tgt.StepID]; ok && steps[sIdx].RunID == tgt.RunID {
			tIdx := len(steps[sIdx].Targets)
			steps[sIdx].Targets = append(steps[sIdx].Targets, tgt)
			if attemptIndex != nil && tgt.AttemptCount > 0 {
				attemptIndex[tgt.ID] = [2]int{sIdx, tIdx}
			}
		}
	}
	return rows.Err()
}
