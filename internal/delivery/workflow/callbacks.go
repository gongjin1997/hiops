package workflow

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/lib/pq"

	"hiops/internal/execution"
)

// ApplyTargetResultTx applies an individual receipt in the caller's transaction.
func (s *Service) ApplyTargetResultTx(ctx context.Context, tx *sql.Tx, run execution.Run, step execution.Step, target execution.Target) error {
	return s.ApplyTargetResultsTx(ctx, tx, run, []execution.TerminalTarget{{Step: &step, Target: &target}})
}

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
			if err := s.applyReceiptBatchTx(ctx, tx, proj, b); err != nil {
				return err
			}
			b = receiptBatch{}
			if err := applyTransferFailureTx(ctx, tx, proj, step.StepKey, kind, key, tgt); err != nil {
				return err
			}
			continue
		}
		b.add(receiptKey{step.ID, kind, key}, planReceipt{step, tgt})
	}
	return s.applyReceiptBatchTx(ctx, tx, proj, b)
}

// A merged staging step binds by service, a legacy staging step by item.
func applyTransferFailureTx(ctx context.Context, tx *sql.Tx, proj Project, stepKey, kind, key string, tgt *execution.Target) error {
	match := "service_name=$4"
	var owner string
	if strings.HasPrefix(stepKey, "artsvc:") {
		owner = parseMergedArtServiceName(stepKey)
	} else {
		match = "id=$4"
		var ok bool
		owner, _, ok = strings.Cut(strings.TrimPrefix(stepKey, "art:"), ":")
		if !ok {
			return nil
		}
	}
	if owner == "" {
		return nil
	}
	_, err := tx.ExecContext(ctx, `UPDATE delivery_v2_plan_items
 SET execution_status=$7,last_error=$8,finished_at=$9
 WHERE env_id=$1 AND project_id=$2 AND execution_id=$3 AND `+match+` AND target_kind=$5 AND target_key=$6
 AND execution_status NOT IN ('succeeded','succeeded_with_warnings','failed','skipped','cancelled')`,
		proj.EnvID, proj.ID, proj.ExecutionRunID, owner, kind, key, tgt.Status, tgt.ErrorMessage, tgt.FinishedAt)
	return err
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
	rows, err := tx.QueryContext(ctx, `SELECT `+receiptItemColumns+`
 FROM delivery_v2_plan_items i
 JOIN unnest($4::text[],$5::text[],$6::text[]) WITH ORDINALITY AS t(step,kind,ref,ord)
   ON i.execution_step_id=t.step AND i.target_kind=t.kind AND i.target_key=t.ref
 WHERE i.env_id=$1 AND i.project_id=$2 AND i.execution_id=$3
   AND i.execution_status NOT IN ('succeeded','succeeded_with_warnings','failed','skipped','cancelled')
 ORDER BY t.ord,i.id FOR UPDATE OF i`, proj.EnvID, proj.ID, proj.ExecutionRunID, b.steps, b.kinds, b.keys)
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
	if err := s.writePlanChangesTx(ctx, tx, proj, changes); err != nil {
		return err
	}

	var ids, names, keys, states, messages pq.StringArray
	for _, c := range changes {
		ids = append(ids, c.item.ID)
		names = append(names, c.item.ServiceName)
		keys = append(keys, c.item.TargetKey)
		states = append(states, c.status)
		messages = append(messages, c.message)
	}
	return writePlanRows(ctx, tx, len(changes), `INSERT INTO delivery_v2_events(project_id,env_id,event_type,step_key,status,message,payload,actor_id)
 SELECT $1,$2,'item.updated','deploy_run',q.state,q.svc||' ['||q.ref||'] 执行状态更新为 '||q.state,
        jsonb_build_object('planItemId',q.id,'serviceName',q.svc,'targetKey',q.ref,'status',q.state,'error',q.msg),''
 FROM unnest($3::text[],$4::text[],$5::text[],$6::text[],$7::text[]) WITH ORDINALITY AS q(id,svc,ref,state,msg,ord)
 ORDER BY q.ord`, proj.ID, proj.EnvID, ids, names, keys, states, messages)
}
