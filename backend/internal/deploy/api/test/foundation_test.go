package api_test

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/deploy/api"
	"hiops/internal/deploy/foundation"
	"hiops/internal/execution"
	"hiops/internal/ops"
	"hiops/internal/testkit/sampleproduct"
)

func softwareAccount(t *testing.T, h *sampleproduct.ClusterHarness) string {
	t.Helper()
	user := sampleproduct.CurrentOSUser(t)
	h.API("POST", "/api/v1/environments/"+h.EnvID+"/ops/accounts", stepMap{"name": "software", "username": user}, 201, nil)
	return user
}

func waitForSoftware(t *testing.T, h *sampleproduct.ClusterHarness, ids ...string) {
	t.Helper()
	for _, id := range ids {
		deadline := time.Now().Add(25 * time.Second)
		for {
			var check ops.ScriptPrecheckResult
			h.API("POST", "/api/v1/environments/"+h.EnvID+"/ops/scripts/precheck", stepMap{"scriptId": id, "targetHosts": h.AgentNames()}, 200, &check)
			if check.Ready {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("node did not sync %s: %s", id, check.Reason)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
}

func softwareCatalog(h *sampleproduct.ClusterHarness) foundation.FoundationCatalog {
	var c foundation.FoundationCatalog
	h.API("GET", configURL(h)+"/foundations", nil, 200, &c)
	return c
}

func TestFoundationPresetPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	path := configURL(h) + "/foundations"
	c := softwareCatalog(h)
	if len(c.Presets) == 0 || c.Presets[0].Code != "redis-local-7.4" || len(c.Plans) != 0 || len(c.Instances) != 0 {
		t.Fatal("initial catalog")
	}
	in := foundation.FoundationSetup{Preset: c.Presets[0].Code, ExecuteUser: "not-registered"}
	h.API("POST", path, in, 422, nil)
	var count int
	if err := h.DB.QueryRow("SELECT count(*) FROM ops_scripts WHERE environment_id=$1 AND script_name LIKE 'hiops.redis%'", h.EnvID).Scan(&count); err != nil || count != 0 {
		t.Fatal("failed setup leaked registrations")
	}
	in.ExecuteUser = softwareAccount(t, h)
	var plan foundation.FoundationPlan
	h.API("POST", path, in, 201, &plan)
	if !plan.Available || !plan.LocalOnly || plan.InstallRevision == plan.CheckRevision || !slices.Equal(plan.Outputs, []string{"REDIS_HOST", "REDIS_PORT"}) || len(plan.InstallInputs) != 2 || plan.InstallUser != in.ExecuteUser {
		t.Fatalf("invalid preset: %+v", plan)
	}
	base := configURL(h)
	target := base + "/templates/" + plan.ID
	h.API("GET", target, nil, 404, nil)
	h.API("GET", target+"/versions", nil, 404, nil)
	pinned := "?version=" + plan.Version + "&revision=" + plan.InstallRevision
	var snap api.TemplateRecord
	h.API("GET", target+pinned, nil, 200, &snap)
	if !snap.Foundation || len(snap.Steps) != 2 {
		t.Fatal("invalid pinned foundation revision")
	}
	h.API("POST", target+"/save-as"+pinned, stepMap{}, 404, nil)
	h.API("GET", target+"/export"+pinned, nil, 404, nil)
	h.API("POST", base+"/stacks", stepMap{"name": "invalid", "templateId": plan.ID, "templateVersion": plan.Version, "templateRevision": plan.InstallRevision}, 404, nil)
	h.API("POST", path, in, 422, nil)
	h.API("GET", "/api/v1/environments/main/deploy/foundations", nil, 200, &c)
	if len(c.Plans) != 0 {
		t.Fatal("cross-environment plan")
	}
	start := foundation.FoundationStart{PlanID: plan.ID, Action: foundation.Install, Name: "first", Host: "absent"}
	h.API("POST", "/api/v1/environments/main/deploy/foundations/instances", start, 404, nil)
	h.API("POST", path+"/instances", start, 422, nil)
	start.Parameters = map[string]string{"INSTANCE_ID": "caller"}
	h.API("POST", path+"/instances", start, 422, nil)
	h.API("DELETE", path+"/"+plan.ID, nil, 200, nil)
	h.API("POST", path, in, 201, nil)
	if err := h.DB.QueryRow("SELECT count(*) FROM ops_scripts WHERE environment_id=$1 AND script_name LIKE 'hiops.redis%'", h.EnvID).Scan(&count); err != nil || count != 2 {
		t.Fatal("duplicate registration")
	}
}

func TestFoundationRealAgentPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 1)
	path := configURL(h) + "/foundations"
	user := softwareAccount(t, h)
	script := func(name, content string) ops.ScriptSummary {
		var row ops.ScriptSummary
		h.API("POST", "/api/v1/environments/"+h.EnvID+"/ops/scripts", stepMap{
			"scriptName": name, "type": "shell", "uploadId": h.UploadScript(content), "executeUser": user,
			"paramRules": map[string]string{"SERVICE_PORT_BASE": "[0-9]{4,5}"},
		}, 201, &row)
		return row
	}
	install := script("setup", `echo setup
exit 2`)
	check := script("ready", `test "$SERVICE_PORT_BASE" = 19090`)
	in := foundation.FoundationSetup{Name: "Sample MQ", Version: "1.0", InstallScriptID: install.ID, InstallRevision: install.Revision, CheckScriptID: check.ID, CheckRevision: check.Revision, Outputs: []string{"SERVICE_PORT_BASE"}}
	var plan foundation.FoundationPlan
	h.API("POST", path, in, 201, &plan)
	waitForSoftware(t, h, install.ID, check.ID)
	start := foundation.FoundationStart{PlanID: plan.ID, Action: foundation.Existing, Name: "shared", Host: h.AgentNames()[0], Parameters: map[string]string{"SERVICE_PORT_BASE": "19090"}}
	url := path + "/" + plan.ID + "/readiness?host="
	for _, action := range []string{foundation.Install, foundation.Existing, foundation.Recheck} {
		var status foundation.FoundationReadiness
		h.API("GET", url+start.Host+"&action="+action, nil, 200, &status)
		if !status.Ready || status.Reason != "" {
			t.Fatalf("%s: %+v", action, status)
		}
	}
	var absent foundation.FoundationReadiness
	h.API("GET", url+"missing-node&action=install", nil, 200, &absent)
	if absent.Ready || absent.Reason == "" {
		t.Fatal("missing node should not be ready")
	}
	h.API("GET", url+start.Host+"&action=invalid", nil, 422, nil)
	h.API("GET", url+start.Host+"&action=install&action=existing", nil, 400, nil)
	t.Run("partial synchronization", func(t *testing.T) {
		// Keep only the check script in this transaction. No agent state is committed.
		tx, err := h.DB.BeginTx(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if _, err = tx.ExecContext(t.Context(), `UPDATE ops_node_script_sync SET synced_digests=jsonb_build_array($3::text) WHERE environment_id=$1 AND node_name=$2`, h.EnvID, start.Host, check.Digest); err != nil {
			t.Fatal(err)
		}
		for _, action := range []string{foundation.Install, foundation.Existing, foundation.Recheck} {
			view, err := foundation.Readiness(t.Context(), tx, h.EnvID, plan.ID, start.Host, action)
			if err != nil || view.Ready != (action != foundation.Install) || view.Ready != (view.Reason == "") {
				t.Fatalf("%s: %+v %v", action, view, err)
			}
		}
	})
	if got := softwareCatalog(h); len(got.Instances) != 0 {
		t.Fatal("readiness must not launch a stack")
	}
	var stack api.StackRecord
	h.API("POST", path+"/instances", start, 202, &stack)
	run := h.WaitJob(stack.ExecutionRunID)
	if run.Status != execution.StatusSucceeded || len(run.Steps) != 1 || run.Steps[0].StepKey != "check" {
		t.Fatalf("unexpected readiness run %s: %+v", run.Status, run.Steps)
	}
	got := softwareCatalog(h)
	if len(got.Instances) != 1 || got.Instances[0].CheckedAt == "" || got.Instances[0].Values["SERVICE_PORT_BASE"] != "19090" {
		t.Fatalf("not verified: %+v", got.Instances)
	}
	conflict := func(method, route string, body any, want string) {
		t.Helper()
		var result apiErrorEnvelope
		h.API(method, route, body, 409, &result)
		if result.Error.Code != "CONFLICT" || result.Error.Message != want {
			t.Fatalf("%s %s: got %s %q, want CONFLICT %q", method, route, result.Error.Code, result.Error.Message, want)
		}
	}
	conflict("DELETE", path+"/"+plan.ID, nil, "请先核对并移出该方案的在用实例")
	start.Name = "alias"
	conflict("POST", path+"/instances", start, "实例名称或连接目标已登记，请复用原实例，或先核对原记录")
	checkAgain := foundation.FoundationStart{PlanID: plan.ID, Action: foundation.Recheck, PreviousStackID: stack.ID}
	var next api.StackRecord
	h.API("POST", path+"/instances", checkAgain, 202, &next)
	if again := h.WaitJob(next.ExecutionRunID); again.Status != execution.StatusSucceeded || len(again.Steps) != 1 {
		t.Fatal("recheck")
	}
	conflict("POST", path+"/instances", checkAgain, "方案、脚本或检查记录已变化，请刷新后重新核对")
	conflict("DELETE", path+"/instances/"+stack.ID, nil, "方案、脚本或检查记录已变化，请刷新后重新核对")
	pv := softwareProduct(t, h)
	siteURL := "/api/v1/environments/" + h.EnvID + "/site/plan"
	var view site.SitePlanView
	h.API("GET", siteURL+"?product="+pv.Product+"&versionId="+pv.ID, nil, 200, &view)
	if len(view.Foundations) != 1 || view.Foundations[0].StackID != next.ID || view.Foundations[0].Service != "" {
		t.Fatalf("invalid suggestions: %+v", view.Foundations)
	}
	use := site.SavePlanRequest{Product: pv.Product, VersionID: pv.ID, Foundation: &site.FoundationChoice{StackID: stack.ID}}
	h.API("PUT", siteURL, use, 409, nil)
	use.Foundation.StackID = next.ID
	h.API("PUT", "/api/v1/environments/main/site/plan", use, 409, nil)
	var saved site.SitePlanView
	h.API("PUT", siteURL, use, 200, &saved)
	if len(saved.Foundations) != 0 || len(saved.Parameters) != 1 || saved.Parameters[0].Value != "19090" || saved.Parameters[0].FoundationStackID != next.ID {
		t.Fatal("copy or source missing")
	}
	h.API("PUT", siteURL, use, 409, nil)
	checkAgain.PreviousStackID = next.ID
	var last api.StackRecord
	h.API("POST", path+"/instances", checkAgain, 202, &last)
	if result := h.WaitJob(last.ExecutionRunID); result.Status != execution.StatusSucceeded {
		t.Fatal("recheck after adoption")
	}
	if row := softwareCatalog(h).Instances[0]; row.StackID != last.ID || len(row.Uses) != 1 || row.Uses[0].Product != pv.Product {
		t.Fatal("recheck broke provenance")
	}
	manual := site.SavePlanRequest{Product: pv.Product, VersionID: pv.ID, Parameters: []site.ParamValueInput{{Scope: "environment", Key: "SERVICE_PORT_BASE", Value: "19091"}}}
	var edited site.SitePlanView
	h.API("PUT", siteURL, manual, 200, &edited)
	if len(edited.Parameters) != 1 || edited.Parameters[0].FoundationStackID != "" || len(softwareCatalog(h).Instances[0].Uses) != 0 {
		t.Fatal("manual override retained old source")
	}
	h.API("DELETE", path+"/instances/"+last.ID, nil, 200, nil)
	h.API("GET", configURL(h)+"/stacks/"+stack.ID, nil, 200, nil)
	h.API("DELETE", path+"/"+plan.ID, nil, 200, nil)
	if list := softwareCatalog(h); len(list.Plans)+len(list.Instances) != 0 {
		t.Fatal("archived catalog")
	}
}

func softwareProduct(t *testing.T, h *sampleproduct.ClusterHarness) version.ProductVersion {
	t.Helper()
	kit, err := sampleproduct.BuildVersion(h.KitRoot, "1.1.0", sampleproduct.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	kit.ManifestV2.Parameters = append(kit.ManifestV2.Parameters,
		version.ParamDefinition{Key: "REDIS_HOST", Type: "string", Scope: "service", Service: "order-api"},
		version.ParamDefinition{Key: "REDIS_PORT", Type: "port", Scope: "service", Service: "order-api"})
	raw, err := json.Marshal(kit.ManifestV2)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(kit.ManifestV2Path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	var pv version.ProductVersion
	h.API("POST", "/api/v1/system/product-versions/import", stepMap{"sourcePath": "1.1.0/" + sampleproduct.ProductCode + "/manifest-v2.json"}, 201, &pv)
	return pv
}

func verifyLocalSoftware(t *testing.T, h *sampleproduct.ClusterHarness, stack, port string) version.ProductVersion {
	t.Helper()
	pv := softwareProduct(t, h)
	prefix := "/api/v1/environments/" + h.EnvID + "/site"
	path := prefix + "/plan"
	host := h.AgentNames()[0]
	bind := func(target string) site.SitePlanView {
		t.Helper()
		var view site.SitePlanView
		h.API("PUT", path, site.SavePlanRequest{Product: pv.Product, VersionID: pv.ID, Bindings: []site.ServiceBinding{{ServiceName: "order-api", TargetKind: "host", Hosts: []string{target}, Replicas: 1}}}, 200, &view)
		return view
	}
	use := site.SavePlanRequest{Product: pv.Product, VersionID: pv.ID, Foundation: &site.FoundationChoice{Service: "order-api", StackID: stack}}
	h.API("PUT", path, use, 409, nil)
	if len(bind("other").Foundations) != 0 {
		t.Fatal("loopback suggested on another host")
	}
	h.API("PUT", path, use, 409, nil)
	view := bind(host)
	if len(view.Foundations) != 1 || view.Foundations[0].FoundationChoice != *use.Foundation || view.Foundations[0].Values["REDIS_PORT"] != port {
		t.Fatalf("invalid same-node suggestion: %+v", view.Foundations)
	}
	use.Parameters = []site.ParamValueInput{{Scope: "service", Service: "order-api", Key: "REDIS_PORT", Value: "6378"}}
	h.API("PUT", path, use, 422, nil)
	use.Parameters = nil
	var saved site.SitePlanView
	h.API("PUT", path, use, 200, &saved)
	if len(saved.Foundations) != 0 || len(saved.Parameters) != 2 {
		t.Fatal("expected two adopted parameters")
	}
	for _, p := range saved.Parameters {
		if p.FoundationStackID != stack || p.FoundationHost != host || p.Value != view.Foundations[0].Values[p.Key] {
			t.Fatal("incorrect parameter source")
		}
	}
	uses := softwareCatalog(h).Instances[0].Uses
	if len(uses) != 1 || uses[0].Product != pv.Product || uses[0].Service != "order-api" || !slices.Equal(uses[0].Keys, []string{"REDIS_HOST", "REDIS_PORT"}) {
		t.Fatal("adoption missing", uses)
	}
	moved := bind("other")
	if !strings.Contains(strings.Join(moved.ValidationErrors, ","), "仅适用于主机") {
		t.Fatal("missing warning after moving host")
	}
	var report site.PrecheckRun
	h.API("POST", prefix+"/prechecks", site.RunPrecheckRequest{VersionID: pv.ID}, 201, &report)
	if !slices.ContainsFunc(report.Items, func(item site.PrecheckItem) bool {
		return item.Category == "params_valid" && item.Status == "failed" && strings.Contains(item.Message, "仅适用于主机")
	}) {
		t.Fatal("local address escaped precheck")
	}
	if again := bind(host); strings.Contains(strings.Join(again.ValidationErrors, ","), "仅适用于主机") {
		t.Fatal("restored host")
	}
	t.Log("copied a checked host and port to the same host service. Rejected different host and mixed inputs. Moving service failed precheck.")
	return pv
}

// CI uses a real node and a small deterministic pair of scripts, with no Docker socket on the node.
func saveSoftwareScript(h *sampleproduct.ClusterHarness, name, body string, rules map[string]string) ops.ScriptSummary {
	var row ops.ScriptSummary
	h.API("POST", "/api/v1/environments/"+h.EnvID+"/ops/scripts", stepMap{"scriptName": name, "uploadId": h.UploadScript(body), "type": "shell", "paramRules": rules}, 201, &row)
	return row
}

func TestFoundationLocalProductPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 1)
	user := softwareAccount(t, h)
	base := configURL(h)
	path := base + "/foundations"
	setup := saveSoftwareScript(h, "install-cache", `test "$HIOPS_ACTION" = install && test "$REDIS_PORT" -gt 1024`,
		map[string]string{"HIOPS_ACTION": "install", "REDIS_PORT": "[0-9]{4}"})
	check := saveSoftwareScript(h, "verify-cache", `test "$HIOPS_ACTION" = check && test -n "$HIOPS_HOST" && test "$REDIS_PORT" = 6379 && test "$REDIS_HOST" = 127.0.0.1`,
		map[string]string{"HIOPS_ACTION": "check", "HIOPS_HOST": ".+", "REDIS_PORT": "[0-9]{4}", "REDIS_HOST": "[0-9.]+"})
	in := foundation.FoundationSetup{ExecuteUser: user, Name: "cache", Version: "1.0", InstallScriptID: setup.ID, InstallRevision: setup.Revision,
		CheckScriptID: check.ID, CheckRevision: check.Revision, Outputs: []string{"UNVERIFIED"}, LocalOnly: true}
	h.API("POST", path, in, 422, nil)
	in.Outputs = []string{"HIOPS_HOST"}
	h.API("POST", path, in, 422, nil)
	in.Outputs = []string{"REDIS_PORT", "REDIS_HOST"}
	var plan foundation.FoundationPlan
	h.API("POST", path, in, 201, &plan)
	if len(plan.InstallInputs) != 2 || len(plan.CheckInputs) != 2 {
		t.Fatal("platform variables exposed as inputs")
	}
	var list api.DeployTemplateList
	h.API("GET", base+"/templates", nil, 200, &list)
	for _, item := range list.Items {
		if item.ID == plan.ID {
			t.Fatal("software duplicated in template library")
		}
	}
	waitForSoftware(t, h, setup.ID, check.ID)
	start := foundation.FoundationStart{PlanID: plan.ID, Action: foundation.Install, Name: "node-cache", Host: h.AgentNames()[0], Parameters: map[string]string{"REDIS_HOST": "127.0.0.1", "REDIS_PORT": "6379"}}
	var stack api.StackRecord
	h.API("POST", path+"/instances", start, 202, &stack)
	run := h.WaitJob(stack.ExecutionRunID)
	if run.Status != execution.StatusSucceeded || len(run.Steps) != 2 || run.Steps[0].StepKey != "install" || run.Steps[1].StepKey != "check" {
		t.Fatalf("install: %s", run.Status)
	}
	pv := verifyLocalSoftware(t, h, stack.ID, "6379")
	start.Name = "check-fails"
	start.Parameters["REDIS_PORT"] = "6380"
	var failed api.StackRecord
	h.API("POST", path+"/instances", start, 202, &failed)
	if result := h.WaitJob(failed.ExecutionRunID); result.Status != execution.StatusFailed {
		t.Fatal(result.Status)
	}
	c := softwareCatalog(h)
	if len(c.Instances) != 2 || c.Instances[0].Reason == "" || len(c.Instances[0].Values) != 0 {
		t.Fatal("failed execution published values")
	}
	h.API("DELETE", path+"/instances/"+failed.ID, nil, 200, nil)
	h.API("POST", base+"/stacks/"+failed.ID+"/actions/retry", stepMap{}, 409, nil)
	var history api.StackRecord
	h.API("GET", base+"/stacks/"+failed.ID, nil, 200, &history)
	if history.CanRetry || history.FoundationState != "history" || failed.FoundationState != "current" {
		t.Fatal("stale stack actions")
	}
	var records api.DeploymentPage
	h.API("GET", base+"/records", nil, 200, &records)
	if len(records.Items) != 2 || records.Items[0].ID != failed.ID || records.Items[0].CanRetry || records.Items[0].FoundationState != "history" || records.Items[1].FoundationState != "current" {
		t.Fatal("unexpected record actions", records.Items)
	}
	writeFixture(t, h.DB, `UPDATE ops_scripts SET registry_revision=registry_revision+1 WHERE environment_id=$1 AND id=$2`, h.EnvID, check.ID)
	c = softwareCatalog(h)
	if c.Plans[0].Available || c.Instances[0].CheckedAt != "" || c.Instances[0].Reason == "" || len(c.Instances[0].Values) != 0 {
		t.Fatal("obsolete script accepted")
	}
	h.API("POST", path+"/instances", foundation.FoundationStart{Action: foundation.Recheck, PlanID: plan.ID, PreviousStackID: stack.ID}, 409, nil)
	host := h.AgentNames()[0]
	path = "/api/v1/environments/" + h.EnvID + "/site/plan"
	writeFixture(t, h.DB, `UPDATE node_agents SET name=name||'~old',disabled_at=now() WHERE environment_id=$1 AND name=$2`, h.EnvID, host)
	writeFixture(t, h.DB, `INSERT INTO node_agents(id,environment_id,name,address,token_hash,last_seen) VALUES('replacement',$1,$2,'192.0.2.222','replacement',now())`, h.EnvID, host)
	var replaced site.SitePlanView
	h.API("GET", path+"?product="+pv.Product+"&versionId="+pv.ID, nil, 200, &replaced)
	if !strings.Contains(strings.Join(replaced.ValidationErrors, ","), "仅适用于原节点") {
		t.Fatal("same name on another node lost source")
	}
}

// 同一共享地址不能因换检查节点、并行操作或重命名而重复登记。
func TestFoundationSharedPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 2)
	path := configURL(h) + "/foundations"
	user := softwareAccount(t, h)
	setup := saveSoftwareScript(h, "mq-setup", "exit 2", map[string]string{"COMPASS": ".*"})
	check := saveSoftwareScript(h, "mq-ready", `test "$MQ_HOST" = redis.example.test`, map[string]string{"MQ_HOST": ".+"})
	in := foundation.FoundationSetup{Name: "MQ", Version: "1", ExecuteUser: user, InstallScriptID: setup.ID, InstallRevision: setup.Revision, CheckScriptID: check.ID, CheckRevision: check.Revision, Outputs: []string{"MQ_HOST"}}
	var plan foundation.FoundationPlan
	h.API("POST", path, in, 201, &plan)
	waitForSoftware(t, h, check.ID)
	start := foundation.FoundationStart{PlanID: plan.ID, Action: foundation.Existing, Name: "mq", Host: h.AgentNames()[0], Parameters: map[string]string{}}
	for _, value := range []string{"localhost:6379", "LOCALHOST.", "127.0.0.1", "::1", "[::1]:6379", "0.0.0.0", "redis://127.0.0.42:6379/1", "redis://user@example.test:6379"} {
		start.Parameters["MQ_HOST"] = value
		h.API("POST", path+"/instances", start, 422, nil)
	}
	if len(softwareCatalog(h).Instances) != 0 {
		t.Fatal("invalid targets left an instance")
	}
	start.Parameters["MQ_HOST"] = "redis.example.test"
	codes := make([]int, 2)
	var group sync.WaitGroup
	for i, node := range h.AgentNames() {
		duplicate := start
		duplicate.Host = node
		duplicate.Name += "-" + node
		group.Go(func() {
			response := h.DoRaw("POST", path+"/instances", duplicate, nil)
			response.Body.Close()
			codes[i] = response.StatusCode
		})
	}
	group.Wait()
	slices.Sort(codes)
	if !slices.Equal(codes, []int{202, 409}) {
		t.Fatal(codes)
	}
	list := softwareCatalog(h)
	if len(list.Instances) != 1 {
		t.Fatal("duplicate endpoint")
	}
	only := list.Instances[0].StackID
	var actual api.StackRecord
	h.API("GET", configURL(h)+"/stacks/"+only, nil, 200, &actual)
	if run := h.WaitJob(actual.ExecutionRunID); run.Status != execution.StatusSucceeded {
		t.Fatal(run.Status)
	}
	if softwareCatalog(h).Instances[0].CheckedAt == "" {
		t.Fatal("unverified")
	}
	// 模拟回执丢失。执行状态本身不能替代检查回执。
	writeFixture(t, h.DB, `UPDATE ops_job_targets SET receipt=NULL WHERE environment_id=$1 AND job IN (SELECT id FROM ops_jobs WHERE environment_id=$1 AND run_id=$2)`, h.EnvID, actual.ExecutionRunID)
	if row := softwareCatalog(h).Instances[0]; row.CheckedAt != "" || len(row.Values) != 0 || row.Reason == "" {
		t.Fatal("receipt missing")
	}
}
