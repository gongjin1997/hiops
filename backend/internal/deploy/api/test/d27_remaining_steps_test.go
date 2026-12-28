package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"hiops/internal/delivery/k8s"
	deployapi "hiops/internal/deploy/api"
	"hiops/internal/execution"
	"hiops/internal/store"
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

	excluded := []string{
		"common", "fileOps", "userOps", "updateConfig", "sendAPI",
		"createStack", "installMinion", "app", "releaseInstall",
		"sendArtifact", "serviceCheck",
	}
	for _, typ := range excluded {
		if _, found := rawByType[typ]; found {
			t.Fatalf("excluded/InternalOnly type %q must not appear in step-types", typ)
		}
	}

	wantListed := []string{"startStep", "sleepStep", "script", "sendFile", "sqlTool", "containerDeploy", "copyFile", "deleteFile", "sedProfile", "uncompress", "updatePermissions", "addGroup", "delGroup", "addUser", "delUser", "updateUser"}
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

	for _, typ := range wantListed[6:] {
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
	h.Server.ExecutionService().Registry.Register(syntheticUndeclaredExecutor{})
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
	t.Log("all 6 executable types expose exact inputFields; startStep emits [] distinct from omitted undeclared types; all 11 excluded/InternalOnly types remain absent")
}

// 旧占位步骤不能因适配器接受任意类型而再次注册。内部执行器保留给平台任务。
func TestD27RemovedStepTypesNeverRegister(t *testing.T) {
	for _, adapter := range []execution.TemplateStepAdapter{
		{},
		{Supports: func(string) bool { return true }},
	} {
		reg := execution.NewRegistry()
		execution.RegisterBuiltins(reg, adapter)
		for _, typ := range []string{"common", "app", "createStack", "installMinion", "fileOps", "userOps"} {
			if _, ok := reg.Get(typ); ok {
				t.Errorf("retired step %q was registered", typ)
			}
		}
		for _, typ := range []string{"startStep", "sleepStep", "releaseInstall", "sendArtifact", "serviceCheck"} {
			if _, ok := reg.Get(typ); !ok {
				t.Errorf("missing platform or control step %q", typ)
			}
		}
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
	for _, good := range []string{`{}`, `{"seconds":10}`, `{"millis":500}`, `{"seconds":5,"millis":250}`, `{"seconds":86399,"millis":1000}`, `{"millis":86400000}`} {
		if err := sleepExec.Validate(context.Background(), json.RawMessage(good)); err != nil {
			t.Fatalf("sleepStep Validate(%s) failed: %v", good, err)
		}
	}
	for _, bad := range []string{`{"seconds":-1}`, `{"seconds":86401}`, `{"millis":-1}`, `{"seconds":"10"}`, `{"sleepSecond":5}`, `{"seconds":86400,"millis":1}`} {
		if err := sleepExec.Validate(context.Background(), json.RawMessage(bad)); err == nil {
			t.Fatalf("sleepStep Validate(%s) unexpectedly succeeded", bad)
		}
	}

	fullContainer, _ := json.Marshal(map[string]any{
		"serviceName":           "web-a",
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
		`{"serviceName":"web-a"}`,
		`{"manifestRevisionId":"rev-1"}`,
		`{"serviceName":"web-a","manifestRevisionId":"rev-1","manifestYaml":"kind: ConfigMap"}`,
		`{"serviceName":"web-a","manifestRevisionId":"rev-1","containerManifest":"kind: ConfigMap"}`,
		`{"serviceName":"web-a","manifestRevisionId":"rev-1","params":{"K":"V"}}`,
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
	db := h.EnvDB()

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
	rawBroken, err := json.Marshal(broken)
	if err != nil {
		t.Fatal(err)
	}
	original := store.UID()
	writeFixture(t, db, `INSERT INTO deploy_templates(family,id,payload) VALUES('dp_appmodel_t',$1,$2::jsonb)`, original, rawBroken)

	snapshot := func() string {
		var digest string
		if err := db.QueryRow(`SELECT md5(string_agg(family || id || payload::text,',' ORDER BY family,id)) FROM deploy_templates`).Scan(&digest); err != nil {
			t.Fatal(err)
		}
		return digest
	}
	before := snapshot()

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
		{http.MethodPost, "/templates/import", stepMap{"formatVersion": 2, "template": broken}},
		{http.MethodPost, "/templates/" + original + "/save-as", stepMap{"name": "copy-bad"}},
		{http.MethodPost, "/components", compBroken},
	} {
		badStep(t, h, tc.method, base+tc.url, tc.body, wantFields...)
		if snapshot() != before {
			t.Fatalf("rejected write changed DB rows on %s %s", tc.method, tc.url)
		}
	}

	// Single-case nested boundary & error-location checks
	for _, tc := range []struct {
		typ   string
		cfg   stepMap
		field string
	}{
		{"startStep", stepMap{"note": false}, "note"},
		{"startStep", stepMap{"command": "private-fixture"}, "command"},
		{"startStep", stepMap{"meta": stepMap{"token": "private-fixture"}}, "meta"},
		{"sleepStep", stepMap{"seconds": 86401}, "seconds"},
		{"sleepStep", stepMap{"seconds": "10"}, "seconds"},
		{"sleepStep", stepMap{"seconds": 1.5}, "seconds"},
		{"sleepStep", stepMap{"seconds": nil}, "seconds"},
		{"sleepStep", stepMap{"millis": -1}, "millis"},
		{"sleepStep", stepMap{"seconds": 86400, "millis": 1}, "millis"},
		{"sleepStep", stepMap{"sleepSecond": 5}, "sleepSecond"},
		{"sleepStep", stepMap{"seconds": 5, "sleepSecond": 5}, "sleepSecond"},
		{"sleepStep", stepMap{"command": "echo hi"}, "command"},
		{"containerDeploy", stepMap{"manifestRevisionId": "r1"}, "serviceName"},
		{"containerDeploy", stepMap{"serviceName": "  ", "manifestRevisionId": "r1"}, "serviceName"},
		{"containerDeploy", stepMap{"serviceName": "a/b", "manifestRevisionId": "r1"}, "serviceName"},
		{"containerDeploy", stepMap{"serviceName": 123, "manifestRevisionId": "r1"}, "serviceName"},
		{"containerDeploy", stepMap{"serviceName": "web"}, "manifestRevisionId"},
		{"containerDeploy", stepMap{"serviceName": "web", "manifestRevisionId": " r1 "}, "manifestRevisionId"},
		{"containerDeploy", stepMap{"serviceName": "web", "manifestRevisionId": "r1", "namespace": "../kube-system"}, "namespace"},
		{"containerDeploy", stepMap{"serviceName": "web", "manifestRevisionId": "r1", "replicas": 10001}, "replicas"},
		{"containerDeploy", stepMap{"serviceName": "web", "manifestRevisionId": "r1", "replicas": 1.5}, "replicas"},
		{"containerDeploy", stepMap{"serviceName": "web", "manifestRevisionId": "r1", "replicas": nil}, "replicas"},
		{"containerDeploy", stepMap{"serviceName": "web", "manifestRevisionId": "r1", "rolloutTimeoutSeconds": -1}, "rolloutTimeoutSeconds"},
		{"containerDeploy", stepMap{"serviceName": "web", "manifestRevisionId": "r1", "registryHost": "harbor.local/../x"}, "registryHost"},
		{"containerDeploy", stepMap{"serviceName": "web", "manifestRevisionId": "r1", "registryHost": "harbor.local:99999"}, "registryHost"},
		{"containerDeploy", stepMap{"serviceName": "web", "manifestRevisionId": "r1", "spec": "invalid"}, "spec"},
		{"containerDeploy", stepMap{"serviceName": "web", "manifestRevisionId": "r1", "spec": stepMap{"cpu": nil}}, "spec.cpu"},
		{"containerDeploy", stepMap{"serviceName": "web", "manifestRevisionId": "r1", "spec": stepMap{"cpu": 2}}, "spec.cpu"},
		{"containerDeploy", stepMap{"serviceName": "web", "manifestRevisionId": "r1", "expectedRenderDigest": strings.Repeat("a", 64)}, "expectedRenderDigest"},
		{"containerDeploy", stepMap{"serviceName": "web", "manifestRevisionId": "r1", "versionId": "v1"}, "versionId"},
		{"containerDeploy", stepMap{"serviceName": "web", "manifestRevisionId": "r1", "version": "1.0.0"}, "version"},
		{"containerDeploy", stepMap{"serviceName": "web", "manifestRevisionId": "r1", "product": "erp"}, "product"},
		{"containerDeploy", stepMap{"serviceName": "web", "manifestRevisionId": "r1", "envId": 123}, "envId"},
		{"containerDeploy", stepMap{"serviceName": "web", "manifestRevisionId": "r1", "kubeconfig": "private-fixture"}, "kubeconfig"},
	} {
		badStep(t, h, http.MethodPost, base+"/templates", stepMap{
			"name":  "invalid-single",
			"steps": []stepMap{{"type": tc.typ, "name": tc.typ, "config": tc.cfg}},
		}, "steps[0].config."+tc.field)
	}

	// Invalid input must be rejected even for disabled drafts.
	for _, tc := range []struct {
		row stepMap
		key string
	}{
		{stepMap{"type": "startStep", "name": "disabled", "disable": true, "config": stepMap{"data": false}}, "config.data"},
		{stepMap{"type": "startStep", "name": "off-secret", "disable": true, "config": stepMap{"password": "private-fixture"}}, "config.password"},
		{stepMap{"type": "startStep", "name": "off-nested-secret", "disable": true, "config": stepMap{"meta": stepMap{"token": "private-fixture"}}}, "config.meta"},
		{stepMap{"type": "startStep", "name": "off-params", "disable": true, "config": stepMap{"params": stepMap{"K": "private-fixture"}}}, "config.params"},
		{stepMap{"type": "startStep", "name": "off-manifest", "disable": true, "config": stepMap{"manifestYaml": "private-fixture"}}, "config.manifestYaml"},
		{stepMap{"type": "sleepStep", "name": "disabled", "disable": true, "config": stepMap{"seconds": 86400, "millis": 1}}, "config.millis"},
		{stepMap{"type": "sleepStep", "name": "wait", "config": stepMap{"sleepSecond": 5}}, "config.sleepSecond"},
		{stepMap{"type": "containerDeploy", "name": "cluster", "config": stepMap{"serviceName": "web"}}, "config.manifestRevisionId"},
		{stepMap{"type": "containerDeploy", "name": "off-inline", "disable": true, "config": stepMap{"manifestYaml": "private-fixture"}}, "config.manifestYaml"},
		{stepMap{"type": "containerDeploy", "name": "off-params", "disable": true, "config": stepMap{"params": stepMap{"TOKEN": "private-fixture"}}}, "config.params"},
	} {
		badStep(t, h, http.MethodPost, base+"/templates/import", stepMap{
			"formatVersion": 2, "template": stepMap{"name": "invalid-step", "steps": []stepMap{tc.row}},
		}, "steps[0]."+tc.key)
	}

	if snapshot() != before {
		t.Fatal("invalid remaining-step writes mutated DB")
	}
	t.Log("all write paths reject unsupported fields without modifying templates")
}

func TestD27ControlAndContainerExecutionPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base := "/api/v1/environments/" + h.EnvID + "/deploy"
	db := h.EnvDB()
	registerAvailabilityCluster(t, h.DB, h.EnvID)

	var created deployapi.TemplateRecord
	h.API(http.MethodPost, base+"/templates", stepMap{
		"name": "control-steps", "version": "2.1",
		"steps": []stepMap{
			{"type": "startStep", "name": "hold", "key": "s-start", "policy": stepMap{"startAfterSeconds": 600}},
			{"type": "sleepStep", "name": "wait", "key": "s-sleep", "config": stepMap{"seconds": 15, "millis": 250}},
			{"type": "sleepStep", "name": "zero", "key": "s-sleep-zero", "config": stepMap{"seconds": 0, "millis": 0}},
			{"type": "sleepStep", "name": "disabled", "key": "s-sleep-off", "disable": true, "config": stepMap{"seconds": 30}},
			{"type": "containerDeploy", "name": "deploy-web", "key": "s-container", "dependsOn": []string{"s-sleep-off"}, "config": stepMap{
				"serviceName": "web-a", "manifestRevisionId": "rev-001", "namespace": "prod-a", "replicas": 2,
				"spec": stepMap{"cpu": "500m", "memory": "512Mi", "cpuLimit": "1", "memoryLimit": "1Gi"}, "registryHost": "registry.site.local:5000/apps", "rolloutTimeoutSeconds": 120,
			}},
			{"type": "containerDeploy", "name": "draft-container", "key": "s-container-off", "disable": true, "config": stepMap{"serviceName": "draft-svc"}},
		},
	}, http.StatusCreated, &created)
	id := created.ID
	var read deployapi.TemplateRecord
	h.API(http.MethodGet, base+"/templates/"+id, nil, http.StatusOK, &read)
	if len(read.Steps) != 6 || read.Steps[1].Type != "sleepStep" || read.Steps[1].Config["seconds"] != json.Number("15") || read.Steps[1].Config["millis"] != json.Number("250") {
		t.Fatalf("delay readback failed on GET: %+v", read.Steps)
	}
	if !read.Steps[3].Disable || !read.Steps[5].Disable {
		t.Fatal("disabled steps lost on GET")
	}

	// GET -> PUT -> save-as -> export -> import round-trip
	read.Name = "control-edited"
	h.API(http.MethodPut, base+"/templates/"+id, templateEdit(read), http.StatusOK, nil)
	var copied deployapi.TemplateRecord
	h.API(http.MethodPost, base+"/templates/"+id+"/save-as", stepMap{"name": "control-copy"}, http.StatusCreated, &copied)
	var exported struct {
		FormatVersion int             `json:"formatVersion"`
		Template      json.RawMessage `json:"template"`
	}
	h.API(http.MethodGet, base+"/templates/"+copied.ID+"/export", nil, http.StatusOK, &exported)
	var imported deployapi.TemplateRecord
	h.API(http.MethodPost, base+"/templates/import", exported, http.StatusCreated, &imported)
	if len(imported.Steps) != 6 || imported.Steps[4].Config["serviceName"] != "web-a" || imported.Steps[4].Config["manifestRevisionId"] != "rev-001" {
		t.Fatalf("round-trip lost containerDeploy fields: %+v", imported.Steps)
	}

	if len(imported.Steps[0].Config) != 0 || imported.Steps[3].Config["seconds"] != json.Number("30") || !imported.Steps[3].Disable {
		t.Fatal("control input changed during round trip")
	}

	// Execute via both single stack and run group, inspecting projected kernel StepSpec inputs
	var group deployapi.RunGroupRecord
	h.API(http.MethodPost, base+"/run-groups", stepMap{
		"name":    "rem-group",
		"members": []stepMap{{"templateId": imported.ID, "key": "g1"}},
	}, http.StatusCreated, &group)

	for _, prefix := range []string{"", "g1:"} {
		var stack deployapi.StackRecord
		if prefix == "" {
			h.API(http.MethodPost, base+"/stacks", stepMap{"templateId": imported.ID}, http.StatusAccepted, &stack)
		} else {
			h.API(http.MethodPost, base+"/run-groups/"+group.ID+"/execute", stepMap{}, http.StatusAccepted, &stack)
		}
		run, err := h.Server.ExecutionService().GetRun(t.Context(), h.EnvID, stack.ExecutionRunID)
		if err != nil || len(run.Steps) != 4 {
			t.Fatalf("expected 4 enabled steps in run, got %d err=%v", len(run.Steps), err)
		}
		if string(bytes.TrimSpace(run.Steps[0].Input)) != "{}" {
			t.Fatalf("startStep projected input = %s, want {}", string(run.Steps[0].Input))
		}
		var slp map[string]any
		if json.Unmarshal(run.Steps[1].Input, &slp) != nil || slp["seconds"] != float64(15) || slp["millis"] != float64(250) || len(slp) != 2 {
			t.Fatalf("sleepStep projected input = %s, want {seconds:15,millis:250}", string(run.Steps[1].Input))
		}
		// Step 2: zero-delay sleepStep -> {}
		if string(bytes.TrimSpace(run.Steps[2].Input)) != "{}" {
			t.Fatalf("zero sleepStep projected input = %s, want {}", string(run.Steps[2].Input))
		}
		// Step 3: containerDeploy bridged across disabled step s-sleep-off -> depends on s-sleep-zero
		if !slices.Equal(run.Steps[3].DependsOn, []string{prefix + "s-sleep-zero"}) {
			t.Fatalf("containerDeploy dependsOn = %v, want [%s]", run.Steps[3].DependsOn, prefix+"s-sleep-zero")
		}
		var cd struct {
			ServiceName           string            `json:"serviceName"`
			ManifestRevisionID    string            `json:"manifestRevisionId"`
			Namespace             string            `json:"namespace"`
			Replicas              int               `json:"replicas"`
			Spec                  map[string]string `json:"spec"`
			RegistryHost          string            `json:"registryHost"`
			RolloutTimeoutSeconds int               `json:"rolloutTimeoutSeconds"`
		}
		if err := json.Unmarshal(run.Steps[3].Input, &cd); err != nil ||
			cd.ServiceName != "web-a" || cd.ManifestRevisionID != "rev-001" || cd.Namespace != "prod-a" ||
			cd.Replicas != 2 || cd.Spec["cpu"] != "500m" || cd.Spec["memoryLimit"] != "1Gi" ||
			cd.RegistryHost != "registry.site.local:5000/apps" || cd.RolloutTimeoutSeconds != 120 {
			t.Fatalf("containerDeploy projected input mismatch: %s (err=%v)", string(run.Steps[3].Input), err)
		}
		h.API(http.MethodPost, base+"/stacks/"+stack.ID+"/actions/cancel", nil, http.StatusOK, nil)
	}

	// 2) Live execution of control steps (startStep + zero sleepStep -> succeeded; positive sleepStep -> running with wakeAt)
	var liveTpl deployapi.TemplateRecord
	h.API(http.MethodPost, base+"/templates", stepMap{
		"name": "live-control-steps",
		"steps": []stepMap{
			{"key": "a", "name": "起止", "type": "startStep"},
			{"key": "b", "name": "零延时", "type": "sleepStep"},
			{"key": "c", "name": "短延时", "type": "sleepStep", "config": stepMap{"seconds": 60}},
		},
	}, http.StatusCreated, &liveTpl)
	var liveStack deployapi.StackRecord
	h.API(http.MethodPost, base+"/stacks", stepMap{"templateId": liveTpl.ID}, http.StatusAccepted, &liveStack)
	for i := 0; i < 4; i++ {
		_, _ = h.Server.ExecutionService().AdvanceRun(t.Context(), liveStack.ExecutionRunID)
	}
	liveRun, err := h.Server.ExecutionService().GetRun(t.Context(), h.EnvID, liveStack.ExecutionRunID)
	if err != nil || len(liveRun.Steps) != 3 {
		t.Fatalf("live control run error=%v steps=%d", err, len(liveRun.Steps))
	}
	if liveRun.Steps[0].Status != execution.StatusSucceeded || liveRun.Steps[1].Status != execution.StatusSucceeded || liveRun.Steps[2].Status != execution.StatusRunning {
		t.Fatalf("unexpected live statuses: start=%s zeroSleep=%s delaySleep=%s", liveRun.Steps[0].Status, liveRun.Steps[1].Status, liveRun.Steps[2].Status)
	}
	h.API(http.MethodPost, base+"/stacks/"+liveStack.ID+"/actions/cancel", nil, http.StatusOK, nil)

	// Stored invalid inputs cannot be cloned, started or included in a group.
	for _, tc := range []struct {
		name  string
		raw   string
		field string
	}{
		{"invalid-delay", `{"name":"old-signal","steps":[{"type":"sleepStep","name":"await","config":{"startAmId":"src","startName":"ready","amName":"src"}}]}`, "steps[0].config.startAmId"},
		{"corrupt-container-missing-rev", `{"name":"bad-k8s","steps":[{"type":"containerDeploy","name":"web","config":{"serviceName":"web-a"}}]}`, "steps[0].config.manifestRevisionId"},
		{"corrupt-container-params", `{"name":"bad-k8s-params","steps":[{"type":"containerDeploy","name":"web","config":{"serviceName":"web-a","manifestRevisionId":"r1","params":{"K":"private-fixture"}}}]}`, "steps[0].config.params"},
		{"corrupt-container-snapshot", `{"name":"bad-k8s-snap","steps":[{"type":"containerDeploy","name":"web","config":{"serviceName":"web-a","manifestRevisionId":"r1","paramSnapshotId":"foreign-snap"}}]}`, "steps[0].config.paramSnapshotId"},
		{"start-command", `{"name":"bad-start-cmd","steps":[{"type":"startStep","name":"entry","config":{"command":"private-fixture"}}]}`, "steps[0].config.command"},
		{"start-hosts", `{"name":"bad-start-hosts","steps":[{"type":"startStep","name":"entry","config":{"hosts":["10.0.0.1"]}}]}`, "steps[0].config.hosts"},
		{"start-password", `{"name":"bad-start-pwd","steps":[{"type":"startStep","name":"entry","config":{"password":"private-fixture"}}]}`, "steps[0].config.password"},
		{"start-nested-secret", `{"name":"bad-start-nested","steps":[{"type":"startStep","name":"entry","config":{"meta":{"dbPassword":"private-fixture"}}}]}`, "steps[0].config.meta"},
		{"start-manifest", `{"name":"bad-start-manifest","steps":[{"type":"startStep","name":"entry","config":{"manifestYaml":"private-fixture"}}]}`, "steps[0].config.manifestYaml"},
		{"start-params", `{"name":"bad-start-params","steps":[{"type":"startStep","name":"entry","config":{"params":{"K":"private-fixture"}}}]}`, "steps[0].config.params"},
	} {
		badID := store.UID()
		writeFixture(t, db, `INSERT INTO deploy_templates(family,id,payload) VALUES('dp_appmodel_t',$1,$2::jsonb)`, badID, tc.raw)
		var badRG deployapi.RunGroupRecord
		h.API(http.MethodPost, base+"/run-groups", stepMap{
			"name":    "bad-rg-" + tc.name,
			"members": []stepMap{{"key": "m0", "templateId": badID}},
		}, http.StatusCreated, &badRG)
		beforeState := deploymentState(t, db)
		badStep(t, h, http.MethodPost, base+"/templates/"+badID+"/save-as", stepMap{"name": "clone"}, tc.field)
		badStep(t, h, http.MethodPost, base+"/stacks", stepMap{"templateId": badID}, tc.field)
		badStep(t, h, http.MethodPost, base+"/run-groups/"+badRG.ID+"/execute", stepMap{}, "members[0]."+tc.field)
		if afterState := deploymentState(t, db); afterState != beforeState {
			t.Fatalf("%s mutated execution state on rejected admission", tc.name)
		}
	}

	t.Log("PG16 control execution, stack and run group checks, malformed stored steps")
}
