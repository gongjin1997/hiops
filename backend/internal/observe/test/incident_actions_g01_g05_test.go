package observe_test

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"unicode"

	"hiops/internal/app"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/observe"
	"hiops/internal/openapi"
	"hiops/internal/store"
	"hiops/internal/testkit/sampleproduct"
)

type incidentErrEnvelope struct {
	Error httpx.ErrorBody `json:"error"`
}

func doIncidentRaw(t *testing.T, h *sampleproduct.ClusterHarness, method, path string, rawBody *string, withAuth bool) (int, []byte) {
	t.Helper()
	var reader io.Reader
	if rawBody != nil {
		reader = strings.NewReader(*rawBody)
	}
	req, err := http.NewRequest(method, h.HTTP.URL+path, reader)
	if err != nil {
		t.Fatalf("NewRequest %s %s: %v", method, path, err)
	}
	if rawBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if withAuth {
		if h.AdminCookie != nil {
			req.AddCookie(h.AdminCookie)
		}
		if h.CSRFCookie != nil {
			req.AddCookie(h.CSRFCookie)
			if method != http.MethodGet && method != http.MethodHead {
				req.Header.Set("X-CSRF-Token", h.CSRFCookie.Value)
			}
		}
	}
	resp, err := h.HTTP.Client().Do(req)
	if err != nil {
		t.Fatalf("HTTP %s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response %s %s: %v", method, path, err)
	}
	return resp.StatusCode, body
}

func doIncidentJSON(t *testing.T, h *sampleproduct.ClusterHarness, method, path string, payload any, wantStatus int, out any) []byte {
	t.Helper()
	var ptr *string
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("marshal payload: %v", err)
		}
		s := string(b)
		ptr = &s
	}
	st, raw := doIncidentRaw(t, h, method, path, ptr, true)
	if wantStatus > 0 && st != wantStatus {
		t.Fatalf("%s %s: got HTTP %d, want %d: %s", method, path, st, wantStatus, string(raw))
	}
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			t.Fatalf("unmarshal %s %s: %v (body=%s)", method, path, err, string(raw))
		}
	}
	return raw
}

func assertIncidentValidationFields(t *testing.T, label string, status int, raw []byte, wantFields []string, forbiddenEchoes ...string) []httpx.FieldError {
	t.Helper()
	if status != http.StatusUnprocessableEntity {
		t.Fatalf("%s: got HTTP %d, want 422: %s", label, status, string(raw))
	}
	rawStr := string(raw)
	for _, secret := range forbiddenEchoes {
		if secret != "" && strings.Contains(rawStr, secret) {
			t.Fatalf("%s: response leaked forbidden string %q in %s", label, secret, rawStr)
		}
	}
	var env incidentErrEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("%s: decode error envelope: %v (body=%s)", label, err, rawStr)
	}
	if env.Error.Code != httpx.ErrCodeValidationFailed {
		t.Fatalf("%s: code=%q, want %q (body=%s)", label, env.Error.Code, httpx.ErrCodeValidationFailed, rawStr)
	}
	if strings.TrimSpace(env.Error.Message) == "" {
		t.Fatalf("%s: empty error message: %s", label, rawStr)
	}
	if env.Error.Details == nil {
		t.Fatalf("%s: missing details in %s", label, rawStr)
	}
	rawFields, err := json.Marshal(env.Error.Details["fields"])
	if err != nil {
		t.Fatalf("%s: marshal details.fields: %v", label, err)
	}
	var fields []httpx.FieldError
	if err := json.Unmarshal(rawFields, &fields); err != nil {
		t.Fatalf("%s: unmarshal details.fields: %v (raw=%s)", label, err, string(rawFields))
	}
	if len(fields) == 0 {
		t.Fatalf("%s: empty details.fields in %s", label, rawStr)
	}
	seen := make(map[string]bool, len(fields))
	for _, f := range fields {
		if strings.TrimSpace(f.Field) == "" || strings.TrimSpace(f.Message) == "" {
			t.Fatalf("%s: incomplete field error %+v", label, f)
		}
		seen[f.Field] = true
	}
	for _, wf := range wantFields {
		if !seen[wf] {
			t.Fatalf("%s: missing field %q in %+v (body=%s)", label, wf, fields, rawStr)
		}
	}
	return fields
}

func seedSyntheticIncident(t *testing.T, db *sql.DB, project, kind, sourceID, name, state string, resolved bool) int64 {
	t.Helper()
	var resolvedAt any
	if resolved {
		resolvedAt = "2026-01-01T00:00:00Z"
	}
	var id int64
	err := db.QueryRow(`INSERT INTO observe_incidents(environment_id, kind, source_id, name, state, source_resolved_at)
		VALUES($1, $2, $3, $4, $5, $6::timestamptz) RETURNING id`,
		project, kind, sourceID, name, state, resolvedAt).Scan(&id)
	if err != nil {
		t.Fatalf("seedSyntheticIncident(%s, %s): %v", project, sourceID, err)
	}
	return id
}

func countIncidentHistories(t *testing.T, db *sql.DB, incidentID int64) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM observe_incident_histories WHERE incident=$1`, incidentID).Scan(&n); err != nil {
		t.Fatalf("count observe_incident_histories: %v", err)
	}
	return n
}

func countIncidentAudits(t *testing.T, db *sql.DB, project, action, resourceID string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM audit_env_events WHERE environment_id=$1 AND action=$2 AND resource_id=$3`, project, action, resourceID).Scan(&n); err != nil {
		t.Fatalf("count audit_env_events(%s): %v", action, err)
	}
	return n
}

func loginIncidentUser(t *testing.T, h *sampleproduct.ClusterHarness, username string) (*sampleproduct.ClusterHarness, string) {
	t.Helper()
	var person struct {
		Account           struct{ ID string }
		TemporaryPassword string
	}
	h.API(http.MethodPost, "/api/v1/accounts", map[string]string{"username": username, "name": username}, http.StatusCreated, &person)
	member := *h
	member.AdminCookie, member.CSRFCookie = nil, nil
	doLogin := func(pass string) {
		member.AdminCookie, member.CSRFCookie = nil, nil
		res := member.DoRaw(http.MethodPost, "/api/v1/login", map[string]string{"username": username, "password": pass}, nil)
		defer res.Body.Close()
		for _, cookie := range res.Cookies() {
			switch cookie.Name {
			case httpx.SessionCookieName:
				member.AdminCookie = cookie
			case httpx.CSRFCookieName:
				member.CSRFCookie = cookie
			}
		}
		if res.StatusCode != http.StatusOK || member.AdminCookie == nil || member.CSRFCookie == nil {
			t.Fatalf("login %s failed with status %d", username, res.StatusCode)
		}
	}
	doLogin(person.TemporaryPassword)
	permanent := "IncUser9!" + store.UID()[:16]
	member.API(http.MethodPost, "/api/v1/me/password", map[string]string{"current": person.TemporaryPassword, "new": permanent}, http.StatusOK, nil)
	doLogin(permanent)
	return &member, person.Account.ID
}

func hasChineseHan(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

func assertIncidentActionOpenAPI(t *testing.T, label string, doc openapi.Document, specs []httpx.RouteSpec) {
	t.Helper()
	const canonicalPath = "/environments/{environment}/incidents/{incident}/actions"

	if hits := openapi.CheckISS24Typos(doc); len(hits) > 0 {
		t.Fatalf("%s: ISS-24 typos: %v", label, hits)
	}
	problems := openapi.ValidateDomainWriteContracts(specs, doc, func(spec httpx.RouteSpec) bool {
		return spec.Pattern == canonicalPath
	})
	if len(problems) > 0 {
		t.Fatalf("%s: ValidateDomainWriteContracts failed:\n%s", label, strings.Join(problems, "\n"))
	}

	pathItem, ok := doc.Paths[canonicalPath]
	if !ok {
		t.Fatalf("%s: missing path %s", label, canonicalPath)
	}
	op, ok := pathItem["post"].(map[string]any)
	if !ok {
		t.Fatalf("%s: missing post op on %s", label, canonicalPath)
	}
	if gotID, _ := op["operationId"].(string); gotID != "postEnvironmentsEnvironmentIncidentsIncidentActions" {
		t.Fatalf("%s: operationId=%q, want postEnvironmentsEnvironmentIncidentsIncidentActions", label, gotID)
	}
	if scope, _ := op["x-hiops-scope"].(string); scope != string(httpx.ScopeEnvironment) {
		t.Fatalf("%s: scope=%q, want environment", label, scope)
	}
	tagsRaw, _ := json.Marshal(op["tags"])
	if string(tagsRaw) != `["observe"]` {
		t.Fatalf("%s: tags=%s, want [\"observe\"]", label, string(tagsRaw))
	}
	permsRaw, _ := json.Marshal(op["x-hiops-permissions"])
	if !strings.Contains(string(permsRaw), `"`+perm.PermObserveAlertHandle+`"`) {
		t.Fatalf("%s: permissions=%s missing %s", label, string(permsRaw), perm.PermObserveAlertHandle)
	}
	summary, _ := op["summary"].(string)
	if !hasChineseHan(summary) || !strings.Contains(summary, "告警") {
		t.Fatalf("%s: summary=%q missing Chinese hint", label, summary)
	}
	desc, _ := op["description"].(string)
	if !hasChineseHan(desc) {
		t.Fatalf("%s: missing Chinese description", label)
	}

	rb, ok := op["requestBody"].(map[string]any)
	if !ok || rb["required"] != true {
		t.Fatalf("%s: missing required requestBody: %+v", label, op["requestBody"])
	}
	rbContent, _ := rb["content"].(map[string]any)
	rbJSON, _ := rbContent["application/json"].(map[string]any)
	rbSchema, _ := rbJSON["schema"].(map[string]any)
	if ref, _ := rbSchema["$ref"].(string); ref != "#/components/schemas/IncidentActionRequest" {
		t.Fatalf("%s: requestBody $ref=%q, want IncidentActionRequest", label, ref)
	}

	responses, _ := op["responses"].(map[string]any)
	okResp, _ := responses["200"].(map[string]any)
	respContent, _ := okResp["content"].(map[string]any)
	respJSON, _ := respContent["application/json"].(map[string]any)
	respSchema, _ := respJSON["schema"].(map[string]any)
	if ref, _ := respSchema["$ref"].(string); ref != "#/components/schemas/IncidentActionView" {
		t.Fatalf("%s: response 200 $ref=%q, want IncidentActionView", label, ref)
	}

	for _, name := range []string{"IncidentActionRequest", "IncidentActionView"} {
		schemaObj, ok := doc.Components.Schemas[name].(map[string]any)
		if !ok {
			t.Fatalf("%s: missing schema %s", label, name)
		}
		props, _ := schemaObj["properties"].(map[string]any)
		if len(props) == 0 {
			t.Fatalf("%s: schema %s has no properties", label, name)
		}
		for propName, rawProp := range props {
			pm, _ := rawProp.(map[string]any)
			title, _ := pm["title"].(string)
			pdesc, _ := pm["description"].(string)
			if !hasChineseHan(title) || !hasChineseHan(pdesc) {
				t.Fatalf("%s: %s.%s missing Chinese title/description: title=%q desc=%q", label, name, propName, title, pdesc)
			}
		}
		if _, dup := doc.Components.Schemas["Observe"+name]; dup {
			t.Fatalf("%s: unexpected duplicate reflected schema Observe%s", label, name)
		}
	}

	reqSchema := doc.Components.Schemas["IncidentActionRequest"].(map[string]any)
	reqRequired, _ := json.Marshal(reqSchema["required"])
	if string(reqRequired) != `["action","revision"]` {
		t.Fatalf("%s: IncidentActionRequest required=%s", label, string(reqRequired))
	}
	reqProps := reqSchema["properties"].(map[string]any)
	actionEnum, _ := json.Marshal(reqProps["action"].(map[string]any)["enum"])
	if string(actionEnum) != `["ack","close"]` {
		t.Fatalf("%s: action enum=%s", label, string(actionEnum))
	}
	revProp := reqProps["revision"].(map[string]any)
	revMin, _ := json.Marshal(revProp["minimum"])
	revMax, _ := json.Marshal(revProp["maximum"])
	if revProp["type"] != "integer" || string(revMin) != "1" || string(revMax) != "2147483647" {
		t.Fatalf("%s: unexpected revision schema: %+v", label, revProp)
	}
	reasonProp := reqProps["reason"].(map[string]any)
	if reasonProp["type"] != "string" {
		t.Fatalf("%s: unexpected reason type: %+v", label, reasonProp)
	}
	if _, hasMin := reasonProp["minLength"]; hasMin {
		t.Fatalf("%s: reason must not set Unicode char minLength (ChangeReason validates UTF-8 bytes): %+v", label, reasonProp)
	}
	if _, hasMax := reasonProp["maxLength"]; hasMax {
		t.Fatalf("%s: reason must not set Unicode char maxLength (ChangeReason validates UTF-8 bytes): %+v", label, reasonProp)
	}
	reasonDesc, _ := reasonProp["description"].(string)
	if !strings.Contains(reasonDesc, "UTF-8") || !strings.Contains(reasonDesc, "选填") || !strings.Contains(reasonDesc, "2400 字节") || !strings.Contains(reasonDesc, "NUL") {
		t.Fatalf("%s: reason description must state optional, UTF-8 2400 byte & NUL semantics, got %q", label, reasonDesc)
	}

	viewSchema := doc.Components.Schemas["IncidentActionView"].(map[string]any)
	viewRequired, _ := json.Marshal(viewSchema["required"])
	if string(viewRequired) != `["id","state","revision"]` {
		t.Fatalf("%s: IncidentActionView required=%s", label, string(viewRequired))
	}
	viewProps := viewSchema["properties"].(map[string]any)
	stateEnum, _ := json.Marshal(viewProps["state"].(map[string]any)["enum"])
	if string(stateEnum) != `["acknowledged","closed"]` {
		t.Fatalf("%s: state enum=%s", label, string(stateEnum))
	}
}

// TestIncidentActionsOpenAPIOfflineContracts verifies the offline OpenAPI 3.1 contract
// for POST /environments/{environment}/incidents/{incident}/actions without requiring PG.
func TestIncidentActionsOpenAPIOfflineContracts(t *testing.T) {
	doc, specs := app.CollectOpenAPIWithSpecs()
	assertIncidentActionOpenAPI(t, "offline", doc, specs)
}

// TestIncidentActionsOpenAPIRuntimeContractsPG16 verifies live loopback /api/v1/openapi.json
// matches the offline contracts and passes ValidateDomainWriteContracts after wire round-trip.
func TestIncidentActionsOpenAPIRuntimeContractsPG16(t *testing.T) {
	_, specs := app.CollectOpenAPIWithSpecs()
	h := sampleproduct.NewClusterHarness(t, 0)
	var runtimeDoc openapi.Document
	h.API(http.MethodGet, "/api/v1/openapi.json", nil, http.StatusOK, &runtimeDoc)
	assertIncidentActionOpenAPI(t, "runtime", runtimeDoc, specs)
}

// TestIncidentActionsG05StateTransitionsHistoryAndAuditPG16 verifies valid ack/close transitions,
// detail read-back, history & audit atomicity, stale revision & invalid transition 409 conflicts,
// invalid path 404, full G05 422 details.fields matrix, 400 malformed/empty/trailing, zero DB/history/audit
// writes on rejection, and zero sensitive value or unsafe key echo on isolated PG16 synthetic incidents.
func TestIncidentActionsG05StateTransitionsHistoryAndAuditPG16(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	envID := h.EnvID

	incA := seedSyntheticIncident(t, h.DB, envID, "service_check", "syn-check-a", "核心接口连续失败", "open", false)
	incB := seedSyntheticIncident(t, h.DB, envID, "api", "/api/v1/syn-b", "接口错误率告警", "open", false)
	incC := seedSyntheticIncident(t, h.DB, envID, "release", "syn-rel-c", "发布失败告警", "open", false)
	incResolved := seedSyntheticIncident(t, h.DB, envID, "workflow", "syn-wf-d", "已自动恢复告警", "resolved", true)

	actionURL := func(id any) string {
		return fmt.Sprintf("/api/v1/environments/%s/incidents/%v/actions", envID, id)
	}
	detailURL := func(id int64) string {
		return fmt.Sprintf("/api/v1/environments/%s/incidents/%d", envID, id)
	}

	// 1. Valid open -> ack -> close lifecycle on incA + detail/history/audit verification.
	var ackView observe.IncidentActionView
	doIncidentJSON(t, h, http.MethodPost, actionURL(incA), map[string]any{
		"action":   "ack",
		"revision": 1,
		"reason":   "值班人员已接手定位",
	}, http.StatusOK, &ackView)
	if ackView.ID != incA || ackView.State != "acknowledged" || ackView.Revision != 2 {
		t.Fatalf("ack view mismatch: %+v", ackView)
	}
	var detail struct {
		Incident map[string]any   `json:"incident"`
		History  []map[string]any `json:"history"`
	}
	h.API(http.MethodGet, detailURL(incA), nil, http.StatusOK, &detail)
	if detail.Incident["state"] != "acknowledged" || detail.Incident["revision"] != float64(2) || len(detail.History) != 1 {
		t.Fatalf("detail read-back after ack mismatch: %+v", detail)
	}
	if detail.History[0]["action"] != "ack" || detail.History[0]["reason"] != "值班人员已接手定位" {
		t.Fatalf("history[0] mismatch: %+v", detail.History[0])
	}
	if got := countIncidentAudits(t, h.DB, envID, "incident.ack", strconv.FormatInt(incA, 10)); got != 1 {
		t.Fatalf("expected 1 incident.ack audit, got %d", got)
	}

	// Duplicate ack on acknowledged -> 409, stale revision close -> 409, zero extra history/audit.
	doIncidentJSON(t, h, http.MethodPost, actionURL(incA), map[string]any{
		"action":   "ack",
		"revision": 2,
		"reason":   "重复确认应返回冲突",
	}, http.StatusConflict, nil)
	doIncidentJSON(t, h, http.MethodPost, actionURL(incA), map[string]any{
		"action":   "close",
		"revision": 1,
		"reason":   "过期修订关闭应冲突",
	}, http.StatusConflict, nil)
	if countIncidentHistories(t, h.DB, incA) != 1 || countIncidentAudits(t, h.DB, envID, "incident.ack", strconv.FormatInt(incA, 10)) != 1 {
		t.Fatalf("409 conflicts wrote unexpected history or audit")
	}

	// Valid acknowledged -> close on incA (rev 2 -> 3).
	var closeView observe.IncidentActionView
	doIncidentJSON(t, h, http.MethodPost, actionURL(incA), map[string]any{
		"action":   "close",
		"revision": 2,
		"reason":   "根因已修复并恢复正常",
	}, http.StatusOK, &closeView)
	if closeView.ID != incA || closeView.State != "closed" || closeView.Revision != 3 {
		t.Fatalf("close view mismatch: %+v", closeView)
	}
	h.API(http.MethodGet, detailURL(incA), nil, http.StatusOK, &detail)
	if detail.Incident["state"] != "closed" || detail.Incident["revision"] != float64(3) || len(detail.History) != 2 {
		t.Fatalf("detail read-back after close mismatch: %+v", detail)
	}
	if got := countIncidentAudits(t, h.DB, envID, "incident.close", strconv.FormatInt(incA, 10)); got != 1 {
		t.Fatalf("expected 1 incident.close audit, got %d", got)
	}

	// Closed incident rejects both ack and close with 409.
	for _, act := range []string{"ack", "close"} {
		doIncidentJSON(t, h, http.MethodPost, actionURL(incA), map[string]any{
			"action":   act,
			"revision": 3,
			"reason":   "已关闭告警不可再次处置",
		}, http.StatusConflict, nil)
	}

	// 2. Direct open -> close on incB (rev 1 -> 2).
	var directClose observe.IncidentActionView
	doIncidentJSON(t, h, http.MethodPost, actionURL(incB), map[string]any{
		"action":   "close",
		"revision": 1,
		"reason":   "误报告警直接关闭",
	}, http.StatusOK, &directClose)
	if directClose.ID != incB || directClose.State != "closed" || directClose.Revision != 2 {
		t.Fatalf("direct close mismatch: %+v", directClose)
	}

	// 3. Resolved incident rejects ack/close with 409; nonexistent numeric id -> 409; invalid path -> 404.
	doIncidentJSON(t, h, http.MethodPost, actionURL(incResolved), map[string]any{
		"action":   "close",
		"revision": 1,
		"reason":   "已恢复告警不可关闭",
	}, http.StatusConflict, nil)
	doIncidentJSON(t, h, http.MethodPost, actionURL(99999999), map[string]any{
		"action":   "ack",
		"revision": 1,
		"reason":   "不存在编号返回冲突",
	}, http.StatusConflict, nil)
	for _, badID := range []any{"not-a-num", 0, -5} {
		doIncidentJSON(t, h, http.MethodPost, actionURL(badID), map[string]any{
			"action":   "ack",
			"revision": 1,
			"reason":   "非法路径参数返回404",
		}, http.StatusNotFound, nil)
	}

	// 4. Full G05 invalid input matrix on open incC -> 422 details.fields / 400, ZERO mutations/history/audit, ZERO secret echo.
	const secretVal = "TOP_SECRET_INCIDENT_VAL_7319"
	const unsafeKey = "bad\nkey$secret"
	incCURL := actionURL(incC)

	// 4a. Missing all 3 fields & explicit nulls.
	for _, body := range []string{`{}`, `{"action":null,"revision":null,"reason":null}`} {
		s := body
		st, raw := doIncidentRaw(t, h, http.MethodPost, incCURL, &s, true)
		assertIncidentValidationFields(t, "missing-"+body, st, raw, []string{"action", "revision"})
	}

	// 4b. Multi-field invalid across all 3 fields in one pass.
	multiBad := fmt.Sprintf(`{"action":"resolve_%s","revision":0,"reason":"a\u0000b"}`, secretVal)
	st, raw := doIncidentRaw(t, h, http.MethodPost, incCURL, &multiBad, true)
	assertIncidentValidationFields(t, "multi-invalid", st, raw, []string{"action", "revision", "reason"}, secretVal)

	// 4c. Action edge cases (empty, uppercase, surrounding whitespace, wrong type).
	for _, badAct := range []string{
		`{"action":"","revision":1,"reason":"有效处置说明"}`,
		`{"action":"ACK","revision":1,"reason":"有效处置说明"}`,
		`{"action":" ack ","revision":1,"reason":"有效处置说明"}`,
		fmt.Sprintf(`{"action":{"nested":%q},"revision":1,"reason":"有效处置说明"}`, secretVal),
		`{"action":123,"revision":1,"reason":"有效处置说明"}`,
	} {
		s := badAct
		st, raw = doIncidentRaw(t, h, http.MethodPost, incCURL, &s, true)
		assertIncidentValidationFields(t, "bad-action", st, raw, []string{"action"}, secretVal)
	}

	// 4d. Revision edge cases (0, negative, int4 overflow, int64 overflow, float, sci, string, bool, object).
	for _, badRev := range []string{
		`{"action":"ack","revision":0,"reason":"有效处置说明"}`,
		`{"action":"ack","revision":-3,"reason":"有效处置说明"}`,
		`{"action":"ack","revision":2147483648,"reason":"有效处置说明"}`,
		`{"action":"ack","revision":99999999999999999999999,"reason":"有效处置说明"}`,
		`{"action":"ack","revision":1.5,"reason":"有效处置说明"}`,
		`{"action":"ack","revision":1.0,"reason":"有效处置说明"}`,
		`{"action":"ack","revision":1e1,"reason":"有效处置说明"}`,
		`{"action":"ack","revision":"1","reason":"有效处置说明"}`,
		`{"action":"ack","revision":true,"reason":"有效处置说明"}`,
		fmt.Sprintf(`{"action":"ack","revision":{"v":%q},"reason":"有效处置说明"}`, secretVal),
	} {
		s := badRev
		st, raw = doIncidentRaw(t, h, http.MethodPost, incCURL, &s, true)
		assertIncidentValidationFields(t, "bad-revision-"+badRev, st, raw, []string{"revision"}, secretVal)
	}

	// 4e. Reason UTF-8 byte boundary matrix (187-33-A):
	// Rejects: whitespace-only, 2-byte ASCII ("ok"), padded 2-byte ("  ok  "), 801 CJK chars (2403 bytes),
	// raw 2401 bytes with leading space (" " + 800 CJK), 2401 ASCII bytes, NUL char, and non-strings -> 0 writes!
	overlongCJK, _ := json.Marshal(map[string]any{
		"action":   "ack",
		"revision": 1,
		"reason":   strings.Repeat("好", 801),
	})
	paddedOverlongCJK, _ := json.Marshal(map[string]any{
		"action":   "ack",
		"revision": 1,
		"reason":   " " + strings.Repeat("好", 800),
	})
	overlongASCII, _ := json.Marshal(map[string]any{
		"action":   "ack",
		"revision": 1,
		"reason":   strings.Repeat("z", 2401),
	})
	for _, badReason := range []string{
		string(overlongCJK),
		string(paddedOverlongCJK),
		string(overlongASCII),
		fmt.Sprintf(`{"action":"ack","revision":1,"reason":"好\u0000%s"}`, secretVal),
		fmt.Sprintf(`{"action":"ack","revision":1,"reason":{"msg":%q}}`, secretVal),
		`{"action":"ack","revision":1,"reason":999}`,
	} {
		s := badReason
		st, raw = doIncidentRaw(t, h, http.MethodPost, incCURL, &s, true)
		assertIncidentValidationFields(t, "bad-reason", st, raw, []string{"reason"}, secretVal)
	}

	// Valid UTF-8 byte boundary acceptance matrix (each on its own fresh open incident):
	// single CJK "好" (1 char / 3 bytes), padded "  好  " (trimmed 3 bytes / raw 7 bytes),
	// 3-byte ASCII "abc", 800 CJK chars (2400 bytes), and 2400 ASCII bytes -> all 200 OK + history + audit!
	validByteCases := []struct {
		name   string
		reason string
	}{
		{"empty-optional", ""},
		{"blank-optional", "   "},
		{"short-ok", "ok"},
		{"single-cjk-3bytes", "好"},
		{"padded-cjk-3bytes", "  好  "},
		{"ascii-3bytes", "abc"},
		{"cjk-800-2400bytes", strings.Repeat("好", 800)},
		{"ascii-2400bytes", strings.Repeat("z", 2400)},
	}
	for idx, tc := range validByteCases {
		id := seedSyntheticIncident(t, h.DB, envID, "service_check", fmt.Sprintf("syn-utf8-%d", idx), "字节边界-"+tc.name, "open", false)
		var v observe.IncidentActionView
		doIncidentJSON(t, h, http.MethodPost, actionURL(id), map[string]any{
			"action":   "ack",
			"revision": 1,
			"reason":   tc.reason,
		}, http.StatusOK, &v)
		if v.ID != id || v.State != "acknowledged" || v.Revision != 2 {
			t.Fatalf("utf8 valid case %s mismatch: %+v", tc.name, v)
		}
		if countIncidentHistories(t, h.DB, id) != 1 || countIncidentAudits(t, h.DB, envID, "incident.ack", strconv.FormatInt(id, 10)) != 1 {
			t.Fatalf("utf8 valid case %s missing history/audit", tc.name)
		}
	}

	// 4f. Duplicate keys & unknown safe/unsafe keys -> zero echo of secrets or unsafe keys.
	dupAll := `{"action":"ack","action":"close","revision":1,"revision":2,"reason":"第一条说明","reason":"第二条说明"}`
	st, raw = doIncidentRaw(t, h, http.MethodPost, incCURL, &dupAll, true)
	assertIncidentValidationFields(t, "dup-all", st, raw, []string{"action", "revision", "reason"})

	unknownKeys := fmt.Sprintf(`{"action":"ack","revision":1,"reason":"有效处置说明","extraSafe":%q,%q:%q}`, secretVal, unsafeKey, secretVal)
	st, raw = doIncidentRaw(t, h, http.MethodPost, incCURL, &unknownKeys, true)
	assertIncidentValidationFields(t, "unknown-keys", st, raw, []string{"extraSafe", "body"}, secretVal, unsafeKey)

	invalid := `{"action":"ack","\u0061ction":"close","revision":null,"revision":1,"reason":[],"extra":1}`
	st, raw = doIncidentRaw(t, h, http.MethodPost, incCURL, &invalid, true)
	fields := assertIncidentValidationFields(t, "duplicate-and-type", st, raw, []string{"action", "revision", "reason", "extra"})
	if len(fields) != 4 {
		t.Fatalf("want one error per field, got %v", fields)
	}

	// 4g. Non-object JSON -> 422 body; empty/malformed/trailing -> 400.
	for _, nonObj := range []string{`[]`, `null`, `"text"`, `123`, `true`} {
		s := nonObj
		st, raw = doIncidentRaw(t, h, http.MethodPost, incCURL, &s, true)
		assertIncidentValidationFields(t, "non-object-"+nonObj, st, raw, []string{"body"})
	}
	st, _ = doIncidentRaw(t, h, http.MethodPost, incCURL, nil, true)
	if st != http.StatusBadRequest {
		t.Fatalf("nil body: got %d want 400", st)
	}
	for _, broken := range []string{"", "  \n", `{"action":`, `{"action":"ack","revision":1,"reason":"有效处置说明"}{"x":1}`} {
		s := broken
		st, _ = doIncidentRaw(t, h, http.MethodPost, incCURL, &s, true)
		if st != http.StatusBadRequest {
			t.Fatalf("malformed %q: got %d want 400", broken, st)
		}
	}

	// Confirm incC is still open @ revision 1 with 0 history and 0 audit rows!
	var stateC string
	var revC int
	if err := h.DB.QueryRow(`SELECT state, revision FROM observe_incidents WHERE id=$1`, incC).Scan(&stateC, &revC); err != nil {
		t.Fatal(err)
	}
	if stateC != "open" || revC != 1 || countIncidentHistories(t, h.DB, incC) != 0 ||
		countIncidentAudits(t, h.DB, envID, "incident.ack", strconv.FormatInt(incC, 10)) != 0 ||
		countIncidentAudits(t, h.DB, envID, "incident.close", strconv.FormatInt(incC, 10)) != 0 {
		t.Fatalf("invalid requests mutated incC: state=%q rev=%d hist=%d", stateC, revC, countIncidentHistories(t, h.DB, incC))
	}
}

// TestIncidentActionsPermissionsEnvIsolationAndConcurrencyPG16 verifies permission-first
// enforcement (401 unauth, 403 viewer, 404/403 outsider, 200 operator), strict cross-env
// isolation, and 6-way concurrent optimistic-locking conflict resolution under -race.
func TestIncidentActionsPermissionsEnvIsolationAndConcurrencyPG16(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	envA := h.EnvID

	var envBResp struct {
		ID string `json:"id"`
	}
	h.API(http.MethodPost, "/api/v1/system/environments", map[string]any{
		"name":      "inc-iso-env-" + store.UID()[:6],
		"class":     "staging",
		"stageRoot": t.TempDir(),
	}, http.StatusCreated, &envBResp)
	envB := envBResp.ID

	incA := seedSyntheticIncident(t, h.DB, envA, "service_check", "iso-check-a", "环境A隔离告警", "open", false)
	incRace := seedSyntheticIncident(t, h.DB, envA, "api", "/api/v1/iso-race", "环境A并发竞争告警", "open", false)
	incB := seedSyntheticIncident(t, h.DB, envB, "service_check", "iso-check-b", "环境B隔离告警", "open", false)

	urlA := fmt.Sprintf("/api/v1/environments/%s/incidents/%d/actions", envA, incA)
	urlCross := fmt.Sprintf("/api/v1/environments/%s/incidents/%d/actions", envB, incA)
	urlB := fmt.Sprintf("/api/v1/environments/%s/incidents/%d/actions", envB, incB)

	viewer, viewerID := loginIncidentUser(t, h, "inc_view_"+store.UID()[:6])
	h.API(http.MethodPut, fmt.Sprintf("/api/v1/system/environments/%s/members/%s", envA, viewerID), map[string]string{"level": "read"}, http.StatusOK, nil)

	outsider, _ := loginIncidentUser(t, h, "inc_out_"+store.UID()[:6])

	operator, opID := loginIncidentUser(t, h, "inc_op_"+store.UID()[:6])
	h.API(http.MethodPut, fmt.Sprintf("/api/v1/system/environments/%s/members/%s", envA, opID), map[string]string{"level": "operate"}, http.StatusOK, nil)

	validBody := `{"action":"ack","revision":1,"reason":"权限测试处置说明"}`
	invalidBody := `{}`

	// 1. Permission-first checks (valid, invalid {}, and nil bodies).
	for _, bodyPtr := range []*string{&validBody, &invalidBody, nil} {
		st, raw := doIncidentRaw(t, h, http.MethodPost, urlA, bodyPtr, false)
		if st != http.StatusUnauthorized {
			t.Fatalf("unauth: got %d want 401 (%s)", st, string(raw))
		}
		st, raw = doIncidentRaw(t, viewer, http.MethodPost, urlA, bodyPtr, true)
		if st != http.StatusForbidden {
			t.Fatalf("viewer: got %d want 403 (%s)", st, string(raw))
		}
		st, raw = doIncidentRaw(t, outsider, http.MethodPost, urlA, bodyPtr, true)
		if st != http.StatusNotFound && st != http.StatusForbidden {
			t.Fatalf("outsider: got %d want 404/403 (%s)", st, string(raw))
		}
	}

	// 2. Cross-environment isolation: envB cannot read or mutate envA's incident.
	doIncidentJSON(t, h, http.MethodGet, fmt.Sprintf("/api/v1/environments/%s/incidents/%d", envB, incA), nil, http.StatusNotFound, nil)
	doIncidentJSON(t, h, http.MethodPost, urlCross, map[string]any{
		"action":   "ack",
		"revision": 1,
		"reason":   "跨环境尝试确认应被隔离",
	}, http.StatusConflict, nil)

	var stateA string
	var revA int
	if err := h.DB.QueryRow(`SELECT state, revision FROM observe_incidents WHERE id=$1`, incA).Scan(&stateA, &revA); err != nil {
		t.Fatal(err)
	}
	if stateA != "open" || revA != 1 || countIncidentHistories(t, h.DB, incA) != 0 {
		t.Fatalf("denied/cross-env calls mutated incA: state=%q rev=%d", stateA, revA)
	}

	// 3. Operator succeeds on envA (ack -> close) and is denied on envB.
	var opAck, opClose observe.IncidentActionView
	doIncidentJSON(t, operator, http.MethodPost, urlA, map[string]any{
		"action":   "ack",
		"revision": 1,
		"reason":   "操作员接手处理告警",
	}, http.StatusOK, &opAck)
	if opAck.State != "acknowledged" || opAck.Revision != 2 {
		t.Fatalf("operator ack mismatch: %+v", opAck)
	}
	doIncidentJSON(t, operator, http.MethodPost, urlA, map[string]any{
		"action":   "close",
		"revision": 2,
		"reason":   "操作员确认恢复并关闭",
	}, http.StatusOK, &opClose)
	if opClose.State != "closed" || opClose.Revision != 3 {
		t.Fatalf("operator close mismatch: %+v", opClose)
	}
	stOpCross, _ := doIncidentRaw(t, operator, http.MethodPost, urlB, &validBody, true)
	if stOpCross != http.StatusNotFound && stOpCross != http.StatusForbidden {
		t.Fatalf("operator on envB: got %d want 404/403", stOpCross)
	}

	// 4. 6-way concurrent optimistic-locking ack on incRace (rev 1): strictly 1 x 200 and 5 x 409.
	const workers = 6
	raceURL := fmt.Sprintf("/api/v1/environments/%s/incidents/%d/actions", envA, incRace)
	statuses := make([]int, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			body := fmt.Sprintf(`{"action":"ack","revision":1,"reason":"并发乐观锁确认验证-%d"}`, idx)
			st, _ := doIncidentRaw(t, h, http.MethodPost, raceURL, &body, true)
			statuses[idx] = st
		}(i)
	}
	wg.Wait()

	var okCount, conflictCount int
	for i, st := range statuses {
		switch st {
		case http.StatusOK:
			okCount++
		case http.StatusConflict:
			conflictCount++
		default:
			t.Fatalf("concurrent ack[%d]: unexpected status %d", i, st)
		}
	}
	if okCount != 1 || conflictCount != workers-1 {
		t.Fatalf("concurrent ack expected 1x200 and %dx409, got statuses=%v", workers-1, statuses)
	}
	var raceState string
	var raceRev int
	if err := h.DB.QueryRow(`SELECT state, revision FROM observe_incidents WHERE id=$1`, incRace).Scan(&raceState, &raceRev); err != nil {
		t.Fatal(err)
	}
	if raceState != "acknowledged" || raceRev != 2 || countIncidentHistories(t, h.DB, incRace) != 1 ||
		countIncidentAudits(t, h.DB, envA, "incident.ack", strconv.FormatInt(incRace, 10)) != 1 {
		t.Fatalf("concurrent ack final state mismatch: state=%q rev=%d hist=%d audit=%d",
			raceState, raceRev, countIncidentHistories(t, h.DB, incRace),
			countIncidentAudits(t, h.DB, envA, "incident.ack", strconv.FormatInt(incRace, 10)))
	}
}
