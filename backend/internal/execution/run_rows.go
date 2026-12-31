package execution

import (
	"database/sql"
	"encoding/json"
	"errors"
)

// Use the same database projections for freshly inserted rows and later
// reads. In both paths JSON, timestamps and defaults come from PostgreSQL.
const (
	runColumns = `id, environment_id, kind, name, service_name, source_ref, parent_run_id,
 actor, actor_type, status, policy_json, inputs_json, database_revisions, summary_json,
 error_message, error_count, manual_reason, idempotency_key,
 deadline, created_at, started_at, finished_at, updated_at`
	stepColumns = `id, run_id, step_key, name, executor_type, position, depends_on, input_json, policy_json,
 status, summary_json, error_message, started_at, finished_at, updated_at`
	targetColumns = `id, run_id, step_id, target_kind, target_key, service_name, batch_index, ordinal,
 status, attempt_count, max_attempts, external_ref, receipt_json, output_json,
 error_message, next_retry_at, deadline, started_at, finished_at, updated_at`
)

// policy_json 是非空 JSONB 对象。读取部分失败时不能用零值继续执行。
func decodePolicy(raw []byte, dest interface{ CheckFields(func(string, string)) }) error {
	// 每条记录都扫描到新的零值，空策略无需再反序列化。
	if string(raw) == "{}" {
		return nil
	}
	if len(raw) == 0 || raw[0] != '{' || json.Unmarshal(raw, dest) != nil {
		return errors.New("执行策略格式有误")
	}
	invalid := false
	dest.CheckFields(func(string, string) { invalid = true })
	if invalid {
		return errors.New("执行策略超出有效范围")
	}
	return nil
}

func scanRun(row interface{ Scan(...any) error }) (Run, error) {
	var run Run
	var policyRaw []byte
	err := row.Scan(
		&run.ID, &run.EnvID, &run.Kind, &run.Name, &run.ServiceName, &run.SourceRef, &run.ParentRunID,
		&run.Actor, &run.ActorType, &run.Status, &policyRaw, &run.Inputs, &run.DatabaseRevisions, &run.Summary,
		&run.ErrorMessage, &run.ErrorCount, &run.ManualReason, &run.IdempotencyKey,
		&run.Deadline, &run.CreatedAt, &run.StartedAt, &run.FinishedAt, &run.UpdatedAt,
	)
	if err != nil {
		return Run{}, err
	}
	if err := decodePolicy(policyRaw, &run.Policy); err != nil {
		return Run{}, err
	}
	return run, nil
}

func scanSteps(rows *sql.Rows) ([]Step, error) {
	defer rows.Close()
	var steps []Step
	for rows.Next() {
		var st Step
		var depsRaw, polRaw []byte
		if err := rows.Scan(
			&st.ID, &st.RunID, &st.StepKey, &st.Name, &st.ExecutorType, &st.Position, &depsRaw, &st.Input, &polRaw,
			&st.Status, &st.Summary, &st.ErrorMessage, &st.StartedAt, &st.FinishedAt, &st.UpdatedAt,
		); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(depsRaw, &st.DependsOn); err != nil {
			return nil, err
		}
		if err := decodePolicy(polRaw, &st.Policy); err != nil {
			return nil, err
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
		if err := rows.Scan(
			&tgt.ID, &tgt.RunID, &tgt.StepID, &tgt.TargetKind, &tgt.TargetKey, &tgt.ServiceName, &tgt.BatchIndex, &tgt.Ordinal,
			&tgt.Status, &tgt.AttemptCount, &tgt.MaxAttempts, &tgt.ExternalRef, &tgt.Receipt, &tgt.Output,
			&tgt.ErrorMessage, &tgt.NextRetryAt, &tgt.Deadline, &tgt.StartedAt, &tgt.FinishedAt, &tgt.UpdatedAt,
		); err != nil {
			return err
		}
		tgt.ErrorReason = FailureReason(tgt.ErrorMessage)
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
