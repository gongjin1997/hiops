package workflow

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/lib/pq"

	"hiops/internal/execution"
	"hiops/internal/httpx"
)

// One receipt belongs to one run, step and concrete target. The execution
// kernel's service name may be the product, not the plan item's service.
func ownsTarget(run *execution.Run, st *execution.Step, target *execution.Target) bool {
	return st != nil && target != nil && run.ID != "" && run.EnvID != "" && st.ID != "" && st.RunID == run.ID &&
		target.RunID == run.ID && target.StepID == st.ID && target.TargetKey != ""
}

// Only SQL uses an executor-specific target name. Resolve the service from
// the frozen input instead of inferring a match from the number of targets.
func planTarget(st *execution.Step, target *execution.Target) (kind, key string) {
	if st.ExecutorType != "sqlTool" {
		return target.TargetKind, target.TargetKey
	}
	var input struct {
		ServiceName string `json:"serviceName"`
	}
	if target.TargetKind != execution.TargetExternal || len(st.Targets) != 1 || json.Unmarshal(st.Input, &input) != nil || input.ServiceName == "" {
		return "", ""
	}
	db := "database:" + input.ServiceName
	if target.TargetKey != "sqlTool:"+st.StepKey && target.TargetKey != db {
		return "", ""
	}
	return "database", db
}

type receiptKey struct{ owner, kind, key string }

type planReceipt struct {
	step   *execution.Step
	target *execution.Target
}

type planReceipts struct {
	steps     map[receiptKey]planReceipt
	artifacts map[receiptKey]planReceipt
}

// Index both types of targets once. A script references staging steps by
// their complete dependency keys, including service, action, version and
// artifact. Neither service names nor artifact IDs have a reserved delimiter.
func indexPlanReceipts(run *execution.Run) planReceipts {
	x := planReceipts{
		steps:     make(map[receiptKey]planReceipt),
		artifacts: make(map[receiptKey]planReceipt),
	}
	for i := range run.Steps {
		st := &run.Steps[i]
		owner, index := st.ID, x.steps
		if st.ExecutorType == "sendArtifact" {
			if !transferStep(st.StepKey) {
				continue
			}
			owner, index = st.StepKey, x.artifacts
		}
		for j := range st.Targets {
			t := &st.Targets[j]
			if !ownsTarget(run, st, t) {
				continue
			}
			kind, key := planTarget(st, t)
			if kind == "" || key == "" {
				continue
			}
			index[receiptKey{owner, kind, key}] = planReceipt{st, t}
		}
	}
	return x
}

func (x planReceipts) lookup(it *PlanItem) (planReceipt, string, string) {
	r := x.steps[receiptKey{it.ExecutionStepID, it.TargetKind, it.TargetKey}]
	if r.target == nil {
		return r, "", ""
	}
	status, msg := r.target.Status, r.target.ErrorMessage
	if r.step.ExecutorType == "script" && len(x.artifacts) > 0 {
		var staging planReceipt
		for _, dep := range r.step.DependsOn {
			art := x.artifacts[receiptKey{dep, it.TargetKind, it.TargetKey}]
			if art.target == nil {
				continue
			}
			// Match the callback precedence: first failure, otherwise the
			// last unresolved transfer, otherwise any active transfer.
			switch art.target.Status {
			case execution.StatusRunning:
				if r.target.Status == execution.StatusPending {
					status = execution.StatusRunning
					if start := art.target.StartedAt; start != nil && (staging.target == nil || start.Before(*staging.target.StartedAt)) {
						staging = art
					}
				}
			case execution.StatusUnconfirmed, execution.StatusManualIntervention, execution.StatusFailed:
				r, status, msg = art, art.target.Status, art.failureMessage()
				if status == execution.StatusFailed {
					return r, status, msg
				}
			}
		}
		// Until the script starts, use the first active transfer on this
		// target. Finishing one file must not reset the clock for the next.
		if status == execution.StatusRunning && staging.target != nil &&
			(it.ExecutionStatus != execution.StatusRunning || it.StartedAt == nil || staging.target.StartedAt.Before(*it.StartedAt)) {
			r = staging
		}
	}
	if it.ExecutionStatus == execution.StatusRunning && status == execution.StatusPending {
		status = execution.StatusRunning
	}
	return r, status, msg
}

func (r planReceipt) failureMessage() string {
	if r.target.ErrorMessage != "" {
		return r.target.ErrorMessage
	}
	return r.step.ErrorMessage
}

// History and operator commands must select the same target as planTarget.
// A one-target step alone is never proof of ownership. Retained successful
// items can display an earlier run but commands also check the active run.
// Expand each execution step once. Joining items to every target before
// resolving the SQL alias can produce a quadratic join on rolling steps.
const planReceiptTargets = `
 SELECT t.id,t.run_id,t.step_id,t.attempt_count,
    CASE WHEN s.executor_type='sqlTool' THEN 'database' ELSE t.target_kind END AS target_kind,
    CASE WHEN s.executor_type='sqlTool' THEN 'database:'||(s.input_json->>'serviceName') ELSE t.target_key END AS target_key
 FROM exec_targets t
 JOIN exec_steps s ON s.id=t.step_id AND s.run_id=t.run_id
 JOIN exec_runs r ON r.id=t.run_id
 WHERE t.step_id=ANY($1::text[]) AND r.environment_id=$2 AND r.source_ref=$3 AND r.kind='delivery_plan'
   AND (s.executor_type<>'sqlTool' OR
     (t.target_kind='external' AND coalesce(s.input_json->>'serviceName','')<>''
      AND t.target_key IN ('database:'||(s.input_json->>'serviceName'),'sqlTool:'||s.step_key)
      AND NOT EXISTS (SELECT 1 FROM exec_targets other WHERE other.step_id=s.id AND other.id<>t.id)))`

// Apply callbacks and background reconciliation to the same locked plan rows.
// The SQL executor can report a tighter duration than wall time and a summary
// to retain on the plan item. Both paths need that evidence.
type planChange struct {
	item                     *PlanItem
	receipt                  planReceipt
	status, message, summary string
	duration                 int64
}

func (r planReceipt) durationMS() int64 {
	if t := r.target; t.StartedAt != nil && t.FinishedAt != nil {
		return t.FinishedAt.Sub(*t.StartedAt).Milliseconds()
	}
	return 0
}

func (r planReceipt) change(it *PlanItem, status, message string) planChange {
	c := planChange{item: it, receipt: r, status: status, message: message, duration: r.durationMS()}
	t := r.target
	if r.step.ExecutorType == "sqlTool" && execution.IsSuccessLikeStatus(status) && len(t.Output) > 0 {
		var out struct {
			Summary    string `json:"summary"`
			DurationMS int64  `json:"durationMs"`
		}
		if json.Unmarshal(t.Output, &out) == nil {
			c.summary = strings.TrimSpace(out.Summary)
			if out.DurationMS > 0 {
				c.duration = out.DurationMS
			}
		}
	}
	return c
}

// Commands publish the receipts they settle before the commit. A later
// kernel callback skips settled items. Background polling stays silent.
func (s *Service) syncPlanReceipts(ctx context.Context, tx *sql.Tx, proj Project, run *execution.Run, items []PlanItem, publish bool) (bool, error) {
	if len(items) == 0 {
		return false, nil
	}
	receipts := indexPlanReceipts(run)
	var changes []planChange
	for i := range items {
		it := &items[i]
		if it.ExecutionID != run.ID || it.ExecutionStepID == "" || execution.IsTerminalStatus(it.ExecutionStatus) {
			continue
		}
		matched, status, message := receipts.lookup(it)
		t := matched.target
		if t == nil {
			continue
		}
		c := matched.change(it, status, message)
		// Preserve a known start when staging or cancellation has no
		// timestamp, but repair missing evidence on an otherwise idle row.
		sameStart := t.StartedAt == nil || it.StartedAt != nil && it.StartedAt.Equal(*t.StartedAt)
		sameEnd := t.FinishedAt == nil && it.FinishedAt == nil ||
			t.FinishedAt != nil && it.FinishedAt != nil && it.FinishedAt.Equal(*t.FinishedAt)
		if it.ExecutionStatus == status && it.LastError == message && it.DurationMS == c.duration && sameStart && sameEnd {
			continue
		}
		changes = append(changes, c)
	}
	if len(changes) == 0 {
		return false, nil
	}
	if err := s.writePlanChangesTx(ctx, tx, proj, changes, publish); err != nil {
		return false, err
	}
	return true, nil
}

// Rows have been matched by environment, project, run, step and target
// under lock. A partial update must roll the receipt and inventory back.
func (s *Service) writePlanChangesTx(ctx context.Context, tx *sql.Tx, proj Project, changes []planChange, publish bool) error {
	// Validate the shared snapshot before publishing any changes. Failed
	// targets, checks and removals do not write a new inventory digest.
	var paramHash string
	if slices.ContainsFunc(changes, planChange.needsParamDigest) {
		if err := tx.QueryRowContext(ctx, `SELECT digest FROM delivery_v2_param_snapshots
 WHERE id=NULLIF($1,'') AND project_id=$2 AND btrim(digest)<>'' FOR SHARE`, proj.ParamSnapshotID, proj.ID).Scan(&paramHash); err != nil {
			return paramsUnavailableError(err)
		}
	}
	return s.persistPlanChangesTx(ctx, tx, proj, changes, publish, paramHash)
}

func (s *Service) persistPlanChangesTx(ctx context.Context, tx *sql.Tx, proj Project, changes []planChange, publish bool, paramHash string) error {
	if s.SiteService == nil && slices.ContainsFunc(changes, planChange.updatesInventory) {
		return httpx.Rejection("未挂载现场服务，无法更新运行台账")
	}
	if err := updateReceiptRows(ctx, tx, proj, changes, publish); err != nil {
		return err
	}
	return s.recordPlanInventoryTx(ctx, tx, proj, changes, paramHash)
}

// For callbacks, insert one event per updated item in receipt order. The
// affected row count now covers both updates and events. Polling only
// reconciles plan state. It must not re-emit the callback's event.
func updateReceiptRows(ctx context.Context, tx *sql.Tx, proj Project, changes []planChange, publish bool) error {
	const update = `UPDATE delivery_v2_plan_items AS item
 SET execution_status=q.state,last_error=q.msg,duration_ms=q.duration,
     started_at=coalesce(q.started,item.started_at),finished_at=q.finished,
     reason=coalesce(nullif(q.summary,''),item.reason)
 FROM `
	const bind = ` AS q(id,state,msg,duration,started,finished,summary,ord)
 WHERE item.environment_id=$1 AND item.project_id=$2 AND item.execution_id=$3 AND item.id=q.id
   AND item.execution_status NOT IN ('succeeded','succeeded_with_warnings','failed','skipped','cancelled')`
	const single = update + `(VALUES ($4::text,$5::text,$6::text,$7::bigint,$8::timestamptz,$9::timestamptz,$10::text,1))` + bind
	const batch = update + `unnest($4::text[],$5::text[],$6::text[],$7::bigint[],$8::timestamptz[],$9::timestamptz[],$10::text[]) WITH ORDINALITY` + bind
	const prefix = `WITH changed AS (`
	const events = `
 RETURNING q.ord,item.id,item.service_name AS svc,item.target_key AS ref,item.execution_status AS state,item.last_error AS msg)
 INSERT INTO delivery_v2_events(project_id,environment_id,event_type,step_key,status,message,payload,actor_id)
 SELECT $2,$1,'item.updated','deploy_run',state,svc||' ['||ref||'] 执行状态更新为 '||state,
        jsonb_build_object('planItemId',id,'serviceName',svc,'targetKey',ref,'status',state,'error',msg),''
 FROM changed ORDER BY ord`

	n := len(changes)
	if n == 1 {
		query := single
		if publish {
			query = prefix + single + events
		}
		c := changes[0]
		return writePlanRows(ctx, tx, 1, query, proj.EnvID, proj.ID, proj.ExecutionRunID,
			c.item.ID, c.status, c.message, c.duration, c.receipt.target.StartedAt, c.receipt.target.FinishedAt, c.summary)
	}
	query := batch
	if publish {
		query = prefix + batch + events
	}
	ids, states, messages := make(pq.StringArray, n), make(pq.StringArray, n), make(pq.StringArray, n)
	durations, summaries := make(pq.Int64Array, n), make(pq.StringArray, n)
	starts, ends := make([]*time.Time, n), make([]*time.Time, n)
	for i, c := range changes {
		ids[i], states[i], messages[i] = c.item.ID, c.status, c.message
		durations[i], summaries[i] = c.duration, c.summary
		starts[i], ends[i] = c.receipt.target.StartedAt, c.receipt.target.FinishedAt
	}
	return writePlanRows(ctx, tx, n, query, proj.EnvID, proj.ID, proj.ExecutionRunID, ids, states, messages, durations, pq.Array(starts), pq.Array(ends), summaries)
}

// Polling only needs the binding, progress and inventory inputs. Do not
// decode check details, dependency graphs or waived history on each poll.
// Callbacks use this same projection for their inventory writes.
const receiptItemColumns = `id,project_id,environment_id,service_name,target_key,target_kind,action,
 from_version,to_version,to_version_id,template_ref,coalesce(template_version,''),coalesce(render_digest,''),
 artifact_digest,replicas,spec,execution_status,last_error,execution_id,execution_step_id,duration_ms,started_at,finished_at`

func scanReceiptItem(row rowScanner, extra ...any) (PlanItem, error) {
	var it PlanItem
	var spec []byte
	dest := []any{&it.ID, &it.ProjectID, &it.EnvID, &it.ServiceName, &it.TargetKey, &it.TargetKind, &it.Action,
		&it.FromVersion, &it.ToVersion, &it.ToVersionID, &it.TemplateRef, &it.TemplateVersion, &it.RenderDigest,
		&it.ArtifactDigest, &it.Replicas, &spec, &it.ExecutionStatus, &it.LastError, &it.ExecutionID, &it.ExecutionStepID,
		&it.DurationMS, &it.StartedAt, &it.FinishedAt}
	err := row.Scan(append(dest, extra...)...)
	if err != nil {
		return PlanItem{}, err
	}
	if err := json.Unmarshal(spec, &it.Spec); err != nil {
		return PlanItem{}, err
	}
	return it, nil
}

func openReceiptItemsTx(ctx context.Context, tx *sql.Tx, proj Project) ([]PlanItem, error) {
	rows, err := tx.QueryContext(ctx, `SELECT `+receiptItemColumns+`
 FROM delivery_v2_plan_items
 WHERE environment_id=$1 AND project_id=$2 AND execution_id=$3 AND execution_step_id<>''
   AND execution_status NOT IN ('succeeded','succeeded_with_warnings','failed','skipped','cancelled')
 ORDER BY seq,id FOR UPDATE`, proj.EnvID, proj.ID, proj.ExecutionRunID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var items []PlanItem
	for rows.Next() {
		it, err := scanReceiptItem(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, it)
	}
	return items, rows.Err()
}
