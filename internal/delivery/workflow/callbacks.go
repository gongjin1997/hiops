package workflow

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/lib/pq"

	"hiops/internal/execution"
)

// ApplyTargetResultsTx shares the kernel's commit (B08). Keep lock order
// consistent with reconciliation and stop/retry: project, items, inventory.
func (s *Service) ApplyTargetResultsTx(ctx context.Context, tx *sql.Tx, run execution.Run, items []execution.TerminalTarget) error {
	if len(items) == 0 || strings.TrimSpace(run.SourceRef) == "" {
		return nil
	}
	if run.Kind == execution.KindDeliveryVerify {
		for _, it := range items {
			if err := s.applyVerifyTargetResultTx(ctx, tx, run, *it.Step, *it.Target); err != nil {
				return err
			}
		}
		return nil
	}
	if run.Kind != execution.KindDeliveryPlan {
		return nil
	}
	proj, err := s.lockProjectRowTx(ctx, tx, run.EnvID, run.SourceRef)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if proj.ExecutionRunID != run.ID || (proj.Status != StatusRunning && proj.Status != StatusFailed && proj.Status != StatusStopped) {
		return nil
	}
	// Preserve the order of staging failures relative to dependent targets.
	// For example, a cancelled script must not replace its transfer failure.
	var b receiptBatch
	var failures transferFailures
	for _, it := range items {
		step, tgt := it.Step, it.Target
		if !ownsTarget(&run, step, tgt) {
			continue
		}
		kind, key := planTarget(step, tgt)
		if kind == "" || key == "" {
			continue
		}
		if strings.HasPrefix(step.StepKey, "artsvc:") || strings.HasPrefix(step.StepKey, "art:") {
			if tgt.Status != execution.StatusFailed && tgt.Status != execution.StatusUnconfirmed {
				continue
			}
			if len(b.byKey) > 0 {
				if err := s.applyReceiptBatchTx(ctx, tx, proj, b); err != nil {
					return err
				}
				b = receiptBatch{}
			}
			failures.add(step.StepKey, kind, key, tgt)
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

// Merged staging binds by service, legacy staging by plan item. Match both
// forms to the exact run and target before choosing the recorded failure.
type transferFailures struct {
	services                              pq.BoolArray
	owners, kinds, keys, states, messages pq.StringArray
	finished                              []*time.Time
}

func (f *transferFailures) add(stepKey, kind, key string, t *execution.Target) {
	grouped := strings.HasPrefix(stepKey, "artsvc:")
	var owner string
	if grouped {
		owner = parseMergedArtServiceName(stepKey)
	} else {
		var ok bool
		owner, _, ok = strings.Cut(strings.TrimPrefix(stepKey, "art:"), ":")
		if !ok {
			return
		}
	}
	if owner == "" {
		return
	}
	f.services = append(f.services, grouped)
	f.owners = append(f.owners, owner)
	f.kinds = append(f.kinds, kind)
	f.keys = append(f.keys, key)
	f.states = append(f.states, t.Status)
	f.messages = append(f.messages, t.ErrorMessage)
	f.finished = append(f.finished, t.FinishedAt)
}

// Failed is terminal. Up to the first failure, each unconfirmed receipt
// replaces the last. Late callbacks for closed items are a normal no-op.
func (f *transferFailures) flush(ctx context.Context, tx *sql.Tx, proj Project) error {
	if len(f.owners) == 0 {
		return nil
	}
	var complete bool
	err := tx.QueryRowContext(ctx, `WITH candidates AS (
 SELECT i.id,t.state,t.msg,t.finished,t.ord FROM delivery_v2_plan_items i
 JOIN unnest($4::boolean[],$5::text[],$6::text[],$7::text[],$8::text[],$9::text[],$10::timestamptz[])
  WITH ORDINALITY AS t(grouped,owner,kind,ref,state,msg,finished,ord)
 ON i.target_kind=t.kind AND i.target_key=t.ref AND (CASE WHEN t.grouped THEN i.service_name ELSE i.id END)=t.owner
 WHERE i.env_id=$1 AND i.project_id=$2 AND i.execution_id=$3
   AND i.execution_status NOT IN ('succeeded','succeeded_with_warnings','failed','skipped','cancelled')
 ORDER BY i.seq,i.id FOR UPDATE OF i
), selected AS (
 SELECT DISTINCT ON (id) id,state,msg,finished FROM candidates
 ORDER BY id,(state='failed') DESC,CASE WHEN state='failed' THEN ord ELSE -ord END
), written AS (
 UPDATE delivery_v2_plan_items i SET execution_status=s.state,last_error=s.msg,finished_at=s.finished
 FROM selected s WHERE i.id=s.id RETURNING i.id
)
SELECT (SELECT count(*) FROM selected)=(SELECT count(*) FROM written)`,
		proj.EnvID, proj.ID, proj.ExecutionRunID, f.services, f.owners, f.kinds, f.keys, f.states, f.messages, pq.Array(f.finished)).Scan(&complete)
	if err != nil {
		return err
	}
	if !complete {
		return planWriteError()
	}
	*f = transferFailures{}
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
	const bind = ` WHERE i.env_id=$1 AND i.project_id=$2 AND i.execution_id=$3
   AND i.execution_status NOT IN ('succeeded','succeeded_with_warnings','failed','skipped','cancelled')`
	var rows *sql.Rows
	var err error
	if len(b.steps) == 1 {
		rows, err = tx.QueryContext(ctx, selection+bind+`
   AND i.execution_step_id=$4 AND i.target_kind=$5 AND i.target_key=$6 ORDER BY i.id FOR UPDATE OF i`,
			proj.EnvID, proj.ID, proj.ExecutionRunID, b.steps[0], b.kinds[0], b.keys[0])
	} else {
		rows, err = tx.QueryContext(ctx, selection+`
 JOIN unnest($4::text[],$5::text[],$6::text[]) WITH ORDINALITY AS t(step,kind,ref,ord)
   ON i.execution_step_id=t.step AND i.target_kind=t.kind AND i.target_key=t.ref`+bind+`
 ORDER BY t.ord,i.id FOR UPDATE OF i`, proj.EnvID, proj.ID, proj.ExecutionRunID, b.steps, b.kinds, b.keys)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var changes []planChange
	for rows.Next() {
		it, err := scanReceiptItem(rows)
		if err != nil {
			return nil, err
		}
		k := receiptKey{it.ExecutionStepID, it.TargetKind, it.TargetKey}
		r, ok := b.byKey[k]
		if !ok {
			return nil, planWriteError()
		}
		delete(b.byKey, k)
		changes = append(changes, r.change(&it, r.target.Status, r.target.ErrorMessage))
	}
	return changes, rows.Err()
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
