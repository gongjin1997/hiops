package workflow

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"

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

// extractRawSelectedServices inspects the optional "selectedServices" JSON entry
// from a decoded raw object so HTTP handlers distinguish omitted (absent),
// explicit null, wrong JSON type, and explicit array ([] or non-empty).
func extractRawSelectedServices(raw map[string]json.RawMessage) (sel []string, present bool, badType bool) {
	rawSel, exists := raw["selectedServices"]
	if !exists {
		return nil, false, false
	}
	trimmed := bytes.TrimSpace(rawSel)
	if bytes.Equal(trimmed, []byte("null")) {
		return []string{}, true, false
	}
	var parsed []string
	if err := json.Unmarshal(trimmed, &parsed); err != nil {
		return nil, true, true
	}
	if parsed == nil {
		parsed = []string{}
	}
	return parsed, true, false
}

// readProjectFields keeps omitted and explicit null selections distinct.
// Match the casing rules of encoding/json, but never let a second selection
// silently replace the first one before validation.
func readProjectFields(w http.ResponseWriter, r *http.Request) (map[string]json.RawMessage, bool) {
	invalid := func() (map[string]json.RawMessage, bool) {
		httpx.Fail(w, http.StatusBadRequest, "请求体 JSON 格式无效")
		return nil, false
	}
	dec := json.NewDecoder(r.Body)
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return invalid()
	}
	raw := make(map[string]json.RawMessage)
	for dec.More() {
		tok, err := dec.Token()
		key, ok := tok.(string)
		if err != nil || !ok {
			return invalid()
		}
		if strings.EqualFold(key, "selectedServices") {
			key = "selectedServices"
			if _, exists := raw[key]; exists {
				httpx.FailField(w, key, "选择的服务不能重复提交")
				return nil, false
			}
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return invalid()
		}
		raw[key] = value
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim('}') {
		return invalid()
	}
	if _, err := dec.Token(); err != io.EOF {
		return invalid()
	}
	return raw, true
}

// A replan can be unfrozen and still carry successful work from a previous
// run. Only proposals without execution evidence can be replaced by an edit.
func (p Project) editablePlan() bool {
	return commandAllowedStatuses["plan"][p.Status] && !p.PlanFrozen &&
		p.ExecutionRunID == "" && p.VerifyRunID == "" && p.ParamSnapshotID == ""
}

// Caller holds the project lock. Examine only the evidence columns, without
// decoding specs and check details for every proposed instance.
func (s *Service) invalidatePlanTx(ctx context.Context, tx *sql.Tx, p Project, actorID string) error {
	var total, replaceable int
	if err := tx.QueryRowContext(ctx, `SELECT count(*),count(*) FILTER (WHERE proposed) FROM (
 SELECT execution_id='' AND execution_step_id='' AND attempt_count=0
 AND execution_status IN ('pending','skipped','pending_manual_confirm')
 AND check_status IN ('pending','skipped') AND started_at IS NULL AND finished_at IS NULL AS proposed
 FROM delivery_v2_plan_items WHERE env_id=$1 AND project_id=$2 ORDER BY seq,id FOR UPDATE
 ) items`, p.EnvID, p.ID).Scan(&total, &replaceable); err != nil {
		return planWriteError()
	}
	if replaceable != total {
		return &GateError{Status: http.StatusConflict, Message: "计划已有执行或调测记录，不能修改范围，请重新规划或新建工程"}
	}
	if err := writePlanRows(ctx, tx, total, `DELETE FROM delivery_v2_plan_items WHERE env_id=$1 AND project_id=$2`, p.EnvID, p.ID); err != nil {
		return planWriteError()
	}
	return s.appendEventTx(ctx, tx, p.ID, p.EnvID, "plan.invalidated", "scene_confirm", StatusDraft,
		"服务范围或强制重装选择已更改，请重新生成计划", actorID,
		map[string]any{"previousPlanDigest": p.PlanDigest, "itemCount": total})
}
