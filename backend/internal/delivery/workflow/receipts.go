package workflow

import (
	"context"
	"database/sql"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/lib/pq"

	"hiops/internal/delivery/site"
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/store"
)

// One receipt belongs to one run, step and concrete target.
func ownsTarget(run *execution.Run, st *execution.Step, target *execution.Target) bool {
	return st != nil && target != nil && run.ID != "" && run.EnvID != "" && st.ID != "" && st.RunID == run.ID &&
		target.RunID == run.ID && target.StepID == st.ID && target.TargetKey != ""
}

// A product database step has exactly one target. Different services may
// share that target, so check the service on the frozen step as well.
func planTarget(st *execution.Step, target *execution.Target) (kind, key string) {
	if st.ExecutorType == "sqlTool" || target.TargetKind == execution.TargetDatabase {
		var input struct {
			ServiceName string `json:"serviceName"`
			TargetKey   string `json:"targetKey"`
		}
		if st.ExecutorType != "sqlTool" || target.TargetKind != execution.TargetDatabase || len(st.Targets) != 1 ||
			json.Unmarshal(st.Input, &input) != nil || input.ServiceName == "" || target.ServiceName != input.ServiceName || target.TargetKey != input.TargetKey {
			return "", ""
		}
	}
	return target.TargetKind, target.TargetKey
}

func (r planReceipt) matchesService(it *PlanItem) bool {
	return it.ServiceName == r.target.ServiceName
}

type receiptKey struct{ owner, kind, key string }

type planReceipt struct {
	step   *execution.Step
	target *execution.Target
}

type planReceipts struct {
	steps         map[receiptKey]planReceipt
	prerequisites map[receiptKey]planReceipt
}

// Index both types of targets once. A script references staging steps by
// their complete dependency keys, including service, action, version and
// artifact. Neither service names nor artifact IDs have a reserved delimiter.
func indexPlanReceipts(run *execution.Run) planReceipts {
	x := planReceipts{
		steps:         make(map[receiptKey]planReceipt),
		prerequisites: make(map[receiptKey]planReceipt),
	}
	for i := range run.Steps {
		st := &run.Steps[i]
		owner, index := st.ID, x.steps
		if isHostPrerequisite(st) {
			owner, index = st.StepKey, x.prerequisites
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
	if r.target == nil || !r.matchesService(it) {
		return planReceipt{}, "", ""
	}
	status, msg := r.target.Status, r.target.ErrorMessage
	if r.step.ExecutorType == "script" && len(x.prerequisites) > 0 {
		var staging planReceipt
		for _, dep := range r.step.DependsOn {
			art := x.prerequisites[receiptKey{dep, it.TargetKind, it.TargetKey}]
			if art.target == nil || !art.matchesService(it) {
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
	msg := r.target.ErrorMessage
	if msg == "" {
		msg = r.step.ErrorMessage
	}
	if r.step.ExecutorType == "script" && isHostPrerequisite(r.step) {
		return strings.TrimSpace(r.step.Name + " " + msg)
	}
	return msg
}

// History and operator commands must select the same target as planTarget.
// A one-target step alone is never proof of ownership. Retained successful
// items can display an earlier run but commands also check the active run.
const planReceiptTargets = `
 SELECT t.id,t.run_id,t.step_id,t.attempt_count,t.target_kind,t.target_key,t.service_name
 FROM exec_targets t
 JOIN exec_steps s ON s.id=t.step_id AND s.run_id=t.run_id
 JOIN exec_runs r ON r.id=t.run_id
 WHERE t.step_id=ANY($1::text[]) AND r.environment_id=$2 AND r.source_ref=$3 AND r.kind='delivery_plan'
   AND ((s.executor_type<>'sqlTool' AND t.target_kind<>'database') OR
     (s.executor_type='sqlTool' AND t.target_kind='database' AND t.service_name<>''
      AND s.input_json->'serviceName'=to_jsonb(t.service_name) AND s.input_json->'targetKey'=to_jsonb(t.target_key)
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
 artifact_digest,port,replicas,spec,execution_status,last_error,execution_id,execution_step_id,duration_ms,started_at,finished_at`

func scanReceiptItem(row rowScanner, extra ...any) (PlanItem, error) {
	var it PlanItem
	var spec []byte
	dest := []any{&it.ID, &it.ProjectID, &it.EnvID, &it.ServiceName, &it.TargetKey, &it.TargetKind, &it.Action,
		&it.FromVersion, &it.ToVersion, &it.ToVersionID, &it.TemplateRef, &it.TemplateVersion, &it.RenderDigest,
		&it.ArtifactDigest, &it.Port, &it.Replicas, &spec, &it.ExecutionStatus, &it.LastError, &it.ExecutionID, &it.ExecutionStepID,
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
	return store.Rows(ctx, tx, func(row *sql.Rows, item *PlanItem) error {
		var err error
		*item, err = scanReceiptItem(row)
		return err
	}, `SELECT `+receiptItemColumns+`
 FROM delivery_v2_plan_items
 WHERE environment_id=$1 AND project_id=$2 AND execution_id=$3 AND execution_step_id<>''
   AND execution_status NOT IN ('succeeded','succeeded_with_warnings','failed','skipped','cancelled')
 ORDER BY seq,id FOR UPDATE`, proj.EnvID, proj.ID, proj.ExecutionRunID)
}

func (c planChange) updatesInventory() bool {
	return (c.status == execution.StatusSucceeded || c.status == execution.StatusSucceededWithWarnings) &&
		c.item.Action != ActionSkip && c.item.Action != ActionCheck
}

func (c planChange) needsParamDigest() bool {
	return c.updatesInventory() && c.item.Action != ActionRemove
}

// A receipt transaction can finish a whole rolling step. All of its
// successful installs share the project's frozen parameter snapshot.
// A removal must observe the earlier writes and archive its own source.
func (s *Service) recordPlanInventoryTx(ctx context.Context, tx *sql.Tx, proj Project, changes []planChange, paramHash string) error {
	var entries []site.LiveInventoryEntry
	for _, c := range changes {
		if !c.updatesInventory() {
			continue
		}
		it := c.item
		if it.Action == ActionRemove {
			if err := s.SiteService.RecordExecutionSuccessBatchTx(ctx, tx, entries); err != nil {
				return err
			}
			entries = entries[:0]
			if err := lockSourceTx(ctx, tx, proj, *it, it.ToVersionID, it.ArtifactDigest); err != nil {
				return err
			}
			if err := s.SiteService.DeleteLiveInventoryWithAuditTx(ctx, tx, proj.EnvID, it.ServiceName, it.TargetKey, proj.ExecutionRunID, "卸载脚本执行成功并下线实例", "system"); err != nil {
				return err
			}
			continue
		}
		entry, err := c.inventoryEntryTx(ctx, tx, proj, paramHash)
		if err != nil {
			return err
		}
		if entries == nil {
			entries = make([]site.LiveInventoryEntry, 0, len(changes))
		}
		entries = append(entries, entry)
	}
	if len(entries) == 0 {
		return nil
	}
	return s.SiteService.RecordExecutionSuccessBatchTx(ctx, tx, entries)
}

func (c planChange) inventoryEntryTx(ctx context.Context, tx *sql.Tx, proj Project, paramHash string) (site.LiveInventoryEntry, error) {
	it, step, target := *c.item, c.receipt.step, c.receipt.target
	runningReplicas := it.Replicas
	runningSpec := it.Spec
	artifactDigest := it.ArtifactDigest
	if isDatabaseRollback(it) {
		var input struct {
			RollbackChain []SQLRollbackStep `json:"rollbackChain"`
		}
		if err := json.Unmarshal(step.Input, &input); err != nil {
			return site.LiveInventoryEntry{}, err
		}
		if len(input.RollbackChain) == 0 || rollbackDigest(input.RollbackChain) != it.ArtifactDigest {
			return site.LiveInventoryEntry{}, staleSource(it, "无法确认数据库回退结果")
		}
		first := input.RollbackChain[0]
		if err := lockSourceTx(ctx, tx, proj, it, first.VersionID, first.ArtifactDigest); err != nil {
			return site.LiveInventoryEntry{}, err
		}
		artifactDigest = input.RollbackChain[len(input.RollbackChain)-1].TargetArtifactDigest
	}
	if it.TargetKind == "container" {
		if strings.TrimSpace(it.RenderDigest) != "" {
			artifactDigest = it.RenderDigest
		}
		if len(target.Output) > 0 {
			var parsed struct {
				RenderDigest string `json:"renderDigest"`
				LiveWorkload *struct {
					ReadyReplicas int               `json:"readyReplicas"`
					RunningSpec   map[string]string `json:"runningSpec"`
				} `json:"liveWorkload"`
			}
			if json.Unmarshal(target.Output, &parsed) == nil {
				if strings.TrimSpace(parsed.RenderDigest) != "" {
					artifactDigest = strings.TrimSpace(parsed.RenderDigest)
				}
				if parsed.LiveWorkload != nil {
					if parsed.LiveWorkload.ReadyReplicas > 0 {
						runningReplicas = parsed.LiveWorkload.ReadyReplicas
					}
					if len(parsed.LiveWorkload.RunningSpec) > 0 {
						runningSpec = parsed.LiveWorkload.RunningSpec
					}
				}
			}
		}
	}
	return site.LiveInventoryEntry{
		EnvID:               proj.EnvID,
		ServiceName:         it.ServiceName,
		TargetKey:           it.TargetKey,
		TargetKind:          it.TargetKind,
		Product:             proj.Product,
		Version:             it.ToVersion,
		VersionID:           it.ToVersionID,
		TemplateRef:         it.TemplateRef,
		TemplateVersion:     it.TemplateVersion,
		ArtifactDigest:      artifactDigest,
		ParamSnapshotDigest: paramHash,
		Port:                it.Port,
		RunningReplicas:     runningReplicas,
		RunningSpec:         runningSpec,
		LastExecutionID:     proj.ExecutionRunID,
	}, nil
}

// 同一工程内，一次重试可能沿用主机和步骤。先按完整绑定索引，避免陈旧计划项覆盖当前回执。
type planBinding struct{ run, step, kind, key, service string }

func indexPlanItems(items []PlanItem, include func(*PlanItem) bool) (pq.StringArray, map[planBinding]*PlanItem) {
	steps := make(map[string]bool)
	targets := make(map[planBinding]*PlanItem)
	for i := range items {
		it := &items[i]
		if it.ExecutionID == "" || it.ExecutionStepID == "" || include != nil && !include(it) {
			continue
		}
		steps[it.ExecutionStepID] = true
		targets[planBinding{it.ExecutionID, it.ExecutionStepID, it.TargetKind, it.TargetKey, it.ServiceName}] = it
	}
	return slices.Collect(maps.Keys(steps)), targets
}

// 详情和验收都指向实例自身的执行。下发或准备受阻时日志定位到前置目标，
// 尝试记录和人工操作仍绑定原部署步骤。验收只封存目标编号，不复制执行输出。
func populatePlanExecution(ctx context.Context, q queryRunner, envID, projectID string, items []PlanItem, attempts bool) error {
	steps, targets := indexPlanItems(items, nil)
	if len(steps) == 0 {
		return nil
	}
	var staging pq.StringArray
	for _, it := range items {
		if it.TargetKind == execution.TargetHost && it.ExecutionStepID != "" &&
			(it.ExecutionStatus == execution.StatusFailed || it.ExecutionStatus == execution.StatusCancelled || it.ExecutionStatus == execution.StatusRunning) {
			staging = append(staging, it.ExecutionStepID)
		}
	}
	return store.EachRow(ctx, q, func(row *sql.Rows) error {
		var key planBinding
		var target string
		var started *time.Time
		var att PlanItemAttempt
		if err := row.Scan(&key.run, &key.step, &key.kind, &key.key, &key.service, &target, &att.AttemptNo, &att.Status, &att.ExternalRef, &att.Message, &started, &att.FinishedAt); err != nil {
			return err
		}
		if it := targets[key]; it != nil {
			it.LogTargetID = target
			if p := it.PendingPrerequisite; p != nil {
				it.LogTargetID = p.TargetID
			}
			if started != nil {
				att.StartedAt = *started
				it.Attempts = append(it.Attempts, att)
			}
		}
		return nil
	}, `WITH targets AS MATERIALIZED (`+planReceiptTargets+`), active AS (
 SELECT DISTINCT ON (s.id,t.target_key,t.service_name) s.id AS script,t.target_key,t.service_name,t.id
 `+prerequisiteTargetsFrom+`
   AND s.id=ANY($5::text[]) AND t.status IN ('failed','running')
 ORDER BY s.id,t.target_key,t.service_name,t.status='failed' DESC,stage.position,stage.id,t.id
 )
 SELECT t.run_id,t.step_id,t.target_kind,t.target_key,t.service_name,coalesce(x.id,t.id),
        coalesce(a.attempt_no,0),coalesce(a.status,''),coalesce(a.external_ref,''),coalesce(a.message,''),a.started_at,a.finished_at
 FROM targets t LEFT JOIN active x ON t.attempt_count=0 AND t.target_kind='host' AND x.script=t.step_id
   AND x.target_key=t.target_key AND x.service_name=t.service_name
 LEFT JOIN exec_attempts a ON $4 AND a.target_id=t.id AND a.step_id=t.step_id AND a.run_id=t.run_id
 ORDER BY a.attempt_no,a.started_at`, steps, envID, projectID, attempts, staging)
}
