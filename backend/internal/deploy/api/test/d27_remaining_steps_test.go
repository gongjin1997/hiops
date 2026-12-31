package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"hiops/internal/delivery/k8s"
	deployapi "hiops/internal/deploy/api"
	"hiops/internal/execution"
	"hiops/internal/testkit/sampleproduct"
)

type syntheticUndeclaredExecutor struct{}

func (syntheticUndeclaredExecutor) Type() string       { return "syntheticUndeclared" }
func (syntheticUndeclaredExecutor) TargetsHosts() bool { return false }
func (syntheticUndeclaredExecutor) Descriptor() execution.ExecutorDescriptor {
	return execution.ExecutorDescriptor{
		Type:        "syntheticUndeclared",
		DisplayName: "未声明字段探针",
		Category:    "control",
		Available:   true,
		Implemented: true,
	}
}
func (syntheticUndeclaredExecutor) Validate(context.Context, json.RawMessage) error { return nil }
func (syntheticUndeclaredExecutor) ExpandTargets(_ context.Context, req execution.ExpandRequest) ([]execution.TargetSpec, error) {
	return []execution.TargetSpec{{Kind: execution.TargetExternal, Key: "probe:" + req.StepKey}}, nil
}
func (syntheticUndeclaredExecutor) IdempotencyKey(req execution.DispatchRequest) string {
	return execution.DefaultIdempotencyKey(req)
}
func (syntheticUndeclaredExecutor) Dispatch(context.Context, execution.DispatchRequest) (execution.DispatchResult, error) {
	return execution.DispatchResult{Done: true, Status: execution.StatusSucceeded}, nil
}
func (syntheticUndeclaredExecutor) Query(context.Context, execution.QueryRequest) (execution.QueryResult, error) {
	return execution.QueryResult{Done: true, Status: execution.StatusSucceeded}, nil
}
func (syntheticUndeclaredExecutor) Cancel(context.Context, execution.CancelRequest) error { return nil }

// TestD27AllExecutableStepLibraryContractsPostgres verifies that GET /deploy/step-types
// exposes exact inputFields for all 16 executable template types, distinguishes declared
// empty fields (startStep -> "inputFields": []) from undeclared types (key omitted),
// preserves the existing 3 types unchanged, and keeps all excluded/InternalOnly types out.
func TestD27AllExecutableStepLibraryContractsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	var rawResp struct {
		Items []map[string]json.RawMessage `json:"items"`
	}
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/deploy/step-types", nil, http.StatusOK, &rawResp)

	rawByType := map[string]map[string]json.RawMessage{}
	for _, item := range rawResp.Items {
		var typ string
		if err := json.Unmarshal(item["type"], &typ); err != nil {
			t.Fatalf("decode type: %v", err)
		}
		rawByType[typ] = item
	}

	excluded := []string{"sendAPI", "sendArtifact", "serviceCheck"}
	for _, typ := range excluded {
		if _, found := rawByType[typ]; found {
			t.Fatalf("excluded/InternalOnly type %q must not appear in step-types", typ)
		}
	}

	hostSteps := []string{"copyFile", "deleteFile", "sedProfile", "uncompress", "updatePermissions", "addGroup", "delGroup", "addUser", "delUser", "updateUser"}
	wantListed := append([]string{"startStep", "sleepStep", "script", "sendFile", "sqlTool", "containerDeploy", "updateConfig"}, hostSteps...)
	if len(rawByType) != len(wantListed) {
		t.Fatalf("expected exactly %d listed step types, got %d (%v)", len(wantListed), len(rawByType), rawByType)
	}

	// Empty fields distinguishability: startStep MUST emit explicit JSON "inputFields": [].
	startRaw, ok := rawByType["startStep"]["inputFields"]
	if !ok || strings.TrimSpace(string(startRaw)) != "[]" {
		t.Fatalf("startStep must emit explicit empty inputFields [], got present=%v raw=%s", ok, string(startRaw))
	}

	type fieldSpec struct {
		Key      string `json:"key"`
		Type     string `json:"type"`
		Required bool   `json:"required"`
	}
	decodeFields := func(typ string) []fieldSpec {
		t.Helper()
		raw, exists := rawByType[typ]["inputFields"]
		if !exists {
			t.Fatalf("%s missing inputFields key in step-types JSON", typ)
		}
		var out []fieldSpec
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("decode %s inputFields: %v", typ, err)
		}
		return out
	}

	if got := decodeFields("startStep"); got == nil || len(got) != 0 {
		t.Fatalf("startStep decoded inputFields must be non-nil empty slice, got %#v", got)
	}

	wantSleep := []fieldSpec{
		{Key: "seconds", Type: "integer", Required: false},
		{Key: "millis", Type: "integer", Required: false},
	}
	if got := decodeFields("sleepStep"); !slices.Equal(got, wantSleep) {
		t.Fatalf("sleepStep inputFields = %+v, want %+v", got, wantSleep)
	}

	wantContainer := []fieldSpec{
		{Key: "product", Type: "string", Required: true},
		{Key: "serviceName", Type: "string", Required: true},
		{Key: "manifestRevisionId", Type: "string", Required: true},
		{Key: "namespace", Type: "string", Required: false},
		{Key: "replicas", Type: "integer", Required: false},
		{Key: "spec", Type: "stringMap", Required: false},
		{Key: "registryHost", Type: "string", Required: false},
		{Key: "rolloutTimeoutSeconds", Type: "integer", Required: false},
	}
	if got := decodeFields("containerDeploy"); !slices.Equal(got, wantContainer) {
		t.Fatalf("containerDeploy inputFields = %+v, want %+v", got, wantContainer)
	}

	if got := decodeFields("updateConfig"); !slices.Equal(got, []fieldSpec{{"configs", "configUpdates", true}}) {
		t.Fatalf("config input = %+v", got)
	}
	for _, typ := range hostSteps {
		fields := decodeFields(typ)
		if len(fields) < 3 || fields[0] != (fieldSpec{Key: "hosts", Type: "hosts", Required: true}) || fields[1] != (fieldSpec{Key: "execUser", Type: "string", Required: true}) {
			t.Fatalf("%s common fields = %+v", typ, fields)
		}
	}
	for typ, want := range map[string][]fieldSpec{
		"copyFile":          {{"srcPath", "string", true}, {"destPath", "string", true}},
		"deleteFile":        {{"filePath", "string", true}},
		"sedProfile":        {{"filePath", "string", true}, {"oldStr", "string", true}, {"newStr", "string", true}},
		"uncompress":        {{"filePath", "string", true}, {"destPath", "string", true}},
		"updatePermissions": {{"filePath", "string", true}, {"mode", "string", false}, {"owner", "string", false}},
	} {
		var fields []struct {
			Fields []fieldSpec `json:"fields"`
		}
		if err := json.Unmarshal(rawByType[typ]["inputFields"], &fields); err != nil || len(fields) != 3 || !slices.Equal(fields[2].Fields, want) || decodeFields(typ)[2] != (fieldSpec{"fileParams", "array", true}) {
			t.Fatalf("invalid %s row contract", typ)
		}
	}
	for typ, want := range map[string][]fieldSpec{
		"addGroup":   {{"groupName", "string", true}, {"gid", "string", false}},
		"delGroup":   {{"groupName", "string", true}},
		"addUser":    {{"userName", "string", true}, {"password", "password", true}, {"groupName", "string", false}},
		"delUser":    {{"userName", "string", true}},
		"updateUser": {{"userName", "string", true}, {"groupName", "string", false}, {"password", "password", false}},
	} {
		if !slices.Equal(decodeFields(typ)[2:], want) {
			t.Fatalf("invalid %s account contract", typ)
		}
	}
	// Register a synthetic undeclared executor in this isolated harness to verify that
	// undeclared step types omit "inputFields" while startStep emits explicit "[]".
	h.Server.Execution.Registry.Register(syntheticUndeclaredExecutor{})
	var probeResp struct {
		Items []map[string]json.RawMessage `json:"items"`
	}
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/deploy/step-types", nil, http.StatusOK, &probeResp)
	var sawProbe, sawStart bool
	for _, item := range probeResp.Items {
		var typ string
		_ = json.Unmarshal(item["type"], &typ)
		switch typ {
		case "syntheticUndeclared":
			sawProbe = true
			if raw, exists := item["inputFields"]; exists {
				t.Fatalf("undeclared executor must omit inputFields, got %s", string(raw))
			}
		case "startStep":
			sawStart = true
			if raw, exists := item["inputFields"]; !exists || strings.TrimSpace(string(raw)) != "[]" {
				t.Fatalf("startStep must still emit [], got exists=%v raw=%s", exists, string(raw))
			}
		}
	}
	if !sawProbe || !sawStart {
		t.Fatalf("missing probe=%v or startStep=%v in step-types", sawProbe, sawStart)
	}
}

// TestD27RemainingStepFieldParity verifies offline parity between the template input
// contracts and the actual step executors (startStep, sleepStep, containerDeploy).
func TestD27RemainingStepFieldParity(t *testing.T) {
	reg := execution.NewRegistry()
	execution.RegisterBuiltins(reg, execution.TemplateStepAdapter{})
	containerExec := &k8s.ContainerDeployExecutor{}
	reg.Register(containerExec)

	startExec, ok := reg.Get("startStep")
	if !ok {
		t.Fatal("startStep executor missing")
	}
	if err := startExec.Validate(context.Background(), json.RawMessage(`{}`)); err != nil {
		t.Fatalf("startStep Validate({}): %v", err)
	}

	sleepExec, ok := reg.Get("sleepStep")
	if !ok {
		t.Fatal("sleepStep executor missing")
	}
	for _, good := range []string{`{}`, `{"seconds":10}`, `{"millis":500}`, `{"seconds":5,"millis":250}`} {
		if err := sleepExec.Validate(context.Background(), json.RawMessage(good)); err != nil {
			t.Fatalf("sleepStep Validate(%s) failed: %v", good, err)
		}
	}
	for _, bad := range []string{`{"seconds":-1}`, `{"seconds":86401}`, `{"millis":-1}`, `{"seconds":"10"}`} {
		if err := sleepExec.Validate(context.Background(), json.RawMessage(bad)); err == nil {
			t.Fatalf("sleepStep Validate(%s) unexpectedly succeeded", bad)
		}
	}

	fullContainer, _ := json.Marshal(map[string]any{
		"product": "example", "serviceName": "web-a",
		"manifestRevisionId":    "rev-1",
		"namespace":             "prod-a",
		"replicas":              2,
		"spec":                  map[string]string{"cpu": "500m", "memory": "512Mi", "cpuLimit": "1", "memoryLimit": "1Gi"},
		"registryHost":          "registry.site.local/apps",
		"rolloutTimeoutSeconds": 120,
	})
	if err := containerExec.Validate(context.Background(), fullContainer); err != nil {
		t.Fatalf("containerDeploy Validate(full) failed: %v", err)
	}
	for _, bad := range []string{
		`{"product":"example","serviceName":"web-a"}`,
		`{"manifestRevisionId":"rev-1"}`,
		`{"product":"example","serviceName":"web-a","manifestRevisionId":"rev-1","manifestYaml":"kind: ConfigMap"}`,
		`{"product":"example","serviceName":"web-a","manifestRevisionId":"rev-1","containerManifest":"kind: ConfigMap"}`,
		`{"product":"example","serviceName":"web-a","manifestRevisionId":"rev-1","params":{"K":"V"}}`,
	} {
		if err := containerExec.Validate(context.Background(), json.RawMessage(bad)); err == nil {
			t.Fatalf("containerDeploy Validate(%s) unexpectedly succeeded", bad)
		}
	}
}

// TestD27RemainingStepWriteGatesPostgres exercises all template and component write paths
// for startStep, sleepStep, and containerDeploy, verifying indexed field error locations,
// zero DB mutation on rejection, zero secret echoing, and InternalOnly exclusion.
func TestD27RemainingStepWriteGatesPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base := "/api/v1/environments/" + h.EnvID + "/deploy"
	var saved deployapi.TemplateRecord
	h.API(http.MethodPost, base+"/templates", stepMap{
		"name":  "origin-d27-rem",
		"steps": []stepMap{{"type": "startStep", "name": "start"}},
	}, http.StatusCreated, &saved)

	broken := stepMap{
		"name": "bad-rem",
		"steps": []stepMap{
			{"type": "startStep", "name": "start", "config": stepMap{"command": "private-fixture"}},
			{"type": "sleepStep", "name": "wait", "config": stepMap{"seconds": -1, "millis": 86400001, "startAmId": "private-fixture"}},
			{"type": "containerDeploy", "name": "k8s", "config": stepMap{
				"manifestYaml":          "private-fixture",
				"containerManifest":     "private-fixture",
				"params":                stepMap{"SECRET": "private-fixture"},
				"paramSnapshotId":       "snap-private-fixture",
				"managedByWorkflow":     true,
				"namespace":             "Bad_NS",
				"replicas":              -1,
				"rolloutTimeoutSeconds": 86401,
				"registryHost":          "https://user:private-fixture@harbor.local",
				"spec":                  stepMap{"cpu": "bad", "extra": "1"},
			}},
			{"type": "sendArtifact", "name": "internal-artifact"},
			{"type": "serviceCheck", "name": "internal-check"},
		},
	}
	before := versionState(t, h)

	wantFields := []string{
		"steps[0].config.command",
		"steps[1].config.seconds",
		"steps[1].config.millis",
		"steps[1].config.startAmId",
		"steps[2].config.serviceName",
		"steps[2].config.manifestRevisionId",
		"steps[2].config.manifestYaml",
		"steps[2].config.containerManifest",
		"steps[2].config.params",
		"steps[2].config.paramSnapshotId",
		"steps[2].config.managedByWorkflow",
		"steps[2].config.namespace",
		"steps[2].config.replicas",
		"steps[2].config.rolloutTimeoutSeconds",
		"steps[2].config.registryHost",
		"steps[2].config.spec.cpu",
		"steps[2].config.spec.extra",
		"steps[3].type",
		"steps[4].type",
	}

	compBroken := stepMap{"name": "bad-comp", "code": "bad-comp-code", "steps": broken["steps"]}
	for _, tc := range []struct {
		method, url string
		body        any
	}{
		{http.MethodPost, "/templates", broken},
		{http.MethodPut, "/templates/" + saved.ID, broken},
		{http.MethodPost, "/templates/import", stepMap{"formatVersion": 1, "template": broken}},
		{http.MethodPost, "/components", compBroken},
	} {
		badStep(t, h, tc.method, base+tc.url, tc.body, wantFields...)
		unchangedVersions(t, h, before)
	}

	// Single-case nested boundary & error-location checks
	for _, tc := range []struct {
		typ   string
		cfg   stepMap
		field string
	}{
		{"startStep", stepMap{"seconds": 1}, "seconds"},
		{"startStep", stepMap{"scriptContent": "echo private-fixture"}, "scriptContent"},
		{"startStep", stepMap{"hosts": []string{"10.0.0.1"}}, "hosts"},
		{"startStep", stepMap{"sqlContent": "select 1"}, "sqlContent"},
		{"startStep", stepMap{"serviceName": "web-a"}, "serviceName"},
		{"startStep", stepMap{"apiUrl": "http://127.0.0.1/private-fixture"}, "apiUrl"},
		{"startStep", stepMap{"configs": []stepMap{{"key": "k"}}}, "configs"},
		{"startStep", stepMap{"password": "private-fixture"}, "password"},
		{"startStep", stepMap{"kubeconfig": "private-fixture"}, "kubeconfig"},
		{"startStep", stepMap{"manifestYaml": "kind: ConfigMap"}, "manifestYaml"},
		{"startStep", stepMap{"containerManifest": "kind: ConfigMap"}, "containerManifest"},
		{"startStep", stepMap{"params": stepMap{"K": "private-fixture"}}, "params"},
		{"startStep", stepMap{"paramSnapshotId": "snap-private-fixture"}, "paramSnapshotId"},
		{"sleepStep", stepMap{"seconds": 86401}, "seconds"},
		{"sleepStep", stepMap{"seconds": "10"}, "seconds"},
		{"sleepStep", stepMap{"seconds": 1.5}, "seconds"},
		{"sleepStep", stepMap{"seconds": nil}, "seconds"},
		{"sleepStep", stepMap{"millis": -1}, "millis"},
		{"sleepStep", stepMap{"seconds": 86400, "millis": 1}, "millis"},
		{"sleepStep", stepMap{"command": "echo hi"}, "command"},
		{"containerDeploy", stepMap{"manifestRevisionId": "r1"}, "serviceName"},
		{"containerDeploy", stepMap{"product": "example", "serviceName": "  ", "manifestRevisionId": "r1"}, "serviceName"},
		{"containerDeploy", stepMap{"product": "example", "serviceName": "a/b", "manifestRevisionId": "r1"}, "serviceName"},
		{"containerDeploy", stepMap{"product": "example", "serviceName": 123, "manifestRevisionId": "r1"}, "serviceName"},
		{"containerDeploy", stepMap{"product": "example", "serviceName": "web"}, "manifestRevisionId"},
		{"containerDeploy", stepMap{"product": "example", "serviceName": "web", "manifestRevisionId": " r1 "}, "manifestRevisionId"},
		{"containerDeploy", stepMap{"product": "example", "serviceName": "web", "manifestRevisionId": "r1", "namespace": "../kube-system"}, "namespace"},
		{"containerDeploy", stepMap{"product": "example", "serviceName": "web", "manifestRevisionId": "r1", "replicas": 10001}, "replicas"},
		{"containerDeploy", stepMap{"product": "example", "serviceName": "web", "manifestRevisionId": "r1", "replicas": 1.5}, "replicas"},
		{"containerDeploy", stepMap{"product": "example", "serviceName": "web", "manifestRevisionId": "r1", "replicas": nil}, "replicas"},
		{"containerDeploy", stepMap{"product": "example", "serviceName": "web", "manifestRevisionId": "r1", "rolloutTimeoutSeconds": -1}, "rolloutTimeoutSeconds"},
		{"containerDeploy", stepMap{"product": "example", "serviceName": "web", "manifestRevisionId": "r1", "registryHost": "harbor.local/../x"}, "registryHost"},
		{"containerDeploy", stepMap{"product": "example", "serviceName": "web", "manifestRevisionId": "r1", "registryHost": "harbor.local:99999"}, "registryHost"},
		{"containerDeploy", stepMap{"product": "example", "serviceName": "web", "manifestRevisionId": "r1", "spec": "invalid"}, "spec"},
		{"containerDeploy", stepMap{"product": "example", "serviceName": "web", "manifestRevisionId": "r1", "spec": stepMap{"cpu": nil}}, "spec.cpu"},
		{"containerDeploy", stepMap{"product": "example", "serviceName": "web", "manifestRevisionId": "r1", "spec": stepMap{"cpu": 2}}, "spec.cpu"},
		{"containerDeploy", stepMap{"product": "example", "serviceName": "web", "manifestRevisionId": "r1", "expectedRenderDigest": strings.Repeat("a", 64)}, "expectedRenderDigest"},
		{"containerDeploy", stepMap{"product": "example", "serviceName": "web", "manifestRevisionId": "r1", "versionId": "v1"}, "versionId"},
		{"containerDeploy", stepMap{"product": "example", "serviceName": "web", "manifestRevisionId": "r1", "version": "1.0.0"}, "version"},
		{"containerDeploy", stepMap{"serviceName": "web", "manifestRevisionId": "r1"}, "product"},
		{"containerDeploy", stepMap{"product": "bad/name", "serviceName": "web", "manifestRevisionId": "r1"}, "product"},
		{"containerDeploy", stepMap{"product": "example", "serviceName": "web", "manifestRevisionId": "r1", "envId": 123}, "envId"},
		{"containerDeploy", stepMap{"product": "example", "serviceName": "web", "manifestRevisionId": "r1", "kubeconfig": "private-fixture"}, "kubeconfig"},
	} {
		badStep(t, h, http.MethodPost, base+"/templates", stepMap{
			"name":  "invalid-single",
			"steps": []stepMap{{"type": tc.typ, "name": tc.typ, "config": tc.cfg}},
		}, "steps[0].config."+tc.field)
	}

	// A disabled step may be incomplete, but it still has no unknown fields. Fields
	// of a step belong in config.
	for _, tc := range []struct {
		row   stepMap
		field string
	}{
		{stepMap{"type": "startStep", "name": "off", "disable": true, "config": stepMap{"password": "private-fixture"}}, "config.password"},
		{stepMap{"type": "containerDeploy", "name": "off", "disable": true, "config": stepMap{"manifestYaml": "private-fixture"}}, "config.manifestYaml"},
		{stepMap{"type": "sleepStep", "name": "flat", "seconds": 5}, "seconds"},
		{stepMap{"stepType": "sleepStep", "name": "old name"}, "stepType"},
	} {
		badStep(t, h, http.MethodPost, base+"/templates/import", stepMap{"formatVersion": 1, "template": stepMap{"name": "invalid", "steps": []stepMap{tc.row}}}, "steps[0]."+tc.field)
	}

	unchangedVersions(t, h, before)
}

// TestD27RemainingStepsRunPostgres copies a template with every way to write
// these steps and checks what a stack and a run group hand to the executors.
func TestD27RemainingStepsRunPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base := "/api/v1/environments/" + h.EnvID + "/deploy"
	registerAvailabilityCluster(t, h.DB, h.EnvID)
	container := stepMap{
		"product": "example", "serviceName": "web-a", "manifestRevisionId": "rev-001", "namespace": "prod-a", "replicas": 2,
		"spec":         stepMap{"cpu": "500m", "memory": "512Mi", "cpuLimit": "1", "memoryLimit": "1Gi"},
		"registryHost": "registry.site.local:5000/apps", "rolloutTimeoutSeconds": 120,
	}
	var tpl, copied, imported deployapi.TemplateRecord
	h.API(http.MethodPost, base+"/templates", stepMap{"name": "remaining", "steps": []stepMap{
		{"key": "start", "name": "hold", "type": "startStep", "policy": stepMap{"startAfterSeconds": 600}},
		{"key": "delay", "name": "delay", "type": "sleepStep", "config": stepMap{"seconds": 15, "millis": 250}},
		{"key": "zero", "name": "zero", "type": "sleepStep"},
		{"key": "off", "name": "off", "type": "sleepStep", "disable": true},
		{"key": "web", "name": "web", "type": "containerDeploy", "dependsOn": []string{"off"}, "config": container},
		{"key": "draft", "name": "draft", "type": "containerDeploy", "disable": true, "config": stepMap{"serviceName": "draft-svc"}},
	}}, http.StatusCreated, &tpl)
	h.API(http.MethodPost, base+"/templates/"+tpl.ID+"/save-as", stepMap{"name": "copy"}, http.StatusCreated, &copied)
	var file json.RawMessage
	h.API(http.MethodGet, base+"/templates/"+copied.ID+"/export", nil, http.StatusOK, &file)
	h.API(http.MethodPost, base+"/templates/import", file, http.StatusCreated, &imported)
	if want, _ := json.Marshal(tpl.Steps); !jsonEqual(t, want, imported.Steps) {
		t.Fatalf("steps changed on the way: %+v", imported.Steps)
	}
	var group deployapi.RunGroupRecord
	h.API(http.MethodPost, base+"/run-groups", stepMap{"name": "rem-group", "members": []stepMap{{"templateId": imported.ID, "key": "g1"}}}, http.StatusCreated, &group)
	for _, tc := range []struct {
		prefix, path string
		body         stepMap
	}{{"", "/stacks", stepMap{"templateId": imported.ID}}, {"g1:", "/stacks", stepMap{"templateKind": "group", "templateId": group.ID}}} {
		var stack deployapi.StackRecord
		h.API(http.MethodPost, base+tc.path, tc.body, http.StatusAccepted, &stack)
		run, err := h.Server.Execution.GetRun(t.Context(), h.EnvID, stack.ExecutionRunID)
		if err != nil || len(run.Steps) != 4 {
			t.Fatalf("expected 4 enabled steps, got %d err=%v", len(run.Steps), err)
		}
		wantContainer, _ := json.Marshal(container)
		for i, want := range []string{`{}`, `{"seconds":15,"millis":250}`, `{}`, string(wantContainer)} {
			if !jsonEqual(t, []byte(want), run.Steps[i].Input) {
				t.Fatalf("%sstep %d input %s, want %s", tc.prefix, i, run.Steps[i].Input, want)
			}
		}
		// The disabled step hands its own dependency on.
		if !slices.Equal(run.Steps[3].DependsOn, []string{tc.prefix + "zero"}) {
			t.Fatalf("containerDeploy dependsOn = %v", run.Steps[3].DependsOn)
		}
		h.API(http.MethodPost, base+"/stacks/"+stack.ID+"/actions/cancel", nil, http.StatusOK, nil)
	}

	var live deployapi.TemplateRecord
	h.API(http.MethodPost, base+"/templates", stepMap{"name": "live", "steps": []stepMap{
		{"key": "a", "name": "起止", "type": "startStep"},
		{"key": "b", "name": "零延时", "type": "sleepStep"},
		{"key": "c", "name": "短延时", "type": "sleepStep", "config": stepMap{"seconds": 60}},
	}}, http.StatusCreated, &live)
	var stack deployapi.StackRecord
	h.API(http.MethodPost, base+"/stacks", stepMap{"templateId": live.ID}, http.StatusAccepted, &stack)
	for range 4 {
		_, _ = h.Server.Execution.AdvanceRun(t.Context(), stack.ExecutionRunID)
	}
	run, err := h.Server.Execution.GetRun(t.Context(), h.EnvID, stack.ExecutionRunID)
	if err != nil || len(run.Steps) != 3 || run.Steps[0].Status != execution.StatusSucceeded || run.Steps[1].Status != execution.StatusSucceeded || run.Steps[2].Status != execution.StatusRunning {
		t.Fatalf("live run: err=%v steps=%+v", err, run.Steps)
	}
	h.API(http.MethodPost, base+"/stacks/"+stack.ID+"/actions/cancel", nil, http.StatusOK, nil)
}

// jsonEqual compares two JSON values without the order of keys.
func jsonEqual(t *testing.T, want []byte, got any) bool {
	t.Helper()
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var a, b any
	if json.Unmarshal(want, &a) != nil || json.Unmarshal(raw, &b) != nil {
		t.Fatalf("invalid JSON %s or %s", want, raw)
	}
	return reflect.DeepEqual(a, b)
}
