package peerprobe_test

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"unicode"

	"hiops/internal/app"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/node/peerprobe"
	"hiops/internal/openapi"
	"hiops/internal/store"
	"hiops/internal/testkit/sampleproduct"
)

type permitErrEnvelope struct {
	Error httpx.ErrorBody `json:"error"`
}

func doPermitRaw(t *testing.T, h *sampleproduct.ClusterHarness, method, path string, rawBody *string, withAuth bool) (int, []byte) {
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

func doPermitJSON(t *testing.T, h *sampleproduct.ClusterHarness, method, path string, payload any, wantStatus int, out any) []byte {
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
	st, raw := doPermitRaw(t, h, method, path, ptr, true)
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

func assertPermitValidationFields(t *testing.T, label string, status int, raw []byte, wantFields []string, forbiddenEchoes ...string) []httpx.FieldError {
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
	var env permitErrEnvelope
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

func seedSyntheticNode(t *testing.T, db *sql.DB, project, id, address string, disabled bool) {
	t.Helper()
	sum := sha256.Sum256([]byte("synthetic-token-" + project + "-" + id))
	tokenHash := hex.EncodeToString(sum[:])
	var disabledAt any
	if disabled {
		disabledAt = "2026-01-01T00:00:00Z"
	}
	_, err := db.Exec(`INSERT INTO node_agents(id, environment_id, name, address, token_hash, disabled_at, last_seen)
		VALUES($1, $2, $1, $3, $4, $5::timestamptz, now())`,
		id, project, address, tokenHash, disabledAt)
	if err != nil {
		t.Fatalf("seedSyntheticNode(%s, %s): %v", project, id, err)
	}
}

func countPeerPermits(t *testing.T, db *sql.DB, project string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM node_peer_permits WHERE environment_id=$1`, project).Scan(&n); err != nil {
		t.Fatalf("count node_peer_permits: %v", err)
	}
	return n
}

func countPeerPermitAudits(t *testing.T, db *sql.DB, project, action string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM audit_env_events WHERE environment_id=$1 AND action=$2`, project, action).Scan(&n); err != nil {
		t.Fatalf("count audit_env_events(%s): %v", action, err)
	}
	return n
}

func loginPermitUser(t *testing.T, h *sampleproduct.ClusterHarness, username string) (*sampleproduct.ClusterHarness, string) {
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
	permanent := "PermitUser9!" + store.UID()[:16]
	member.API(http.MethodPost, "/api/v1/me/password", map[string]string{"current": person.TemporaryPassword, "new": permanent}, http.StatusOK, nil)
	doLogin(permanent)
	return &member, person.Account.ID
}

func hasHan(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

func assertPeerPermitsOpenAPI(t *testing.T, label string, doc openapi.Document, specs []httpx.RouteSpec) {
	t.Helper()
	const canonicalPath = "/environments/{environment}" + peerprobe.PermitPath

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

	type opExpect struct {
		method      string
		opID        string
		summaryHint string
	}
	for _, w := range []opExpect{
		{"put", "putEnvironmentsEnvironmentNodesSourcePeerPermits", "授予"},
		{"delete", "deleteEnvironmentsEnvironmentNodesSourcePeerPermits", "撤销"},
	} {
		op, ok := pathItem[w.method].(map[string]any)
		if !ok {
			t.Fatalf("%s: missing %s on %s", label, w.method, canonicalPath)
		}
		if gotID, _ := op["operationId"].(string); gotID != w.opID {
			t.Fatalf("%s: %s operationId=%q, want %q", label, w.method, gotID, w.opID)
		}
		if scope, _ := op["x-hiops-scope"].(string); scope != string(httpx.ScopeEnvironment) {
			t.Fatalf("%s: %s scope=%q, want environment", label, w.method, scope)
		}
		tagsRaw, _ := json.Marshal(op["tags"])
		if string(tagsRaw) != `["node"]` {
			t.Fatalf("%s: %s tags=%s, want [\"node\"]", label, w.method, string(tagsRaw))
		}
		permsRaw, _ := json.Marshal(op["x-hiops-permissions"])
		if !strings.Contains(string(permsRaw), `"`+perm.PermNodeAgentWrite+`"`) {
			t.Fatalf("%s: %s permissions=%s missing %s", label, w.method, string(permsRaw), perm.PermNodeAgentWrite)
		}
		summary, _ := op["summary"].(string)
		if !hasHan(summary) || !strings.Contains(summary, w.summaryHint) {
			t.Fatalf("%s: %s summary=%q missing Chinese hint %q", label, w.method, summary, w.summaryHint)
		}
		desc, _ := op["description"].(string)
		if !hasHan(desc) {
			t.Fatalf("%s: %s missing Chinese description", label, w.method)
		}
		rb, ok := op["requestBody"].(map[string]any)
		if !ok || rb["required"] != true {
			t.Fatalf("%s: %s missing required requestBody: %+v", label, w.method, op["requestBody"])
		}
		rbContent, _ := rb["content"].(map[string]any)
		rbJSON, _ := rbContent["application/json"].(map[string]any)
		rbSchema, _ := rbJSON["schema"].(map[string]any)
		if ref, _ := rbSchema["$ref"].(string); ref != "#/components/schemas/PeerProbePermitRequest" {
			t.Fatalf("%s: %s requestBody $ref=%q, want PeerProbePermitRequest", label, w.method, ref)
		}
		responses, _ := op["responses"].(map[string]any)
		okResp, _ := responses["200"].(map[string]any)
		respContent, _ := okResp["content"].(map[string]any)
		respJSON, _ := respContent["application/json"].(map[string]any)
		respSchema, _ := respJSON["schema"].(map[string]any)
		if ref, _ := respSchema["$ref"].(string); ref != "#/components/schemas/PeerProbePermitView" {
			t.Fatalf("%s: %s response 200 $ref=%q, want PeerProbePermitView", label, w.method, ref)
		}
	}

	// Verify both component schemas have Chinese title/description & constraints, and zero duplicate Peerprobe* schemas.
	for _, name := range []string{"PeerProbePermitRequest", "PeerProbePermitView"} {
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
			desc, _ := pm["description"].(string)
			if !hasHan(title) || !hasHan(desc) {
				t.Fatalf("%s: %s.%s missing Chinese title/description: title=%q desc=%q", label, name, propName, title, desc)
			}
		}
		if _, dup := doc.Components.Schemas["Peerprobe"+name]; dup {
			t.Fatalf("%s: unexpected duplicate reflected schema Peerprobe%s", label, name)
		}
	}

	reqSchema := doc.Components.Schemas["PeerProbePermitRequest"].(map[string]any)
	reqRequired, _ := json.Marshal(reqSchema["required"])
	if string(reqRequired) != `["targetNode","port"]` {
		t.Fatalf("%s: PeerProbePermitRequest required=%s", label, string(reqRequired))
	}
	reqProps := reqSchema["properties"].(map[string]any)
	targetProp := reqProps["targetNode"].(map[string]any)
	if targetProp["pattern"] != `^[a-zA-Z0-9][a-zA-Z0-9._-]{0,127}$` {
		t.Fatalf("%s: unexpected targetNode pattern: %+v", label, targetProp["pattern"])
	}
	portProp := reqProps["port"].(map[string]any)
	portMin, _ := json.Marshal(portProp["minimum"])
	portMax, _ := json.Marshal(portProp["maximum"])
	if portProp["type"] != "integer" || string(portMin) != "1" || string(portMax) != "65535" {
		t.Fatalf("%s: unexpected port schema: %+v", label, portProp)
	}

	viewSchema := doc.Components.Schemas["PeerProbePermitView"].(map[string]any)
	viewRequired, _ := json.Marshal(viewSchema["required"])
	if string(viewRequired) != `["sourceNode","targetNode","port","enabled"]` {
		t.Fatalf("%s: PeerProbePermitView required=%s", label, string(viewRequired))
	}

	// Declaration-driven DELETE body parity: every DELETE in specs must carry a required
	// requestBody if and only if its RouteSpec.Request or a registered Fragment override
	// declares one. This validates peer-permits and preserves any other validly declared
	// body-bearing DELETEs (e.g. file-store / collection-directory revision deletes) without
	// hardcoding global route counts or assuming a single body-bearing DELETE platform-wide.
	overrideDeleteBody := map[string]bool{}
	for _, frag := range openapi.RegisteredFragments() {
		for key, ov := range frag.Operations {
			method, pattern, ok := strings.Cut(strings.TrimSpace(key), " ")
			if !ok || !strings.EqualFold(strings.TrimSpace(method), http.MethodDelete) {
				continue
			}
			overrideDeleteBody[strings.TrimSpace(pattern)] = strings.TrimSpace(ov.RequestSchema) != ""
		}
	}
	declaredDeleteBody := map[string]bool{}
	for _, spec := range specs {
		if !strings.EqualFold(strings.TrimSpace(spec.Method), http.MethodDelete) || spec.Pattern == "" {
			continue
		}
		declaredDeleteBody[spec.Pattern] = spec.Request != nil || overrideDeleteBody[spec.Pattern]
	}
	if !declaredDeleteBody[canonicalPath] {
		t.Fatalf("%s: DELETE %s was not declared as body-bearing in specs/fragments", label, canonicalPath)
	}
	for pattern, wantBody := range declaredDeleteBody {
		methods, ok := doc.Paths[pattern]
		if !ok {
			t.Fatalf("%s: missing DELETE path %s in OpenAPI document", label, pattern)
		}
		delOp, ok := methods["delete"].(map[string]any)
		if !ok {
			t.Fatalf("%s: missing delete operation on %s", label, pattern)
		}
		rb, hasBody := delOp["requestBody"].(map[string]any)
		if wantBody {
			if !hasBody || rb["required"] != true {
				t.Fatalf("%s: declared body-bearing DELETE %s missing required requestBody: %+v", label, pattern, delOp["requestBody"])
			}
		} else if hasBody {
			t.Fatalf("%s: bodyless DELETE control failed: undeclared requestBody on DELETE %s", label, pattern)
		}
	}

	// Explicit bodyless DELETE control samples that must remain without a requestBody.
	bodylessSamples := []string{
		"/accounts/{account}/sessions",
		"/accounts/{account}/sessions/{session}",
		"/environments/{environment}/api-call-rules/{ruleId}",
		"/environments/{environment}/dictionaries/{id}",
	}
	for _, samplePath := range bodylessSamples {
		methods, ok := doc.Paths[samplePath]
		if !ok {
			t.Fatalf("%s: bodyless DELETE control sample missing from OpenAPI paths: %s", label, samplePath)
		}
		delOp, ok := methods["delete"].(map[string]any)
		if !ok {
			t.Fatalf("%s: bodyless DELETE control sample missing delete op: %s", label, samplePath)
		}
		if _, hasBody := delOp["requestBody"]; hasBody {
			t.Fatalf("%s: bodyless DELETE control sample unexpectedly gained requestBody: %s", label, samplePath)
		}
	}
}

// TestPeerPermitsOpenAPIOfflineContractsAndBodylessDeleteControl verifies offline OpenAPI 3.1
// declarations for PUT and DELETE /environments/{environment}/nodes/{source}/peer-permits,
// Chinese labels, operationId stability, zero duplicate schemas, ValidateDomainWriteContracts,
// and bodyless DELETE control across all other DELETE routes without requiring PG.
func TestPeerPermitsOpenAPIOfflineContractsAndBodylessDeleteControl(t *testing.T) {
	doc, specs := app.CollectOpenAPIWithSpecs()
	assertPeerPermitsOpenAPI(t, "offline", doc, specs)
}

// TestPeerPermitsOpenAPIRuntimeContractsPG16 verifies live loopback /api/v1/openapi.json
// matches the offline contracts and passes ValidateDomainWriteContracts after JSON round-trip.
func TestPeerPermitsOpenAPIRuntimeContractsPG16(t *testing.T) {
	_, specs := app.CollectOpenAPIWithSpecs()
	h := sampleproduct.NewClusterHarness(t, 0)
	var runtimeDoc openapi.Document
	h.API(http.MethodGet, "/api/v1/openapi.json", nil, http.StatusOK, &runtimeDoc)
	assertPeerPermitsOpenAPI(t, "runtime", runtimeDoc, specs)
}

// TestPeerPermitsPutDeleteG05CompatAndAuditPG16 verifies PUT & DELETE peer-permits on
// isolated PG16 synthetic node records (no real probing or external connections):
// valid grant/update/delete/idempotency/legacy-alias/audit, 404 unavailable nodes,
// full G05 422 details.fields matrix, 400 malformed/empty/trailing, zero DB/audit writes
// on rejection, and zero sensitive value or unsafe key echo.
func TestPeerPermitsPutDeleteG05CompatAndAuditPG16(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	envID := h.EnvID

	seedSyntheticNode(t, h.DB, envID, "src-node-01", "10.60.1.10", false)
	seedSyntheticNode(t, h.DB, envID, "dst-node-01", "10.60.1.11", false)
	seedSyntheticNode(t, h.DB, envID, "dst-disabled", "10.60.1.12", true)
	seedSyntheticNode(t, h.DB, envID, "dst-no-ip", "", false)

	permitURL := fmt.Sprintf("/api/v1/environments/%s/nodes/src-node-01/peer-permits", envID)
	legacyURL := fmt.Sprintf("/api/v1/projects/%s/nodes/src-node-01/peer-permits", envID)

	// 1. Valid PUT: standard port 443, boundary ports 1 and 65535, idempotent repeat PUT, legacy alias.
	var view peerprobe.PeerProbePermitView
	doPermitJSON(t, h, http.MethodPut, permitURL, map[string]any{"targetNode": "dst-node-01", "port": 443}, http.StatusOK, &view)
	if view.SourceNode != "src-node-01" || view.TargetNode != "dst-node-01" || view.Port != 443 || !view.Enabled {
		t.Fatalf("PUT 443 view mismatch: %+v", view)
	}
	doPermitJSON(t, h, http.MethodPut, permitURL, map[string]any{"targetNode": "dst-node-01", "port": 1}, http.StatusOK, &view)
	if view.Port != 1 || !view.Enabled {
		t.Fatalf("PUT 1 view mismatch: %+v", view)
	}
	doPermitJSON(t, h, http.MethodPut, legacyURL, map[string]any{"targetNode": "dst-node-01", "port": 65535}, http.StatusNotFound, nil)
	doPermitJSON(t, h, http.MethodPut, permitURL, map[string]any{"targetNode": "dst-node-01", "port": 65535}, http.StatusOK, &view)
	if view.Port != 65535 || !view.Enabled {
		t.Fatalf("PUT 65535 view mismatch: %+v", view)
	}
	// Idempotent re-PUT on 443 succeeds without duplicating row.
	doPermitJSON(t, h, http.MethodPut, permitURL, map[string]any{"targetNode": "dst-node-01", "port": 443}, http.StatusOK, &view)
	if countPeerPermits(t, h.DB, envID) != 3 {
		t.Fatalf("expected 3 permits after 4 PUTs (1 idempotent), got %d", countPeerPermits(t, h.DB, envID))
	}
	if got := countPeerPermitAudits(t, h.DB, envID, "node.peer.permit.PUT"); got != 4 {
		t.Fatalf("expected 4 PUT audit events, got %d", got)
	}

	// Verify exact target_address stored in node_peer_permits.
	var storedAddr string
	if err := h.DB.QueryRow(`SELECT host(target_address) FROM node_peer_permits WHERE environment_id=$1 AND source_node='src-node-01' AND target_node='dst-node-01' AND target_port=443`, envID).Scan(&storedAddr); err != nil {
		t.Fatal(err)
	}
	if storedAddr != "10.60.1.11" {
		t.Fatalf("stored target_address=%q, want 10.60.1.11", storedAddr)
	}

	// 2. PUT 404 cases: missing target, disabled target, target with empty IP, missing source -> 0 DB/audit writes.
	permitsBefore404 := countPeerPermits(t, h.DB, envID)
	auditsBefore404 := countPeerPermitAudits(t, h.DB, envID, "node.peer.permit.PUT")
	for _, tc := range []struct {
		name string
		url  string
		body map[string]any
	}{
		{"missing-target", permitURL, map[string]any{"targetNode": "no-such-node", "port": 443}},
		{"disabled-target", permitURL, map[string]any{"targetNode": "dst-disabled", "port": 443}},
		{"empty-ip-target", permitURL, map[string]any{"targetNode": "dst-no-ip", "port": 443}},
		{"missing-source", fmt.Sprintf("/api/v1/environments/%s/nodes/no-such-src/peer-permits", envID), map[string]any{"targetNode": "dst-node-01", "port": 443}},
	} {
		doPermitJSON(t, h, http.MethodPut, tc.url, tc.body, http.StatusNotFound, nil)
	}
	if countPeerPermits(t, h.DB, envID) != permitsBefore404 || countPeerPermitAudits(t, h.DB, envID, "node.peer.permit.PUT") != auditsBefore404 {
		t.Fatalf("404 PUT cases mutated DB or audit")
	}

	// 3. Full G05 invalid matrix on BOTH PUT and DELETE -> 422 details.fields / 400, ZERO DB/audit writes, ZERO secret/unsafe-key echo.
	const secretVal = "TOP_SECRET_PEER_PERMIT_9918"
	const unsafeKey = "bad\nsecret$key"

	putAuditsBefore := countPeerPermitAudits(t, h.DB, envID, "node.peer.permit.PUT")
	delAuditsBefore := countPeerPermitAudits(t, h.DB, envID, "node.peer.permit.DELETE")
	permitsBeforeInvalid := countPeerPermits(t, h.DB, envID)

	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		// 3a. Missing both fields & explicit nulls.
		for _, body := range []string{`{}`, `{"targetNode":null,"port":null}`} {
			s := body
			st, raw := doPermitRaw(t, h, method, permitURL, &s, true)
			assertPermitValidationFields(t, method+"-missing-"+body, st, raw, []string{"targetNode", "port"})
		}

		// 3b. Self-target + invalid port in one pass.
		selfBad := `{"targetNode":"src-node-01","port":0}`
		st, raw := doPermitRaw(t, h, method, permitURL, &selfBad, true)
		assertPermitValidationFields(t, method+"-self-and-port0", st, raw, []string{"targetNode", "port"})

		// 3c. Invalid source path + invalid targetNode + out-of-range port in one pass -> no echo.
		badSourceURL := fmt.Sprintf("/api/v1/environments/%s/nodes/.bad_src/peer-permits", envID)
		badAll := fmt.Sprintf(`{"targetNode":"bad$%s","port":65536}`, secretVal)
		st, raw = doPermitRaw(t, h, method, badSourceURL, &badAll, true)
		assertPermitValidationFields(t, method+"-all-three-invalid", st, raw, []string{"source", "targetNode", "port"}, secretVal)

		// 3d. Leading/trailing spaces in targetNode (must NOT silently trim), >128 chars, NUL char.
		for _, badTarget := range []string{
			`{"targetNode":" dst-node-01 ","port":443}`,
			fmt.Sprintf(`{"targetNode":%q,"port":443}`, strings.Repeat("n", 129)),
			fmt.Sprintf(`{"targetNode":"bad\u0000%s","port":443}`, secretVal),
		} {
			s := badTarget
			st, raw = doPermitRaw(t, h, method, permitURL, &s, true)
			assertPermitValidationFields(t, method+"-bad-target", st, raw, []string{"targetNode"}, secretVal)
		}

		// 3e. Invalid port variants: negative, >65535, int64 overflow, floats, scientific notation, string, bool, nested object.
		for _, badPort := range []string{
			`{"targetNode":"dst-node-01","port":-1}`,
			`{"targetNode":"dst-node-01","port":65536}`,
			`{"targetNode":"dst-node-01","port":99999999999999999999999}`,
			`{"targetNode":"dst-node-01","port":80.5}`,
			`{"targetNode":"dst-node-01","port":80.0}`,
			`{"targetNode":"dst-node-01","port":1e2}`,
			`{"targetNode":"dst-node-01","port":"443"}`,
			`{"targetNode":"dst-node-01","port":true}`,
			fmt.Sprintf(`{"targetNode":"dst-node-01","port":{"p":%q}}`, secretVal),
		} {
			s := badPort
			st, raw = doPermitRaw(t, h, method, permitURL, &s, true)
			assertPermitValidationFields(t, method+"-bad-port-"+badPort, st, raw, []string{"port"}, secretVal)
		}

		// 3f. Wrong targetNode type, duplicate keys, unknown safe & unsafe keys -> no secret or unsafe key echo.
		wrongTarget := fmt.Sprintf(`{"targetNode":{"id":%q},"port":443}`, secretVal)
		st, raw = doPermitRaw(t, h, method, permitURL, &wrongTarget, true)
		assertPermitValidationFields(t, method+"-wrong-target-type", st, raw, []string{"targetNode"}, secretVal)

		dupKeys := `{"targetNode":"dst-node-01","targetNode":"dst-node-02","port":80,"port":443}`
		st, raw = doPermitRaw(t, h, method, permitURL, &dupKeys, true)
		assertPermitValidationFields(t, method+"-dup-keys", st, raw, []string{"targetNode", "port"})

		unknownKeys := fmt.Sprintf(`{"targetNode":"dst-node-01","port":443,"extraSafe":%q,%q:%q}`, secretVal, unsafeKey, secretVal)
		st, raw = doPermitRaw(t, h, method, permitURL, &unknownKeys, true)
		assertPermitValidationFields(t, method+"-unknown-keys", st, raw, []string{"extraSafe", "body"}, secretVal, unsafeKey)

		// 3g. Non-object JSON -> 422 body.
		for _, nonObj := range []string{`[]`, `null`, `"text"`, `123`, `true`} {
			s := nonObj
			st, raw = doPermitRaw(t, h, method, permitURL, &s, true)
			assertPermitValidationFields(t, method+"-non-object-"+nonObj, st, raw, []string{"body"})
		}

		// 3h. Empty body, whitespace-only body, malformed JSON, trailing JSON -> 400.
		st, _ = doPermitRaw(t, h, method, permitURL, nil, true)
		if st != http.StatusBadRequest {
			t.Fatalf("%s empty nil body: got %d want 400", method, st)
		}
		for _, broken := range []string{"", "   \n", `{"targetNode":`, `{"targetNode":"dst-node-01","port":443}{"x":1}`} {
			s := broken
			st, _ = doPermitRaw(t, h, method, permitURL, &s, true)
			if st != http.StatusBadRequest {
				t.Fatalf("%s malformed %q: got %d want 400", method, broken, st)
			}
		}
	}

	// Confirm ZERO DB mutations and ZERO audit writes from all rejected PUT/DELETE requests!
	if countPeerPermits(t, h.DB, envID) != permitsBeforeInvalid ||
		countPeerPermitAudits(t, h.DB, envID, "node.peer.permit.PUT") != putAuditsBefore ||
		countPeerPermitAudits(t, h.DB, envID, "node.peer.permit.DELETE") != delAuditsBefore {
		t.Fatalf("invalid PUT/DELETE mutated permits or audit")
	}

	// 4. Valid DELETE: removes only targeted port (443), leaves 1 & 65535 intact; repeat DELETE is idempotent; legacy alias is gone.
	var delView peerprobe.PeerProbePermitView
	doPermitJSON(t, h, http.MethodDelete, permitURL, map[string]any{"targetNode": "dst-node-01", "port": 443}, http.StatusOK, &delView)
	if delView.SourceNode != "src-node-01" || delView.TargetNode != "dst-node-01" || delView.Port != 443 || delView.Enabled {
		t.Fatalf("DELETE 443 view mismatch: %+v", delView)
	}
	if countPeerPermits(t, h.DB, envID) != 2 {
		t.Fatalf("expected 2 permits remaining after deleting 443, got %d", countPeerPermits(t, h.DB, envID))
	}
	// Repeat DELETE on already-deleted permit succeeds idempotently with enabled=false.
	doPermitJSON(t, h, http.MethodDelete, legacyURL, map[string]any{"targetNode": "dst-node-01", "port": 443}, http.StatusNotFound, nil)
	doPermitJSON(t, h, http.MethodDelete, permitURL, map[string]any{"targetNode": "dst-node-01", "port": 443}, http.StatusOK, &delView)
	if delView.Enabled || countPeerPermits(t, h.DB, envID) != 2 {
		t.Fatalf("idempotent DELETE mismatch: %+v count=%d", delView, countPeerPermits(t, h.DB, envID))
	}
	if got := countPeerPermitAudits(t, h.DB, envID, "node.peer.permit.DELETE"); got != 2 {
		t.Fatalf("expected 2 DELETE audit events, got %d", got)
	}
}

// TestPeerPermitsPermissionsEnvIsolationAndConcurrencyPG16 verifies permission-first
// enforcement (401 unauth, 403 viewer/operator, 404/403 outsider, 200 env admin),
// strict cross-environment isolation, and race-free concurrent PUT/DELETE execution.
func TestPeerPermitsPermissionsEnvIsolationAndConcurrencyPG16(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	envA := h.EnvID

	var envBResp struct {
		ID string `json:"id"`
	}
	h.API(http.MethodPost, "/api/v1/system/environments", map[string]any{
		"name":      "peer-permit-iso-" + store.UID()[:6],
		"class":     "staging",
		"stageRoot": t.TempDir(),
	}, http.StatusCreated, &envBResp)
	envB := envBResp.ID

	seedSyntheticNode(t, h.DB, envA, "node-a1", "10.61.1.10", false)
	seedSyntheticNode(t, h.DB, envA, "node-a2", "10.61.1.11", false)
	seedSyntheticNode(t, h.DB, envB, "node-b1", "10.61.2.10", false)
	seedSyntheticNode(t, h.DB, envB, "node-b2", "10.61.2.11", false)

	urlA := fmt.Sprintf("/api/v1/environments/%s/nodes/node-a1/peer-permits", envA)
	urlB := fmt.Sprintf("/api/v1/environments/%s/nodes/node-b1/peer-permits", envB)

	// Seed one permit in envA.
	doPermitJSON(t, h, http.MethodPut, urlA, map[string]any{"targetNode": "node-a2", "port": 8443}, http.StatusOK, nil)
	permitsA := countPeerPermits(t, h.DB, envA)
	putAuditsA := countPeerPermitAudits(t, h.DB, envA, "node.peer.permit.PUT")
	delAuditsA := countPeerPermitAudits(t, h.DB, envA, "node.peer.permit.DELETE")

	// Create viewer, operator, outsider, and project-scoped admin users.
	viewer, viewerID := loginPermitUser(t, h, "pp_view_"+store.UID()[:6])
	h.API(http.MethodPut, fmt.Sprintf("/api/v1/system/environments/%s/members/%s", envA, viewerID), map[string]string{"role": "viewer"}, http.StatusOK, nil)

	operator, opID := loginPermitUser(t, h, "pp_op_"+store.UID()[:6])
	h.API(http.MethodPut, fmt.Sprintf("/api/v1/system/environments/%s/members/%s", envA, opID), map[string]string{"role": "operator"}, http.StatusOK, nil)

	outsider, _ := loginPermitUser(t, h, "pp_out_"+store.UID()[:6])

	projAdmin, adminID := loginPermitUser(t, h, "pp_adm_"+store.UID()[:6])
	h.API(http.MethodPut, fmt.Sprintf("/api/v1/system/environments/%s/members/%s", envA, adminID), map[string]string{"role": "admin"}, http.StatusOK, nil)

	validBody := `{"targetNode":"node-a2","port":8443}`
	invalidBody := `{}`

	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		for _, bodyPtr := range []*string{&validBody, &invalidBody, nil} {
			st, raw := doPermitRaw(t, h, method, urlA, bodyPtr, false)
			if st != http.StatusUnauthorized {
				t.Fatalf("unauth %s: got %d want 401 (%s)", method, st, string(raw))
			}
			st, raw = doPermitRaw(t, viewer, method, urlA, bodyPtr, true)
			if st != http.StatusForbidden {
				t.Fatalf("viewer %s: got %d want 403 (%s)", method, st, string(raw))
			}
			st, raw = doPermitRaw(t, operator, method, urlA, bodyPtr, true)
			if st != http.StatusForbidden {
				t.Fatalf("operator %s: got %d want 403 (%s)", method, st, string(raw))
			}
			st, raw = doPermitRaw(t, outsider, method, urlA, bodyPtr, true)
			if st != http.StatusNotFound && st != http.StatusForbidden {
				t.Fatalf("outsider %s: got %d want 404/403 (%s)", method, st, string(raw))
			}
		}
	}

	if countPeerPermits(t, h.DB, envA) != permitsA ||
		countPeerPermitAudits(t, h.DB, envA, "node.peer.permit.PUT") != putAuditsA ||
		countPeerPermitAudits(t, h.DB, envA, "node.peer.permit.DELETE") != delAuditsA {
		t.Fatalf("denied callers mutated envA permits or audit")
	}

	// Cross-environment isolation:
	// 1. envA cannot grant permit targeting envB's node.
	doPermitJSON(t, h, http.MethodPut, urlA, map[string]any{"targetNode": "node-b2", "port": 8443}, http.StatusNotFound, nil)
	// 2. envB cannot grant permit for envA's nodes.
	doPermitJSON(t, h, http.MethodPut, fmt.Sprintf("/api/v1/environments/%s/nodes/node-a1/peer-permits", envB), map[string]any{"targetNode": "node-a2", "port": 8443}, http.StatusNotFound, nil)
	// 3. DELETE in envB with envA's source/target/port must NOT remove envA's permit!
	doPermitJSON(t, h, http.MethodDelete, fmt.Sprintf("/api/v1/environments/%s/nodes/node-a1/peer-permits", envB), map[string]any{"targetNode": "node-a2", "port": 8443}, http.StatusOK, nil)
	if countPeerPermits(t, h.DB, envA) != 1 {
		t.Fatalf("cross-env DELETE removed envA permit! count=%d", countPeerPermits(t, h.DB, envA))
	}
	// 4. envB can independently manage its own nodes.
	doPermitJSON(t, h, http.MethodPut, urlB, map[string]any{"targetNode": "node-b2", "port": 9443}, http.StatusOK, nil)
	if countPeerPermits(t, h.DB, envB) != 1 {
		t.Fatalf("expected 1 permit in envB, got %d", countPeerPermits(t, h.DB, envB))
	}

	// Project-scoped admin (non-platform admin) succeeds on PUT and DELETE in envA,
	// and is denied on envB where they have no membership.
	var paView peerprobe.PeerProbePermitView
	doPermitJSON(t, projAdmin, http.MethodPut, urlA, map[string]any{"targetNode": "node-a2", "port": 8080}, http.StatusOK, &paView)
	if !paView.Enabled || paView.Port != 8080 {
		t.Fatalf("projAdmin PUT mismatch: %+v", paView)
	}
	doPermitJSON(t, projAdmin, http.MethodDelete, urlA, map[string]any{"targetNode": "node-a2", "port": 8080}, http.StatusOK, &paView)
	if paView.Enabled || paView.Port != 8080 {
		t.Fatalf("projAdmin DELETE mismatch: %+v", paView)
	}
	doPermitJSON(t, projAdmin, http.MethodPut, urlB, map[string]any{"targetNode": "node-b2", "port": 8080}, http.StatusNotFound, nil)

	// Concurrency verification under -race: 6 concurrent PUTs followed by 6 concurrent DELETEs.
	const workers = 6
	var wg sync.WaitGroup
	putCodes := make([]int, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			body := `{"targetNode":"node-a2","port":9090}`
			st, _ := doPermitRaw(t, h, http.MethodPut, urlA, &body, true)
			putCodes[idx] = st
		}(i)
	}
	wg.Wait()
	for i, st := range putCodes {
		if st != http.StatusOK {
			t.Fatalf("concurrent PUT[%d]: got %d want 200", i, st)
		}
	}
	if countPeerPermits(t, h.DB, envA) != 2 {
		t.Fatalf("expected 2 permits in envA (8443 and 9090), got %d", countPeerPermits(t, h.DB, envA))
	}

	delCodes := make([]int, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			body := `{"targetNode":"node-a2","port":9090}`
			st, _ := doPermitRaw(t, h, http.MethodDelete, urlA, &body, true)
			delCodes[idx] = st
		}(i)
	}
	wg.Wait()
	for i, st := range delCodes {
		if st != http.StatusOK {
			t.Fatalf("concurrent DELETE[%d]: got %d want 200", i, st)
		}
	}
	if countPeerPermits(t, h.DB, envA) != 1 {
		t.Fatalf("expected 1 permit remaining in envA (8443), got %d", countPeerPermits(t, h.DB, envA))
	}
}
