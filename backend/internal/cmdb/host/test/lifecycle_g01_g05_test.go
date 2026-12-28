package host_test

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"unicode"

	"hiops/internal/app"
	"hiops/internal/cmdb/catalog"
	"hiops/internal/cmdb/host"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/openapi"
	"hiops/internal/store"
	"hiops/internal/testkit/sampleproduct"
)

type apiErrorEnvelope struct {
	Error httpx.ErrorBody `json:"error"`
}

func doHostRawText(t *testing.T, h *sampleproduct.ClusterHarness, method, path string, rawBody *string, withAuth bool) (int, []byte) {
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

func doHostJSON(t *testing.T, h *sampleproduct.ClusterHarness, method, path string, payload any, wantStatus int, out any) []byte {
	t.Helper()
	var bodyPtr *string
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("marshal payload: %v", err)
		}
		s := string(raw)
		bodyPtr = &s
	}
	status, raw := doHostRawText(t, h, method, path, bodyPtr, true)
	if wantStatus > 0 && status != wantStatus {
		t.Fatalf("%s %s: got HTTP %d, want %d: %s", method, path, status, wantStatus, string(raw))
	}
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			t.Fatalf("unmarshal %s %s: %v (body=%s)", method, path, err, string(raw))
		}
	}
	return raw
}

func assertHostValidationFields(t *testing.T, label string, status int, raw []byte, wantFields []string, forbiddenEchoes ...string) []httpx.FieldError {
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
	var env apiErrorEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("%s: decode error envelope: %v (body=%s)", label, err, rawStr)
	}
	if env.Error.Code != httpx.ErrCodeValidationFailed {
		t.Fatalf("%s: error code = %q, want %q (body=%s)", label, env.Error.Code, httpx.ErrCodeValidationFailed, rawStr)
	}
	if env.Error.Message == "" {
		t.Fatalf("%s: empty error message: %s", label, rawStr)
	}
	if env.Error.Details == nil {
		t.Fatalf("%s: missing details object in %s", label, rawStr)
	}
	rawFields, err := json.Marshal(env.Error.Details["fields"])
	if err != nil {
		t.Fatalf("%s: marshal details.fields: %v", label, err)
	}
	var fields []httpx.FieldError
	if err := json.Unmarshal(rawFields, &fields); err != nil {
		t.Fatalf("%s: decode details.fields: %v (raw=%s)", label, err, string(rawFields))
	}
	if len(fields) == 0 {
		t.Fatalf("%s: expected non-empty details.fields, got %s", label, rawStr)
	}
	seen := make(map[string]bool, len(fields))
	for _, f := range fields {
		if strings.TrimSpace(f.Field) == "" || strings.TrimSpace(f.Message) == "" {
			t.Fatalf("%s: field error missing field/message: %+v", label, f)
		}
		seen[f.Field] = true
	}
	for _, wf := range wantFields {
		if !seen[wf] {
			t.Fatalf("%s: expected field %q in details.fields, got %+v (body=%s)", label, wf, fields, rawStr)
		}
	}
	return fields
}

func countHostRows(t *testing.T, envDB *sql.DB) int {
	t.Helper()
	var n int
	if err := envDB.QueryRow(`SELECT count(*) FROM cmdb_instances WHERE kind=$1`, catalog.HostKind).Scan(&n); err != nil {
		t.Fatalf("count cmdb_instances hosts: %v", err)
	}
	return n
}

func countUsageRequests(t *testing.T, controlDB *sql.DB, project string) int {
	t.Helper()
	var n int
	if err := controlDB.QueryRow(`SELECT count(*) FROM approval_resource_requests WHERE environment_id=$1`, project).Scan(&n); err != nil {
		t.Fatalf("count approval_resource_requests: %v", err)
	}
	return n
}

func countEnvAudits(t *testing.T, controlDB *sql.DB, project, action string) int {
	t.Helper()
	var n int
	if err := controlDB.QueryRow(`SELECT count(*) FROM audit_env_events WHERE environment_id=$1 AND action=$2`, project, action).Scan(&n); err != nil {
		t.Fatalf("count audit_env_events(%s): %v", action, err)
	}
	return n
}

func loginHostUser(t *testing.T, h *sampleproduct.ClusterHarness, username string) (*sampleproduct.ClusterHarness, string) {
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
	permanent := "HostUser9!" + store.UID()[:16]
	member.API(http.MethodPost, "/api/v1/me/password", map[string]string{"current": person.TemporaryPassword, "new": permanent}, http.StatusOK, nil)
	doLogin(permanent)
	return &member, person.Account.ID
}

func hasHanRune(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

func assertHostOpenAPIContracts(t *testing.T, label string, doc openapi.Document) {
	t.Helper()

	if hits := openapi.CheckISS24Typos(doc); len(hits) > 0 {
		t.Fatalf("%s: ISS-24 typo hits: %v", label, hits)
	}

	type routeExpect struct {
		pattern     string
		method      string
		opID        string
		reqSchema   string
		respSchema  string
		statusCode  string
		permission  string
		summaryHint string
	}
	wantRoutes := []routeExpect{
		{
			pattern:     "/environments/{environment}/hosts",
			method:      "post",
			opID:        "postEnvironmentsEnvironmentHosts",
			reqSchema:   "CreateHostRequest",
			respSchema:  "HostAssetView",
			statusCode:  "201",
			permission:  perm.PermCMDBAssetWrite,
			summaryHint: "主机",
		},
		{
			pattern:     "/environments/{environment}/hosts/{hostId}/lifecycle",
			method:      "put",
			opID:        "putEnvironmentsEnvironmentHostsHostIdLifecycle",
			reqSchema:   "UpdateHostLifecycleRequest",
			respSchema:  "HostAssetView",
			statusCode:  "200",
			permission:  perm.PermCMDBAssetWrite,
			summaryHint: "生命周期",
		},
		{
			pattern:     "/environments/{environment}/hosts/{hostId}/requests",
			method:      "post",
			opID:        "postEnvironmentsEnvironmentHostsHostIdRequests",
			reqSchema:   "CreateHostUsageRequest",
			respSchema:  "HostReqView",
			statusCode:  "201",
			permission:  perm.PermCMDBRequestCreate,
			summaryHint: "使用",
		},
		{
			pattern:     "/environments/{environment}/hosts/{hostId}/requests/{requestId}/return",
			method:      "post",
			opID:        "postEnvironmentsEnvironmentHostsHostIdRequestsRequestIdReturn",
			reqSchema:   "ReturnHostUsageRequest",
			respSchema:  "HostReqView",
			statusCode:  "200",
			permission:  perm.PermCMDBRequestCreate,
			summaryHint: "归还",
		},
	}

	for _, w := range wantRoutes {
		pathItem, ok := doc.Paths[w.pattern]
		if !ok {
			t.Fatalf("%s: missing path %s", label, w.pattern)
		}
		op, ok := pathItem[w.method].(map[string]any)
		if !ok {
			t.Fatalf("%s: missing method %s on %s", label, w.method, w.pattern)
		}
		if gotID, _ := op["operationId"].(string); gotID != w.opID {
			t.Fatalf("%s: %s %s operationId=%q, want %q", label, w.method, w.pattern, gotID, w.opID)
		}
		summary, _ := op["summary"].(string)
		if !hasHanRune(summary) || !strings.Contains(summary, w.summaryHint) {
			t.Fatalf("%s: %s %s summary=%q missing Chinese hint %q", label, w.method, w.pattern, summary, w.summaryHint)
		}
		desc, _ := op["description"].(string)
		if !hasHanRune(desc) {
			t.Fatalf("%s: %s %s missing Chinese description", label, w.method, w.pattern)
		}
		rb, _ := op["requestBody"].(map[string]any)
		rbContent, _ := rb["content"].(map[string]any)
		rbJSON, _ := rbContent["application/json"].(map[string]any)
		rbSchema, _ := rbJSON["schema"].(map[string]any)
		wantReqRef := "#/components/schemas/" + w.reqSchema
		if gotRef, _ := rbSchema["$ref"].(string); gotRef != wantReqRef {
			t.Fatalf("%s: %s %s requestBody $ref=%q, want %q", label, w.method, w.pattern, gotRef, wantReqRef)
		}
		responses, _ := op["responses"].(map[string]any)
		okResp, ok := responses[w.statusCode].(map[string]any)
		if !ok {
			t.Fatalf("%s: %s %s missing response status %s", label, w.method, w.pattern, w.statusCode)
		}
		respContent, _ := okResp["content"].(map[string]any)
		respJSON, _ := respContent["application/json"].(map[string]any)
		respSchema, _ := respJSON["schema"].(map[string]any)
		wantRespRef := "#/components/schemas/" + w.respSchema
		if gotRef, _ := respSchema["$ref"].(string); gotRef != wantRespRef {
			t.Fatalf("%s: %s %s response %s $ref=%q, want %q", label, w.method, w.pattern, w.statusCode, gotRef, wantRespRef)
		}
		permsRaw, _ := json.Marshal(op["x-hiops-permissions"])
		if !strings.Contains(string(permsRaw), `"`+w.permission+`"`) {
			t.Fatalf("%s: %s %s missing permission %q in %s", label, w.method, w.pattern, w.permission, string(permsRaw))
		}
	}

	// Ensure all 6 schemas exist with Chinese title & description on every property and zero duplicate Host* prefixes.
	wantSchemas := []string{
		"CreateHostRequest",
		"UpdateHostLifecycleRequest",
		"CreateHostUsageRequest",
		"ReturnHostUsageRequest",
		"HostAssetView",
		"HostReqView",
	}
	for _, name := range wantSchemas {
		schemaObj, ok := doc.Components.Schemas[name].(map[string]any)
		if !ok {
			t.Fatalf("%s: missing component schema %s", label, name)
		}
		props, ok := schemaObj["properties"].(map[string]any)
		if !ok || len(props) == 0 {
			t.Fatalf("%s: schema %s has no properties", label, name)
		}
		for propName, rawProp := range props {
			pm, ok := rawProp.(map[string]any)
			if !ok {
				t.Fatalf("%s: schema %s.%s not a map", label, name, propName)
			}
			title, _ := pm["title"].(string)
			desc, _ := pm["description"].(string)
			if !hasHanRune(title) || !hasHanRune(desc) {
				t.Fatalf("%s: schema %s.%s missing Chinese title/description: title=%q desc=%q", label, name, propName, title, desc)
			}
		}
		dupName := "Host" + name
		if _, dup := doc.Components.Schemas[dupName]; dup {
			t.Fatalf("%s: unexpected duplicate reflected schema %s", label, dupName)
		}
	}

	// Verify key constraints in CreateHostRequest and UpdateHostLifecycleRequest.
	createSchema := doc.Components.Schemas["CreateHostRequest"].(map[string]any)
	reqJSON, _ := json.Marshal(createSchema["required"])
	if !strings.Contains(string(reqJSON), `"hostName"`) || !strings.Contains(string(reqJSON), `"address"`) {
		t.Fatalf("%s: CreateHostRequest required=%s, want hostName & address", label, string(reqJSON))
	}
	createProps := createSchema["properties"].(map[string]any)
	lcProp := createProps["lifecycleStatus"].(map[string]any)
	lcEnum, _ := json.Marshal(lcProp["enum"])
	if string(lcEnum) != `["planned","active","maintenance"]` {
		t.Fatalf("%s: CreateHostRequest.lifecycleStatus enum=%s", label, string(lcEnum))
	}
	updSchema := doc.Components.Schemas["UpdateHostLifecycleRequest"].(map[string]any)
	updReqJSON, _ := json.Marshal(updSchema["required"])
	if string(updReqJSON) != `["status"]` {
		t.Fatalf("%s: UpdateHostLifecycleRequest required=%s, want [status]", label, string(updReqJSON))
	}
	retSchema := doc.Components.Schemas["ReturnHostUsageRequest"].(map[string]any)
	if _, hasReq := retSchema["required"]; hasReq {
		t.Fatalf("%s: ReturnHostUsageRequest should not require reason: %+v", label, retSchema["required"])
	}
}

// TestHostManageOpenAPIOfflineContracts verifies the offline OpenAPI 3.1 document
// for the 4 host management write endpoints, single-source schemas, Chinese labels,
// operationId compatibility, and ValidateDomainWriteContracts without requiring PG.
func TestHostManageOpenAPIOfflineContracts(t *testing.T) {
	doc, specs := app.CollectOpenAPIWithSpecs()

	targetPatterns := map[string]bool{
		"/environments/{environment}/hosts":                                      true,
		"/environments/{environment}/hosts/{hostId}/lifecycle":                   true,
		"/environments/{environment}/hosts/{hostId}/requests":                    true,
		"/environments/{environment}/hosts/{hostId}/requests/{requestId}/return": true,
	}
	problems := openapi.ValidateDomainWriteContracts(specs, doc, func(spec httpx.RouteSpec) bool {
		return targetPatterns[spec.Pattern]
	})
	if len(problems) > 0 {
		t.Fatalf("ValidateDomainWriteContracts failed for host manage routes:\n%s", strings.Join(problems, "\n"))
	}
	assertHostOpenAPIContracts(t, "offline", doc)
}

// TestHostManageOpenAPIRuntimeContractsPG16 verifies runtime /api/v1/openapi.json
// matches the offline contracts for all 4 host management write endpoints and 6 schemas.
func TestHostManageOpenAPIRuntimeContractsPG16(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	var runtimeDoc openapi.Document
	h.API(http.MethodGet, "/api/v1/openapi.json", nil, http.StatusOK, &runtimeDoc)
	assertHostOpenAPIContracts(t, "runtime", runtimeDoc)
}

// TestHostCreateAndLifecycleG05PG16 verifies POST /hosts and PUT /hosts/{hostId}/lifecycle:
// valid create/transitions/readback/audit, master-data resolution and missing-ref G05 errors,
// duplicate hostName/address 409 conflict, multi-field G05 validation, no-secret-echo,
// zero DB writes on rejection, and retirement/un-retire conflict guards.
func TestHostCreateAndLifecycleG05PG16(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	envID := h.EnvID
	envDB := h.EnvDB()
	hostsURL := fmt.Sprintf("/api/v1/environments/%s/hosts", envID)

	var node struct{ ID string }
	h.API("POST", "/api/v1/environments/"+envID+"/cmdb/topology", map[string]string{"name": "支付核心"}, 201, &node)
	for _, ref := range []map[string]any{{"topologyNodeId": "支付核心"}, {"businessGroup": "支付核心"}} {
		ref["hostName"], ref["address"] = "no-fallback", "192.0.2.140"
		doHostJSON(t, h, "POST", hostsURL, ref, 422, nil)
	}

	// 1. Valid create omitting lifecycleStatus & region/zone: default lifecycleStatus="active", IPv6 & labels.
	var hDefault host.HostAssetView
	doHostJSON(t, h, http.MethodPost, hostsURL, map[string]any{
		"hostName":       "host-default-01.prod",
		"address":        "2001:db8::10",
		"topologyNodeId": node.ID,
		"description":    "省略生命周期与区域",
		"labels": map[string]string{
			"tier": "core",
			"role": "api",
		},
	}, http.StatusCreated, &hDefault)
	if hDefault.ID == "" || hDefault.HostName != "host-default-01.prod" || hDefault.Address != "2001:db8::10" ||
		hDefault.LifecycleStatus != catalog.HostLifecycleActive || hDefault.TopologyNodeID != node.ID || hDefault.TopologyNodeName != "支付核心" || hDefault.Revision != 1 {
		t.Fatalf("unexpected default host created: %+v", hDefault)
	}
	if countEnvAudits(t, h.DB, envID, "cmdb.host.create") != 1 {
		t.Fatalf("expected 1 cmdb.host.create audit event")
	}

	// 2. Seed master data (enterprise -> region -> security_domain).
	var ent, reg, zone struct {
		ID string `json:"id"`
	}
	h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/master-data", envID), map[string]any{
		"sourceType": "enterprise",
		"sourceName": "示例总部",
		"code":       "ent-demo",
	}, http.StatusCreated, &ent)
	h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/master-data", envID), map[string]any{
		"sourceType": "region",
		"sourceName": "华东一区",
		"parentId":   ent.ID,
		"code":       "cn-east-1",
	}, http.StatusCreated, &reg)
	h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/master-data", envID), map[string]any{
		"sourceType": "security_domain",
		"sourceName": "核心生产域",
		"parentId":   reg.ID,
		"code":       "sec-core",
	}, http.StatusCreated, &zone)

	// 3. Valid create referencing master-data sourceIds with explicit lifecycleStatus="planned".
	var hPlanned host.HostAssetView
	doHostJSON(t, h, http.MethodPost, hostsURL, map[string]any{
		"hostName":        "app-node-01",
		"address":         "10.66.1.10",
		"lifecycleStatus": "planned",
		"regionId":        reg.ID,
		"securityZoneId":  zone.ID,
		"description":     "标准主机登记测试",
	}, http.StatusCreated, &hPlanned)
	if hPlanned.ID == "" || hPlanned.LifecycleStatus != catalog.HostLifecyclePlanned ||
		hPlanned.RegionID != reg.ID || hPlanned.RegionName != "华东一区" ||
		hPlanned.SecurityZoneID != zone.ID || hPlanned.SecurityZoneName != "核心生产域" {
		t.Fatalf("unexpected master-data host created: %+v", hPlanned)
	}

	// Verify GET detail and GET list read-back consistency.
	var detailView host.HostAssetView
	h.API(http.MethodGet, hostsURL+"/"+hPlanned.ID, nil, http.StatusOK, &detailView)
	if detailView.ID != hPlanned.ID || detailView.HostName != "app-node-01" || detailView.Address != "10.66.1.10" ||
		detailView.LifecycleStatus != catalog.HostLifecyclePlanned || detailView.RegionID != reg.ID || detailView.SecurityZoneID != zone.ID {
		t.Fatalf("GET detail mismatch: %+v", detailView)
	}
	var listResp struct {
		Items []host.HostAssetView `json:"items"`
		Total int                  `json:"total"`
	}
	h.API(http.MethodGet, hostsURL+"?q=app-node-01", nil, http.StatusOK, &listResp)
	if listResp.Total != 1 || len(listResp.Items) != 1 || listResp.Items[0].ID != hPlanned.ID {
		t.Fatalf("GET list read-back mismatch: %+v", listResp)
	}

	rowsBeforeInvalid := countHostRows(t, envDB)

	// 4. Duplicate hostName & duplicate address -> 409 Conflict, 0 extra rows.
	for _, dup := range []struct {
		name string
		body map[string]any
	}{
		{"dup-hostname", map[string]any{"hostName": "app-node-01", "address": "10.66.1.99"}},
		{"dup-address", map[string]any{"hostName": "app-node-99", "address": "10.66.1.10"}},
	} {
		raw := doHostJSON(t, h, http.MethodPost, hostsURL, dup.body, http.StatusConflict, nil)
		var env apiErrorEnvelope
		if err := json.Unmarshal(raw, &env); err != nil || env.Error.Code != httpx.ErrCodeConflict {
			t.Fatalf("%s: expected CONFLICT 409, got %s", dup.name, string(raw))
		}
	}
	if got := countHostRows(t, envDB); got != rowsBeforeInvalid {
		t.Fatalf("duplicate creates wrote rows: got %d want %d", got, rowsBeforeInvalid)
	}

	// 5. Invalid POST /hosts matrix -> 422 VALIDATION_FAILED with details.fields / 400 malformed, 0 DB writes, 0 secret echo.
	const secretVal = "TOP_SECRET_HOST_VAL_8842"
	const unsafeKey = "bad\nkey$secret"

	// 5a. Empty object -> both hostName & address missing.
	emptyObj := `{}`
	st, raw := doHostRawText(t, h, http.MethodPost, hostsURL, &emptyObj, true)
	assertHostValidationFields(t, "create-empty", st, raw, []string{"hostName", "address"})

	// 5b. Multi-field invalid in one pass (overlong hostName, invalid IP, retired lifecycle, control char topologyNodeId, overlong desc, bad labels).
	multiBad := map[string]any{
		"hostName":        strings.Repeat("a", 33),
		"address":         "not-an-ip",
		"lifecycleStatus": "retired",
		"topologyNodeId":  "group\nbad",
		"description":     strings.Repeat("说", 501),
		"labels": map[string]any{
			"":     "empty-key",
			"tier": 12345,
			"ok":   secretVal + "\x00tail",
		},
	}
	rawMulti, _ := json.Marshal(multiBad)
	sMulti := string(rawMulti)
	st, raw = doHostRawText(t, h, http.MethodPost, hostsURL, &sMulti, true)
	assertHostValidationFields(t, "create-multi-invalid", st, raw,
		[]string{"hostName", "address", "lifecycleStatus", "topologyNodeId", "description", "labels", "labels.tier", "labels.ok"},
		secretVal,
	)

	// 缺失的区域、安全域和业务节点一次报全。
	missingRefBody := `{"hostName":"ref-check-01","address":"10.66.2.10","regionId":"no-such-region","securityZoneId":"no-such-zone","topologyNodeId":"missing"}`
	st, raw = doHostRawText(t, h, http.MethodPost, hostsURL, &missingRefBody, true)
	assertHostValidationFields(t, "create-missing-master-refs", st, raw, []string{"regionId", "securityZoneId", "topologyNodeId"})

	// 5d. Nested/wrong types, duplicate keys, unknown safe & unsafe keys -> no secret or unsafe key echo.
	badTypes := fmt.Sprintf(
		`{"hostName":{"nested":%q},"hostName":"dup","address":12345,"lifecycleStatus":["active"],"regionId":true,"securityZoneId":false,"topologyNodeId":{"a":1},"description":999,"labels":["not-obj"],"extraSafe":%q,%q:%q}`,
		secretVal, secretVal, unsafeKey, secretVal,
	)
	st, raw = doHostRawText(t, h, http.MethodPost, hostsURL, &badTypes, true)
	assertHostValidationFields(t, "create-bad-types-dups-unknown", st, raw,
		[]string{"hostName", "address", "lifecycleStatus", "regionId", "securityZoneId", "topologyNodeId", "description", "labels", "extraSafe", "body"},
		secretVal, unsafeKey,
	)

	// 5e. Duplicate key inside labels object, invalid hostName pattern, >64 labels, >64-char label key, >256-byte label value.
	dupLabelBody := `{"hostName":"dup-lbl-01","address":"10.66.2.20","labels":{"env":"prod","env":"dev"}}`
	st, raw = doHostRawText(t, h, http.MethodPost, hostsURL, &dupLabelBody, true)
	assertHostValidationFields(t, "create-dup-label-key", st, raw, []string{"labels.env"})

	badHostPattern := `{"hostName":"bad host!","address":"10.66.2.21","lifecycleStatus":"bogus"}`
	st, raw = doHostRawText(t, h, http.MethodPost, hostsURL, &badHostPattern, true)
	assertHostValidationFields(t, "create-bad-pattern-and-status", st, raw, []string{"hostName", "lifecycleStatus"})

	tooManyLabels := make(map[string]string, 65)
	for i := 0; i < 65; i++ {
		tooManyLabels[fmt.Sprintf("k%02d", i)] = "v"
	}
	rawTooMany, _ := json.Marshal(map[string]any{"hostName": "too-many-lbl", "address": "10.66.2.22", "labels": tooManyLabels})
	sTooMany := string(rawTooMany)
	st, raw = doHostRawText(t, h, http.MethodPost, hostsURL, &sTooMany, true)
	assertHostValidationFields(t, "create-too-many-labels", st, raw, []string{"labels"})

	overlongLabelKV, _ := json.Marshal(map[string]any{
		"hostName": "overlong-lbl",
		"address":  "10.66.2.23",
		"labels": map[string]string{
			strings.Repeat("k", 65): "ok",
			"longval":               strings.Repeat("v", 257),
		},
	})
	sOverLbl := string(overlongLabelKV)
	st, raw = doHostRawText(t, h, http.MethodPost, hostsURL, &sOverLbl, true)
	assertHostValidationFields(t, "create-overlong-label-kv", st, raw, []string{"labels", "labels.longval"})

	// 5f. Non-object JSON -> 422 body; malformed & trailing JSON -> 400.
	for _, nonObj := range []string{`[]`, `null`, `"text"`, `123`} {
		s := nonObj
		st, raw = doHostRawText(t, h, http.MethodPost, hostsURL, &s, true)
		assertHostValidationFields(t, "create-non-object-"+nonObj, st, raw, []string{"body"})
	}
	for _, broken := range []string{`{"hostName":`, `{"hostName":"a","address":"10.1.1.1"}{"extra":1}`} {
		s := broken
		st, _ = doHostRawText(t, h, http.MethodPost, hostsURL, &s, true)
		if st != http.StatusBadRequest {
			t.Fatalf("create-malformed %q: got %d, want 400", broken, st)
		}
	}
	if got := countHostRows(t, envDB); got != rowsBeforeInvalid {
		t.Fatalf("invalid POST /hosts mutated DB: got %d rows, want %d", got, rowsBeforeInvalid)
	}

	// 6. PUT /hosts/{hostId}/lifecycle — invalid inputs MUST NOT mutate host state or revision.
	lifecycleURL := hostsURL + "/" + hPlanned.ID + "/lifecycle"

	// 6a. Empty object / blank status -> 422 status (must NOT silently default to active).
	for _, body := range []string{`{}`, `{"status":""}`, `{"status":"   "}`} {
		s := body
		st, raw = doHostRawText(t, h, http.MethodPut, lifecycleURL, &s, true)
		assertHostValidationFields(t, "lifecycle-blank-"+body, st, raw, []string{"status"})
	}

	// 6b. Unknown status + NUL control char reason -> both reported, no secret echo.
	badStatusAndReason := fmt.Sprintf(`{"status":"invalid_state","reason":"bad\u0000%s"}`, secretVal)
	st, raw = doHostRawText(t, h, http.MethodPut, lifecycleURL, &badStatusAndReason, true)
	assertHostValidationFields(t, "lifecycle-invalid-status-and-reason", st, raw, []string{"status", "reason"}, secretVal)

	// 6c. F-13: the retire reason is optional, but a NUL or overlong reason is still rejected.
	for _, body := range []string{`{"status":"retired","reason":"a\u0000b"}`, `{"status":"retired","reason":"` + strings.Repeat("z", 2401) + `"}`} {
		s := body
		st, raw = doHostRawText(t, h, http.MethodPut, lifecycleURL, &s, true)
		assertHostValidationFields(t, "lifecycle-retire-reason-"+body, st, raw, []string{"reason"})
	}

	// 6d. Overlong whitespace-only reason (>2400 bytes) rejected even for non-retired status.
	overlongReason, _ := json.Marshal(map[string]any{"status": "active", "reason": strings.Repeat(" ", 2401)})
	sOver := string(overlongReason)
	st, raw = doHostRawText(t, h, http.MethodPut, lifecycleURL, &sOver, true)
	assertHostValidationFields(t, "lifecycle-overlong-reason", st, raw, []string{"reason"})

	// 6e. Wrong types, duplicate keys, unknown safe/unsafe fields, non-object, malformed.
	badLifecycle := fmt.Sprintf(`{"status":123,"reason":{"nested":%q},"extraSafe":%q,%q:%q}`, secretVal, secretVal, unsafeKey, secretVal)
	st, raw = doHostRawText(t, h, http.MethodPut, lifecycleURL, &badLifecycle, true)
	assertHostValidationFields(t, "lifecycle-bad-types", st, raw, []string{"status", "reason", "extraSafe", "body"}, secretVal, unsafeKey)

	dupLifecycle := `{"status":"active","status":"maintenance"}`
	st, raw = doHostRawText(t, h, http.MethodPut, lifecycleURL, &dupLifecycle, true)
	assertHostValidationFields(t, "lifecycle-dup-key", st, raw, []string{"status"})

	nonObjArr := `[]`
	st, raw = doHostRawText(t, h, http.MethodPut, lifecycleURL, &nonObjArr, true)
	assertHostValidationFields(t, "lifecycle-non-object", st, raw, []string{"body"})

	brokenLC := `{"status":"active"`
	st, _ = doHostRawText(t, h, http.MethodPut, lifecycleURL, &brokenLC, true)
	if st != http.StatusBadRequest {
		t.Fatalf("lifecycle-malformed: got %d want 400", st)
	}

	// Confirm host is still planned @ revision 1 after all rejected calls.
	h.API(http.MethodGet, hostsURL+"/"+hPlanned.ID, nil, http.StatusOK, &detailView)
	if detailView.LifecycleStatus != catalog.HostLifecyclePlanned || detailView.Revision != 1 {
		t.Fatalf("invalid PUT /lifecycle mutated host: %+v", detailView)
	}

	// 6f. Nonexistent host -> 404.
	doHostJSON(t, h, http.MethodPut, hostsURL+"/nonexistent-host-id/lifecycle", map[string]any{"status": "active"}, http.StatusNotFound, nil)

	// 7. Valid lifecycle transitions: planned -> active (omitting reason), active -> maintenance (with reason),
	// maintenance -> maintenance (idempotent), maintenance -> retired (blocked while usage active, then succeeds).
	var lv host.HostAssetView
	doHostJSON(t, h, http.MethodPut, lifecycleURL, map[string]any{"status": "active"}, http.StatusOK, &lv)
	if lv.LifecycleStatus != catalog.HostLifecycleActive || lv.Revision != 2 {
		t.Fatalf("planned->active mismatch: %+v", lv)
	}
	doHostJSON(t, h, http.MethodPut, lifecycleURL, map[string]any{"status": "maintenance", "reason": "计划内系统补丁维护"}, http.StatusOK, &lv)
	if lv.LifecycleStatus != catalog.HostLifecycleMaintenance || lv.Revision != 3 {
		t.Fatalf("active->maintenance mismatch: %+v", lv)
	}
	// Idempotent transition does not bump revision.
	doHostJSON(t, h, http.MethodPut, lifecycleURL, map[string]any{"status": "maintenance"}, http.StatusOK, &lv)
	if lv.LifecycleStatus != catalog.HostLifecycleMaintenance || lv.Revision != 3 {
		t.Fatalf("idempotent maintenance mismatch: %+v", lv)
	}

	// Active usage blocks retirement with 409.
	var activeUsage host.HostReqView
	doHostJSON(t, h, http.MethodPost, hostsURL+"/"+hPlanned.ID+"/requests", map[string]any{
		"purpose": "退役门控校验使用登记",
	}, http.StatusCreated, &activeUsage)
	doHostJSON(t, h, http.MethodPut, lifecycleURL, map[string]any{
		"status": "retired",
		"reason": "使用未归还时尝试退役",
	}, http.StatusConflict, nil)

	// Return usage then retire succeeds.
	doHostJSON(t, h, http.MethodPost, hostsURL+"/"+hPlanned.ID+"/requests/"+activeUsage.ID+"/return", nil, http.StatusOK, nil)
	doHostJSON(t, h, http.MethodPut, lifecycleURL, map[string]any{
		"status": "retired",
		"reason": "服务器硬件下线退役",
	}, http.StatusOK, &lv)
	if lv.LifecycleStatus != catalog.HostLifecycleRetired || lv.RetiredAt == "" || lv.RetireReason != "服务器硬件下线退役" || lv.Revision != 4 {
		t.Fatalf("retire mismatch: %+v", lv)
	}

	// Read-back detail & filtered list + audit records.
	h.API(http.MethodGet, hostsURL+"/"+hPlanned.ID, nil, http.StatusOK, &detailView)
	if detailView.LifecycleStatus != catalog.HostLifecycleRetired || detailView.Revision != 4 {
		t.Fatalf("retired detail read-back mismatch: %+v", detailView)
	}
	h.API(http.MethodGet, hostsURL+"?lifecycle=retired", nil, http.StatusOK, &listResp)
	if listResp.Total != 1 || len(listResp.Items) != 1 || listResp.Items[0].ID != hPlanned.ID {
		t.Fatalf("retired list filter mismatch: %+v", listResp)
	}
	if countEnvAudits(t, h.DB, envID, "cmdb.host.lifecycle.active") < 1 ||
		countEnvAudits(t, h.DB, envID, "cmdb.host.lifecycle.maintenance") < 1 ||
		countEnvAudits(t, h.DB, envID, "cmdb.host.retire") < 1 {
		t.Fatalf("missing expected lifecycle audit records in audit_env_events")
	}

	// A-01: a retired host's name and address can be registered again; while that new
	// host is in use the retired one cannot come back, and once it is retired it can.
	var reused host.HostAssetView
	doHostJSON(t, h, http.MethodPost, hostsURL, map[string]any{
		"hostName": "app-node-01", "address": "10.66.1.10", "regionId": reg.ID, "securityZoneId": zone.ID,
	}, http.StatusCreated, &reused)
	doHostJSON(t, h, http.MethodPut, lifecycleURL, map[string]any{"status": "active"}, http.StatusConflict, nil)
	doHostJSON(t, h, http.MethodPut, hostsURL+"/"+reused.ID+"/lifecycle", map[string]any{"status": "retired"}, http.StatusOK, nil)
	var back host.HostAssetView
	doHostJSON(t, h, http.MethodPut, lifecycleURL, map[string]any{"status": "active"}, http.StatusOK, &back)
	if back.LifecycleStatus != catalog.HostLifecycleActive || back.RetiredAt != "" || back.RetireReason != "" || back.Revision != 5 {
		t.Fatalf("unretire mismatch: %+v", back)
	}
	if countEnvAudits(t, h.DB, envID, "cmdb.host.unretire") < 1 {
		t.Fatalf("missing cmdb.host.unretire audit record")
	}
}

// TestHostUsageRegisterAndReturnG05AndCompatPG16 verifies 页面设计「主机资产」 direct usage registration
// (state=assigned without approval), optional-body return (explicit reason / empty body / whitespace / {}),
// G05 multi-field validation, zero DB writes on error, cross-host return rejection, retired-host 409,
// list/detail read-back, and audit events.
func TestHostUsageRegisterAndReturnG05AndCompatPG16(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	envID := h.EnvID
	hostsURL := fmt.Sprintf("/api/v1/environments/%s/hosts", envID)

	var hostA, hostB host.HostAssetView
	doHostJSON(t, h, http.MethodPost, hostsURL, map[string]any{
		"hostName": "usage-host-a",
		"address":  "10.77.1.10",
	}, http.StatusCreated, &hostA)
	doHostJSON(t, h, http.MethodPost, hostsURL, map[string]any{
		"hostName": "usage-host-b",
		"address":  "10.77.1.11",
	}, http.StatusCreated, &hostB)

	reqURLA := hostsURL + "/" + hostA.ID + "/requests"

	// 1. Valid usage registration (real UI format {purpose, reason: purpose}) -> immediately assigned (页面设计「主机资产」, no approval).
	var reqUI host.HostReqView
	doHostJSON(t, h, http.MethodPost, reqURLA, map[string]any{
		"purpose": "部署支付网关主节点",
		"reason":  "部署支付网关主节点",
	}, http.StatusCreated, &reqUI)
	if reqUI.ID == "" || reqUI.AssetID != hostA.ID || reqUI.State != "assigned" || reqUI.Revision != 1 || reqUI.Purpose != "部署支付网关主节点" {
		t.Fatalf("UI usage register mismatch: %+v", reqUI)
	}

	// Exclusive assignment guard: registering a second usage while one is active returns 409 Conflict.
	doHostJSON(t, h, http.MethodPost, reqURLA, map[string]any{
		"purpose": "重复独占分配应冲突",
	}, http.StatusConflict, nil)

	// Verify GET detail shows activeRequest and GET /requests returns the assigned record.
	var detailA host.HostAssetView
	h.API(http.MethodGet, hostsURL+"/"+hostA.ID, nil, http.StatusOK, &detailA)
	if detailA.ActiveRequest == nil || detailA.ActiveRequest.ID != reqUI.ID || detailA.ActiveRequest.State != "assigned" {
		t.Fatalf("expected active assigned request on host detail, got %+v", detailA.ActiveRequest)
	}
	var reqList struct {
		Items []host.HostReqView `json:"items"`
	}
	h.API(http.MethodGet, reqURLA, nil, http.StatusOK, &reqList)
	if len(reqList.Items) != 1 || reqList.Items[0].ID != reqUI.ID {
		t.Fatalf("expected 1 usage request, got %+v", reqList.Items)
	}

	// 2. Invalid POST /requests matrix -> 422 / 400, 0 DB writes, 0 secret echo.
	reqCountBefore := countUsageRequests(t, h.DB, envID)
	const secretUsage = "SECRET_USAGE_MARKER_7731"
	const unsafeKey = "bad\nusageKey"

	// 2a. Empty object / blank purpose.
	for _, body := range []string{`{}`, `{"purpose":"   ","reason":"  "}`} {
		s := body
		st, raw := doHostRawText(t, h, http.MethodPost, reqURLA, &s, true)
		assertHostValidationFields(t, "usage-empty-"+body, st, raw, []string{"purpose"})
	}
	// 2b. Identical invalid purpose/reason -> single purpose error (not duplicated on reason).
	uiShort := `{"purpose":"a\u0000b","reason":"a\u0000b"}`
	st, raw := doHostRawText(t, h, http.MethodPost, reqURLA, &uiShort, true)
	uiFields := assertHostValidationFields(t, "usage-ui-short", st, raw, []string{"purpose"})
	if len(uiFields) != 1 {
		t.Fatalf("expected single purpose error for identical UI short purpose/reason, got %+v", uiFields)
	}
	// 2c. Multi-field invalid across all 4 fields.
	multiUsageBad, _ := json.Marshal(map[string]any{
		"user":      "alice\ninject",
		"expiresAt": strings.Repeat("9", 65),
		"purpose":   "x\x00",
		"reason":    "y\x00",
	})
	sMultiUsage := string(multiUsageBad)
	st, raw = doHostRawText(t, h, http.MethodPost, reqURLA, &sMultiUsage, true)
	assertHostValidationFields(t, "usage-multi-invalid", st, raw, []string{"user", "expiresAt", "purpose", "reason"})

	// 2d. Wrong types, duplicate keys, unknown safe/unsafe keys, no secret echo.
	badUsageTypes := fmt.Sprintf(
		`{"user":123,"purpose":{"x":%q},"purpose":"dup","expiresAt":["2026"],"reason":true,"extraField":%q,%q:%q}`,
		secretUsage, secretUsage, unsafeKey, secretUsage,
	)
	st, raw = doHostRawText(t, h, http.MethodPost, reqURLA, &badUsageTypes, true)
	assertHostValidationFields(t, "usage-bad-types-dups-unknown", st, raw,
		[]string{"user", "purpose", "expiresAt", "reason", "extraField", "body"},
		secretUsage, unsafeKey,
	)

	// 2e. Non-object -> 422 body; malformed/trailing -> 400.
	nonObj := `[]`
	st, raw = doHostRawText(t, h, http.MethodPost, reqURLA, &nonObj, true)
	assertHostValidationFields(t, "usage-non-object", st, raw, []string{"body"})
	broken := `{"purpose":"ok"} trailing`
	st, _ = doHostRawText(t, h, http.MethodPost, reqURLA, &broken, true)
	if st != http.StatusBadRequest {
		t.Fatalf("usage-trailing: got %d want 400", st)
	}

	// 2f. Nonexistent host -> 404.
	doHostJSON(t, h, http.MethodPost, hostsURL+"/missing-host/requests", map[string]any{"purpose": "有效使用目的"}, http.StatusNotFound, nil)

	if got := countUsageRequests(t, h.DB, envID); got != reqCountBefore {
		t.Fatalf("invalid POST /requests inserted rows: got %d want %d", got, reqCountBefore)
	}

	// 3. Invalid POST /requests/{requestId}/return MUST NOT mutate the assigned request.
	retURLUI := reqURLA + "/" + reqUI.ID + "/return"

	badRetTypes := fmt.Sprintf(`{"reason":{"nested":%q},"extraSafe":%q,%q:%q}`, secretUsage, secretUsage, unsafeKey, secretUsage)
	st, raw = doHostRawText(t, h, http.MethodPost, retURLUI, &badRetTypes, true)
	assertHostValidationFields(t, "return-bad-types-unknown", st, raw, []string{"reason", "extraSafe", "body"}, secretUsage, unsafeKey)

	dupRet := `{"reason":"one","reason":"two"}`
	st, raw = doHostRawText(t, h, http.MethodPost, retURLUI, &dupRet, true)
	assertHostValidationFields(t, "return-dup-key", st, raw, []string{"reason"})

	overlongRet, _ := json.Marshal(map[string]any{"reason": strings.Repeat("归", 900)})
	sOverRet := string(overlongRet)
	st, raw = doHostRawText(t, h, http.MethodPost, retURLUI, &sOverRet, true)
	assertHostValidationFields(t, "return-overlong", st, raw, []string{"reason"})

	nulRet := fmt.Sprintf(`{"reason":"ok\u0000%s"}`, secretUsage)
	st, raw = doHostRawText(t, h, http.MethodPost, retURLUI, &nulRet, true)
	assertHostValidationFields(t, "return-nul", st, raw, []string{"reason"}, secretUsage)

	for _, nonObjBody := range []string{`[]`, `null`, `"reason"`} {
		s := nonObjBody
		st, raw = doHostRawText(t, h, http.MethodPost, retURLUI, &s, true)
		assertHostValidationFields(t, "return-non-object-"+nonObjBody, st, raw, []string{"body"})
	}
	for _, badJSON := range []string{`{broken`, `{}{}`} {
		s := badJSON
		st, _ = doHostRawText(t, h, http.MethodPost, retURLUI, &s, true)
		if st != http.StatusBadRequest {
			t.Fatalf("return-malformed %q: got %d want 400", badJSON, st)
		}
	}

	// Cross-host return MUST fail with 409 and leave hostA's request assigned!
	crossHostRetURL := hostsURL + "/" + hostB.ID + "/requests/" + reqUI.ID + "/return"
	doHostJSON(t, h, http.MethodPost, crossHostRetURL, map[string]any{"reason": "跨主机归还测试"}, http.StatusConflict, nil)

	// Confirm reqUI is still assigned @ revision 1.
	var stateCheck string
	var revCheck int
	if err := h.DB.QueryRow(`SELECT state, revision FROM approval_resource_requests WHERE environment_id=$1 AND id=$2`, envID, reqUI.ID).Scan(&stateCheck, &revCheck); err != nil {
		t.Fatal(err)
	}
	if stateCheck != "assigned" || revCheck != 1 {
		t.Fatalf("invalid/cross-host return mutated request: state=%q rev=%d", stateCheck, revCheck)
	}

	// 4. Valid return variants paired with compatible register variants (each returned before next exclusive assignment):
	// 4a. Explicit reason (UI format).
	var ret1 host.HostReqView
	doHostJSON(t, h, http.MethodPost, retURLUI, map[string]any{"reason": "使用完毕归还主机"}, http.StatusOK, &ret1)
	if ret1.State != "returned" || ret1.Revision != 2 || ret1.Reason != "使用完毕归还主机" {
		t.Fatalf("explicit return mismatch: %+v", ret1)
	}
	// Duplicate return -> 409 Conflict.
	doHostJSON(t, h, http.MethodPost, retURLUI, map[string]any{"reason": "重复归还"}, http.StatusConflict, nil)
	// Nonexistent requestId -> 409 Conflict.
	doHostJSON(t, h, http.MethodPost, reqURLA+"/missing-req-id/return", nil, http.StatusConflict, nil)

	// 4b. Full register ({user, purpose, expiresAt}) + Empty HTTP body (nil / 0 bytes) return -> default reason.
	var reqFull host.HostReqView
	doHostJSON(t, h, http.MethodPost, reqURLA, map[string]any{
		"user":      "运维工程师A",
		"purpose":   "执行数据库压测验证",
		"expiresAt": "2026-12-31",
	}, http.StatusCreated, &reqFull)
	if reqFull.State != "assigned" || !strings.Contains(reqFull.Reason, "使用人：运维工程师A") ||
		!strings.Contains(reqFull.Reason, "用途：执行数据库压测验证") || !strings.Contains(reqFull.Reason, "到期时间：2026-12-31") {
		t.Fatalf("full usage register mismatch: %+v", reqFull)
	}
	st, raw = doHostRawText(t, h, http.MethodPost, reqURLA+"/"+reqFull.ID+"/return", nil, true)
	if st != http.StatusOK {
		t.Fatalf("empty-body return failed: %d %s", st, string(raw))
	}
	var ret2 host.HostReqView
	_ = json.Unmarshal(raw, &ret2)
	if ret2.State != "returned" || ret2.Reason != "归还主机使用登记" {
		t.Fatalf("empty-body return mismatch: %+v", ret2)
	}

	// 4c. Legacy reason-only register + Empty JSON object {} return -> default reason.
	var reqLegacy host.HostReqView
	doHostJSON(t, h, http.MethodPost, reqURLA, map[string]any{
		"reason": "兼容旧客户端仅传 reason 字段",
	}, http.StatusCreated, &reqLegacy)
	if reqLegacy.State != "assigned" || reqLegacy.Purpose != "兼容旧客户端仅传 reason 字段" {
		t.Fatalf("legacy reason-only register mismatch: %+v", reqLegacy)
	}
	emptyJSON := `{}`
	st, raw = doHostRawText(t, h, http.MethodPost, reqURLA+"/"+reqLegacy.ID+"/return", &emptyJSON, true)
	if st != http.StatusOK {
		t.Fatalf("empty-json return failed: %d %s", st, string(raw))
	}
	var ret3 host.HostReqView
	_ = json.Unmarshal(raw, &ret3)
	if ret3.State != "returned" || ret3.Reason != "归还主机使用登记" {
		t.Fatalf("empty-json return mismatch: %+v", ret3)
	}

	// 4d. Purpose-only register + Whitespace-only HTTP body return -> default reason.
	var reqWS host.HostReqView
	doHostJSON(t, h, http.MethodPost, reqURLA, map[string]any{"purpose": "用于空白正文归还测试"}, http.StatusCreated, &reqWS)
	wsBody := "   \n\t "
	st, raw = doHostRawText(t, h, http.MethodPost, reqURLA+"/"+reqWS.ID+"/return", &wsBody, true)
	if st != http.StatusOK {
		t.Fatalf("whitespace-body return failed: %d %s", st, string(raw))
	}
	var ret4 host.HostReqView
	_ = json.Unmarshal(raw, &ret4)
	if ret4.State != "returned" || ret4.Reason != "归还主机使用登记" {
		t.Fatalf("whitespace-body return mismatch: %+v", ret4)
	}

	// 4e. Purpose-only register + Explicit JSON null reason return -> default reason.
	var reqNull host.HostReqView
	doHostJSON(t, h, http.MethodPost, reqURLA, map[string]any{"purpose": "用于空对象归还测试"}, http.StatusCreated, &reqNull)
	nullReason := `{"reason":null}`
	st, raw = doHostRawText(t, h, http.MethodPost, reqURLA+"/"+reqNull.ID+"/return", &nullReason, true)
	if st != http.StatusOK {
		t.Fatalf("null-reason return failed: %d %s", st, string(raw))
	}
	var ret5 host.HostReqView
	_ = json.Unmarshal(raw, &ret5)
	if ret5.State != "returned" || ret5.Reason != "归还主机使用登记" {
		t.Fatalf("null-reason return mismatch: %+v", ret5)
	}

	// Confirm GET /requests returns all 5 historical usage records.
	h.API(http.MethodGet, reqURLA, nil, http.StatusOK, &reqList)
	if len(reqList.Items) != 5 {
		t.Fatalf("expected 5 historical usage requests, got %d", len(reqList.Items))
	}

	// 5. After returning all requests, host detail activeRequest is nil, host can retire,
	// and subsequent POST /requests on retired host returns 409 Conflict.
	var detailAfter host.HostAssetView
	h.API(http.MethodGet, hostsURL+"/"+hostA.ID, nil, http.StatusOK, &detailAfter)
	if detailAfter.ActiveRequest != nil {
		t.Fatalf("expected nil activeRequest after returning all requests, got %+v", detailAfter.ActiveRequest)
	}
	doHostJSON(t, h, http.MethodPut, hostsURL+"/"+hostA.ID+"/lifecycle", map[string]any{
		"status": "retired",
		"reason": "全部归还后下线退役",
	}, http.StatusOK, nil)
	doHostJSON(t, h, http.MethodPost, reqURLA, map[string]any{"purpose": "已退役主机不能登记使用"}, http.StatusConflict, nil)

	if countEnvAudits(t, h.DB, envID, "cmdb.host.usage.register") != 5 ||
		countEnvAudits(t, h.DB, envID, "cmdb.host.usage.return") != 5 {
		t.Fatalf("unexpected usage audit counts: register=%d return=%d",
			countEnvAudits(t, h.DB, envID, "cmdb.host.usage.register"),
			countEnvAudits(t, h.DB, envID, "cmdb.host.usage.return"))
	}
}

// TestHostManagePermissionsAndEnvIsolationPG16 verifies 401 unauthenticated, 403 viewer
// (before validation), 404/403 non-member outsider, operator write access, and strict
// cross-environment isolation across all 4 host management write endpoints.
func TestHostManagePermissionsAndEnvIsolationPG16(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	envA := h.EnvID
	envADB := h.EnvDB()

	// Create sibling environment envB.
	var envBResp struct {
		ID string `json:"id"`
	}
	h.API(http.MethodPost, "/api/v1/system/environments", map[string]any{
		"name":      "sibling-host-env-" + store.UID()[:6],
		"class":     "staging",
		"stageRoot": t.TempDir(),
	}, http.StatusCreated, &envBResp)
	envB := envBResp.ID

	hostsA := fmt.Sprintf("/api/v1/environments/%s/hosts", envA)
	hostsB := fmt.Sprintf("/api/v1/environments/%s/hosts", envB)

	// Seed one host and one active usage request in envA.
	var hostA host.HostAssetView
	doHostJSON(t, h, http.MethodPost, hostsA, map[string]any{
		"hostName": "iso-host-01",
		"address":  "10.88.9.10",
	}, http.StatusCreated, &hostA)
	var reqA host.HostReqView
	doHostJSON(t, h, http.MethodPost, hostsA+"/"+hostA.ID+"/requests", map[string]any{
		"purpose": "环境A隔离测试使用登记",
	}, http.StatusCreated, &reqA)

	hostCountA := countHostRows(t, envADB)
	reqCountA := countUsageRequests(t, h.DB, envA)

	// Create viewer, outsider, and operator accounts.
	viewer, viewerID := loginHostUser(t, h, "host_view_"+store.UID()[:6])
	h.API(http.MethodPut, fmt.Sprintf("/api/v1/system/environments/%s/members/%s", envA, viewerID), map[string]string{"role": "viewer"}, http.StatusOK, nil)

	outsider, _ := loginHostUser(t, h, "host_out_"+store.UID()[:6])

	operator, opID := loginHostUser(t, h, "host_op_"+store.UID()[:6])
	h.API(http.MethodPut, fmt.Sprintf("/api/v1/system/environments/%s/members/%s", envA, opID), map[string]string{"role": "operator"}, http.StatusOK, nil)

	type writeOp struct {
		name   string
		method string
		path   string
		body   string
	}
	ops := []writeOp{
		{"create", http.MethodPost, hostsA, `{"hostName":"denied-host","address":"10.88.9.20"}`},
		{"create-invalid", http.MethodPost, hostsA, `{}`},
		{"lifecycle", http.MethodPut, hostsA + "/" + hostA.ID + "/lifecycle", `{"status":"maintenance"}`},
		{"lifecycle-invalid", http.MethodPut, hostsA + "/" + hostA.ID + "/lifecycle", `{}`},
		{"usage-create", http.MethodPost, hostsA + "/" + hostA.ID + "/requests", `{"purpose":"无权登记使用"}`},
		{"usage-create-invalid", http.MethodPost, hostsA + "/" + hostA.ID + "/requests", `{}`},
		{"usage-return", http.MethodPost, hostsA + "/" + hostA.ID + "/requests/" + reqA.ID + "/return", `{"reason":"无权归还"}`},
	}

	// 1. Unauthenticated -> 401 on all write operations.
	for _, op := range ops {
		body := op.body
		st, raw := doHostRawText(t, h, op.method, op.path, &body, false)
		if st != http.StatusUnauthorized {
			t.Fatalf("unauth %s: got %d want 401 (%s)", op.name, st, string(raw))
		}
	}

	// 2. Viewer -> 403 on all write operations (including invalid {} bodies, proving auth precedes validation).
	for _, op := range ops {
		body := op.body
		st, raw := doHostRawText(t, viewer, op.method, op.path, &body, true)
		if st != http.StatusForbidden {
			t.Fatalf("viewer %s: got %d want 403 (%s)", op.name, st, string(raw))
		}
	}

	// 3. Outsider (non-member) -> 404 or 403 on all write operations.
	for _, op := range ops {
		body := op.body
		st, raw := doHostRawText(t, outsider, op.method, op.path, &body, true)
		if st != http.StatusNotFound && st != http.StatusForbidden {
			t.Fatalf("outsider %s: got %d want 404/403 (%s)", op.name, st, string(raw))
		}
	}

	// Confirm zero DB mutations from denied callers.
	if countHostRows(t, envADB) != hostCountA || countUsageRequests(t, h.DB, envA) != reqCountA {
		t.Fatalf("denied callers mutated envA DB")
	}

	// 4. Cross-environment isolation: envB cannot read or mutate envA's host or request,
	// and envB can independently register the same hostName & address.
	doHostJSON(t, h, http.MethodGet, hostsB+"/"+hostA.ID, nil, http.StatusNotFound, nil)
	doHostJSON(t, h, http.MethodPut, hostsB+"/"+hostA.ID+"/lifecycle", map[string]any{"status": "maintenance"}, http.StatusNotFound, nil)
	doHostJSON(t, h, http.MethodPost, hostsB+"/"+hostA.ID+"/requests", map[string]any{"purpose": "跨环境使用登记应被拒绝"}, http.StatusNotFound, nil)
	doHostJSON(t, h, http.MethodPost, hostsB+"/"+hostA.ID+"/requests/"+reqA.ID+"/return", map[string]any{"reason": "跨环境归还应被拒绝"}, http.StatusConflict, nil)

	var hostB host.HostAssetView
	doHostJSON(t, h, http.MethodPost, hostsB, map[string]any{
		"hostName": "iso-host-01",
		"address":  "10.88.9.10",
	}, http.StatusCreated, &hostB)
	if hostB.ID == "" || hostB.ID == hostA.ID {
		t.Fatalf("expected independent host in envB, got %+v vs %+v", hostB, hostA)
	}

	// Confirm envA host & usage request remain untouched.
	var checkA host.HostAssetView
	h.API(http.MethodGet, hostsA+"/"+hostA.ID, nil, http.StatusOK, &checkA)
	if checkA.LifecycleStatus != catalog.HostLifecycleActive || checkA.Revision != 1 || checkA.ActiveRequest == nil || checkA.ActiveRequest.ID != reqA.ID || checkA.ActiveRequest.State != "assigned" {
		t.Fatalf("cross-env operations mutated envA host: %+v", checkA)
	}

	// 5. Operator succeeds across create, lifecycle, usage register, and return in envA.
	var opHost host.HostAssetView
	doHostJSON(t, operator, http.MethodPost, hostsA, map[string]any{
		"hostName": "op-created-01",
		"address":  "10.88.9.30",
	}, http.StatusCreated, &opHost)
	doHostJSON(t, operator, http.MethodPut, hostsA+"/"+opHost.ID+"/lifecycle", map[string]any{
		"status": "maintenance",
		"reason": "操作员维护变更",
	}, http.StatusOK, nil)
	var opReq host.HostReqView
	doHostJSON(t, operator, http.MethodPost, hostsA+"/"+opHost.ID+"/requests", map[string]any{
		"purpose": "操作员登记主机使用",
	}, http.StatusCreated, &opReq)
	doHostJSON(t, operator, http.MethodPost, hostsA+"/"+opHost.ID+"/requests/"+opReq.ID+"/return", map[string]any{
		"reason": "操作员归还使用登记",
	}, http.StatusOK, nil)
}

// TestHostManageConcurrentConflictsPG16 verifies concurrent duplicate host creation,
// concurrent exclusive usage registration, and concurrent return each admit exactly 1
// winner and reject the remaining callers with 409 Conflict without data races.
func TestHostManageConcurrentConflictsPG16(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	envID := h.EnvID
	hostsURL := fmt.Sprintf("/api/v1/environments/%s/hosts", envID)

	const workers = 6

	// 1. Concurrent duplicate POST /hosts -> 1 x 201, 5 x 409.
	createStatuses := make([]int, workers)
	createIDs := make([]string, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			body := `{"hostName":"race-host-01","address":"10.91.1.10"}`
			st, raw := doHostRawText(t, h, http.MethodPost, hostsURL, &body, true)
			createStatuses[idx] = st
			if st == http.StatusCreated {
				var v host.HostAssetView
				if err := json.Unmarshal(raw, &v); err == nil {
					createIDs[idx] = v.ID
				}
			}
		}(i)
	}
	wg.Wait()
	var createdCount, conflictCount int
	var hostID string
	for i, st := range createStatuses {
		switch st {
		case http.StatusCreated:
			createdCount++
			hostID = createIDs[i]
		case http.StatusConflict:
			conflictCount++
		default:
			t.Fatalf("concurrent create[%d]: unexpected status %d", i, st)
		}
	}
	if createdCount != 1 || conflictCount != workers-1 || hostID == "" {
		t.Fatalf("concurrent create expected 1x201 and %dx409, got statuses=%v", workers-1, createStatuses)
	}

	// 2. Concurrent exclusive POST /hosts/{hostId}/requests -> 1 x 201, 5 x 409.
	reqStatuses := make([]int, workers)
	reqIDs := make([]string, workers)
	reqURL := hostsURL + "/" + hostID + "/requests"
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			body := `{"purpose":"并发独占使用登记验证"}`
			st, raw := doHostRawText(t, h, http.MethodPost, reqURL, &body, true)
			reqStatuses[idx] = st
			if st == http.StatusCreated {
				var rv host.HostReqView
				if err := json.Unmarshal(raw, &rv); err == nil {
					reqIDs[idx] = rv.ID
				}
			}
		}(i)
	}
	wg.Wait()
	createdCount, conflictCount = 0, 0
	var reqID string
	for i, st := range reqStatuses {
		switch st {
		case http.StatusCreated:
			createdCount++
			reqID = reqIDs[i]
		case http.StatusConflict:
			conflictCount++
		default:
			t.Fatalf("concurrent usage register[%d]: unexpected status %d", i, st)
		}
	}
	if createdCount != 1 || conflictCount != workers-1 || reqID == "" {
		t.Fatalf("concurrent usage register expected 1x201 and %dx409, got statuses=%v", workers-1, reqStatuses)
	}

	// 3. Concurrent POST /hosts/{hostId}/requests/{requestId}/return -> 1 x 200, 5 x 409.
	retStatuses := make([]int, workers)
	retURL := reqURL + "/" + reqID + "/return"
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			body := `{"reason":"并发归还验证"}`
			st, _ := doHostRawText(t, h, http.MethodPost, retURL, &body, true)
			retStatuses[idx] = st
		}(i)
	}
	wg.Wait()
	var okCount int
	conflictCount = 0
	for i, st := range retStatuses {
		switch st {
		case http.StatusOK:
			okCount++
		case http.StatusConflict:
			conflictCount++
		default:
			t.Fatalf("concurrent return[%d]: unexpected status %d", i, st)
		}
	}
	if okCount != 1 || conflictCount != workers-1 {
		t.Fatalf("concurrent return expected 1x200 and %dx409, got statuses=%v", workers-1, retStatuses)
	}
}
