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
)

type verifyStepInputMeta struct {
	EnvID       string            `json:"envId"`
	ProjectID   string            `json:"projectId"`
	VersionID   string            `json:"versionId"`
	Version     string            `json:"version"`
	ServiceName string            `json:"serviceName"`
	Check       version.CheckSpec `json:"check"`
	CheckIndex  int               `json:"checkIndex"`
	TotalChecks int               `json:"totalChecks"`
}

func verifyStepMeta(step *execution.Step) *verifyStepInputMeta {
	var meta verifyStepInputMeta
	if len(step.Input) > 0 && json.Unmarshal(step.Input, &meta) != nil {
		return nil
	}
	if meta.TotalChecks == 0 {
		meta.TotalChecks = 1
	}
	if meta.CheckIndex < 0 || meta.CheckIndex >= meta.TotalChecks {
		return nil
	}
	return &meta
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
	out.Passed = execution.IsSuccessLikeStatus(target.Status)
	if strings.TrimSpace(out.Message) == "" {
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

type recordedCheck struct {
	CheckOutcome
	CheckIndex *int `json:"checkIndex,omitempty"`
	Attempt    int  `json:"attempt,omitempty"`
}

type verificationDetails struct {
	Checks    []recordedCheck `json:"checks"`
	CheckedAt time.Time       `json:"checkedAt"`
}

// Check labels need not be unique. Use the frozen index within this
// target's check list. Only old receipts without an index need a label
// lookup, and even then two endpoints must not overwrite each other.
func (d *verificationDetails) record(meta *verifyStepInputMeta, out CheckOutcome, attempt int) bool {
	idx := -1
	for i, c := range d.Checks {
		if c.CheckIndex != nil {
			if *c.CheckIndex == meta.CheckIndex {
				idx = i
				break
			}
		} else if c.Name == out.Name && c.Kind == out.Kind && (c.Target == out.Target || meta.TotalChecks == 1) {
			idx = i
		}
	}
	position := meta.CheckIndex
	record := recordedCheck{CheckOutcome: out, CheckIndex: &position, Attempt: attempt}
	if idx >= 0 {
		old := d.Checks[idx]
		if old.Attempt > attempt || old.CheckIndex != nil && old.Attempt == attempt && old.CheckOutcome == out {
			return false
		}
		d.Checks[idx] = record
	} else {
		d.Checks = append(d.Checks, record)
	}
	// Keep partial results in manifest order even when checks finish in
	// the reverse order. Unmatched older records keep their relative order.
	slices.SortStableFunc(d.Checks, func(a, b recordedCheck) int {
		switch {
		case a.CheckIndex != nil && b.CheckIndex != nil:
			return *a.CheckIndex - *b.CheckIndex
		case a.CheckIndex != nil:
			return -1
		case b.CheckIndex != nil:
			return 1
		default:
			return 0
		}
	})
	d.CheckedAt = time.Now().UTC()
	return true
}

func (d verificationDetails) status(expected int) string {
	for _, c := range d.Checks {
		if !c.Passed {
			return "failed"
		}
	}
	if len(d.Checks) == expected {
		return "passed"
	}
	return "running"
}

type verifyKey struct{ service, target string }

type verifyItem struct {
	verifyKey
	id, kind, versionID, version, status string
	details                              verificationDetails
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
func verificationInputs(proj Project, run *execution.Run, items []execution.TerminalTarget) ([]verifyRecord, map[verifyKey]*verifyItem) {
	records := make([]verifyRecord, 0, len(items))
	plans := make(map[verifyKey]*verifyItem, len(items))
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
		if meta == nil || meta.EnvID != "" && meta.EnvID != proj.EnvID || meta.ProjectID != "" && meta.ProjectID != proj.ID {
			continue
		}
		// Older kernel targets may carry the product label. A different
		// concrete service cannot confirm a check for this plan item.
		label := strings.TrimSpace(tgt.ServiceName)
		service := strings.TrimSpace(meta.ServiceName)
		if service == "" {
			service = label
		}
		if service == "" || label != "" && label != proj.Product && label != service {
			continue
		}
		key := verifyKey{service, tgt.TargetKey}
		item := plans[key]
		if item == nil {
			item = &verifyItem{verifyKey: key}
			plans[key] = item
		}
		records = append(records, verifyRecord{item, meta, tgt})
	}
	return records, plans
}

func lockVerifyItemsTx(ctx context.Context, tx *sql.Tx, proj Project, plans map[verifyKey]*verifyItem) error {
	const base = `SELECT i.service_name,i.target_key,i.id,i.target_kind,i.to_version_id,i.to_version,i.check_details
 FROM delivery_v2_plan_items i WHERE i.env_id=$1 AND i.project_id=$2 AND i.action NOT IN ('skip','remove')
 AND NOT (i.waived AND i.execution_status='skipped') AND `
	const single = base + `i.service_name=$3 AND i.target_key=$4 FOR UPDATE`
	const batch = base + `(i.service_name,i.target_key) IN (SELECT * FROM unnest($3::text[], $4::text[])) ORDER BY i.id FOR UPDATE`
	var rows *sql.Rows
	var err error
	if len(plans) == 1 {
		for key := range plans {
			rows, err = tx.QueryContext(ctx, single, proj.EnvID, proj.ID, key.service, key.target)
		}
	} else {
		services, targets := make(pq.StringArray, 0, len(plans)), make(pq.StringArray, 0, len(plans))
		for key := range plans {
			services = append(services, key.service)
			targets = append(targets, key.target)
		}
		rows, err = tx.QueryContext(ctx, batch, proj.EnvID, proj.ID, services, targets)
	}
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var v verifyItem
		var raw []byte
		if err := rows.Scan(&v.service, &v.target, &v.id, &v.kind, &v.versionID, &v.version, &raw); err != nil {
			return err
		}
		if err := json.Unmarshal(raw, &v.details); err != nil {
			return planWriteError()
		}
		if v.kind == "database" {
			v.kind = execution.TargetExternal
		}
		if v.versionID == "" && v.version == "" {
			v.versionID, v.version = proj.TargetVersionID, proj.TargetVersion
		}
		*plans[v.verifyKey] = v
	}
	return rows.Err()
}

func (v *verifyItem) matches(meta *verifyStepInputMeta, tgt *execution.Target) bool {
	if v.id == "" || v.kind != tgt.TargetKind {
		return false
	}
	if v.versionID != "" && meta.VersionID != "" {
		return v.versionID == meta.VersionID
	}
	return v.version == "" || meta.Version == "" || v.version == meta.Version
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
		item.status = item.details.status(r.meta.TotalChecks)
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
	return writePlanRows(ctx, tx, len(events), `INSERT INTO delivery_v2_events(project_id,env_id,event_type,step_key,status,message,payload)
 SELECT $2,$1,'item.updated','verify',e->>'checkStatus',
 (e->>'serviceName')||' ['||(e->>'targetKey')||'] 检查 '||(e->>'checkName')||'：'||(e->>'message'),e
 FROM jsonb_array_elements($3) WITH ORDINALITY AS events(e,ord) ORDER BY ord`, proj.EnvID, proj.ID, raw)
}

// A probe does not require a ledger entry. Lock and count just the
// matching live versions, in a consistent order across projects. If a
// trigger suppresses any expected change, the kernel must also roll back.
func writeVerifyItemsTx(ctx context.Context, tx *sql.Tx, proj Project, items []*verifyItem) error {
	const start = `WITH changed AS (
 UPDATE delivery_v2_plan_items i SET check_status=q.state, check_details=q.details FROM `
	const finish = ` AS q(id,state,details,version_id,version)
 WHERE i.env_id=$1 AND i.project_id=$2 AND i.id=q.id
 RETURNING i.env_id,i.service_name,i.target_key,i.execution_id,i.check_status,q.version_id,q.version,
 -- Keep the two inventory kinds used by site.prepareInventoryEntryTx.
 CASE WHEN i.target_kind='container' THEN 'container' ELSE 'host' END AS target_kind
 ), tracked AS MATERIALIZED (
 SELECT l.env_id,l.service_name,l.target_key,c.check_status FROM changed c
 JOIN delivery_live_inventory l USING (env_id,service_name,target_key,target_kind)
 WHERE c.check_status IN ('passed','failed') AND (l.product='' OR $3='' OR l.product=$3)
 AND (c.execution_id='' OR l.last_execution_id='' OR c.execution_id=l.last_execution_id)
 AND CASE WHEN l.version_id<>'' AND c.version_id<>'' THEN l.version_id=c.version_id
 ELSE l.version='' OR c.version='' OR l.version=c.version END
 ORDER BY l.service_name,l.target_key FOR UPDATE OF l
 ), stamped AS (
 UPDATE delivery_live_inventory l SET last_check_status=t.check_status,last_check_at=now(),updated_at=now()
 FROM tracked t WHERE l.env_id=t.env_id AND l.service_name=t.service_name AND l.target_key=t.target_key
 RETURNING 1)
 SELECT (SELECT count(*) FROM changed), (SELECT count(*) FROM tracked)=(SELECT count(*) FROM stamped)`
	const single = start + `(VALUES ($4::text,$5::text,$6::jsonb,$7::text,$8::text))` + finish
	const batch = start + `unnest($4::text[],$5::text[],$6::jsonb[],$7::text[],$8::text[])` + finish
	n := len(items)
	var row *sql.Row
	if n == 1 {
		v := items[0]
		raw, err := json.Marshal(v.details)
		if err != nil {
			return planWriteError()
		}
		row = tx.QueryRowContext(ctx, single, proj.EnvID, proj.ID, proj.Product, v.id, v.status, raw, v.versionID, v.version)
	} else {
		ids, states, details := make(pq.StringArray, n), make(pq.StringArray, n), make(pq.StringArray, n)
		versionIDs, versions := make(pq.StringArray, n), make(pq.StringArray, n)
		for i, v := range items {
			raw, err := json.Marshal(v.details)
			if err != nil {
				return planWriteError()
			}
			ids[i], states[i], details[i], versionIDs[i], versions[i] = v.id, v.status, string(raw), v.versionID, v.version
		}
		row = tx.QueryRowContext(ctx, batch, proj.EnvID, proj.ID, proj.Product, ids, states, details, versionIDs, versions)
	}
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
