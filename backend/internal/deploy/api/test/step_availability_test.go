package api_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"hiops/internal/app"
	deployapi "hiops/internal/deploy/api"
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/store"
	"hiops/internal/testkit"
	"hiops/internal/testkit/sampleproduct"
)

func writeFixture(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

// registerOnlineNode adds a node that counts as online without a real agent, so
// nothing claims the work these tests admit.
func registerOnlineNode(t *testing.T, h *sampleproduct.ClusterHarness) {
	t.Helper()
	writeFixture(t, h.DB, `INSERT INTO node_agents(id,environment_id,name,address,token_hash,last_seen)
		VALUES('idle-node',$1,'idle-node','192.0.2.90','fixture',now())`, h.EnvID)
}

func markNodesOffline(t *testing.T, h *sampleproduct.ClusterHarness) {
	t.Helper()
	writeFixture(t, h.DB, `UPDATE node_agents SET last_seen=now()-interval '3 minutes' WHERE environment_id=$1`, h.EnvID)
}

// The first step stays pending dispatch. These tests cover admission and cancellation
// through the real kernel without submitting a file, script or container workload.
func deploymentSteps(t *testing.T, db *sql.DB, env string) []deployapi.TemplateStep {
	t.Helper()
	sum, err := testkit.SeedRepositoryFile(t.Context(), db, env, "ready-file", "ready.txt", []byte("private-fixture"), "")
	if err != nil {
		t.Fatal(err)
	}
	return []deployapi.TemplateStep{
		{Key: "start", Type: "startStep", Policy: execution.StepPolicy{StartAfterSeconds: 600}},
		{Key: "file", Type: " sendFile ", Config: map[string]any{"repositoryFileId": "ready-file", "repositoryFileSha256": sum, "targetPath": "/tmp/fixture.txt", "hosts": []string{"sample-node"}, "execUser": "service"}},
		{Key: "wait", Type: "sleepStep"},
		{Key: "run", Type: "script", Config: map[string]any{"scriptContent": "echo ready", "hosts": []string{"sample-node"}, "execUser": "service"}},
		{Key: "container", Type: "containerDeploy", Config: map[string]any{"serviceName": "sample", "manifestRevisionId": "r1"}},
		{Key: "sql", Type: "sqlTool", Config: map[string]any{"connectionRef": "本地测试库", "sqlContent": "SELECT 1"}},
	}
}

func stepLibrary(t *testing.T, h *sampleproduct.ClusterHarness, env string, host, script, cluster bool) map[string]execution.ExecutorDescriptor {
	t.Helper()
	var resp struct {
		Items []execution.ExecutorDescriptor
	}
	h.API(http.MethodGet, "/api/v1/environments/"+env+"/deploy/step-types", nil, http.StatusOK, &resp)
	got := make(map[string]execution.ExecutorDescriptor)
	for _, d := range resp.Items {
		got[d.Type] = d
	}
	channel, registration, k8s := "在线的 hiops-agent", "已登记脚本", "容器集群"
	nodePath := "/console/env/" + env + "/assets/nodes"
	scriptPath := "/console/env/" + env + "/ops/scripts"
	if !host {
		registration, scriptPath = channel, nodePath
	}
	var hasDatabase bool
	if err := h.DB.QueryRow("SELECT EXISTS(SELECT 1 FROM env_database_connections WHERE environment_id=$1)", env).Scan(&hasDatabase); err != nil {
		t.Fatal(err)
	}
	for _, want := range []struct {
		typ             string
		ready           bool
		requires        []string
		reason, fixPath string
	}{
		{"startStep", true, nil, "", ""},
		{"sleepStep", true, nil, "", ""},
		{"sqlTool", hasDatabase, []string{"database_connection"}, "数据库连接", "/console/admin/environments/" + env + "/database-connections"},
		{"sendFile", host, []string{"host_channel"}, channel, nodePath},
		{"script", host && script, []string{"host_channel", "registered_script"}, registration, scriptPath},
		{"containerDeploy", cluster, []string{"k8s_cluster"}, k8s, "/console/admin/environments/" + env + "/k8s"},
	} {
		d, ok := got[want.typ]
		if !ok || d.Available != want.ready || !slices.Equal(d.Requires, want.requires) {
			t.Fatalf("step-types[%s] = %+v, want %+v", want.typ, d, want)
		}
		if want.ready {
			if d.UnavailableReason != "" || d.FixPath != "" {
				t.Fatalf("stale availability in %+v", d)
			}
		} else if !strings.Contains(d.UnavailableReason, want.reason) || d.FixPath != want.fixPath {
			t.Fatalf("missing condition or fix in %+v", d)
		}
	}
	return got
}

// Include execution status changes as well as row counts. The HTTP idempotency
// middleware independently records a response for each new key, including 422.
func deploymentState(t *testing.T, db *sql.DB) string {
	t.Helper()
	var state string
	err := db.QueryRow(`SELECT jsonb_build_array(
		(SELECT count(*) FROM deploy_stacks WHERE family='dp_stack_v1'),
		(SELECT count(*) FROM exec_runs),
		(SELECT count(*) FROM exec_steps),
		(SELECT count(*) FROM exec_targets),
		(SELECT count(*) FROM exec_target_locks),
		(SELECT count(*) FROM exec_attempts),
		(SELECT count(*) FROM exec_events),
		(SELECT count(*) FROM audit_env_events WHERE action LIKE 'deploy.%' OR action LIKE 'execution.%'),
		(SELECT string_agg(status, ',' ORDER BY id) FROM exec_runs),
		(SELECT string_agg(status, ',' ORDER BY id) FROM exec_steps),
		(SELECT string_agg(status, ',' ORDER BY id) FROM exec_targets))::text`).Scan(&state)
	if err != nil {
		t.Fatal(err)
	}
	return state
}

type stepIssue struct {
	field string
	index int
	desc  execution.ExecutorDescriptor
}

func rejectDeployment(t *testing.T, h *sampleproduct.ClusterHarness, db *sql.DB, path string, body any, want ...stepIssue) {
	t.Helper()
	before := deploymentState(t, db)
	resp := h.DoRaw(http.MethodPost, path, body, map[string]string{httpx.IdempotencyKeyHeader: store.UID()})
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if after := deploymentState(t, db); after != before {
		t.Errorf("rejected deployment changed state: %s -> %s", before, after)
	}
	if resp.StatusCode != http.StatusUnprocessableEntity {
		var stack deployapi.StackRecord
		if json.Unmarshal(raw, &stack) == nil && stack.Run != nil {
			for _, step := range stack.Run.Steps {
				var config struct{ EnvID string }
				if step.ExecutorType == "containerDeploy" && json.Unmarshal(step.Input, &config) == nil &&
					config.EnvID != "" && config.EnvID != stack.Run.EnvID {
					t.Errorf("container input environment differs from run environment (step status %s)", step.Status)
				}
			}
		}
		t.Fatalf("POST %s returned %d, want 422", path, resp.StatusCode)
	}
	var failure struct {
		Error struct {
			Code    string
			Details struct{ Fields []httpx.FieldError }
		}
	}
	if err := json.Unmarshal(raw, &failure); err != nil {
		t.Fatal(err)
	}
	fields := failure.Error.Details.Fields
	if failure.Error.Code != httpx.ErrCodeValidationFailed || len(fields) != len(want) || strings.Contains(string(raw), "private-fixture") {
		t.Fatalf("unexpected %s with %d fields, want VALIDATION_FAILED with %d safe fields", failure.Error.Code, len(fields), len(want))
	}
	for i, issue := range want {
		got := fields[i]
		if got.Field != issue.field || !strings.Contains(got.Message, fmt.Sprintf("第 %d 步", issue.index+1)) ||
			!strings.Contains(got.Message, issue.desc.UnavailableReason) || !strings.Contains(got.Message, issue.desc.FixPath) {
			t.Fatalf("field %d = %+v, want %s with %q and %q", i, got, issue.field, issue.desc.UnavailableReason, issue.desc.FixPath)
		}
	}
	t.Logf("HTTP 422 %s, deployment state unchanged", raw)
}

// An enabled but empty integration is not a configured cluster. Only the
// synthetic public metadata is used; these fixtures do not contact a cluster.
func registerAvailabilityCluster(t *testing.T, db *sql.DB, env string) {
	t.Helper()
	writeFixture(t, db, `INSERT INTO env_integrations(scope,kind,config) VALUES($1,'k8s_cluster','{"apiServer":"https://cluster.invalid","namespace":"lab"}')`, env)
}

func registerAvailabilityDatabase(t *testing.T, h *sampleproduct.ClusterHarness, env string) {
	t.Helper()
	h.AllowLocalOutbound()
	h.API("POST", "/api/v1/environments/"+env+"/database-connections", map[string]any{
		"name": "本地测试库", "host": "127.0.0.1", "port": 1, "dbname": "sample", "username": "fixture", "password": store.UID(),
	}, 201, nil)
}

func TestU02AgentHeartbeatPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	registerOnlineNode(t, h)
	stepLibrary(t, h, h.EnvID, true, false, false)
	for _, tc := range []struct{ name, adjust string }{
		{"未来心跳", "last_seen=now()+interval '10 minutes'"},
		{"未完成接入", "last_seen=now(),token_hash=''"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeFixture(t, h.DB, "UPDATE node_agents SET "+tc.adjust+" WHERE environment_id=$1", h.EnvID)
			stepLibrary(t, h, h.EnvID, false, false, false)
		})
	}
	writeFixture(t, h.DB, `UPDATE node_agents SET last_seen=now(),token_hash='fixture',retired_at=now() WHERE environment_id=$1`, h.EnvID)
	stepLibrary(t, h, h.EnvID, false, false, false)
}

func TestU02StackUsesCurrentTemplateAndEnvironmentPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 1)
	registerAvailabilityDatabase(t, h, h.EnvID)
	// Keep the session on the configured environment while requesting the other one.
	registerAvailabilityCluster(t, h.DB, h.EnvID)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/ops/scripts", map[string]string{
		"scriptName": "ready", "type": "shell", "content": "echo ready",
	}, http.StatusCreated, nil)
	stepLibrary(t, h, h.EnvID, true, true, true)
	var other struct{ ID string }
	h.API(http.MethodPost, "/api/v1/system/environments", map[string]string{
		"name": "other-" + store.UID()[:8], "class": "staging", "stageRoot": t.TempDir(),
	}, http.StatusCreated, &other)
	registerAvailabilityDatabase(t, h, other.ID)
	db, err := h.Server.OpenEnvironmentDB(t.Context(), other.ID)
	if err != nil {
		t.Fatal(err)
	}
	base := "/api/v1/environments/" + other.ID + "/deploy"
	steps := deploymentSteps(t, db, other.ID)
	var tpl deployapi.TemplateRecord
	h.API(http.MethodPost, base+"/templates", deployapi.DeployTemplateCreateRequest{
		Name: "本地模板", Version: "1", Steps: steps[:1],
	}, http.StatusCreated, &tpl)
	h.API(http.MethodPut, base+"/templates/"+tpl.ID, deployapi.DeployTemplateUpdateRequest{
		Version: "2", Steps: steps,
	}, http.StatusOK, nil)
	d := stepLibrary(t, h, other.ID, false, false, false)
	rejectDeployment(t, h, db, base+"/stacks", map[string]string{"templateId": tpl.ID},
		stepIssue{"steps[1].type", 1, d["sendFile"]}, stepIssue{"steps[3].type", 3, d["script"]}, stepIssue{"steps[4].type", 4, d["containerDeploy"]})
}

func TestU02RunGroupPrechecksAllMembersPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	registerAvailabilityDatabase(t, h, h.EnvID)
	base := "/api/v1/environments/" + h.EnvID + "/deploy"
	db := h.EnvDB()
	registerOnlineNode(t, h)
	writeFixture(t, db, `INSERT INTO ops_scripts(id,appid,script_name,type,content,sha256,script_status)
		VALUES('another','other','ready','shell','echo ready',repeat('1',64),'approved')`)
	var a, b deployapi.TemplateRecord
	steps := deploymentSteps(t, db, h.EnvID)
	product := slices.Clone(steps[:4])
	product[1] = deployapi.TemplateStep{Key: "gap", Type: "sleepStep"}
	h.API(http.MethodPost, base+"/templates", deployapi.DeployTemplateCreateRequest{
		Name: "版本模板", ReadOnly: true, SourceVersionID: "v1", Steps: product,
	}, http.StatusCreated, &a)
	h.API(http.MethodPost, base+"/templates", deployapi.DeployTemplateCreateRequest{
		Name: "组合成员", Steps: steps,
	}, http.StatusCreated, &b)
	var group deployapi.RunGroupRecord
	h.API(http.MethodPost, base+"/run-groups", deployapi.RunGroupRecord{
		Name: "组合", Members: []deployapi.RunGroupMember{{TemplateID: a.ID}, {TemplateID: b.ID}},
	}, http.StatusCreated, &group)
	d := stepLibrary(t, h, h.EnvID, true, false, false)
	rejectDeployment(t, h, db, base+"/run-groups/"+group.ID+"/execute", nil,
		stepIssue{"members[0].steps[3].type", 3, d["script"]}, stepIssue{"members[1].steps[3].type", 3, d["script"]},
		stepIssue{"members[1].steps[4].type", 4, d["containerDeploy"]})
	rejectDeployment(t, h, db, base+"/stacks", map[string]string{"templateId": a.ID}, stepIssue{"steps[3].type", 3, d["script"]})
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/ops/scripts", map[string]string{
		"scriptName": "current", "type": "shell", "content": "echo ready",
	}, http.StatusCreated, nil)
	registerAvailabilityCluster(t, h.DB, h.EnvID)
	stepLibrary(t, h, h.EnvID, true, true, true)
	h.API(http.MethodPost, base+"/stacks", map[string]string{"templateId": a.ID}, http.StatusAccepted, nil)
	var stack deployapi.StackRecord
	h.API(http.MethodPost, base+"/run-groups/"+group.ID+"/execute", nil, http.StatusAccepted, &stack)
	actions := base + "/stacks/" + stack.ID + "/actions/"
	markNodesOffline(t, h)
	d = stepLibrary(t, h, h.EnvID, false, true, true)
	h.API(http.MethodPost, actions+"cancel", nil, http.StatusOK, nil)
	// A group stack's positions are those of its original flattened execution.
	rejectDeployment(t, h, db, actions+"resume", nil,
		stepIssue{"steps[3].type", 3, d["script"]},
		stepIssue{"steps[5].type", 5, d["sendFile"]}, stepIssue{"steps[7].type", 7, d["script"]})
}

func TestU02RetryUsesExecutionStepsAndLiveConditionsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 1)
	registerAvailabilityDatabase(t, h, h.EnvID)
	env := "/api/v1/environments/" + h.EnvID
	base := env + "/deploy"
	db := h.EnvDB()
	var script struct{ ID string }
	h.API(http.MethodPost, env+"/ops/scripts", map[string]string{
		"scriptName": "ready", "type": "shell", "content": "echo ready",
	}, http.StatusCreated, &script)
	registerAvailabilityCluster(t, h.DB, h.EnvID)
	stepLibrary(t, h, h.EnvID, true, true, true)
	var tpl deployapi.TemplateRecord
	steps := deploymentSteps(t, db, h.EnvID)
	steps[4].Config["envId"] = h.EnvID
	h.API(http.MethodPost, base+"/templates", deployapi.DeployTemplateCreateRequest{
		Name: "原始模板", Version: "1", Steps: steps,
	}, http.StatusCreated, &tpl)
	body := map[string]string{"templateId": tpl.ID}
	var stack deployapi.StackRecord
	key := map[string]string{httpx.IdempotencyKeyHeader: store.UID()}
	resp := h.DoRaw(http.MethodPost, base+"/stacks", body, key)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted || json.NewDecoder(resp.Body).Decode(&stack) != nil || stack.ExecutionRunID == "" {
		t.Fatalf("expected accepted stack, got %d", resp.StatusCode)
	}
	actions := base + "/stacks/" + stack.ID + "/actions/"
	// A newer version of the template has no runtime prerequisites.
	h.API(http.MethodPut, base+"/templates/"+tpl.ID, deployapi.DeployTemplateUpdateRequest{
		Version: "2", Steps: steps[:1],
	}, http.StatusOK, nil)
	h.StopAgent(h.Agents[0])
	markNodesOffline(t, h)
	writeFixture(t, h.DB, `UPDATE env_integrations SET enabled=false WHERE scope=$1 AND kind='k8s_cluster'`, h.EnvID)
	d := stepLibrary(t, h, h.EnvID, false, true, false)
	h.API(http.MethodPost, actions+"cancel", nil, http.StatusOK, nil)
	before := deploymentState(t, db)
	replay := h.DoRaw(http.MethodPost, base+"/stacks", body, key)
	defer replay.Body.Close()
	if replay.StatusCode != http.StatusAccepted || replay.Header.Get(httpx.IdempotencyReplayedHeader) != "true" || deploymentState(t, db) != before {
		t.Fatal("idempotent replay must not start a second execution")
	}
	h.API(http.MethodPost, base+"/stacks", body, http.StatusAccepted, nil)
	h.API(http.MethodPost, actions+"retry", map[string]string{"stepId": "unknown"}, http.StatusConflict, nil)
	// All cancelled descendants of the selected start step are checked.
	rejectDeployment(t, h, db, actions+"retry", map[string]string{"stepId": "start"},
		stepIssue{"steps[1].type", 1, d["sendFile"]}, stepIssue{"steps[3].type", 3, d["script"]},
		stepIssue{"steps[4].type", 4, d["containerDeploy"]})
	writeFixture(t, h.DB, `UPDATE node_agents SET last_seen=now(),disabled_at=now() WHERE environment_id=$1`, h.EnvID)
	stepLibrary(t, h, h.EnvID, false, true, false)
	writeFixture(t, h.DB, `UPDATE node_agents SET disabled_at=NULL,retired_at=now() WHERE environment_id=$1`, h.EnvID)
	stepLibrary(t, h, h.EnvID, false, true, false)
	writeFixture(t, h.DB, `UPDATE node_agents SET retired_at=NULL,last_seen=now() WHERE environment_id=$1`, h.EnvID)
	writeFixture(t, h.DB, `UPDATE env_integrations SET enabled=true WHERE scope=$1 AND kind='k8s_cluster'`, h.EnvID)
	h.API(http.MethodPost, env+"/ops/scripts/"+script.ID+"/actions/revoke", nil, http.StatusOK, nil)
	d = stepLibrary(t, h, h.EnvID, true, false, true)
	rejectDeployment(t, h, db, actions+"resume", nil, stepIssue{"steps[3].type", 3, d["script"]})
	h.API(http.MethodPost, env+"/ops/scripts", map[string]string{
		"scriptName": "restored", "type": "shell", "content": "echo ready",
	}, http.StatusCreated, nil)
	stepLibrary(t, h, h.EnvID, true, true, true)
	var resumed deployapi.StackRecord
	h.API(http.MethodPost, actions+"resume", nil, http.StatusOK, &resumed)
	if resumed.ExecutionRunID != stack.ExecutionRunID || resumed.Status != execution.StatusRunning {
		t.Fatal("resume did not restart the original execution")
	}
}

func TestU02RetryFailedStepPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base := "/api/v1/environments/" + h.EnvID + "/deploy"
	db := h.EnvDB()
	registerOnlineNode(t, h)
	// A valid file request to a missing node fails locally before node I/O.
	var tpl deployapi.TemplateRecord
	h.API(http.MethodPost, base+"/templates", deployapi.DeployTemplateCreateRequest{
		Name: "文件", Steps: deploymentSteps(t, db, h.EnvID)[1:2],
	}, http.StatusCreated, &tpl)
	var stack deployapi.StackRecord
	h.API(http.MethodPost, base+"/stacks", map[string]string{"templateId": tpl.ID}, http.StatusAccepted, &stack)
	if stack.Status != execution.StatusFailed || stack.Run == nil || len(stack.Run.Steps) != 1 {
		t.Fatalf("expected a failed single step, got %s", stack.Status)
	}
	markNodesOffline(t, h)
	d := stepLibrary(t, h, h.EnvID, false, false, false)
	rejectDeployment(t, h, db, base+"/stacks/"+stack.ID+"/actions/retry", map[string]string{"stepId": stack.Run.Steps[0].ID},
		stepIssue{"steps[0].type", 0, d["sendFile"]})

	// A failed target in a step that tolerated the failure has the same
	// runtime requirements. Both retry modes must check them before writing.
	writeFixture(t, h.DB, `UPDATE exec_steps SET status='succeeded_with_warnings' WHERE run_id=$1`, stack.ExecutionRunID)
	writeFixture(t, h.DB, `UPDATE exec_runs SET status='succeeded_with_warnings' WHERE id=$1`, stack.ExecutionRunID)
	// Only an omitted selector denotes a whole-run retry.
	for _, body := range []map[string]string{{}, {"stepId": stack.Run.Steps[0].StepKey}} {
		rejectDeployment(t, h, db, base+"/stacks/"+stack.ID+"/actions/retry", body,
			stepIssue{"steps[0].type", 0, d["sendFile"]})
	}
}

func TestU02ExcludedTemplateTypesPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base := "/api/v1/environments/" + h.EnvID + "/deploy"
	db := h.EnvDB()
	d := stepLibrary(t, h, h.EnvID, false, false, false)
	tpl := deployapi.TemplateRecord{ID: store.UID(), Name: "存量模板", Steps: []deployapi.TemplateStep{{Key: "start", Type: "startStep"}}}
	var issues []stepIssue
	for _, typ := range []string{"common", "fileOps", "userOps", "updateConfig", "sendAPI", "createStack", "installMinion", "app", "releaseInstall", "sendArtifact", "serviceCheck"} {
		if _, exists := d[typ]; exists {
			t.Fatalf("excluded type %s listed", typ)
		}
		i := len(tpl.Steps)
		tpl.Steps = append(tpl.Steps, deployapi.TemplateStep{Type: typ})
		issues = append(issues, stepIssue{fmt.Sprintf("steps[%d].type", i), i, execution.ExecutorDescriptor{UnavailableReason: "替换"}})
	}
	raw, err := json.Marshal(tpl)
	if err != nil {
		t.Fatal(err)
	}
	writeFixture(t, db, `INSERT INTO deploy_templates(family,id,payload) VALUES('dp_appmodel_t',$1,$2)`, tpl.ID, raw)
	rejectDeployment(t, h, db, base+"/stacks", map[string]string{"templateId": tpl.ID}, issues...)

	// Run groups must reject the same unavailable steps once each, too.
	var group deployapi.RunGroupRecord
	h.API(http.MethodPost, base+"/run-groups", deployapi.RunGroupRecord{
		Name: "存量步骤组合", Members: []deployapi.RunGroupMember{{TemplateID: tpl.ID}},
	}, http.StatusCreated, &group)
	for i := range issues {
		issues[i].field = "members[0]." + issues[i].field
	}
	rejectDeployment(t, h, db, base+"/run-groups/"+group.ID+"/execute", nil, issues...)
}

func TestU02ContainerEnvironmentPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base := "/api/v1/environments/" + h.EnvID + "/deploy"
	db := h.EnvDB()
	registerAvailabilityCluster(t, h.DB, h.EnvID)
	var other struct{ ID string }
	h.API(http.MethodPost, "/api/v1/system/environments", map[string]string{
		"name": "other-" + store.UID()[:8], "class": "staging", "stageRoot": t.TempDir(),
	}, http.StatusCreated, &other)
	steps := []deployapi.TemplateStep{
		{Key: "start", Type: "startStep", Policy: execution.StepPolicy{StartAfterSeconds: 600}},
		{Key: "container", Type: "containerDeploy", Config: map[string]any{"serviceName": "sample", "manifestRevisionId": "r1"}},
	}
	var tpl deployapi.TemplateRecord
	h.API(http.MethodPost, base+"/templates", deployapi.DeployTemplateCreateRequest{Name: "容器", Steps: steps}, http.StatusCreated, &tpl)
	body := map[string]string{"templateId": tpl.ID}
	var stack deployapi.StackRecord
	h.API(http.MethodPost, base+"/stacks", body, http.StatusAccepted, &stack)
	h.API(http.MethodPost, base+"/stacks/"+stack.ID+"/actions/cancel", nil, http.StatusOK, nil)
	steps[1].Config["envId"] = other.ID
	// Update only the steps. Sending a zero-value TemplateRecord would set
	// version to an explicit empty string, which is not a valid version.
	h.API(http.MethodPut, base+"/templates/"+tpl.ID, map[string]any{"steps": steps}, http.StatusOK, nil)
	mismatch := stepIssue{"steps[1].config.envId", 1, execution.ExecutorDescriptor{UnavailableReason: "当前环境"}}
	rejectDeployment(t, h, db, base+"/stacks", body, mismatch)
	var group deployapi.RunGroupRecord
	h.API(http.MethodPost, base+"/run-groups", deployapi.RunGroupRecord{
		Name: "组合", Members: []deployapi.RunGroupMember{{TemplateID: tpl.ID}},
	}, http.StatusCreated, &group)
	rejectDeployment(t, h, db, base+"/run-groups/"+group.ID+"/execute", nil,
		stepIssue{"members[0].steps[1].config.envId", 1, mismatch.desc})
	// Simulate a pre-existing run carrying an explicit, conflicting environment.
	writeFixture(t, h.DB, `UPDATE exec_steps SET input_json=jsonb_set(input_json,'{envId}',to_jsonb($2::text))
		WHERE run_id=$1 AND executor_type='containerDeploy'`, stack.ExecutionRunID, other.ID)
	rejectDeployment(t, h, db, base+"/stacks/"+stack.ID+"/actions/resume", nil, mismatch)
}

// An enabled but incomplete environment integration must not bypass U02.
// Missing local prerequisites for a supported type do not retire the type.
func TestG02ConditionalChecksPostgres(t *testing.T) {
	dsn := os.Getenv("HIOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set HIOPS_TEST_DATABASE_URL")
	}
	db := testkit.FreshDB(t, dsn)
	opts := app.Options{EnvironmentDSN: dsn, AdminPassword: "Isolated-Checks!28"}
	opts.Delivery.CredentialKey = strings.Repeat("67", 32)
	srv, err := app.New(t.Context(), db, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	env, err := srv.OpenEnvironmentDB(t.Context(), "main")
	if err != nil {
		t.Fatal(err)
	}
	handler := srv.Handler(nil)
	var cookie *http.Cookie
	request := func(method, path string, body any, want int) []byte {
		t.Helper()
		data, _ := json.Marshal(body)
		req := httptest.NewRequest(method, "/api/v1/"+path, bytes.NewReader(data))
		if cookie != nil {
			req.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s %s returned %d, want %d", method, path, w.Code, want)
		}
		if cookie == nil {
			cookie = w.Result().Cookies()[0]
		}
		return w.Body.Bytes()
	}
	request("POST", "login", map[string]string{"username": "admin", "password": opts.AdminPassword}, 200)
	const root = "environments/main/"
	const base = root + "deploy/"
	writeFixture(t, db, `INSERT INTO env_integrations(scope,kind) VALUES('main','k8s_cluster')`)
	for _, tc := range []struct {
		enabled bool
		config  string
		ready   bool
	}{
		{true, `{"apiServer":"https://cluster.invalid"}`, true},
		{false, `{"apiServer":"https://cluster.invalid"}`, false},
		{true, `{"apiServer":"   "}`, false},
		{true, `{}`, false},
	} {
		writeFixture(t, db, `UPDATE env_integrations SET enabled=$1,config=$2 WHERE scope='main' AND kind='k8s_cluster'`, tc.enabled, tc.config)
		var status struct{ Configured bool }
		if json.Unmarshal(request("GET", root+"integrations/k8s_cluster", nil, 200), &status) != nil || status.Configured != tc.ready {
			t.Fatal("integration state")
		}
		var lib struct {
			Items []execution.ExecutorDescriptor
		}
		data := request("GET", base+"step-types", nil, 200)
		if json.Unmarshal(data, &lib) != nil || bytes.Contains(data, []byte("cluster.invalid")) {
			t.Fatal("step metadata")
		}
		found := false
		for _, d := range lib.Items {
			switch d.Type {
			case "sendAPI", "updateConfig":
				t.Fatal("conditional type listed without prerequisites")
			case "containerDeploy":
				found = true
				if d.Available != status.Configured || !d.Available && (d.UnavailableReason == "" || d.FixPath != "/console/admin/environments/main/k8s") {
					t.Fatal("cluster not aligned with environment")
				}
			}
		}
		if !found {
			t.Fatal("missing container step")
		}
	}
	// The stored unsupported type stays blocked even when marked disabled.
	writeFixture(t, env, `INSERT INTO deploy_templates(family,id,payload) VALUES('dp_appmodel_t','g02',
 '{"amName":"旧模板","amVersion":"1.0","steps":[
 {"stepType":"containerDeploy","stepName":"容器","serviceName":"demo","manifestRevisionId":"r1"},
 {"stepType":"sendAPI","stepName":"调用"},
 {"stepType":"updateConfig","stepName":"配置"},
 {"stepType":"containerDeploy","stepName":"跳过","disable":true},
 {"stepType":"common","stepName":"停用","disable":true}]}')`)
	body := map[string]string{"templateId": "g02"}
	var group deployapi.RunGroupRecord
	if json.Unmarshal(request("POST", base+"run-groups", map[string]any{"name": "步骤条件", "members": []any{body}}, 201), &group) != nil || group.ID == "" {
		t.Fatal("group")
	}
	for _, tt := range []struct {
		url, pre string
		body     any
	}{{"stacks", "", body}, {"run-groups/" + group.ID + "/execute", "members[0].", map[string]any{}}} {
		before := deploymentState(t, env)
		raw := request("POST", base+tt.url, tt.body, 422)
		var rejected struct {
			Error struct {
				Code    string
				Details struct{ Fields []httpx.FieldError }
			}
		}
		if json.Unmarshal(raw, &rejected) != nil || rejected.Error.Code != "VALIDATION_FAILED" || len(rejected.Error.Details.Fields) != 4 || deploymentState(t, env) != before {
			t.Fatal("admission state or errors")
		}
		for j, idx := range []int{0, 1, 2, 4} {
			v := rejected.Error.Details.Fields[j]
			if v.Field != fmt.Sprintf("%ssteps[%d].type", tt.pre, idx) || !strings.Contains(v.Message, []string{"容器集群", "接口调用规则", "普通配置项", "停用"}[j]) {
				t.Fatal("step reason", v)
			}
		}
	}
}
