package execution

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/lib/pq"

	"hiops/internal/store"
)

type preparedStep struct {
	id      string
	spec    StepSpec
	targets []preparedTarget
}

type preparedTarget struct {
	TargetSpec
	ordinal int
}

// validateDAG trims keys and ignores empty or repeated edges. Persist and
// schedule the same edges, including runs admitted before this normalization.
// Do not mutate a slice supplied by the caller.
func dependencyKeys(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	if len(in) == 1 && in[0] != "" && strings.TrimSpace(in[0]) == in[0] {
		return in
	}
	out := make([]string, 0, len(in))
	seen := make(map[string]bool, len(in))
	for _, raw := range in {
		key := strings.TrimSpace(raw)
		if key != "" && !seen[key] {
			seen[key] = true
			out = append(out, key)
		}
	}
	return out
}

// Resolve identity exactly once. The lock and the persisted target must refer
// to the same instance, including when an executor omits a key or service.
func prepareTargets(targets []TargetSpec, service string) []preparedTarget {
	seen := make(map[string]bool, len(targets))
	out := make([]preparedTarget, 0, len(targets))
	for i, target := range targets {
		target.Key = strings.TrimSpace(target.Key)
		if target.Key == "" {
			target.Key = fmt.Sprintf("target-%d", i)
		}
		if seen[target.Key] {
			continue
		}
		seen[target.Key] = true
		if target.Kind != TargetHost && target.Kind != TargetContainer {
			target.Kind = TargetExternal
		}
		target.ServiceName = strings.TrimSpace(target.ServiceName)
		if target.ServiceName == "" {
			target.ServiceName = service
		}
		// Duplicate keys do not change later ordinals or rollout boundaries.
		out = append(out, preparedTarget{TargetSpec: target, ordinal: i})
	}
	return out
}

// A fresh run has no attempts. Build its response from INSERT RETURNING,
// without rescanning the three ledgers or querying the empty attempt table.
func insertRunTx(ctx context.Context, tx *sql.Tx, runID string, req CreateRunRequest, prepared []preparedStep) (Run, error) {
	policyJSON, _ := json.Marshal(req.Policy)
	var deadline any
	if req.Policy.OverallTimeoutSeconds > 0 {
		t := time.Now().UTC().Add(time.Duration(req.Policy.OverallTimeoutSeconds) * time.Second)
		deadline = t
	}
	run, err := scanRun(tx.QueryRowContext(ctx, `INSERT INTO exec_runs(
 id, env_id, kind, name, service_name, source_ref, parent_run_id,
 actor, actor_type, status, policy_json, inputs_json, idempotency_key, deadline, due
) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,now()) RETURNING `+runColumns,
		runID, req.EnvID, req.Kind, req.Name, req.ServiceName, req.SourceRef, req.ParentRunID,
		req.Actor, req.ActorType, StatusPending, policyJSON, defaultJSON(req.Inputs, "{}"), req.IdempotencyKey, deadline,
	))
	if err != nil {
		return Run{}, err
	}

	stepRows, err := insertStepsTx(ctx, tx, runID, prepared)
	if err != nil {
		return Run{}, err
	}
	run.Steps, err = scanSteps(stepRows)
	if err != nil {
		return Run{}, err
	}
	if len(run.Steps) != len(prepared) {
		return Run{}, fmt.Errorf("execution admission: wrote %d of %d steps", len(run.Steps), len(prepared))
	}

	// RETURNING has no ordering guarantee. Restore the same per-step order
	// as loadRunTx before returning the run to its caller.
	slices.SortFunc(run.Steps, func(a, b Step) int { return cmp.Compare(a.Position, b.Position) })
	for i, st := range run.Steps {
		if st.ID != prepared[i].id || st.Position != i {
			return Run{}, fmt.Errorf("execution admission: unexpected step at position %d", i)
		}
		run.Steps[i].Targets = make([]Target, 0, len(prepared[i].targets))
	}
	targetRows, err := insertTargetsTx(ctx, tx, runID, prepared)
	if err != nil {
		return Run{}, err
	}
	if err := scanTargets(targetRows, run.Steps, nil); err != nil {
		return Run{}, err
	}
	for i, st := range run.Steps {
		if len(st.Targets) != len(prepared[i].targets) {
			return Run{}, fmt.Errorf("execution admission: wrote %d of %d targets for step %d", len(st.Targets), len(prepared[i].targets), i)
		}
		slices.SortFunc(st.Targets, func(a, b Target) int { return cmp.Compare(a.Ordinal, b.Ordinal) })
	}

	if err := appendEventTx(ctx, tx, runID, req.EnvID, "", "", "run.created", StatusPending, "执行任务已受理", nil); err != nil {
		return Run{}, err
	}
	return run, nil
}

// PostgreSQL arrays preserve JSON null, large numbers and literal text keys.
// Keep a fixed number of bind parameters regardless of step and target count.
func insertStepsTx(ctx context.Context, tx *sql.Tx, runID string, steps []preparedStep) (*sql.Rows, error) {
	n := len(steps)
	ids, keys := make(pq.StringArray, n), make(pq.StringArray, n)
	names, executors := make(pq.StringArray, n), make(pq.StringArray, n)
	dependencies, inputs, policies := make(pq.StringArray, n), make(pq.StringArray, n), make(pq.StringArray, n)
	for i, step := range steps {
		spec := step.spec
		depsJSON, err := json.Marshal(dependencyKeys(spec.DependsOn))
		if err != nil {
			return nil, err
		}
		policy, err := json.Marshal(spec.Policy)
		if err != nil {
			return nil, err
		}
		ids[i], keys[i], names[i], executors[i] = step.id, spec.Key, spec.Name, spec.ExecutorType
		dependencies[i], inputs[i], policies[i] = string(depsJSON), string(defaultJSON(spec.Input, "{}")), string(policy)
	}
	const insert = `INSERT INTO exec_steps(
 id, run_id, step_key, name, executor_type, position, depends_on, input_json, policy_json, status) `
	if n == 1 {
		return tx.QueryContext(ctx, insert+`VALUES ($1,$2,$3,$4,$5,0,$6,$7,$8,$9) RETURNING `+stepColumns,
			ids[0], runID, keys[0], names[0], executors[0], dependencies[0], inputs[0], policies[0], StatusPending)
	}
	return tx.QueryContext(ctx, insert+`
 SELECT id,$1,step_key,name,executor_type,ord-1,deps,inputs,policy,$2
 FROM unnest($3::text[],$4::text[],$5::text[],$6::text[],$7::jsonb[],$8::jsonb[],$9::jsonb[])
 WITH ORDINALITY AS s(id,step_key,name,executor_type,deps,inputs,policy,ord) RETURNING `+stepColumns,
		runID, StatusPending, ids, keys, names, executors, dependencies, inputs, policies)
}

func insertTargetsTx(ctx context.Context, tx *sql.Tx, runID string, steps []preparedStep) (*sql.Rows, error) {
	n := 0
	for _, step := range steps {
		n += len(step.targets)
	}
	ids, stepIDs := make(pq.StringArray, n), make(pq.StringArray, n)
	kinds, keys, services := make(pq.StringArray, n), make(pq.StringArray, n), make(pq.StringArray, n)
	batches, ordinals, limits := make(pq.Int64Array, n), make(pq.Int64Array, n), make(pq.Int64Array, n)
	i := 0
	for _, step := range steps {
		batchSize := step.spec.Policy.BatchSize
		maxAttempts := max(1, 1+step.spec.Policy.RetryCount)
		for _, target := range step.targets {
			ids[i], stepIDs[i] = store.UID(), step.id
			kinds[i], keys[i], services[i] = target.Kind, target.Key, target.ServiceName
			if batchSize > 0 {
				batches[i] = int64(target.ordinal / batchSize)
			}
			ordinals[i], limits[i] = int64(target.ordinal), int64(maxAttempts)
			i++
		}
	}
	const insert = `INSERT INTO exec_targets(
 id, run_id, step_id, target_kind, target_key, service_name, batch_index, ordinal, status, max_attempts) `
	if n == 1 {
		return tx.QueryContext(ctx, insert+`VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) RETURNING `+targetColumns,
			ids[0], runID, stepIDs[0], kinds[0], keys[0], services[0], batches[0], ordinals[0], StatusPending, limits[0])
	}
	return tx.QueryContext(ctx, insert+`
 SELECT id,$1,step_id,kind,key,service,batch,ord,$2,attempts
 FROM unnest($3::text[],$4::text[],$5::text[],$6::text[],$7::text[],$8::int[],$9::int[],$10::int[])
 AS t(id,step_id,kind,key,service,batch,ord,attempts) RETURNING `+targetColumns,
		runID, StatusPending, ids, stepIDs, kinds, keys, services, batches, ordinals, limits)
}
