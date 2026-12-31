package workflow

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/lib/pq"

	"hiops/internal/execution"
	"hiops/internal/store"
)

// ApplyTargetResultsTx shares the kernel's commit (B08). Keep lock order
// consistent with reconciliation and stop/retry: project, items, inventory.
func (s *Service) ApplyTargetResultsTx(ctx context.Context, tx *sql.Tx, run execution.Run, items []execution.TerminalTarget) error {
	if len(items) == 0 || run.SourceRef == "" {
		return nil
	}
	if run.Kind != execution.KindDeliveryVerify && run.Kind != execution.KindDeliveryPlan {
		return nil
	}
	if run.Kind == execution.KindDeliveryPlan && len(items) == 1 {
		it := items[0]
		if !ownsTarget(&run, it.Step, it.Target) {
			return nil
		}
		if !isHostPrerequisite(it.Step) {
			return s.applyOneReceiptTx(ctx, tx, run, planReceipt{it.Step, it.Target})
		}
	}
	proj, err := s.lockProjectRowTx(ctx, tx, run.EnvID, run.SourceRef)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if run.Kind == execution.KindDeliveryVerify {
		return verifyTargetResultsTx(ctx, tx, proj, run, items)
	}
	if proj.ExecutionRunID != run.ID || (proj.Status != StatusRunning && proj.Status != StatusFailed && proj.Status != StatusStopped) {
		return nil
	}
	// Preserve the order of staging failures relative to dependent targets.
	// For example, a cancelled script must not replace its transfer failure.
	var b receiptBatch
	var failures prerequisiteFailures
	for _, it := range items {
		step, tgt := it.Step, it.Target
		if !ownsTarget(&run, step, tgt) {
			continue
		}
		kind, key := planTarget(step, tgt)
		if kind == "" || key == "" {
			continue
		}
		if isHostPrerequisite(step) {
			if tgt.Status != execution.StatusFailed && tgt.Status != execution.StatusUnconfirmed {
				continue
			}
			if len(b.byKey) > 0 {
				if err := s.applyReceiptBatchTx(ctx, tx, proj, b); err != nil {
					return err
				}
				b = receiptBatch{}
			}
			failures.add(planReceipt{step, tgt}, kind, key)
			continue
		}
		if err := failures.flush(ctx, tx, proj); err != nil {
			return err
		}
		b.add(receiptKey{step.ID, kind, key}, planReceipt{step, tgt})
	}
	if err := failures.flush(ctx, tx, proj); err != nil {
		return err
	}
	return s.applyReceiptBatchTx(ctx, tx, proj, b)
}

func isHostPrerequisite(st *execution.Step) bool {
	return st.ExecutorType == "sendArtifact" && transferStep(st.StepKey) || st.ExecutorType == "script" && strings.HasPrefix(st.StepKey, preparationPrefix)
}

const hostPrerequisiteSQL = `((stage.executor_type='sendArtifact' AND starts_with(stage.step_key,'artsvc:'))
    OR (stage.executor_type='script' AND starts_with(stage.step_key,'` + preparationPrefix + `')))`

func transferStep(key string) bool {
	return strings.HasPrefix(key, "artsvc:")
}

// One target is the common callback path. Materialize the project before
// locking its item, then read the same project's frozen digest only for a
// successful install. This also avoids loading the full plan selection.
func (s *Service) applyOneReceiptTx(ctx context.Context, tx *sql.Tx, run execution.Run, r planReceipt) error {
	kind, key := planTarget(r.step, r.target)
	if kind == "" || key == "" {
		return nil
	}
	const query = `WITH owner AS MATERIALIZED (
 SELECT id AS pid,product,param_snapshot_id FROM delivery_v2_projects
 WHERE environment_id=$1 AND id=$2 AND execution_run_id=$3 AND status IN ('running','failed','stopped') FOR UPDATE
 ), matched AS MATERIALIZED (
 SELECT ` + receiptItemColumns + `,p.product,p.param_snapshot_id
 FROM delivery_v2_plan_items i JOIN owner p ON p.pid=i.project_id
 WHERE i.environment_id=$1 AND i.project_id=$2 AND i.execution_id=$3
 AND i.execution_step_id=$4 AND i.target_kind=$5 AND i.target_key=$6
 AND i.execution_status NOT IN ('succeeded','succeeded_with_warnings','failed','skipped','cancelled')
 ORDER BY i.id LIMIT 2 FOR UPDATE OF i
 )
 SELECT m.*, count(*) OVER (),
 CASE WHEN $7 AND count(*) OVER ()=1 AND m.action NOT IN ('skip','check','remove') AND m.param_snapshot_id<>''
 THEN (SELECT digest FROM delivery_v2_param_snapshots ps WHERE ps.id=m.param_snapshot_id
 AND ps.project_id=m.project_id AND btrim(ps.digest)<>'' FOR SHARE) END
 FROM matched m`
	proj := Project{DeliveryProjectItem: DeliveryProjectItem{ID: run.SourceRef, EnvID: run.EnvID}, ExecutionRunID: run.ID}
	var matches int
	var digest sql.NullString
	wantsDigest := r.target.Status == execution.StatusSucceeded || r.target.Status == execution.StatusSucceededWithWarnings
	it, err := scanReceiptItem(tx.QueryRowContext(ctx, query, proj.EnvID, proj.ID, run.ID, r.step.ID, kind, key, wantsDigest),
		&proj.Product, &proj.ParamSnapshotID, &matches, &digest)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if matches != 1 {
		return planWriteError()
	}
	if !r.matchesService(&it) {
		return nil
	}
	change := r.change(&it, r.target.Status, r.target.ErrorMessage)
	if change.needsParamDigest() && !digest.Valid {
		return paramsUnavailableError(sql.ErrNoRows)
	}
	return s.persistPlanChangesTx(ctx, tx, proj, []planChange{change}, true, digest.String)
}

// Bind each staging failure to the script that actually depends on that
// step. One run can stage several versions of the same service and host.
type prerequisiteFailures struct {
	steps, kinds, keys, states, messages, services pq.StringArray
	started, finished                              []*time.Time
	durations                                      pq.Int64Array
}

func (f *prerequisiteFailures) add(r planReceipt, kind, key string) {
	f.steps = append(f.steps, r.step.ID)
	f.kinds = append(f.kinds, kind)
	f.keys = append(f.keys, key)
	f.services = append(f.services, r.target.ServiceName)
	f.states = append(f.states, r.target.Status)
	f.messages = append(f.messages, r.failureMessage())
	f.started = append(f.started, r.target.StartedAt)
	f.finished = append(f.finished, r.target.FinishedAt)
	f.durations = append(f.durations, r.durationMS())
}

// Failed is terminal. Up to the first failure, each unconfirmed receipt
// replaces the last. Late callbacks for closed items are a normal no-op.
func (f *prerequisiteFailures) flush(ctx context.Context, tx *sql.Tx, proj Project) error {
	if len(f.steps) == 0 {
		return nil
	}
	var complete bool
	err := tx.QueryRowContext(ctx, `WITH candidates AS (
 SELECT i.id,t.state,t.msg,t.started,t.finished,t.duration,t.ord FROM delivery_v2_plan_items i
 JOIN unnest($4::text[],$5::text[],$6::text[],$7::text[],$8::text[],$9::timestamptz[],$10::timestamptz[],$11::bigint[],$12::text[])
  WITH ORDINALITY AS t(step,kind,ref,state,msg,started,finished,duration,service,ord)
 ON i.target_kind=t.kind AND i.target_key=t.ref AND i.service_name=t.service
 JOIN exec_steps stage ON stage.id=t.step AND stage.run_id=i.execution_id AND `+hostPrerequisiteSQL+`
 JOIN exec_steps script ON script.id=i.execution_step_id AND script.run_id=i.execution_id
  AND script.executor_type='script' AND script.depends_on ? stage.step_key
 WHERE i.environment_id=$1 AND i.project_id=$2 AND i.execution_id=$3
   AND i.execution_status NOT IN ('succeeded','succeeded_with_warnings','failed','skipped','cancelled')
 ORDER BY i.seq,i.id FOR UPDATE OF i
), selected AS (
 SELECT DISTINCT ON (id) id,state,msg,started,finished,duration FROM candidates
 ORDER BY id,(state='failed') DESC,CASE WHEN state='failed' THEN ord ELSE -ord END
), written AS (
 UPDATE delivery_v2_plan_items i SET execution_status=s.state,last_error=s.msg,
        started_at=coalesce(s.started,i.started_at),finished_at=s.finished,duration_ms=s.duration
 FROM selected s WHERE i.id=s.id RETURNING i.id
)
SELECT (SELECT count(*) FROM selected)=(SELECT count(*) FROM written)`,
		proj.EnvID, proj.ID, proj.ExecutionRunID, f.steps, f.kinds, f.keys, f.states, f.messages,
		pq.Array(f.started), pq.Array(f.finished), f.durations, f.services).Scan(&complete)
	if err != nil {
		return err
	}
	if !complete {
		return planWriteError()
	}
	*f = prerequisiteFailures{}
	return nil
}

// Keep the callback order separately from the identity index. One step can
// span many hosts, and a host can occur in multiple steps of the same run.
type receiptBatch struct {
	steps, kinds, keys pq.StringArray
	byKey              map[receiptKey]planReceipt
}

func (b *receiptBatch) add(k receiptKey, r planReceipt) {
	if b.byKey == nil {
		b.byKey = make(map[receiptKey]planReceipt)
	}
	if _, ok := b.byKey[k]; ok {
		return
	}
	b.byKey[k] = r
	b.steps = append(b.steps, k.owner)
	b.kinds = append(b.kinds, k.kind)
	b.keys = append(b.keys, k.key)
}

func (b receiptBatch) changesTx(ctx context.Context, tx *sql.Tx, proj Project) ([]planChange, error) {
	const selection = `SELECT ` + receiptItemColumns + ` FROM delivery_v2_plan_items i `
	const bind = ` WHERE i.environment_id=$1 AND i.project_id=$2 AND i.execution_id=$3
   AND i.execution_status NOT IN ('succeeded','succeeded_with_warnings','failed','skipped','cancelled')`
	return store.Rows(ctx, tx, func(row *sql.Rows, change *planChange) error {
		it, err := scanReceiptItem(row)
		if err != nil {
			return err
		}
		k := receiptKey{it.ExecutionStepID, it.TargetKind, it.TargetKey}
		r, ok := b.byKey[k]
		if !ok || !r.matchesService(&it) {
			return planWriteError()
		}
		delete(b.byKey, k)
		*change = r.change(&it, r.target.Status, r.target.ErrorMessage)
		return nil
	}, selection+`
 JOIN unnest($4::text[],$5::text[],$6::text[]) WITH ORDINALITY AS t(step,kind,ref,ord)
   ON i.execution_step_id=t.step AND i.target_kind=t.kind AND i.target_key=t.ref`+bind+`
 ORDER BY t.ord,i.id FOR UPDATE OF i`, proj.EnvID, proj.ID, proj.ExecutionRunID, b.steps, b.kinds, b.keys)
}

func (s *Service) applyReceiptBatchTx(ctx context.Context, tx *sql.Tx, proj Project, b receiptBatch) error {
	if len(b.byKey) == 0 {
		return nil
	}
	changes, err := b.changesTx(ctx, tx, proj)
	if err != nil || len(changes) == 0 {
		return err
	}
	return s.writePlanChangesTx(ctx, tx, proj, changes, true)
}
