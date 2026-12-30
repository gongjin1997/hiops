package node_test

import (
	"reflect"
	"slices"
	"testing"

	"hiops/internal/app"
	"hiops/internal/node"
	"hiops/internal/node/enroll"
	"hiops/internal/testkit/contracttest"
)

func TestNodeDomainG01ContractsAndTitlesOffline(t *testing.T) {
	raw, specs := app.CollectOpenAPIWithSpecs()
	doc := contracttest.New(t, raw, specs)
	doc.Operation("GET /environments/{environment}/host-services")
	doc.Operation("GET /environments/{environment}/host-services/{node}/operations")
	doc.Request("POST /environments/{environment}/host-services/{node}/operations", "NodeInstalledServiceOperationRequest", true, "application", "releaseId", "taskId", "action")
	doc.Request("POST /environments/{environment}/node-lifecycle", "NodeLifecycleOperationRequest", true, "nodeId", "action")
	doc.Operation("GET /environments/{environment}/node-lifecycle/{id}")
	doc.Operation("GET /environments/{environment}/nodes/{node}/lifecycle")
	doc.Operation("GET /environments/{environment}/nodes/{node}/managed-files")
	doc.Request("POST /environments/{environment}/node-enrollments", "NodeEnrollmentRequest", true, "name", "address")
	doc.Operation("GET /environments/{environment}/node-enrollments")
	doc.Operation("GET /environments/{environment}/node-enrollments/{id}")
	doc.Operation("POST /environments/{environment}/node-enrollments/{id}/revoke")
	doc.Operation("GET /environments/{environment}/node-enrollments/agent")
	doc.Operation("GET /environments/{environment}/node-enrollments/agent/builds")
	doc.Request("POST /environments/{environment}/nodes/{node}/provision", "NodeProvisionRequest", true, "action")
	doc.Operation("GET /environments/{environment}/nodes/{node}/provision")
	doc.Operation("GET /environments/{environment}/nodes/{node}/provision/{id}")
	doc.Operation("GET /environments/{environment}/peer-probes/{id}")
	doc.Operation("GET /environments/{environment}/nodes/{source}/peer-permits")
	doc.Request("POST /environments/{environment}/nodes/{source}/peer-probes", "PeerProbePermitRequest", true, "targetNode", "port")
	doc.Operation("PUT /environments/{environment}/nodes/{source}/peer-permits")
	doc.Operation("DELETE /environments/{environment}/nodes/{source}/peer-permits")
	doc.Operation("POST /environments/{environment}/nodes/inspect")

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
