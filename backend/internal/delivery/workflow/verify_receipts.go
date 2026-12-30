package workflow

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/lib/pq"

	"hiops/internal/delivery/version"
	"hiops/internal/execution"
	"hiops/internal/store"
)

type verifyStepInputMeta struct {
	EnvID       string            `json:"envId"`
	ProjectID   string            `json:"projectId"`
	VersionID   string            `json:"versionId"`
	Version     string            `json:"version"`
	ServiceName string            `json:"serviceName"`
	Check       version.CheckSpec `json:"check"`
	CheckIndex  *int              `json:"checkIndex"`
	TotalChecks int               `json:"totalChecks"`
}

func verifyStepMeta(step *execution.Step) *verifyStepInputMeta {
	var meta verifyStepInputMeta
	if json.Unmarshal(step.Input, &meta) != nil || meta.CheckIndex == nil ||
		*meta.CheckIndex < 0 || *meta.CheckIndex >= meta.TotalChecks ||
		meta.VersionID == "" || meta.Version == "" || meta.ServiceName == "" {
		return nil
	}
	return &meta
}

// A skipped dependency can unblock a DAG. A successful deployment or
// health check always needs an actual success receipt.
func receiptSucceeded(status string) bool {
	return status == execution.StatusSucceeded || status == execution.StatusSucceededWithWarnings
}

func (meta *verifyStepInputMeta) outcome(target *execution.Target) CheckOutcome {
	var out CheckOutcome
	if len(target.Output) > 0 {
		_ = json.Unmarshal(target.Output, &out)
	}
	if strings.TrimSpace(out.Name) == "" {
		out.Name = meta.Check.Name
	}
	if strings.TrimSpace(out.Kind) == "" {
		out.Kind = meta.Check.Kind
	}
	if strings.TrimSpace(out.Execution) == "" {
		out.Execution = meta.Check.Execution
	}
	if strings.TrimSpace(out.Target) == "" {
		out.Target = meta.Check.Target
	}
	out.Passed = receiptSucceeded(target.Status)
	if target.Status == execution.StatusSkipped {
		out.Message = "内核跳过了本项检查，请重新调测"
	} else if strings.TrimSpace(out.Message) == "" {
		if strings.TrimSpace(target.ErrorMessage) != "" {
			out.Message = target.ErrorMessage
		} else if out.Passed {
			out.Message = "服务检查通过"
		} else {
			out.Message = "服务检查失败"
		}
	}
	if out.LatencyMS == 0 && target.StartedAt != nil && target.FinishedAt != nil {
		out.LatencyMS = target.FinishedAt.Sub(*target.StartedAt).Milliseconds()
	}

	return out
}

// RecordedCheck keeps the manifest position even when check names repeat.
type RecordedCheck struct {
	CheckOutcome
	CheckIndex *int `json:"checkIndex"`
	Attempt    int  `json:"attempt,omitempty"`
	// Reason 是没通过的原因，只由固定的话和数字组成，可以直接显示。
	Reason string `json:"reason,omitempty"`
}

// VerificationDetails is shared by the receipt writer and project detail.
type VerificationDetails struct {
	// All entries in this batch start waiting for their checks in the same SQL statement.
	StartedAt   *time.Time      `json:"startedAt,omitempty"`
	CheckedAt   *time.Time      `json:"checkedAt,omitempty"`
	Message     string          `json:"message,omitempty"`
	TotalChecks int             `json:"totalChecks,omitempty"`
	Checks      []RecordedCheck `json:"checks"`
	failed      int
}

// Only a complete set of distinct, ordered positions can satisfy a check.
// Never infer a position from a display name or an endpoint.
func (d *VerificationDetails) prepare() bool {
	if d.TotalChecks <= 0 || d.Checks == nil {
		return false
	}
	d.failed = 0
	prev := -1
	for _, c := range d.Checks {
		if c.CheckIndex == nil || *c.CheckIndex <= prev || *c.CheckIndex >= d.TotalChecks {
			return false
		}
		prev = *c.CheckIndex
		if !c.Passed {
			d.failed++
		}
	}
	return true
}

func (d *VerificationDetails) record(meta *verifyStepInputMeta, out CheckOutcome, attempt int) bool {
	idx, found := slices.BinarySearchFunc(d.Checks, *meta.CheckIndex, func(c RecordedCheck, position int) int {
		return *c.CheckIndex - position
	})
	record := RecordedCheck{CheckOutcome: out, CheckIndex: meta.CheckIndex, Attempt: attempt}
	if !out.Passed {
		record.Reason = CheckReason(out.Message)
	}
	if found {
		old := d.Checks[idx]
		if old.Attempt > attempt || old.Attempt == attempt && old.CheckOutcome == out {
			return false
		}
		if !old.Passed {
			d.failed--
		}
		d.Checks[idx] = record
	} else {
		d.Checks = slices.Insert(d.Checks, idx, record)
	}
	if !out.Passed {
		d.failed++
	}
	return true
}

func (d VerificationDetails) status() string {
	if d.failed > 0 {
		return "failed"
	}
	if len(d.Checks) == d.TotalChecks {
		return "passed"
	}
	return "running"
}

type verifyItem struct {
	instanceKey
	id, kind, versionID, version, status string
	details                              VerificationDetails
}

type verifyRecord struct {
	item   *verifyItem
	meta   *verifyStepInputMeta
	target *execution.Target
}

type verifyEvent struct {
	ItemID  string `json:"planItemId"`
	Service string `json:"serviceName"`
	Target  string `json:"targetKey"`
	Status  string `json:"checkStatus"`
	Check   string `json:"checkName"`
	Message string `json:"message"`
}

// The kernel shares a step (including its full target list) across its
// receipts. Parse it once. Group reads by plan key, but keep the original
// order for recording checks and publishing intermediate status events.
func verificationInputs(proj Project, run *execution.Run, items []execution.TerminalTarget) ([]verifyRecord, map[instanceKey]*verifyItem) {
	records := make([]verifyRecord, 0, len(items))
	plans := make(map[instanceKey]*verifyItem, len(items))
	metas := make(map[*execution.Step]*verifyStepInputMeta)
	for _, it := range items {
		step, tgt := it.Step, it.Target
		if !ownsTarget(run, step, tgt) || step.ExecutorType != "serviceCheck" || !execution.IsTerminalStatus(tgt.Status) {
			continue
		}
		meta, found := metas[step]
		if !found {
			meta = verifyStepMeta(step)
			metas[step] = meta
		}
		if meta == nil || meta.EnvID != proj.EnvID || meta.ProjectID != proj.ID {
			continue
		}
		if tgt.ServiceName != meta.ServiceName {
			continue
		}
		key := instanceKey{meta.ServiceName, tgt.TargetKey}
		item := plans[key]
		if item == nil {
			item = &verifyItem{instanceKey: key}
			plans[key] = item
		}
		records = append(records, verifyRecord{item, meta, tgt})
	}
	return records, plans
}

func lockVerifyItemsTx(ctx context.Context, tx *sql.Tx, proj Project, plans map[instanceKey]*verifyItem) error {
	services, targets := make(pq.StringArray, 0, len(plans)), make(pq.StringArray, 0, len(plans))
	for key := range plans {
		services, targets = append(services, key.service), append(targets, key.target)
	}
	return store.EachRow(ctx, tx, func(rows *sql.Rows) error {
		var v verifyItem
		var raw []byte
		if err := rows.Scan(&v.service, &v.target, &v.id, &v.kind, &v.versionID, &v.version, &raw); err != nil {
			return err
		}
		if err := json.Unmarshal(raw, &v.details); err != nil {
			return planWriteError()
		}
		if !v.details.prepare() {
			return nil
		}
		if v.kind == "database" {
			v.kind = execution.TargetExternal
		}
		*plans[v.instanceKey] = v
		return nil
	}, `SELECT i.service_name,i.target_key,i.id,i.target_kind,i.to_version_id,i.to_version,i.check_details
 FROM delivery_v2_plan_items i WHERE i.environment_id=$1 AND i.project_id=$2 AND i.action NOT IN ('skip','remove')
 AND i.check_status NOT IN ('waived','skipped')
 AND (i.service_name,i.target_key) IN (SELECT * FROM unnest($3::text[], $4::text[])) ORDER BY i.id FOR UPDATE`,
		proj.EnvID, proj.ID, services, targets)
}

func (v *verifyItem) matches(meta *verifyStepInputMeta, tgt *execution.Target) bool {
	return v.id != "" && v.kind == tgt.TargetKind && v.details.TotalChecks == meta.TotalChecks &&
		v.versionID == meta.VersionID && v.version == meta.Version
}

func verifyTargetResultsTx(ctx context.Context, tx *sql.Tx, proj Project, run execution.Run, items []execution.TerminalTarget) error {
	if len(items) == 0 || proj.VerifyRunID != run.ID || (proj.Status != StatusVerifying && proj.Status != StatusVerifyFailed && proj.Status != StatusStopped) {
		return nil
	}
	records, plans := verificationInputs(proj, &run, items)
	if len(records) == 0 {
		return nil
	}
	if err := lockVerifyItemsTx(ctx, tx, proj, plans); err != nil {
		return err
	}
	changed := make([]*verifyItem, 0, len(plans))
	events := make([]verifyEvent, 0, len(records))
	for _, r := range records {
		item := r.item
		if !item.matches(r.meta, r.target) {
			continue
		}
		out := r.meta.outcome(r.target)
		if !item.details.record(r.meta, out, r.target.AttemptCount) {
			continue
		}
		if item.status == "" {
			changed = append(changed, item)
		}
		item.status = item.details.status()
		events = append(events, verifyEvent{item.id, item.service, item.target, item.status, out.Name, out.Message})
	}
	if len(changed) == 0 {
		return nil
	}
	if err := writeVerifyItemsTx(ctx, tx, proj, changed); err != nil {
		return err
	}
	raw, err := json.Marshal(events)
	if err != nil {
		return planWriteError()
	}
	return writePlanRows(ctx, tx, len(events), `INSERT INTO delivery_v2_events(project_id,environment_id,event_type,step_key,status,message,payload)
 SELECT $2,$1,'item.updated',$4,e->>'checkStatus',
 (e->>'serviceName')||' ['||(e->>'targetKey')||'] 检查 '||(e->>'checkName')||'：'||(e->>'message'),e
 FROM jsonb_array_elements($3) WITH ORDINALITY AS events(e,ord) ORDER BY ord`, proj.EnvID, proj.ID, raw, proj.verificationStep())
}

// A probe does not require a ledger entry. Lock and count just the
// matching live versions, in a consistent order across projects. If a
// trigger suppresses any expected change, the kernel must also roll back.
func writeVerifyItemsTx(ctx context.Context, tx *sql.Tx, proj Project, items []*verifyItem) error {
	// 发起和回执时间都取数据库时钟。重复回执未进入 changed，不重置已记录的时间。
	n := len(items)
	ids, states, details := make(pq.StringArray, n), make(pq.StringArray, n), make(pq.StringArray, n)
	for i, v := range items {
		raw, err := json.Marshal(v.details)
		if err != nil {
			return planWriteError()
		}
		ids[i], states[i], details[i] = v.id, v.status, string(raw)
	}
	row := tx.QueryRowContext(ctx, `WITH changed AS (
 UPDATE delivery_v2_plan_items i
 SET check_status=q.state, check_details=q.details || jsonb_build_object('checkedAt',statement_timestamp())
 FROM unnest($4::text[],$5::text[],$6::jsonb[]) AS q(id,state,details)
 WHERE i.environment_id=$1 AND i.project_id=$2 AND i.id=q.id
 RETURNING i.environment_id,i.service_name,i.target_key,i.execution_id,i.check_status,i.to_version_id AS version_id,i.to_version AS version,
 -- Keep the two inventory kinds used by site.prepareInventoryEntry.
 CASE WHEN i.target_kind='container' THEN 'container' ELSE 'host' END AS target_kind
 ), tracked AS MATERIALIZED (
 SELECT l.environment_id,l.service_name,l.target_key,c.check_status FROM changed c
 JOIN delivery_live_inventory l USING (environment_id,service_name,target_key,target_kind)
 WHERE c.check_status IN ('passed','failed') AND l.product=$3
 AND (c.execution_id='' OR c.execution_id=l.last_execution_id)
 AND l.version_id=c.version_id AND l.version=c.version
 ORDER BY l.service_name,l.target_key FOR UPDATE OF l
 ), stamped AS (
 UPDATE delivery_live_inventory l SET last_check_status=t.check_status,last_check_at=now(),updated_at=now()
 FROM tracked t WHERE l.environment_id=t.environment_id AND l.service_name=t.service_name AND l.target_key=t.target_key
 RETURNING 1)
 SELECT (SELECT count(*) FROM changed), (SELECT count(*) FROM tracked)=(SELECT count(*) FROM stamped)`, proj.EnvID, proj.ID, proj.Product, ids, states, details)
	var count int
	var complete bool
	if err := row.Scan(&count, &complete); err != nil {
		return err
	}
	if count != n || !complete {
		return planWriteError()
	}
	return nil
}
