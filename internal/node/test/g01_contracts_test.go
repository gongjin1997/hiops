package node_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode"

	"hiops/internal/app"
	"hiops/internal/httpx"
	"hiops/internal/node"
	"hiops/internal/node/enroll"
	"hiops/internal/node/saltapi"
	"hiops/internal/openapi"
)

func hasHan(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

func jsonStringSlice(raw any) []string {
	switch v := raw.(type) {
	case []string:
		return v
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	default:
		return nil
	}
}

func TestNodeDomainG01ContractsAndTitlesOffline(t *testing.T) {
	doc, specs := app.CollectOpenAPIWithSpecs()
	if typos := openapi.CheckISS24Typos(doc); len(typos) != 0 {
		t.Fatalf("unexpected ISS-24 typos: %v", typos)
	}

	// All JSON write routes owned by internal/node and its subpackages.
	wantSchemas := map[string]struct {
		schema   string
		required []string
		optional bool
	}{
		"POST /environments/{project}/host-services/{node}/operations": {
			schema:   "NodeInstalledServiceOperationRequest",
			required: []string{"application", "releaseId", "taskId", "action"},
		},
		"POST /environments/{project}/node-lifecycle": {
			schema:   "NodeLifecycleOperationRequest",
			required: []string{"nodeId", "action"},
		},
		"POST /environments/{project}/node-enrollments": {
			schema:   "NodeEnrollmentRequest",
			required: []string{"name", "address"},
		},
		"POST /environments/{project}/nodes/{node}/provision": {
			schema:   "NodeProvisionRequest",
			required: []string{"action"},
		},
		"POST /environments/{project}/nodes/{source}/peer-probes": {
			schema:   "PeerProbePermitRequest",
			required: []string{"targetNode", "port"},
		},
		"PUT /environments/{project}/salt/masters/{id}": {
			schema: "NodeSaltMasterUpdateRequest", required: []string{"revision", "endpoint", "address", "username"},
		},
		"POST /environments/{project}/salt/masters/{id}/scan": {
			schema: "NodeSaltMasterScanRequest", required: []string{"revision"},
		},
		"POST /environments/{project}/salt/masters": {
			schema:   "NodeSaltMasterCreateRequest",
			required: []string{"endpoint", "address", "username", "password"},
		},
		"PUT /environments/{project}/salt/bindings": {
			schema:   "NodeSaltBindingUpsertRequest",
			required: []string{"assetId", "hostName", "hostIp", "masterId", "minionId"},
		},
		"POST /environments/{project}/salt/managed-files/dispatch": {
			schema: "NodeSaltManagedFileDispatchRequest", required: []string{"targets", "backup"},
		},
		"PUT /environments/{project}/salt/managed-files": {
			schema:   "NodeSaltManagedFileUpsertRequest",
			required: []string{"assetId", "source", "destination", "sha256"},
		},
	}

	matchWrite := func(spec httpx.RouteSpec) bool {
		key := strings.ToUpper(spec.Method) + " " + spec.Pattern
		_, ok := wantSchemas[key]
		return ok
	}
	if problems := openapi.ValidateDomainWriteContracts(specs, doc, matchWrite); len(problems) != 0 {
		t.Fatalf("ValidateDomainWriteContracts failed for node domain: %v", problems)
	}

	// Verify all routes in node domain (GET/DELETE/POST/PUT) carry Chinese summaries.
	nodeRoutes := []struct {
		method, path string
	}{
		{"GET", "/environments/{project}/host-services"},
		{"GET", "/environments/{project}/host-services/{node}/operations"},
		{"POST", "/environments/{project}/host-services/{node}/operations"},
		{"POST", "/environments/{project}/node-lifecycle"},
		{"GET", "/environments/{project}/node-lifecycle/{id}"},
		{"GET", "/environments/{project}/nodes/{node}/lifecycle"},
		{"GET", "/environments/{project}/nodes/{node}/managed-files"},
		{"POST", "/environments/{project}/node-enrollments"},
		{"GET", "/environments/{project}/node-enrollments"},
		{"GET", "/environments/{project}/node-enrollments/{id}"},
		{"POST", "/environments/{project}/node-enrollments/{id}/revoke"},
		{"GET", "/environments/{project}/node-enrollments/agent"},
		{"GET", "/environments/{project}/node-enrollments/agent/builds"},
		{"POST", "/environments/{project}/nodes/{node}/provision"},
		{"GET", "/environments/{project}/nodes/{node}/provision"},
		{"GET", "/environments/{project}/nodes/{node}/provision/{id}"},
		{"GET", "/environments/{project}/peer-probes/{id}"},
		{"GET", "/environments/{project}/nodes/{source}/peer-permits"},
		{"POST", "/environments/{project}/nodes/{source}/peer-probes"},
		{"PUT", "/environments/{project}/nodes/{source}/peer-permits"},
		{"DELETE", "/environments/{project}/nodes/{source}/peer-permits"},
		{"GET", "/environments/{project}/salt/masters"},
		{"PUT", "/environments/{project}/salt/masters/{id}"},
		{"POST", "/environments/{project}/salt/masters/{id}/scan"},
		{"POST", "/environments/{project}/salt/masters"},
		{"DELETE", "/environments/{project}/salt/masters/{id}"},
		{"GET", "/environments/{project}/salt/bindings"},
		{"PUT", "/environments/{project}/salt/bindings"},
		{"DELETE", "/environments/{project}/salt/bindings"},
		{"GET", "/environments/{project}/salt/managed-files"},
		{"POST", "/environments/{project}/salt/managed-files/dispatch"},
		{"GET", "/environments/{project}/salt/managed-files/jobs/{jobId}"},
		{"PUT", "/environments/{project}/salt/managed-files"},
		{"DELETE", "/environments/{project}/salt/managed-files"},
		{"POST", "/environments/{project}/salt/inspect"},
	}

	for _, rt := range nodeRoutes {
		methods, ok := doc.Paths[rt.path]
		if !ok {
			t.Fatalf("missing path %s in OpenAPI", rt.path)
		}
		op, ok := methods[strings.ToLower(rt.method)].(map[string]any)
		if !ok {
			t.Fatalf("missing operation %s %s in OpenAPI", rt.method, rt.path)
		}
		summary, _ := op["summary"].(string)
		if !hasHan(summary) || summary == rt.method+" "+rt.path {
			t.Fatalf("%s %s missing Chinese summary: %q", rt.method, rt.path, summary)
		}
		if want, isWrite := wantSchemas[rt.method+" "+rt.path]; isWrite {
			rb, _ := op["requestBody"].(map[string]any)
			if gotReq, _ := rb["required"].(bool); gotReq != !want.optional {
				t.Fatalf("%s %s requestBody.required = %v, want %v", rt.method, rt.path, gotReq, !want.optional)
			}
			content, _ := rb["content"].(map[string]any)
			appJSON, _ := content["application/json"].(map[string]any)
			schemaRef, _ := appJSON["schema"].(map[string]any)
			if got := schemaRef["$ref"]; got != "#/components/schemas/"+want.schema {
				t.Fatalf("%s %s schema $ref = %v, want %s", rt.method, rt.path, got, want.schema)
			}
			def, ok := doc.Components.Schemas[want.schema].(map[string]any)
			if !ok {
				t.Fatalf("missing component schema %s", want.schema)
			}
			gotRequired := jsonStringSlice(def["required"])
			for _, reqField := range want.required {
				if !slices.Contains(gotRequired, reqField) {
					t.Fatalf("schema %s missing required field %q (got %v)", want.schema, reqField, gotRequired)
				}
			}
		}
	}

	// Verify writeOnly on Salt master password.
	saltMasterSchema := doc.Components.Schemas["NodeSaltMasterCreateRequest"].(map[string]any)
	saltMasterProps := saltMasterSchema["properties"].(map[string]any)
	passProp := saltMasterProps["password"].(map[string]any)
	if wo, _ := passProp["writeOnly"].(bool); !wo {
		t.Fatalf("NodeSaltMasterCreateRequest.password must declare writeOnly=true, got %#v", passProp)
	}

	// Verify genuinely bodyless route does NOT attach a fabricated schema $ref.
	revokeOp := doc.Paths["/environments/{project}/node-enrollments/{id}/revoke"]["post"].(map[string]any)
	if _, exists := revokeOp["requestBody"]; exists {
		t.Fatal("bodyless command must omit requestBody")
	}

	// Verify struct JSON keys stay 1:1 aligned with OpenAPI properties.
	for schemaName, sample := range map[string]any{
		"NodeInstalledServiceOperationRequest": node.NodeInstalledServiceOperationRequest{},
		"NodeLifecycleOperationRequest":        node.NodeLifecycleOperationRequest{},
		"NodeEnrollmentRequest":                enroll.NodeEnrollmentRequest{},
		"NodeProvisionRequest":                 enroll.NodeProvisionRequest{},
		"NodeSaltMasterCreateRequest":          saltapi.NodeSaltMasterCreateRequest{},
		"NodeSaltBindingUpsertRequest":         saltapi.NodeSaltBindingUpsertRequest{},
		"NodeSaltManagedFileUpsertRequest":     saltapi.NodeSaltManagedFileUpsertRequest{},
	} {
		props := doc.Components.Schemas[schemaName].(map[string]any)["properties"].(map[string]any)
		rt := reflect.TypeOf(sample)
		if len(props) != rt.NumField() {
			t.Fatalf("schema %s has %d properties, struct has %d fields", schemaName, len(props), rt.NumField())
		}
	}
}

func TestSaltAPIFormValidationG05Synthetic(t *testing.T) {
	reg := httpx.NewRouteRegistry(nil)
	svc := saltapi.NewService(saltapi.Options{
		Routes: reg,
		ProjectAuth: func(w http.ResponseWriter, r *http.Request, _ string) (httpx.Actor, bool) {
			return httpx.Actor{ID: "synthetic-admin", Username: "synthetic-admin", Role: "admin"}, true
		},
		OpenEnvDB: func(context.Context, string) (*sql.DB, string, error) {
			return nil, "synthetic-app", nil
		},
	})
	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)

	assertFields := func(t *testing.T, method, path string, body map[string]any, secret string, wantFields ...string) {
		t.Helper()
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(method, "/api/v1/environments/env-synth"+path, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != http.StatusUnprocessableEntity {
			t.Fatalf("%s %s status = %d, want 422; body=%s", method, path, w.Code, w.Body.String())
		}
		if secret != "" && strings.Contains(w.Body.String(), secret) {
			t.Fatalf("%s %s echoed writeOnly field in 422 body", method, path)
		}
		var env struct {
			Error struct {
				Code    string `json:"code"`
				Details struct {
					Fields []httpx.FieldError `json:"fields"`
				} `json:"details"`
			} `json:"error"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
			t.Fatalf("decode error envelope: %v", err)
		}
		if env.Error.Code != httpx.ErrCodeValidationFailed {
			t.Fatalf("error.code = %q, want %q", env.Error.Code, httpx.ErrCodeValidationFailed)
		}
		got := make([]string, 0, len(env.Error.Details.Fields))
		for _, f := range env.Error.Details.Fields {
			got = append(got, f.Field)
		}
		for _, wf := range wantFields {
			if !slices.Contains(got, wf) {
				t.Fatalf("%s %s missing field %q in %v", method, path, wf, got)
			}
		}
	}

	const synthCred = "synthetic-placeholder-not-real"
	assertFields(t, http.MethodPost, "/salt/masters", map[string]any{
		"endpoint": "ftp://invalid",
		"address":  "not-an-ip",
		"username": "ab",
		"password": "",
	}, "", "endpoint", "address", "username", "password")

	assertFields(t, http.MethodPost, "/salt/masters", map[string]any{
		"endpoint": "ftp://invalid",
		"address":  "127.0.0.1",
		"username": "salt-user",
		"password": synthCred,
	}, synthCred, "endpoint")

	assertFields(t, http.MethodPut, "/salt/bindings", map[string]any{
		"assetId":  "",
		"hostName": "",
		"hostIp":   "",
		"masterId": 0,
		"minionId": "",
	}, "", "assetId", "hostName", "hostIp", "masterId", "minionId")

	assertFields(t, http.MethodPut, "/salt/managed-files", map[string]any{
		"assetId":     "",
		"source":      "/etc/passwd",
		"destination": "/etc/passwd",
		"sha256":      "bad-digest",
	}, "", "assetId", "source", "destination", "sha256")
}

func TestNodeEnrollmentAndProvisionValidationG05Synthetic(t *testing.T) {
	fe := enroll.ValidateNodeEnrollmentRequest(enroll.NodeEnrollmentRequest{
		Name:              "-bad-host",
		Address:           "not-an-ip",
		Environment:       "bad/target",
		ReplaceCredential: true,
	})
	if !fe.Any() {
		t.Fatal("expected enrollment validation errors")
	}
	got := make([]string, 0, len(fe.List()))
	for _, f := range fe.List() {
		got = append(got, f.Field)
	}
	for _, want := range []string{"name", "address", "environment", "nodeId"} {
		if !slices.Contains(got, want) {
			t.Fatalf("enrollment validation missing field %q in %v", want, got)
		}
	}
	if okFE := enroll.ValidateNodeEnrollmentRequest(enroll.NodeEnrollmentRequest{
		Name:        "app-node-01",
		Address:     "192.0.2.10",
		Environment: "staging",
	}); okFE.Any() {
		t.Fatalf("valid enrollment input rejected: %+v", okFE.List())
	}

	pfe := enroll.ValidateNodeProvisionRequest("bad\x00node", enroll.NodeProvisionRequest{
		Action: "invalid",
	})
	pgot := make([]string, 0, len(pfe.List()))
	for _, f := range pfe.List() {
		pgot = append(pgot, f.Field)
	}
	for _, want := range []string{"node", "action"} {
		if !slices.Contains(pgot, want) {
			t.Fatalf("provision validation missing field %q in %v", want, pgot)
		}
	}
	ufe := enroll.ValidateNodeProvisionRequest("node-1", enroll.NodeProvisionRequest{
		Action:  "uninstall",
		Version: "1.0.0",
	})
	if !ufe.Any() || ufe.List()[0].Field != "version" {
		t.Fatalf("uninstall with version expected version field error, got %+v", ufe.List())
	}
}
