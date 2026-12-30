package workflow

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"hiops/internal/delivery/site"
	"hiops/internal/httpx"
)

const maxSelectedServiceRunes = 256

func hasInvalidSelectionChars(s string) bool {
	if !utf8.ValidString(s) {
		return true
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

// ValidateSelectedServices validates and normalizes an explicit selectedServices list.
//
// Contract semantics (#160 e1471):
//   - nil slice means "omitted / unspecified": returns (nil, nil) so create preserves
//     default full-selection semantics and patch leaves existing selection untouched.
//   - non-nil empty slice ([]string{}) or whitespace-only entries means "explicitly
//     cleared": rejected with G05 422 VALIDATION_FAILED on field "selectedServices"
//     to prevent silently expanding back to all services during planning.
//   - non-empty slice: trims, drops blank entries, rejects control/invalid-UTF-8/oversized
//     entries, and deduplicates while preserving order. A list whose entries are all blank
//     counts as explicitly cleared.
func ValidateSelectedServices(raw []string, isUpdate bool) ([]string, error) {
	if raw == nil {
		return nil, nil
	}
	var fe httpx.FieldErrors
	emptyMsg := "请至少选择一个服务；如需默认选择全部服务，请省略 selectedServices 字段"
	if isUpdate {
		emptyMsg = "请至少选择一个服务，不能清空已选服务"
	}
	if len(raw) == 0 {
		fe.Add("selectedServices", emptyMsg)
		return nil, fe.Err()
	}

	seen := make(map[string]bool, len(raw))
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		if hasInvalidSelectionChars(item) {
			fe.Add("selectedServices", "所选服务名称包含无效字符")
			return nil, fe.Err()
		}
		name := strings.TrimSpace(item)
		if name == "" {
			continue
		}
		if len([]rune(name)) > maxSelectedServiceRunes {
			fe.Add("selectedServices", "所选服务名称长度不能超过 256 个字符")
			return nil, fe.Err()
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	if len(out) == 0 {
		fe.Add("selectedServices", emptyMsg)
		return nil, fe.Err()
	}
	return out, nil
}

const invalidReinstallName = "强制重装服务名称须为 1 到 256 个字符，且不能包含控制字符"

func validReinstallName(raw string) bool {
	name := strings.TrimSpace(raw)
	return name != "" && !hasInvalidSelectionChars(raw) && utf8.RuneCountInString(name) <= maxSelectedServiceRunes
}

// Omitted choices keep their previous values. An explicit empty array
// clears them. Preserve the first occurrence for display and audit.
func reinstallSelection(raw, selected []string) ([]string, error) {
	if raw == nil {
		return nil, nil
	}
	var fe httpx.FieldErrors
	allowed := toStringSet(selected)
	seen := make(map[string]bool, len(raw))
	names := make([]string, 0, len(raw))
	for _, v := range raw {
		name := strings.TrimSpace(v)
		if !validReinstallName(v) {
			fe.Add("forceReinstallServices", invalidReinstallName)
			return nil, fe.Err()
		}
		if len(selected) > 0 && !allowed[name] {
			fe.Add("forceReinstallServices", "强制重装服务须在本次选择的服务范围内")
			return nil, fe.Err()
		}
		if !seen[name] {
			seen[name] = true
			names = append(names, name)
		}
	}
	return names, nil
}

// Project creation, configuration and commands share strict JSON decoding.
// Only omitted fields keep their default. Null and duplicate fields are errors.
type projectFields struct {
	*httpx.JSONObject
	fields []string
}

func readProjectFields(w http.ResponseWriter, r *http.Request, optional bool) (*projectFields, bool) {
	obj, ok := httpx.ReadJSONObject(w, r, 2<<20, optional)
	if !ok {
		return nil, false
	}
	return &projectFields{JSONObject: obj}, true
}

func (p *projectFields) read(key, message string, dest any) {
	p.fields = append(p.fields, key)
	if !p.Has(key) {
		return
	}
	raw, ok := p.Value(key)
	if !p.Bad(key) && (!ok || json.Unmarshal(raw, dest) != nil) {
		p.Reject(key, message)
	}
}

func (p *projectFields) selection(selected, force *[]string) {
	p.read("selectedServices", "选择的服务须为字符串数组", selected)
	p.read("forceReinstallServices", "强制重装服务须为字符串数组", force)
}

func (p *projectFields) valid(w http.ResponseWriter) bool {
	p.Only(p.fields...)
	return p.OK(w)
}

// Keep the exact timestamp, including PostgreSQL's sub-millisecond precision.
func (p Project) checkUpdatedAt(expected *time.Time) error {
	if expected != nil && !p.UpdatedAt.Equal(*expected) {
		return &GateError{Status: http.StatusConflict, Message: "工程已更新，请核对最新状态后再操作"}
	}
	return nil
}

// A replan can be unfrozen and still carry successful work from a previous
// run. Only proposals without execution evidence can be replaced by an edit.
func (p Project) editablePlan() bool {
	return commandAllowedStatuses["plan"][p.Status] && !p.PlanFrozen &&
		p.ExecutionRunID == "" && p.VerifyRunID == "" && p.ParamSnapshotID == ""
}

func (p Project) planCommand(items []PlanItem) string {
	if p.editablePlan() && !slices.ContainsFunc(items, func(it PlanItem) bool { return receiptSucceeded(it.ExecutionStatus) }) {
		return "plan"
	}
	return "replan"
}

// PlanningScopeTx 固定工程所属的产品、版本和服务范围。已冻结的工程只读本次快照。
func PlanningScopeTx(ctx context.Context, tx *sql.Tx, env string, selection site.PlanSelection, write bool) (site.ProjectScope, error) {
	query := selectProject
	if write {
		query += " FOR SHARE"
	}
	p, err := scanProjectRow(tx.QueryRowContext(ctx, query, env, selection.ProjectID))
	if err != nil {
		return site.ProjectScope{}, err
	}
	if (selection.Product != "" && p.Product != selection.Product) || p.TargetVersionID != selection.VersionID || write && !p.editablePlan() {
		return site.ProjectScope{}, sql.ErrNoRows
	}
	scope := site.ProjectScope{Product: p.Product, Services: p.SelectedServices}
	if !p.PlanFrozen && !p.closed() {
		return scope, nil
	}
	scope.Snapshot = &site.ParameterSnapshotView{ID: p.ParamSnapshotID, Entries: []site.RedactedParamEntry{}}
	if p.ParamSnapshotID == "" {
		return scope, nil
	}
	items, err := loadPlanItemsWith(ctx, tx, env, p.ID)
	if err != nil {
		return site.ProjectScope{}, err
	}
	entries, err := snapshotParamsTx(ctx, tx, p, items, false)
	if err != nil {
		return site.ProjectScope{}, site.ErrPlanSnapshot
	}
	// 现场可以提前配置本次没有选择的服务。工程只呈现本次范围。
	for _, e := range entries {
		if e.ServiceName == "" || len(p.SelectedServices) == 0 || slices.Contains(p.SelectedServices, e.ServiceName) {
			scope.Snapshot.Entries = append(scope.Snapshot.Entries, e)
		}
	}
	return scope, nil
}

// Caller holds the project lock. Examine only the evidence columns, without
// decoding specs and check details for every proposed instance.
func (s *Service) invalidatePlanTx(ctx context.Context, tx *sql.Tx, p Project, actorID string) error {
	var total, replaceable int
	if err := tx.QueryRowContext(ctx, `SELECT count(*),count(*) FILTER (WHERE proposed) FROM (
 SELECT execution_id='' AND execution_step_id='' AND attempt_count=0
 AND execution_status IN ('pending','skipped','pending_manual_confirm')
 AND check_status IN ('pending','skipped') AND started_at IS NULL AND finished_at IS NULL AS proposed
 FROM delivery_v2_plan_items WHERE environment_id=$1 AND project_id=$2 ORDER BY seq,id FOR UPDATE
 ) items`, p.EnvID, p.ID).Scan(&total, &replaceable); err != nil {
		return planWriteError()
	}
	if replaceable != total {
		return &GateError{Status: http.StatusConflict, Message: "计划已有执行或调测记录，不能修改范围，请重新规划或新建工程"}
	}
	if err := writePlanRows(ctx, tx, total, `DELETE FROM delivery_v2_plan_items WHERE environment_id=$1 AND project_id=$2`, p.EnvID, p.ID); err != nil {
		return planWriteError()
	}
	return s.appendEventTx(ctx, tx, p.ID, p.EnvID, "plan.invalidated", p.CurrentStep, StatusDraft,
		"服务范围或强制重装选择已更改，请重新生成计划", actorID,
		map[string]any{"previousPlanDigest": p.PlanDigest, "itemCount": total})
}
