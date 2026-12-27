package node_test

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode"

	"hiops/internal/app"
	"hiops/internal/httpx"
	"hiops/internal/node"
	"hiops/internal/node/enroll"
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
		"POST /environments/{environment}/host-services/{node}/operations": {
			schema:   "NodeInstalledServiceOperationRequest",
			required: []string{"application", "releaseId", "taskId", "action"},
		},
		"POST /environments/{environment}/node-lifecycle": {
			schema:   "NodeLifecycleOperationRequest",
			required: []string{"nodeId", "action"},
		},
		"POST /environments/{environment}/node-enrollments": {
			schema:   "NodeEnrollmentRequest",
			required: []string{"name", "address"},
		},
		"POST /environments/{environment}/nodes/{node}/provision": {
			schema:   "NodeProvisionRequest",
			required: []string{"action"},
		},
		"POST /environments/{environment}/nodes/{source}/peer-probes": {
			schema:   "PeerProbePermitRequest",
			required: []string{"targetNode", "port"},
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
		{"GET", "/environments/{environment}/host-services"},
		{"GET", "/environments/{environment}/host-services/{node}/operations"},
		{"POST", "/environments/{environment}/host-services/{node}/operations"},
		{"POST", "/environments/{environment}/node-lifecycle"},
		{"GET", "/environments/{environment}/node-lifecycle/{id}"},
		{"GET", "/environments/{environment}/nodes/{node}/lifecycle"},
		{"GET", "/environments/{environment}/nodes/{node}/managed-files"},
		{"POST", "/environments/{environment}/node-enrollments"},
		{"GET", "/environments/{environment}/node-enrollments"},
		{"GET", "/environments/{environment}/node-enrollments/{id}"},
		{"POST", "/environments/{environment}/node-enrollments/{id}/revoke"},
		{"GET", "/environments/{environment}/node-enrollments/agent"},
		{"GET", "/environments/{environment}/node-enrollments/agent/builds"},
		{"POST", "/environments/{environment}/nodes/{node}/provision"},
		{"GET", "/environments/{environment}/nodes/{node}/provision"},
		{"GET", "/environments/{environment}/nodes/{node}/provision/{id}"},
		{"GET", "/environments/{environment}/peer-probes/{id}"},
		{"GET", "/environments/{environment}/nodes/{source}/peer-permits"},
		{"POST", "/environments/{environment}/nodes/{source}/peer-probes"},
		{"PUT", "/environments/{environment}/nodes/{source}/peer-permits"},
		{"DELETE", "/environments/{environment}/nodes/{source}/peer-permits"},
		{"POST", "/environments/{environment}/nodes/inspect"},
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

	// Verify genuinely bodyless route does NOT attach a fabricated schema $ref.
	revokeOp := doc.Paths["/environments/{environment}/node-enrollments/{id}/revoke"]["post"].(map[string]any)
	if _, exists := revokeOp["requestBody"]; exists {
		t.Fatal("bodyless command must omit requestBody")
	}

	// Verify struct JSON keys stay 1:1 aligned with OpenAPI properties.
	for schemaName, sample := range map[string]any{
		"NodeInstalledServiceOperationRequest": node.NodeInstalledServiceOperationRequest{},
		"NodeLifecycleOperationRequest":        node.NodeLifecycleOperationRequest{},
		"NodeEnrollmentRequest":                enroll.NodeEnrollmentRequest{},
		"NodeProvisionRequest":                 enroll.NodeProvisionRequest{},
	} {
		props := doc.Components.Schemas[schemaName].(map[string]any)["properties"].(map[string]any)
		rt := reflect.TypeOf(sample)
		if len(props) != rt.NumField() {
			t.Fatalf("schema %s has %d properties, struct has %d fields", schemaName, len(props), rt.NumField())
		}
	}
}

func TestNodeEnrollmentAndProvisionValidationG05Synthetic(t *testing.T) {
	fe := enroll.ValidateNodeEnrollmentRequest(enroll.NodeEnrollmentRequest{
		Name:              "-bad-host",
		Address:           "not-an-ip",
		ReplaceCredential: true,
	})
	if !fe.Any() {
		t.Fatal("expected enrollment validation errors")
	}
	got := make([]string, 0, len(fe.List()))
	for _, f := range fe.List() {
		got = append(got, f.Field)
	}
	for _, want := range []string{"name", "address", "nodeId"} {
		if !slices.Contains(got, want) {
			t.Fatalf("enrollment validation missing field %q in %v", want, got)
		}
	}
	if okFE := enroll.ValidateNodeEnrollmentRequest(enroll.NodeEnrollmentRequest{
		Name:    "app-node-01",
		Address: "192.0.2.10",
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
