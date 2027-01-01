package workflow

import (
	"context"
	"database/sql"
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/lib/pq"

	"hiops/internal/execution"
	"hiops/internal/store"
)

func verifyStepMeta(step *execution.Step) *VerificationInput {
	var meta VerificationInput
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

func (meta *VerificationInput) outcome(target *execution.Target) CheckOutcome {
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

// 检查没通过的原因。检查的原始消息里可能有地址和脚本输出，页面不显示它；
// 这里只认平台和节点自己写的几种说法，拿出其中的数字，换成一句固定的话。认不出来时不写原因。
var checkReasons = []struct {
	pattern *regexp.Regexp
	text    string
}{
	{regexp.MustCompile(`^检查脚本退出码 (-?\d+)（期望 (\d+)）`), "脚本退出码 $1，应为 $2"},
	{regexp.MustCompile(`^HTTP 状态码 (\d+) 不在期望范围 \[(\d+), (\d+)\] 内$`), "返回 $1，应在 $2 到 $3 之间"},
	{regexp.MustCompile(`^HTTP 状态码 (\d+) 不等于预期 (\d+)$`), "返回 $1，应为 $2"},
	{regexp.MustCompile(`^HTTP 响应内容未包含期望关键字$|^HTTP 响应体未包含预期内容$`), "返回的内容里没有要求的文字"},
	{regexp.MustCompile(`^进程实例数不足（匹配 (\d+)，要求至少 (\d+)）$`), "找到 $1 个进程，至少要 $2 个"},
	{regexp.MustCompile(`^容器工作负载 .* 就绪副本数 (\d+) 不等于期望值 (\d+)$`), "就绪 $1 个副本，应为 $2 个"},
	{regexp.MustCompile(`^当前环境未配置已启用的 Kubernetes 集群集成$`), "环境没有启用容器集群"},
	{regexp.MustCompile(`^(读取 Kubernetes 集群配置|查询容器工作负载状态)失败: `), "读不到容器集群里的状态"},
	{regexp.MustCompile(`^数据库连接检查失败，`), "数据库连不上"},
	{regexp.MustCompile(`^节点检查脚本 .* 未在当前环境登记$`), "检查脚本没有在这个环境登记"},
	{regexp.MustCompile(`^内核跳过了本项检查，`), "这次没有执行，请重新调测"},
	// 下面几种来自网络库，前面都有平台写的开头。
	{regexp.MustCompile(`^(HTTP|TCP) .*(超时|timeout|deadline exceeded)`), "等不到回应，超时了"},
	{regexp.MustCompile(`^(HTTP|TCP) .*connection refused`), "连接被拒绝，服务可能没有启动"},
	{regexp.MustCompile(`^(HTTP|TCP) .*no such host`), "域名解析不到"},
	{regexp.MustCompile(`^(HTTP|TCP) .*(no route to host|network is unreachable)`), "网络不通"},
	{regexp.MustCompile(`^(HTTP|TCP) .*(x509|certificate)`), "证书没有通过校验"},
	{regexp.MustCompile(`^(HTTP|TCP) .*(connection reset|EOF)`), "连接被对方断开"},
	{regexp.MustCompile(`^(进程检查|节点检查脚本执行|读取 HTTP 响应体)超时$`), "超时没有完成"},
}

// CheckReason 把一条没通过的检查消息换成可以直接显示的原因，认不出来时返回空。
func CheckReason(message string) string {
	message = strings.TrimSpace(message)
	for _, r := range checkReasons {
		if m := r.pattern.FindStringSubmatchIndex(message); m != nil {
			return string(r.pattern.ExpandString(nil, r.text, message, m))
		}
	}
	return ""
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

func (d *VerificationDetails) record(meta *VerificationInput, out CheckOutcome, attempt int) bool {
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
	id, kind, versionID, version, status, snapshotID string
	details                                          VerificationDetails
}

type verifyRecord struct {
	item   *verifyItem
	meta   *VerificationInput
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
	metas := make(map[*execution.Step]*VerificationInput)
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
		if meta == nil || meta.EnvID != proj.EnvID || meta.ProjectID != proj.ID ||
			meta.Product != proj.Product || meta.ParamSnapshotID == "" {
			continue
		}
		if tgt.ServiceName != meta.ServiceName || tgt.TargetKind != meta.TargetKind || !meta.Check.AppliesTo(meta.TargetKind) {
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
		if err := rows.Scan(&v.service, &v.target, &v.id, &v.kind, &v.versionID, &v.version, &v.snapshotID, &raw); err != nil {
			return err
		}
		if err := json.Unmarshal(raw, &v.details); err != nil {
			return planWriteError()
		}
		if !v.details.prepare() {
			return nil
		}
		*plans[v.instanceKey] = v
		return nil
	}, `SELECT i.service_name,i.target_key,i.id,i.target_kind,i.to_version_id,i.to_version,coalesce(i.param_snapshot_id,$5),i.check_details
 FROM delivery_v2_plan_items i WHERE i.environment_id=$1 AND i.project_id=$2 AND i.action NOT IN ('skip','remove')
 AND i.check_status NOT IN ('waived','skipped')
 AND (i.service_name,i.target_key) IN (SELECT * FROM unnest($3::text[], $4::text[])) ORDER BY i.id FOR UPDATE`,
		proj.EnvID, proj.ID, services, targets, proj.ParamSnapshotID)
}

func (v *verifyItem) matches(meta *VerificationInput, tgt *execution.Target) bool {
	return v.id != "" && v.snapshotID == meta.ParamSnapshotID && v.kind == tgt.TargetKind && v.details.TotalChecks == meta.TotalChecks &&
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
 i.target_kind,i.port
 ), tracked AS MATERIALIZED (
 SELECT l.environment_id,l.service_name,l.target_key,c.check_status FROM changed c
 JOIN delivery_live_inventory l USING (environment_id,service_name,target_key,target_kind)
 WHERE c.check_status IN ('passed','failed') AND l.product=$3
 AND (c.execution_id='' OR c.execution_id=l.last_execution_id)
 AND l.version_id=c.version_id AND l.version=c.version AND l.port=c.port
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
