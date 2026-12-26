package api_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/user"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"hiops/internal/delivery/k8s"
	deployapi "hiops/internal/deploy/api"
	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/step"
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/ops"
	"hiops/internal/testkit/sampleproduct"
)

// TestW05StepTypesAvailabilityAndLibraryFilteringPostgres verifies W05 Step 1 / G02:
//   - GET /deploy/step-types excludes unimplemented step types and deprecated "common"
//   - Every returned step type carries available, unavailableReason, fixPath, deprecated, requires
//   - On a fresh environment with no online hiops-agent, scripts or K8s cluster, host/script/container steps
//     are marked available=false with Chinese unavailableReason and fixPath pointing to where to configure them.
func TestW05StepTypesAvailabilityAndLibraryFilteringPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)

	var resp struct {
		Items []execution.ExecutorDescriptor `json:"items"`
	}
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/deploy/step-types", nil, http.StatusOK, &resp)

	byType := map[string]execution.ExecutorDescriptor{}
	for _, it := range resp.Items {
		byType[it.Type] = it
	}

	// Deprecated "common" and unimplemented/internal types must NOT appear in template step library.
	for _, excluded := range []string{"common", "fileOps", "userOps", "updateConfig", "sendAPI", "createStack", "installMinion", "app", "releaseInstall", "serviceCheck"} {
		if _, found := byType[excluded]; found {
			t.Fatalf("step type %q must not appear in template step library before implementation / when deprecated", excluded)
		}
	}

	// Implemented control steps should be present and available.
	for _, want := range []string{"startStep", "sleepStep"} {
		d, ok := byType[want]
		if !ok {
			t.Fatalf("expected implemented step type %q in step-types, got %+v", want, resp.Items)
		}
		if !d.Available {
			t.Fatalf("expected %q to be available=true, got %+v", want, d)
		}
		if d.Deprecated {
			t.Fatalf("expected %q deprecated=false", want)
		}
	}

	// Implemented host/container steps without environment prerequisites must be listed as available=false with reason + fixPath.
	for _, wantUnavail := range []string{"script", "sendFile", "containerDeploy", "sqlTool", "copyFile", "deleteFile", "sedProfile", "uncompress", "updatePermissions", "addGroup", "delGroup", "addUser", "delUser", "updateUser"} {
		d, ok := byType[wantUnavail]
		if !ok {
			t.Fatalf("expected implemented step type %q in step-types, got %+v", wantUnavail, resp.Items)
		}
		if d.Available {
			t.Fatalf("expected %q to be available=false on bare env without nodes/k8s, got %+v", wantUnavail, d)
		}
		if d.UnavailableReason == "" || d.FixPath == "" {
			t.Fatalf("expected %q to include non-empty unavailableReason and fixPath, got %+v", wantUnavail, d)
		}
	}
}

type w05FakeK8s struct {
	mu           sync.Mutex
	token        string
	objects      map[string]map[string]any
	patchCount   int
	fieldManager string
	srv          *httptest.Server
}

func newW05FakeK8s(token string) *w05FakeK8s {
	f := &w05FakeK8s{token: token, objects: map[string]map[string]any{}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	return f
}

func (f *w05FakeK8s) serve(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer "+f.token {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if r.URL.Path == "/version" {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"major":"1","minor":"30","gitVersion":"v1.30.4"}`))
		return
	}
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	nsIdx := slices.Index(parts, "namespaces")
	if nsIdx < 0 || nsIdx+3 >= len(parts) {
		http.NotFound(w, r)
		return
	}
	ns, res, name := parts[nsIdx+1], parts[nsIdx+2], parts[nsIdx+3]
	kindMap := map[string]string{"deployments": "Deployment", "configmaps": "ConfigMap", "services": "Service"}
	kind, ok := kindMap[res]
	if !ok {
		http.NotFound(w, r)
		return
	}
	key := kind + "/" + ns + "/" + name
	f.mu.Lock()
	defer f.mu.Unlock()
	switch r.Method {
	case http.MethodGet:
		doc, exists := f.objects[key]
		if !exists {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(doc)
	case http.MethodPatch:
		var incoming map[string]any
		if err := json.NewDecoder(r.Body).Decode(&incoming); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		meta, _ := incoming["metadata"].(map[string]any)
		if meta == nil {
			meta = map[string]any{}
			incoming["metadata"] = meta
		}
		meta["name"] = name
		meta["namespace"] = ns
		meta["generation"] = float64(1)
		incoming["kind"] = kind
		if kind == "Deployment" {
			desired := 1
			if sp, ok := incoming["spec"].(map[string]any); ok {
				if rep, ok := sp["replicas"].(float64); ok && rep > 0 {
					desired = int(rep)
				}
			}
			incoming["status"] = map[string]any{
				"observedGeneration": float64(1),
				"replicas":           desired,
				"updatedReplicas":    desired,
				"readyReplicas":      desired,
			}
		}
		f.objects[key] = incoming
		f.patchCount++
		f.fieldManager = r.URL.Query().Get("fieldManager")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(incoming)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func w05WaitSync(t *testing.T, db *sql.DB, envID string, nodes, digests []string) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		okAll := true
		for _, node := range nodes {
			var raw []byte
			err := db.QueryRow(`SELECT synced_digests FROM ops_node_script_sync WHERE project_id=$1 AND node_name=$2`, envID, node).Scan(&raw)
			if err != nil {
				okAll = false
				break
			}
			var got []string
			_ = json.Unmarshal(raw, &got)
			for _, d := range digests {
				if !slices.Contains(got, strings.ToLower(d)) {
					okAll = false
					break
				}
			}
			if !okAll {
				break
			}
		}
		if okAll {
			return
		}
		time.Sleep(150 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for nodes %v to sync digests %v", nodes, digests)
}

type w05StackDetail struct {
	ID             string         `json:"id"`
	Status         string         `json:"status"`
	ExecutionRunID string         `json:"executionRunId"`
	Run            *execution.Run `json:"run"`
}

type w05StepTypeItem struct {
	execution.ExecutorDescriptor
	InputFields []struct {
		Key      string `json:"key"`
		Type     string `json:"type"`
		Required bool   `json:"required"`
	} `json:"inputFields"`
}

func w05WaitStack(t *testing.T, h *sampleproduct.ClusterHarness, base, stackID string, timeout time.Duration) w05StackDetail {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		_, _ = h.Server.ExecutionService().AdvanceWithBurst(context.Background(), h.EnvID)
		var detail w05StackDetail
		h.API(http.MethodGet, base+"/stacks/"+stackID, nil, http.StatusOK, &detail)
		switch detail.Status {
		case execution.StatusSucceeded, execution.StatusFailed, execution.StatusCancelled:
			return detail
		}
		time.Sleep(120 * time.Millisecond)
	}
	t.Fatalf("stack %s did not reach terminal state within %s", stackID, timeout)
	return w05StackDetail{}
}

func w05CountTable(t *testing.T, db *sql.DB, query string, args ...any) int {
	t.Helper()
	var n int
	if err := db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatalf("count %s: %v", query, err)
	}
	return n
}

// TestW05FullStepMatrixContractExecutorReadbackAndHostGuardsPostgres verifies W05 end-to-end on isolated PG16:
//  1. Complete 18-type step library matrix on a fully configured environment (all 18 executable types available=true,
//     exact backend<->frontend inputFields contract parity, all 9 excluded/deprecated/internal types absent & 422-rejected).
//  2. containerDeploy end-to-end execution through /deploy/stacks against a controlled local mock K8s API server
//     (Server-Side Apply + rollout check + same-run-ID read-back across /stacks/{id}, /stacks, /logs, /executions/{runId},
//     zero K8s credential leakage).
//  3. Hosts without hiops-agent & unified host/script guards:
//     - Environment without an agent: all 10 host-action steps plus script & sendFile unavailable + rejected 422 on
//     stack/run-group with zero runs and jobs, even while a host still has its old Salt binding.
//     - Environment with agents: a host-action naming one host without an agent rejects the entire stack 422; script &
//     sendFile to that host fail at dispatch with a safe Chinese error and zero ops_basic_targets;
//     a target rewritten to the retired transport='salt' fails hostaction.Query.
//     - Unified guards in execution_adapter: CMDB-retired host rejected across script/sendFile/hostaction;
//     duplicate active node_agents rejected fail-closed; script_risk_patterns blocks both hostaction and script;
//     tampered ops_scripts content/digest mismatch fails closed with zero ops_basic_targets.
func TestW05FullStepMatrixContractExecutorReadbackAndHostGuardsPostgres(t *testing.T) {
	ctx := context.Background()
	curUser, err := user.Current()
	if err != nil {
		t.Fatalf("user.Current: %v", err)
	}
	execUser := curUser.Username

	const k8sToken = "w05-k8s-bearer-secret-9988"
	fakeK8s := newW05FakeK8s(k8sToken)
	defer fakeK8s.srv.Close()

	// =========================================================================
	// PART 1: Complete 18-type step library matrix & backend<->frontend contract
	// =========================================================================
	h := sampleproduct.NewClusterHarness(t, 2)
	db := h.EnvDB()
	envBase := "/api/v1/environments/" + h.EnvID
	base := envBase + "/deploy"
	node1, node2 := h.Agents[0].Name, h.Agents[1].Name
	appID := h.EnvServer().LegacyAppID()

	// 1a. Register an approved shell script and wait for sync to both real hiops-agents.
	var baseScript ops.ScriptRecord
	h.API(http.MethodPost, envBase+"/ops/scripts", stepMap{
		"scriptName":  "w05-base-script",
		"type":        "shell",
		"content":     "#!/bin/sh\nset -eu\necho W05_BASE_OK\n",
		"executeUser": execUser,
	}, http.StatusCreated, &baseScript)
	w05WaitSync(t, db, h.EnvID, []string{node1, node2}, []string{baseScript.Digest})

	// 1b. Register a PostgreSQL database connection (sqlTool prerequisite; also calls AllowLocalOutbound).
	registerAvailabilityDatabase(t, h, h.EnvID)
	h.API(http.MethodPut, envBase+"/integrations/k8s_cluster", stepMap{
		"enabled":     true,
		"config":      stepMap{"apiServer": fakeK8s.srv.URL, "namespace": "w05-ns", "rolloutTimeoutSeconds": 15},
		"credentials": stepMap{"bearerToken": k8sToken},
	}, http.StatusOK, nil)

	// 1d. Register an api-call-rule (sendAPI prerequisite) & normal config item (updateConfig prerequisite).
	h.API(http.MethodPost, envBase+"/api-call-rules", stepMap{
		"appId": appID, "name": "w05-api-rule", "httpsPrefix": "https://192.0.2.19/w05",
		"authType": "bearer", "credentials": stepMap{"token": "w05-api-bearer-secret-4455"},
	}, http.StatusCreated, nil)
	writeFixture(t, db, `INSERT INTO config_labels(id,payload) VALUES('w05-lbl',jsonb_build_object('appId',$1::text,'name','W05分组'))`, appID)
	writeFixture(t, db, `INSERT INTO config_items(id,payload) VALUES('w05-cfg',jsonb_build_object('confId','w05-lbl','key','w05-cfg','name','w05-cfg','type','string','value','init'))`)

	// Query GET /deploy/step-types on fully configured environment.
	var stepLib struct {
		Items []w05StepTypeItem `json:"items"`
	}
	h.API(http.MethodGet, base+"/step-types", nil, http.StatusOK, &stepLib)

	// Verify exact 18 executable step types match frontend registries (stepInputs.ts, hostOperations/declarations.ts, apiStep/rules.ts, configUpdates.ts).
	wantMatrix := map[string]struct {
		category     string
		targetsHosts bool
		fieldKeys    string
		requires     []string
	}{
		"startStep":         {"control", false, "", nil},
		"sleepStep":         {"control", false, "seconds millis", nil},
		"script":            {"host", true, "scriptId scriptContent scriptType scriptDigest scriptName execUser hosts params", []string{"host_channel", "registered_script"}},
		"sendFile":          {"host", true, "filePath kittingFile repositoryFileId repositoryFileSha256 targetPath execUser hosts user group mode", []string{"host_channel"}},
		"sqlTool":           {"database", false, "connectionRef sqlContent sqlFile kittingFile sqlVersion forceExecute replace lockTimeoutSeconds statementTimeoutSeconds", []string{"database_connection"}},
		"containerDeploy":   {"container", false, "serviceName manifestRevisionId namespace replicas spec registryHost rolloutTimeoutSeconds", []string{"k8s_cluster"}},
		"updateConfig":      {"config", false, "configs", []string{"configuration_item"}},
		"sendAPI":           {"external", false, "execMachine apiUrl apiType ruleId authType header receiveParams bodyFormat bodyFields body timeoutSeconds successCode successTexts", []string{"api_call_rule"}},
		"copyFile":          {"host", true, "hosts execUser fileParams", []string{"host_channel", "registered_script"}},
		"deleteFile":        {"host", true, "hosts execUser fileParams", []string{"host_channel", "registered_script"}},
		"sedProfile":        {"host", true, "hosts execUser fileParams", []string{"host_channel", "registered_script"}},
		"uncompress":        {"host", true, "hosts execUser fileParams", []string{"host_channel", "registered_script"}},
		"updatePermissions": {"host", true, "hosts execUser fileParams", []string{"host_channel", "registered_script"}},
		"addGroup":          {"host", true, "hosts execUser groupName gid", []string{"host_channel", "registered_script"}},
		"delGroup":          {"host", true, "hosts execUser groupName", []string{"host_channel", "registered_script"}},
		"addUser":           {"host", true, "hosts execUser userName password groupName", []string{"host_channel", "registered_script"}},
		"delUser":           {"host", true, "hosts execUser userName", []string{"host_channel", "registered_script"}},
		"updateUser":        {"host", true, "hosts execUser userName groupName password", []string{"host_channel", "registered_script"}},
	}
	if len(stepLib.Items) != len(wantMatrix) {
		gotTypes := make([]string, 0, len(stepLib.Items))
		for _, it := range stepLib.Items {
			gotTypes = append(gotTypes, it.Type)
		}
		t.Fatalf("expected exactly %d executable step types, got %d: %v", len(wantMatrix), len(stepLib.Items), gotTypes)
	}
	byType := map[string]w05StepTypeItem{}
	for _, d := range stepLib.Items {
		byType[d.Type] = d
		spec, ok := wantMatrix[d.Type]
		if !ok {
			t.Fatalf("unexpected step type in library: %+v", d)
		}
		if !d.Available || d.Deprecated || d.UnavailableReason != "" || d.FixPath != "" {
			t.Fatalf("step type %q expected available=true & clean descriptor on full env, got %+v", d.Type, d)
		}
		if d.TargetsHosts != spec.targetsHosts {
			t.Fatalf("step type %q targetsHosts=%v, want %v", d.Type, d.TargetsHosts, spec.targetsHosts)
		}
		if d.Category != spec.category {
			t.Fatalf("step type %q category=%q, want %q", d.Type, d.Category, spec.category)
		}
		var keys []string
		for _, f := range d.InputFields {
			keys = append(keys, f.Key)
		}
		if strings.Join(keys, " ") != spec.fieldKeys {
			t.Fatalf("step type %q inputFields keys=%q, want %q", d.Type, strings.Join(keys, " "), spec.fieldKeys)
		}
		for _, req := range spec.requires {
			if !slices.Contains(d.Requires, req) {
				t.Fatalf("step type %q missing require %q in %v", d.Type, req, d.Requires)
			}
		}
	}
	// Verify all 9 excluded/deprecated/unimplemented/internal types are absent from library and rejected 422 (enabled & disabled).
	excludedTypes := []string{"common", "app", "createStack", "installMinion", "fileOps", "userOps", "releaseInstall", "sendArtifact", "serviceCheck"}
	for _, ex := range excludedTypes {
		if _, found := byType[ex]; found {
			t.Fatalf("excluded type %q appeared in fully-configured step-types", ex)
		}
		for _, disabled := range []bool{false, true} {
			badStep(t, h, http.MethodPost, base+"/templates", stepMap{
				"name":  "w05-ex-" + ex,
				"steps": []stepMap{{"key": "s0", "name": "ex", "type": ex, "disable": disabled}},
			}, "steps[0].type")
		}
	}
	t.Logf("W05 Part 1 passed: all 18 executable step types available=true with exact backend<->frontend contracts; all 9 excluded types absent and 422-rejected")

	// =========================================================================
	// PART 2: containerDeploy E2E execution & same-run-ID read-back
	//         (completes 18/18 step types with executor + readback proof)
	// =========================================================================
	writeFixture(t, h.DB, `INSERT INTO delivery_product_versions(id,product,version,scope,env_id,manifest_sha256)
		VALUES('w05-pv-1','w05-prod','1.0.0','env_local',$1,'w05-manifest-sha')`, h.EnvID)
	writeFixture(t, h.DB, `INSERT INTO delivery_version_services(id,version_id,service_name,deploy_mode,default_replicas,default_spec)
		VALUES('w05-svc-1','w05-pv-1','w05-web','container',2,'{"cpu":"100m"}')`)
	const w05Manifest = `apiVersion: v1
kind: ConfigMap
metadata:
  name: w05-web-cfg
data:
  release: "1.0.0"
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: w05-web
spec:
  replicas: 1
  template:
    spec:
      containers:
        - name: w05-web
          image: w05-web:1.0.0
`
	manifestRev, err := k8s.CreateManualRevision(ctx, h.DB, h.EnvID, "w05-web", w05Manifest, "", "w05-test")
	if err != nil {
		t.Fatalf("CreateManualRevision: %v", err)
	}
	var cTpl deployapi.TemplateRecord
	h.API(http.MethodPost, base+"/templates", stepMap{
		"name":    "w05-container-tpl",
		"version": "1.0.0",
		"steps": []stepMap{
			{"key": "k-start", "name": "起点", "type": "startStep"},
			{
				"key": "k-k8s", "name": "容器发布", "type": "containerDeploy",
				"config": stepMap{
					"serviceName":           "w05-web",
					"manifestRevisionId":    manifestRev.ID,
					"namespace":             "w05-ns",
					"replicas":              2,
					"rolloutTimeoutSeconds": 15,
				},
			},
		},
	}, http.StatusCreated, &cTpl)

	var cReopen deployapi.TemplateRecord
	h.API(http.MethodGet, base+"/templates/"+cTpl.ID, nil, http.StatusOK, &cReopen)
	if len(cReopen.Steps) != 2 || cReopen.Steps[1].Config["serviceName"] != "w05-web" || cReopen.Steps[1].Config["manifestRevisionId"] != manifestRev.ID {
		t.Fatalf("containerDeploy reopen mismatch: %+v", cReopen.Steps)
	}

	var cStack deployapi.StackRecord
	h.API(http.MethodPost, base+"/stacks", stepMap{"name": "w05-container-run", "templateId": cTpl.ID}, http.StatusAccepted, &cStack)
	cDetail := w05WaitStack(t, h, base, cStack.ID, 20*time.Second)
	if cDetail.Status != execution.StatusSucceeded || cDetail.ExecutionRunID != cStack.ExecutionRunID {
		t.Fatalf("containerDeploy stack failed or runId mismatch: %+v", cDetail)
	}
	// Verify fake K8s server actually received Server-Side Apply PATCH with replicas=2!
	fakeK8s.mu.Lock()
	patchCount := fakeK8s.patchCount
	fm := fakeK8s.fieldManager
	depDoc := fakeK8s.objects["Deployment/w05-ns/w05-web"]
	cmDoc := fakeK8s.objects["ConfigMap/w05-ns/w05-web-cfg"]
	fakeK8s.mu.Unlock()
	if patchCount < 2 || fm == "" || depDoc == nil || cmDoc == nil {
		t.Fatalf("fake K8s did not receive expected SSA patches: patches=%d fm=%q dep=%v cm=%v", patchCount, fm, depDoc != nil, cmDoc != nil)
	}
	if sp, _ := depDoc["spec"].(map[string]any); sp["replicas"] != float64(2) {
		t.Fatalf("containerDeploy applied replicas=%v, want 2", sp["replicas"])
	}
	// Cross-check same-run-ID read-back across /stacks/{id}, /stacks, /stacks/{id}/logs, /executions/{runId}.
	var stackList struct {
		Items []deployapi.StackRecord `json:"items"`
	}
	h.API(http.MethodGet, base+"/stacks", nil, http.StatusOK, &stackList)
	var listMatched bool
	for _, it := range stackList.Items {
		if it.ID == cStack.ID && it.ExecutionRunID == cStack.ExecutionRunID && it.Status == execution.StatusSucceeded {
			listMatched = true
		}
	}
	if !listMatched {
		t.Fatalf("containerDeploy stack %s not matched in /stacks list", cStack.ID)
	}
	var cLogs struct {
		Events []execution.Event `json:"events"`
	}
	h.API(http.MethodGet, base+"/stacks/"+cStack.ID+"/logs", nil, http.StatusOK, &cLogs)
	if len(cLogs.Events) == 0 {
		t.Fatal("containerDeploy stack logs empty")
	}
	var cExecRun execution.Run
	h.API(http.MethodGet, envBase+"/executions/"+cStack.ExecutionRunID, nil, http.StatusOK, &cExecRun)
	if cExecRun.ID != cStack.ExecutionRunID || cExecRun.Status != execution.StatusSucceeded || len(cExecRun.Steps) != 2 {
		t.Fatalf("containerDeploy /executions readback mismatch: %+v", cExecRun)
	}
	// Verify K8s bearer token never leaks in API readback or logs.
	rawDetail, _ := json.Marshal(cDetail)
	rawLogs, _ := json.Marshal(cLogs)
	if strings.Contains(string(rawDetail), k8sToken) || strings.Contains(string(rawLogs), k8sToken) {
		t.Fatal("K8s bearer token leaked in stack detail or logs")
	}
	t.Logf("W05 Part 2 passed: containerDeploy SSA applied %d objects (fieldManager=%s, replicas=2) and closed same-run-ID readback (runId=%s events=%d)", patchCount, fm, cStack.ExecutionRunID, len(cLogs.Events))

	// =========================================================================
	// PART 3A: an environment without hiops-agent
	// =========================================================================
	hBare := sampleproduct.NewClusterHarness(t, 0)
	bareDB := hBare.EnvDB()
	bareEnvBase := "/api/v1/environments/" + hBare.EnvID
	bareBase := bareEnvBase + "/deploy"
	bareAppID := hBare.EnvServer().LegacyAppID()

	// The host still has a Salt master and binding from an older version. That is not an execution channel.
	var masterID int64
	if err := bareDB.QueryRow(`INSERT INTO node_salt_masters(address,endpoint,username,secret,properties,creator,updater)
		VALUES('192.0.2.50','https://192.0.2.50','saltapi',''::bytea,'{}','w05','w05') RETURNING id`).Scan(&masterID); err != nil {
		t.Fatalf("insert old salt master: %v", err)
	}
	barePayload, _ := json.Marshal(stepMap{"id": "bare-asset-1", "appid": bareAppID, "host_name": "bare-node", "host_innerip": "192.0.2.51"})
	writeFixture(t, bareDB, `INSERT INTO cmdb_instances(kind,id,payload) VALUES('cmdb_host_t','bare-asset-1',$1::jsonb)`, string(barePayload))
	writeFixture(t, bareDB, `INSERT INTO node_salt_minion_bindings(app_id,asset_id,host_name,host_ip,master_id,minion_id,actor)
		VALUES($1,'bare-asset-1','bare-node','192.0.2.51',$2,'bare-node','w05')`, bareAppID, masterID)
	var bareScript ops.ScriptRecord
	hBare.API(http.MethodPost, bareEnvBase+"/ops/scripts", stepMap{
		"scriptName":  "w05-bare-env-script",
		"type":        "shell",
		"content":     "#!/bin/sh\necho SHOULD_NOT_RUN\n",
		"executeUser": execUser,
	}, http.StatusCreated, &bareScript)
	txS, err := bareDB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := contract.SaveTemplateAttachment(ctx, txS, bareAppID, "bare-att.conf", "bare-att.conf", []byte("SAMPLE=NO\n"), "w05"); err != nil {
		txS.Rollback()
		t.Fatal(err)
	}
	if err := txS.Commit(); err != nil {
		t.Fatal(err)
	}

	// 1. Every step that needs a host is unavailable.
	var bareLib struct {
		Items []execution.ExecutorDescriptor `json:"items"`
	}
	hBare.API(http.MethodGet, bareBase+"/step-types", nil, http.StatusOK, &bareLib)
	bareByType := map[string]execution.ExecutorDescriptor{}
	for _, d := range bareLib.Items {
		bareByType[d.Type] = d
	}
	for _, typ := range []string{"script", "sendFile", "copyFile", "deleteFile", "sedProfile", "uncompress", "updatePermissions", "addGroup", "delGroup", "addUser", "delUser", "updateUser"} {
		d, ok := bareByType[typ]
		if !ok || d.Available || d.UnavailableReason != "本环境还没有在线的 hiops-agent" || d.FixPath != "/console/env/"+hBare.EnvID+"/assets/nodes" {
			t.Fatalf("step %q without an agent: %+v", typ, d)
		}
	}

	// 2. A stack or run group with such a step is refused before anything is created.
	for i, config := range []stepMap{
		{"type": "copyFile", "config": stepMap{"hosts": []string{"bare-node"}, "execUser": execUser, "fileParams": []stepMap{{"srcPath": "/srv/a", "destPath": "/srv/b"}}}},
		{"type": "script", "config": stepMap{"scriptId": bareScript.ID, "execUser": execUser, "hosts": []string{"bare-node"}}},
		{"type": "sendFile", "config": stepMap{"filePath": "bare-att.conf", "targetPath": "/opt/hiops/files/bare-att.conf", "execUser": execUser, "hosts": []string{"bare-node"}}},
	} {
		config["key"], config["name"] = "k-1", "步骤"
		var tpl deployapi.TemplateRecord
		hBare.API(http.MethodPost, bareBase+"/templates", stepMap{
			"name": fmt.Sprintf("w05-bare-%d", i), "version": "1.0.0", "steps": []stepMap{config},
		}, http.StatusCreated, &tpl)
		badStep(t, hBare, http.MethodPost, bareBase+"/stacks", stepMap{"templateId": tpl.ID}, "steps[0].type")
		var group struct {
			ID string `json:"id"`
		}
		hBare.API(http.MethodPost, bareBase+"/run-groups", stepMap{
			"name":    fmt.Sprintf("w05-bare-rg-%d", i),
			"members": []stepMap{{"key": "m1", "templateId": tpl.ID, "templateVersion": "1.0.0"}},
		}, http.StatusCreated, &group)
		badStep(t, hBare, http.MethodPost, bareBase+"/run-groups/"+group.ID+"/execute", stepMap{}, "members[0].steps[0].type")
	}
	for _, table := range []string{"exec_runs", "ops_jobs", "ops_basic_targets"} {
		if n := w05CountTable(t, bareDB, `SELECT count(*) FROM `+table); n != 0 {
			t.Fatalf("refused stacks created %d rows in %s", n, table)
		}
	}
	t.Log("W05 Part 3A passed: without an agent all host steps are unavailable and refused with 422, zero runs and jobs")

	// =========================================================================
	// PART 3B: one host without hiops-agent next to enrolled hosts
	// =========================================================================
	mixedPayload, _ := json.Marshal(stepMap{"id": "mixed-bare-1", "appid": appID, "host_name": "bare-mixed", "host_innerip": "192.0.2.61"})
	writeFixture(t, db, `INSERT INTO cmdb_instances(kind,id,payload) VALUES('cmdb_host_t','mixed-bare-1',$1::jsonb)`, string(mixedPayload))

	// Compile & register a copyFile action script and sync to both real agents.
	copyInput := stepMap{
		"hosts":      []string{node1, "bare-mixed"},
		"execUser":   execUser,
		"fileParams": []stepMap{{"srcPath": "/srv/w05-src", "destPath": "/srv/w05-dst"}},
	}
	compiledCopy, err := step.CompileRegisteredAction(contract.Document{
		"stepType":   "copyFile",
		"hosts":      []any{node1, "bare-mixed"},
		"execUser":   execUser,
		"fileParams": []any{map[string]any{"srcPath": "/srv/w05-src", "destPath": "/srv/w05-dst"}},
	})
	if err != nil {
		t.Fatalf("CompileRegisteredAction(copyFile): %v", err)
	}
	var copyActScript ops.ScriptRecord
	h.API(http.MethodPost, envBase+"/ops/scripts", stepMap{
		"scriptName":  "w05-copy-action",
		"type":        "shell",
		"content":     compiledCopy,
		"executeUser": execUser,
	}, http.StatusCreated, &copyActScript)
	w05WaitSync(t, db, h.EnvID, []string{node1, node2}, []string{copyActScript.Digest})

	// 1. A host-action naming an enrolled host and a host without an agent rejects the ENTIRE stack at admission (422, 0 new exec_runs/targets).
	var mixedCopyTpl deployapi.TemplateRecord
	h.API(http.MethodPost, base+"/templates", stepMap{
		"name": "w05-mixed-copy",
		"steps": []stepMap{{
			"key": "k-cp", "name": "混布复制", "type": "copyFile",
			"config": copyInput,
		}},
	}, http.StatusCreated, &mixedCopyTpl)
	runsBefore := w05CountTable(t, db, `SELECT count(*) FROM exec_runs`)
	targetsBefore := w05CountTable(t, db, `SELECT count(*) FROM ops_basic_targets`)
	status, reply := readFieldErrors(t, h.DoRaw(http.MethodPost, base+"/stacks", stepMap{"templateId": mixedCopyTpl.ID}, nil))
	if status != http.StatusUnprocessableEntity || reply.Error.Code != httpx.ErrCodeValidationFailed {
		t.Fatalf("host-action with one bare host expected 422, got %d %+v", status, reply)
	}
	if w05CountTable(t, db, `SELECT count(*) FROM exec_runs`) != runsBefore || w05CountTable(t, db, `SELECT count(*) FROM ops_basic_targets`) != targetsBefore {
		t.Fatal("the refused host-action leaked exec_runs or ops_basic_targets")
	}

	// Script and file steps name their hosts at run time: the step to the bare host fails, nothing is queued.
	for i, config := range []stepMap{
		{"type": "script", "config": stepMap{"scriptId": copyActScript.ID, "execUser": execUser, "hosts": []string{"bare-mixed"}}},
		{"type": "sendFile", "config": stepMap{"content": "sample", "path": "/opt/hiops/files/bare.conf", "execUser": execUser, "hosts": []string{"bare-mixed"}}},
	} {
		config["key"], config["name"] = "k-1", "步骤"
		var tpl deployapi.TemplateRecord
		h.API(http.MethodPost, base+"/templates", stepMap{"name": fmt.Sprintf("w05-mixed-%d", i), "steps": []stepMap{config}}, http.StatusCreated, &tpl)
		var stack deployapi.StackRecord
		h.API(http.MethodPost, base+"/stacks", stepMap{"templateId": tpl.ID}, http.StatusAccepted, &stack)
		final := w05WaitStack(t, h, base, stack.ID, 10*time.Second)
		raw, _ := json.Marshal(final)
		if final.Status != execution.StatusFailed || !strings.Contains(string(raw), "hiops-agent") {
			t.Fatalf("%v to a host without an agent: got %s", config["type"], raw)
		}
		if strings.Contains(string(raw), "sql: no rows") || strings.Contains(string(raw), "pq:") {
			t.Fatalf("dispatch leaked raw SQL/driver error: %s", raw)
		}
	}
	if w05CountTable(t, db, `SELECT count(*) FROM ops_basic_targets`) != targetsBefore {
		t.Fatal("steps to a host without an agent queued ops_basic_targets")
	}

	// 2. A target rewritten to the retired transport='salt' never counts as success:
	//    Use an isolated 0-agent harness with a synthetic online node_agents row (so no real agent races to claim it),
	//    admit a copyFile stack, rewrite its target with a synthetic success receipt, and verify Query fails it.
	hTamper := sampleproduct.NewClusterHarness(t, 0)
	tDB := hTamper.EnvDB()
	tEnvBase := "/api/v1/environments/" + hTamper.EnvID
	tBase := tEnvBase + "/deploy"
	writeFixture(t, hTamper.DB, `INSERT INTO node_agents(id,project_id,name,address,environment,token_hash,last_seen)
		VALUES('w05-t-node',$1,'t-node-1','192.0.2.71','staging','w05-tok-hash',now())`, hTamper.EnvID)
	var tCopyScript ops.ScriptRecord
	hTamper.API(http.MethodPost, tEnvBase+"/ops/scripts", stepMap{
		"scriptName":  "w05-tamper-copy",
		"type":        "shell",
		"content":     compiledCopy,
		"executeUser": execUser,
	}, http.StatusCreated, &tCopyScript)
	writeFixture(t, tDB, `INSERT INTO ops_node_script_sync(project_id,node_id,node_name,synced_revision,synced_digests,synced_at)
		VALUES($1,'w05-t-node','t-node-1',$2,jsonb_build_array(lower($3)),now())`, hTamper.EnvID, tCopyScript.Revision, tCopyScript.Digest)
	var tCopyTpl deployapi.TemplateRecord
	hTamper.API(http.MethodPost, tBase+"/templates", stepMap{
		"name": "w05-tamper-tpl",
		"steps": []stepMap{{
			"key": "k-cp", "name": "防篡改", "type": "copyFile",
			"config": stepMap{
				"hosts":      []string{"t-node-1"},
				"execUser":   execUser,
				"fileParams": []stepMap{{"srcPath": "/srv/w05-src", "destPath": "/srv/w05-dst"}},
			},
		}},
	}, http.StatusCreated, &tCopyTpl)
	var tStack deployapi.StackRecord
	hTamper.API(http.MethodPost, tBase+"/stacks", stepMap{"templateId": tCopyTpl.ID}, http.StatusAccepted, &tStack)
	// Layer 1: DB CHECK constraint rejects partial transport='salt' with node_id/credential_hash intact.
	if _, err := tDB.Exec(`UPDATE ops_basic_targets SET transport='salt' WHERE node_name='t-node-1'`); err == nil {
		t.Fatal("expected basic_target_transport_identity CHECK constraint to reject partial transport='salt' rewrite")
	}
	// Layer 2: Even a CHECK-valid transport='salt' spoofed success row (NULL node_id/credential_hash/lease_hash)
	// MUST be rejected by hostaction.Query (never marked succeeded).
	writeFixture(t, tDB, `UPDATE ops_basic_targets SET transport='salt', node_id=NULL, credential_hash=NULL, lease_hash=NULL, status='success', finished_at=now(), receipt='{"success":true,"message":"spoofed salt"}' WHERE node_name='t-node-1'`)
	tFinal := w05WaitStack(t, hTamper, tBase, tStack.ID, 10*time.Second)
	if tFinal.Status != execution.StatusFailed {
		t.Fatalf("tampered transport='salt' host-action expected failed, got %s", tFinal.Status)
	}
	t.Log("W05 Part 3B passed: a host without an agent is refused; DB CHECK constraint + hostaction.Query both reject a rewritten transport")

	// =========================================================================
	// PART 3C: Unified execution_adapter guards (CMDB retired, duplicate active
	//          node_agents, script_risk_patterns, ops_scripts digest tamper)
	// =========================================================================
	// Seed a template attachment for sendFile tests on h.
	txA, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := contract.SaveTemplateAttachment(ctx, txA, appID, "w05-guard.conf", "w05-guard.conf", []byte("GUARD=1\n"), "w05"); err != nil {
		txA.Rollback()
		t.Fatal(err)
	}
	if err := txA.Commit(); err != nil {
		t.Fatal(err)
	}

	var n2ScriptTpl, n2FileTpl, n2CopyTpl deployapi.TemplateRecord
	h.API(http.MethodPost, base+"/templates", stepMap{
		"name": "w05-n2-script",
		"steps": []stepMap{{
			"key": "k-sc", "name": "脚本", "type": "script",
			"config": stepMap{"scriptId": baseScript.ID, "execUser": execUser, "hosts": []string{node2}},
		}},
	}, http.StatusCreated, &n2ScriptTpl)
	h.API(http.MethodPost, base+"/templates", stepMap{
		"name": "w05-n2-file",
		"steps": []stepMap{{
			"key": "k-sf", "name": "分发", "type": "sendFile",
			"config": stepMap{"filePath": "w05-guard.conf", "targetPath": "/opt/hiops/files/w05-guard.conf", "execUser": execUser, "hosts": []string{node2}},
		}},
	}, http.StatusCreated, &n2FileTpl)
	h.API(http.MethodPost, base+"/templates", stepMap{
		"name": "w05-n2-copy",
		"steps": []stepMap{{
			"key": "k-cp", "name": "复制", "type": "copyFile",
			"config": stepMap{"hosts": []string{node2}, "execUser": execUser, "fileParams": []stepMap{{"srcPath": "/srv/w05-src", "destPath": "/srv/w05-dst"}}},
		}},
	}, http.StatusCreated, &n2CopyTpl)

	// 3C-1. CMDB retired host must block script, sendFile, AND host-action (zero new ops_basic_targets).
	retiredPayload, _ := json.Marshal(stepMap{
		"id": "cmdb-ret-n2", "appid": appID, "host_name": node2, "lifecycle_status": "retired",
	})
	writeFixture(t, db, `INSERT INTO cmdb_instances(kind,id,payload) VALUES('cmdb_host_t','cmdb-ret-n2',$1::jsonb)`, string(retiredPayload))
	targetsBefore = w05CountTable(t, db, `SELECT count(*) FROM ops_basic_targets`)
	// Host-action fails at admission (422).
	stRetHA, _ := readFieldErrors(t, h.DoRaw(http.MethodPost, base+"/stacks", stepMap{"templateId": n2CopyTpl.ID}, nil))
	if stRetHA != http.StatusUnprocessableEntity {
		t.Fatalf("CMDB retired host copyFile expected 422, got %d", stRetHA)
	}
	// script & sendFile fail closed at dispatch (resolveKernelAgentTargetTx -> ErrHostRetired).
	for _, tpl := range []deployapi.TemplateRecord{n2ScriptTpl, n2FileTpl} {
		var st deployapi.StackRecord
		h.API(http.MethodPost, base+"/stacks", stepMap{"templateId": tpl.ID}, http.StatusAccepted, &st)
		fin := w05WaitStack(t, h, base, st.ID, 10*time.Second)
		if fin.Status != execution.StatusFailed {
			t.Fatalf("CMDB retired host %s expected failed, got %s", tpl.Name, fin.Status)
		}
		raw, _ := json.Marshal(fin)
		if !strings.Contains(string(raw), "退役") {
			t.Fatalf("CMDB retired host %s expected Chinese retired message, got %s", tpl.Name, raw)
		}
	}
	if w05CountTable(t, db, `SELECT count(*) FROM ops_basic_targets`) != targetsBefore {
		t.Fatal("CMDB retired host dispatched ops_basic_targets")
	}
	writeFixture(t, db, `DELETE FROM cmdb_instances WHERE kind='cmdb_host_t' AND id='cmdb-ret-n2'`)

	// 3C-2. Duplicate active node_agents for the same host name must fail closed for script & sendFile (no ORDER BY id LIMIT 1 pick).
	writeFixture(t, h.DB, `INSERT INTO env_targets(project_id,slug,name,protected) VALUES($1,'w05-dup-env','W05重复校验',false) ON CONFLICT DO NOTHING`, h.EnvID)
	writeFixture(t, h.DB, `INSERT INTO node_agents(id,project_id,name,address,environment,token_hash,last_seen)
		VALUES('w05-dup-n2',$1,$2,'192.0.2.99','w05-dup-env','w05-dup-hash',now())`, h.EnvID, node2)
	targetsBefore = w05CountTable(t, db, `SELECT count(*) FROM ops_basic_targets`)
	for _, tpl := range []deployapi.TemplateRecord{n2ScriptTpl, n2FileTpl} {
		var st deployapi.StackRecord
		h.API(http.MethodPost, base+"/stacks", stepMap{"templateId": tpl.ID}, http.StatusAccepted, &st)
		fin := w05WaitStack(t, h, base, st.ID, 10*time.Second)
		if fin.Status != execution.StatusFailed {
			t.Fatalf("duplicate active node_agents %s expected failed, got %s", tpl.Name, fin.Status)
		}
	}
	if w05CountTable(t, db, `SELECT count(*) FROM ops_basic_targets`) != targetsBefore {
		t.Fatal("duplicate active node_agents dispatched ops_basic_targets")
	}
	writeFixture(t, h.DB, `DELETE FROM node_agents WHERE id='w05-dup-n2'`)
	writeFixture(t, h.DB, `DELETE FROM env_targets WHERE project_id=$1 AND slug='w05-dup-env'`, h.EnvID)

	// 3C-3. Script risk rules (config_dictionaries.script_risk_patterns) block BOTH hostaction (422) AND script (dispatch fail-closed).
	var riskyScript ops.ScriptRecord
	h.API(http.MethodPost, envBase+"/ops/scripts", stepMap{
		"scriptName":  "w05-risky-script",
		"type":        "shell",
		"content":     "#!/bin/sh\necho W05_FORBIDDEN_DANGER_TOKEN\n",
		"executeUser": execUser,
	}, http.StatusCreated, &riskyScript)
	w05WaitSync(t, db, h.EnvID, []string{node1, node2}, []string{riskyScript.Digest})
	var riskyTpl deployapi.TemplateRecord
	h.API(http.MethodPost, base+"/templates", stepMap{
		"name": "w05-risky-tpl",
		"steps": []stepMap{{
			"key": "k-risk", "name": "高危脚本", "type": "script",
			"config": stepMap{"scriptId": riskyScript.ID, "execUser": execUser, "hosts": []string{node2}},
		}},
	}, http.StatusCreated, &riskyTpl)

	writeFixture(t, db, `INSERT INTO config_dictionaries(id,namespace,parent_code,code,name,value,ext_value1,order_num)
		VALUES('w05-risk-root','platform','0','script_risk_patterns','脚本高危规则','true','true',1),
		      ('w05-risk-rule-1','platform','script_risk_patterns','w05_block_token','禁止高危标记','W05_FORBIDDEN_DANGER_TOKEN','W05_FORBIDDEN_DANGER_TOKEN',10),
		      ('w05-risk-rule-2','platform','script_risk_patterns','w05_block_copy','禁止复制路径','/srv/w05-src','/srv/w05-src',9)`)
	targetsBefore = w05CountTable(t, db, `SELECT count(*) FROM ops_basic_targets`)
	// Host-action matching compiled script content blocked at admission (422).
	stRiskHA, _ := readFieldErrors(t, h.DoRaw(http.MethodPost, base+"/stacks", stepMap{"templateId": n2CopyTpl.ID}, nil))
	if stRiskHA != http.StatusUnprocessableEntity {
		t.Fatalf("script_risk_patterns host-action expected 422, got %d", stRiskHA)
	}
	// script matching risk rule blocked at dispatch (0 ops_basic_targets).
	var riskyStack deployapi.StackRecord
	h.API(http.MethodPost, base+"/stacks", stepMap{"templateId": riskyTpl.ID}, http.StatusAccepted, &riskyStack)
	riskyFinal := w05WaitStack(t, h, base, riskyStack.ID, 10*time.Second)
	if riskyFinal.Status != execution.StatusFailed {
		t.Fatalf("script_risk_patterns script expected failed, got %s", riskyFinal.Status)
	}
	if raw, _ := json.Marshal(riskyFinal); !strings.Contains(string(raw), "风险规则") {
		t.Fatalf("script_risk_patterns script expected Chinese risk rule error, got %s", raw)
	}
	if w05CountTable(t, db, `SELECT count(*) FROM ops_basic_targets`) != targetsBefore {
		t.Fatal("script_risk_patterns dispatched ops_basic_targets")
	}
	writeFixture(t, db, `DELETE FROM config_dictionaries WHERE id IN ('w05-risk-root','w05-risk-rule-1','w05-risk-rule-2')`)

	// 3C-4. Tampered ops_scripts content/sha256 mismatch fails closed in dispatchKernelHostScript with zero ops_basic_targets.
	writeFixture(t, db, `UPDATE ops_scripts SET content='#!/bin/sh\necho TAMPERED\n' WHERE id=$1`, baseScript.ID)
	targetsBefore = w05CountTable(t, db, `SELECT count(*) FROM ops_basic_targets`)
	var tamperScriptStack deployapi.StackRecord
	h.API(http.MethodPost, base+"/stacks", stepMap{"templateId": n2ScriptTpl.ID}, http.StatusAccepted, &tamperScriptStack)
	tamperScriptFinal := w05WaitStack(t, h, base, tamperScriptStack.ID, 10*time.Second)
	if tamperScriptFinal.Status != execution.StatusFailed {
		t.Fatalf("tampered ops_scripts digest expected failed, got %s", tamperScriptFinal.Status)
	}
	if raw, _ := json.Marshal(tamperScriptFinal); !strings.Contains(string(raw), "摘要不一致") {
		t.Fatalf("tampered ops_scripts expected digest mismatch error, got %s", raw)
	}
	if w05CountTable(t, db, `SELECT count(*) FROM ops_basic_targets`) != targetsBefore {
		t.Fatal("tampered ops_scripts dispatched ops_basic_targets")
	}
	t.Log("W05 Part 3C passed: CMDB retired host, duplicate active node_agents, script_risk_patterns, and ops_scripts digest tamper all fail closed across script/sendFile/hostaction with zero ops_basic_targets")
}
