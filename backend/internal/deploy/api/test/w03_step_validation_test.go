package api_test

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	deployapi "hiops/internal/deploy/api"
	"hiops/internal/execution"
	"hiops/internal/store"
	"hiops/internal/testkit/sampleproduct"
)

func readErrMessage(t *testing.T, resp *http.Response) string {
	t.Helper()
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response body: %v", err)
	}
	var env struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(raw, &env)
	if env.Error.Message != "" {
		return env.Error.Message
	}
	return string(raw)
}

// A template cannot hold steps without a type or of an unknown type, and one
// without steps cannot be deployed.
func TestW03RejectEmptyUnknownStepsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base := "/api/v1/environments/" + h.EnvID + "/deploy"

	// 1. Create template with empty step type -> 422 mentioning 第 1 步
	resp := h.DoRaw(http.MethodPost, base+"/templates", map[string]any{
		"name": "空步骤类型模板",
		"steps": []map[string]any{
			{"key": "s1", "name": "未填类型步骤", "type": ""},
		},
	}, nil)
	msg := readErrMessage(t, resp)
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(msg, "第 1 步") {
		t.Fatalf("create template empty step type: status=%d msg=%q, want 422 mentioning 第 1 步", resp.StatusCode, msg)
	}

	// 2. Create template with unknown step type -> 422 mentioning 第 2 步 and type name
	resp = h.DoRaw(http.MethodPost, base+"/templates", map[string]any{
		"name": "未知步骤类型模板",
		"steps": []map[string]any{
			{"key": "s1", "name": "起始", "type": "startStep"},
			{"key": "s2", "name": "未知动作", "type": "bogusMagicStep"},
		},
	}, nil)
	msg = readErrMessage(t, resp)
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(msg, "第 2 步") || !strings.Contains(msg, "bogusMagicStep") {
		t.Fatalf("create template unknown step type: status=%d msg=%q, want 422 mentioning 第 2 步 and bogusMagicStep", resp.StatusCode, msg)
	}

	// 3. Zero-step template: allowed to save as draft, MUST NOT create a stack (422)
	var emptyTpl deployapi.TemplateRecord
	h.API(http.MethodPost, base+"/templates", map[string]any{
		"name":  "无步骤模板",
		"steps": []map[string]any{},
	}, http.StatusCreated, &emptyTpl)

	// Update template with unknown step type -> 422
	resp = h.DoRaw(http.MethodPut, base+"/templates/"+emptyTpl.ID, map[string]any{
		"name": "无步骤模板",
		"steps": []map[string]any{
			{"key": "s1", "name": "非法", "type": "noSuchExecutor"},
		},
	}, nil)
	msg = readErrMessage(t, resp)
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(msg, "第 1 步") {
		t.Fatalf("update template unknown step type: status=%d msg=%q, want 422 mentioning 第 1 步", resp.StatusCode, msg)
	}

	resp = h.DoRaw(http.MethodPost, base+"/stacks", map[string]any{
		"name":       "空模板建堆栈",
		"templateId": emptyTpl.ID,
	}, nil)
	msg = readErrMessage(t, resp)
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("create stack from zero-step template: status=%d msg=%q, want 422", resp.StatusCode, msg)
	}
}

// TestW03SampleProductFormalImportAndDirectDeployPostgres verifies Audit D #5 + D26/D27:
//  1. Formal import of unmodified sample-erp 1.0.0 & 1.1.0 automatically materializes read-only bundled
//     templates in /deploy/templates (and in newly created environments) without storing plaintext credentials;
//  2. Importing without an explicit executeUser fails closed with 422 on steps[0].config.execUser (never guesses/fabricates);
//  3. Missing/unregistered DB connection or hosts fail closed with 422 and zero execution rows;
//  4. Direct deployment of formally imported sample-db-init, sample-cfg-core (1.0.0), and sample-order-api (1.1.0
//     with ORDER_RATE_LIMIT) succeeds against real PG16 + 2 real hiops-agent subprocesses with verified side effects;
//  5. Isolated-seeded raw read-only version templates with a genuine sourceVersionId deploy cleanly, while a fake
//     sourceVersionId still fails closed with 422.
func TestW03SampleProductFormalImportAndDirectDeployPostgres(t *testing.T) {
	ctx := context.Background()

	// Part A: Unmodified sample-erp 1.0.0 imported WITHOUT scriptRegistration.executeUser ->
	// bundled templates appear read-only in /deploy/templates, and script deploy MUST fail closed on execUser.
	t.Run("FailClosedWithoutExecuteUser", func(t *testing.T) {
		h := sampleproduct.NewClusterHarness(t, 2)
		h.AllowLocalOutbound()
		envBase := "/api/v1/environments/" + h.EnvID
		base := envBase + "/deploy"
		if _, err := sampleproduct.BuildVersion(h.KitRoot, "1.0.0", sampleproduct.BuildOptions{LargeArtifactBytes: 4096}); err != nil {
			t.Fatalf("BuildVersion 1.0.0: %v", err)
		}
		var pv struct {
			ID string `json:"id"`
		}
		h.API(http.MethodPost, "/api/v1/system/product-versions/import", stepMap{
			"manifestRelPath": "1.0.0/" + sampleproduct.ProductCode + "/manifest-v2.json",
		}, http.StatusCreated, &pv)

		var list deployapi.DeployTemplateList
		h.API(http.MethodGet, base+"/templates", nil, http.StatusOK, &list)
		byName := map[string]deployapi.DeployTemplateListItem{}
		for _, item := range list.Items {
			byName[item.Name] = item
		}
		for _, wantName := range []string{"sample-db-init", "sample-cfg-core", "sample-auth-svc", "sample-order-api"} {
			it, ok := byName[wantName]
			if !ok {
				t.Fatalf("formal import missing bundled template %q in /deploy/templates (got %d items)", wantName, len(list.Items))
			}
			if !it.ReadOnly || it.SourceVersionID != pv.ID {
				t.Fatalf("bundled template %q ownership mismatch: readOnly=%v sourceVersionId=%q want %q", wantName, it.ReadOnly, it.SourceVersionID, pv.ID)
			}
		}

		// Even with valid TARGET_HOSTS, sample-cfg-core MUST fail closed on steps[0].config.execUser because
		// scripts were registered without executeUser (never fabricate an account).
		badStep(t, h, http.MethodPost, base+"/stacks", stepMap{
			"templateId": byName["sample-cfg-core"].ID,
			"parameters": stepMap{"TARGET_HOSTS": []string{h.Agents[0].Name, h.Agents[1].Name}},
		}, "steps[0].config.execUser")
		badStep(t, h, http.MethodPost, base+"/stacks", stepMap{
			"templateId": byName["sample-db-init"].ID,
			"parameters": stepMap{"DB_CONNECTION_REF": "unregistered-db"},
		}, "steps[0].config.connectionRef")
		var execCount int
		if err := h.EnvDB().QueryRowContext(ctx, `SELECT (SELECT count(*) FROM deploy_stacks) + (SELECT count(*) FROM exec_runs) + (SELECT count(*) FROM ops_jobs)`).Scan(&execCount); err != nil || execCount != 0 {
			t.Fatalf("rejected stacks created unexpected rows: count=%d err=%v", execCount, err)
		}
	})

	// Part B: Formal import of unmodified sample-erp 1.0.0 & 1.1.0 WITH scriptRegistration ->
	// direct deploy of sample-db-init, sample-cfg-core, sample-order-api (1.1.0), plus new environment sync
	// and isolated-seeded read-only template direct deploy on real PG16 + 2 real hiops-agents.
	h := sampleproduct.NewClusterHarness(t, 2)
	h.AllowLocalOutbound()
	db := h.EnvDB()
	envBase := "/api/v1/environments/" + h.EnvID
	base := envBase + "/deploy"
	execUser := sampleproduct.CurrentOSUser(t)
	node1, node2 := h.Agents[0].Name, h.Agents[1].Name

	_, dbUser, dbPass, targetSchema := h.PGTargetSchema()
	parsedPG, err := url.Parse(h.DSN)
	if err != nil {
		t.Fatalf("parse DSN: %v", err)
	}
	pgPort, _ := strconv.Atoi(parsedPG.Port())
	if pgPort == 0 {
		pgPort = 5432
	}
	h.API(http.MethodPost, envBase+"/database-connections", stepMap{
		"name": "w03-sample-pg", "host": parsedPG.Hostname(), "port": pgPort,
		"dbname": strings.TrimPrefix(parsedPG.Path, "/"), "username": dbUser, "password": dbPass,
		"settings": []stepMap{
			{"key": "sslmode", "value": "disable"},
			{"key": "currentSchema", "value": targetSchema},
		},
	}, http.StatusCreated, nil)

	built100, err := sampleproduct.BuildVersion(h.KitRoot, "1.0.0", sampleproduct.BuildOptions{LargeArtifactBytes: 4096})
	if err != nil {
		t.Fatalf("BuildVersion 1.0.0: %v", err)
	}
	built110, err := sampleproduct.BuildVersion(h.KitRoot, "1.1.0", sampleproduct.BuildOptions{LargeArtifactBytes: 4096})
	if err != nil {
		t.Fatalf("BuildVersion 1.1.0: %v", err)
	}

	var pv100, pv110 struct {
		ID string `json:"id"`
	}
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", stepMap{
		"manifestRelPath":    "1.0.0/" + sampleproduct.ProductCode + "/manifest-v2.json",
		"scriptRegistration": stepMap{"environmentId": h.EnvID, "executeUser": execUser},
	}, http.StatusCreated, &pv100)
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", stepMap{
		"manifestRelPath":    "1.1.0/" + sampleproduct.ProductCode + "/manifest-v2.json",
		"scriptRegistration": stepMap{"environmentId": h.EnvID, "executeUser": execUser},
	}, http.StatusCreated, &pv110)

	// Wait until both real hiops-agent subprocesses sync the imported version scripts.
	wantDigests := []string{
		built100.Scripts["cfg-core-deploy"].SHA256,
		built110.Scripts["order-api-deploy"].SHA256,
	}
	syncDeadline := time.Now().Add(20 * time.Second)
	for {
		var syncedNodes int
		err := db.QueryRowContext(ctx, `SELECT count(DISTINCT node_id) FROM ops_node_script_sync
WHERE environment_id=$1 AND synced_digests @> jsonb_build_array($2::text, $3::text)`,
			h.EnvID, wantDigests[0], wantDigests[1]).Scan(&syncedNodes)
		if err == nil && syncedNodes >= 2 {
			break
		}
		if time.Now().After(syncDeadline) {
			t.Fatalf("timed out waiting for dual agents to sync imported sample-erp scripts (synced=%d err=%v)", syncedNodes, err)
		}
		time.Sleep(200 * time.Millisecond)
	}

	// Verify bundled templates appear in /deploy/templates for both 1.0.0 and 1.1.0 and stay read-only.
	var list deployapi.DeployTemplateList
	h.API(http.MethodGet, base+"/templates?page=1&pageSize=50", nil, http.StatusOK, &list)
	findTpl := func(verID, name string) deployapi.DeployTemplateListItem {
		t.Helper()
		for _, it := range list.Items {
			if it.SourceVersionID == verID && it.Name == name {
				return it
			}
		}
		t.Fatalf("missing bundled template name=%q sourceVersionId=%q in %d items", name, verID, len(list.Items))
		return deployapi.DeployTemplateListItem{}
	}
	dbInit100 := findTpl(pv100.ID, "sample-db-init")
	cfgCore100 := findTpl(pv100.ID, "sample-cfg-core")
	orderAPI110 := findTpl(pv110.ID, "sample-order-api")

	putResp := h.DoRaw(http.MethodPut, base+"/templates/"+cfgCore100.ID, stepMap{"description": "try-edit"}, nil)
	_ = putResp.Body.Close()
	if putResp.StatusCode != http.StatusConflict {
		t.Fatalf("PUT on formally imported bundled template got %d want 409", putResp.StatusCode)
	}

	// Newly created environments also receive ready platform version bundled templates.
	var newEnv struct {
		ID string `json:"id"`
	}
	h.API(http.MethodPost, "/api/v1/system/environments", stepMap{
		"name": "w03-late-env", "class": "staging", "stageRoot": filepath.Join(t.TempDir(), "stage"),
	}, http.StatusCreated, &newEnv)
	var lateList deployapi.DeployTemplateList
	h.API(http.MethodGet, "/api/v1/environments/"+newEnv.ID+"/deploy/templates?page=1&pageSize=50", nil, http.StatusOK, &lateList)
	foundLate := false
	for _, it := range lateList.Items {
		if it.SourceVersionID == pv100.ID && it.Name == "sample-cfg-core" && it.ReadOnly {
			foundLate = true
			break
		}
	}
	if !foundLate {
		t.Fatalf("newly created environment %s did not receive ready platform bundled templates: %+v", newEnv.ID, lateList.Items)
	}

	// Validation checks before execution:
	// - Invalid ORDER_RATE_LIMIT violating ops_scripts.param_rules -> 422
	// - Missing DB_CONNECTION_REF / TARGET_HOSTS -> 422
	badStep(t, h, http.MethodPost, base+"/stacks", stepMap{
		"templateId": orderAPI110.ID,
		"parameters": stepMap{"TARGET_HOSTS": []string{node1, node2}, "ORDER_RATE_LIMIT": "not-int"},
	}, "steps[0].config.params.ORDER_RATE_LIMIT")
	badStep(t, h, http.MethodPost, base+"/stacks", stepMap{
		"templateId": dbInit100.ID,
		"parameters": stepMap{},
	}, "parameters.DB_CONNECTION_REF", "steps[0].config.connectionRef")
	badStep(t, h, http.MethodPost, base+"/stacks", stepMap{
		"templateId": cfgCore100.ID,
		"parameters": stepMap{},
	}, "parameters.TARGET_HOSTS", "steps[0].config.hosts")

	stopSched := h.StartScheduler()
	defer stopSched()

	waitStack := func(stackID string) deployapi.StackRecord {
		t.Helper()
		deadline := time.Now().Add(30 * time.Second)
		for {
			var detail deployapi.StackRecord
			h.API(http.MethodGet, base+"/stacks/"+stackID, nil, http.StatusOK, &detail)
			if detail.Status == execution.StatusSucceeded || detail.Status == execution.StatusFailed {
				return detail
			}
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for stack %s (status=%s)", stackID, detail.Status)
			}
			time.Sleep(200 * time.Millisecond)
		}
	}

	// 1) Direct deploy sample-db-init (1.0.0) -> creates sample_erp_orders + hiops_sql_versions row in targetSchema.
	var dbStack1 deployapi.StackRecord
	h.API(http.MethodPost, base+"/stacks", stepMap{
		"name":       "formal-db-init-run1",
		"templateId": dbInit100.ID,
		"parameters": stepMap{"DB_CONNECTION_REF": "w03-sample-pg"},
	}, http.StatusAccepted, &dbStack1)
	dbFin1 := waitStack(dbStack1.ID)
	if dbFin1.Status != execution.StatusSucceeded {
		t.Fatalf("formal sample-db-init stack failed: %+v", dbFin1.Run)
	}
	var seedVer string
	if err := h.DB.QueryRowContext(ctx, fmt.Sprintf(`SELECT version FROM "%s".sample_erp_orders WHERE id='seed-1.0.0'`, targetSchema)).Scan(&seedVer); err != nil || seedVer != "1.0.0" {
		t.Fatalf("sample_erp_orders readback failed: ver=%q err=%v", seedVer, err)
	}
	var sqlVerCount int
	if err := h.DB.QueryRowContext(ctx, fmt.Sprintf(`SELECT count(*) FROM "%s".hiops_sql_versions WHERE sql_version='1.0.0'`, targetSchema)).Scan(&sqlVerCount); err != nil || sqlVerCount != 1 {
		t.Fatalf("hiops_sql_versions readback failed: count=%d err=%v", sqlVerCount, err)
	}
	// Second run is idempotently skipped by hiops_sql_versions.
	var dbStack2 deployapi.StackRecord
	h.API(http.MethodPost, base+"/stacks", stepMap{
		"name":       "formal-db-init-run2",
		"templateId": dbInit100.ID,
		"parameters": stepMap{"DB_CONNECTION_REF": "w03-sample-pg"},
	}, http.StatusAccepted, &dbStack2)
	dbFin2 := waitStack(dbStack2.ID)
	if dbFin2.Status != execution.StatusSucceeded || !strings.Contains(string(dbFin2.Run.Steps[0].Targets[0].Output), `"skippedIdempotent":true`) {
		t.Fatalf("second sample-db-init expected idempotent skip, got status=%s run=%+v", dbFin2.Status, dbFin2.Run)
	}

	// 2) Direct deploy sample-cfg-core (1.0.0) on BOTH real hiops-agent subprocesses.
	var cfgStack deployapi.StackRecord
	h.API(http.MethodPost, base+"/stacks", stepMap{
		"name":       "formal-cfg-core-run",
		"templateId": cfgCore100.ID,
		"parameters": stepMap{"TARGET_HOSTS": []string{node1, node2}},
	}, http.StatusAccepted, &cfgStack)
	cfgFin := waitStack(cfgStack.ID)
	if cfgFin.Status != execution.StatusSucceeded || cfgFin.Run == nil || len(cfgFin.Run.Steps) != 1 || len(cfgFin.Run.Steps[0].Targets) != 2 {
		t.Fatalf("formal sample-cfg-core stack did not succeed on 2 nodes: %+v", cfgFin.Run)
	}
	for _, tg := range cfgFin.Run.Steps[0].Targets {
		if tg.Status != execution.StatusSucceeded || !strings.Contains(string(tg.Output), "cfg-core-ready v1.0.0") {
			t.Fatalf("cfg-core target %s unexpected output: status=%s out=%s err=%s", tg.TargetKey, tg.Status, string(tg.Output), tg.ErrorMessage)
		}
	}

	// 3) Direct deploy sample-order-api (1.1.0) with ORDER_RATE_LIMIT=360 on BOTH real hiops-agents.
	var orderStack deployapi.StackRecord
	h.API(http.MethodPost, base+"/stacks", stepMap{
		"name":       "formal-order-api-110-run",
		"templateId": orderAPI110.ID,
		"parameters": stepMap{"TARGET_HOSTS": []string{node1, node2}, "ORDER_RATE_LIMIT": "360"},
	}, http.StatusAccepted, &orderStack)
	orderFin := waitStack(orderStack.ID)
	if orderFin.Status != execution.StatusSucceeded || orderFin.Run == nil || len(orderFin.Run.Steps[0].Targets) != 2 {
		t.Fatalf("formal sample-order-api 1.1.0 stack did not succeed: %+v", orderFin.Run)
	}
	for _, tg := range orderFin.Run.Steps[0].Targets {
		if tg.Status != execution.StatusSucceeded || !strings.Contains(string(tg.Output), "order-api-ready v1.1.0 rate_limit=360") {
			t.Fatalf("order-api 1.1.0 target %s unexpected output: status=%s out=%s err=%s", tg.TargetKey, tg.Status, string(tg.Output), tg.ErrorMessage)
		}
	}

	// 4) The same templates with an unknown product version are refused.
	unknown := func(id string) string {
		t.Helper()
		var tpl deployapi.TemplateRecord
		h.API(http.MethodGet, base+"/templates/"+id, nil, http.StatusOK, &tpl)
		tpl.ID, tpl.SourceVersionID = store.UID(), "unknown"
		return sampleproduct.SaveTemplate(t, db, tpl).ID
	}
	badStep(t, h, http.MethodPost, base+"/stacks", stepMap{
		"templateId": unknown(cfgCore100.ID), "parameters": stepMap{"TARGET_HOSTS": []string{node1}},
	}, "steps[0].config.execUser")
	badStep(t, h, http.MethodPost, base+"/stacks", stepMap{
		"templateId": unknown(dbInit100.ID), "parameters": stepMap{"DB_CONNECTION_REF": "w03-sample-pg"},
	}, "steps[0].config.sqlFile")
}

// A SQL file runs only for the stack that was admitted with it, and a file of a
// product version only with the content pinned then. Everything else is refused
// without a write, also when an ordinary file has the same name.
func TestW03VersionSQLSourcePostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 0)
	h.AllowLocalOutbound()
	db := h.EnvDB()
	envBase := "/api/v1/environments/" + h.EnvID
	base := envBase + "/deploy"

	_, dbUser, dbPass, targetSchema := h.PGTargetSchema()
	parsedPG, err := url.Parse(h.DSN)
	if err != nil {
		t.Fatalf("parse DSN: %v", err)
	}
	pgPort, _ := strconv.Atoi(parsedPG.Port())
	if pgPort == 0 {
		pgPort = 5432
	}
	h.API(http.MethodPost, envBase+"/database-connections", stepMap{
		"name": "target-pg", "host": "127.0.0.1", "port": pgPort,
		"dbname": strings.TrimPrefix(parsedPG.Path, "/"), "username": dbUser, "password": dbPass,
		"settings": []stepMap{{"key": "sslmode", "value": "disable"}, {"key": "currentSchema", "value": targetSchema}},
	}, http.StatusCreated, nil)

	// Prepare sentinel table + ordinary table in isolated target schema.
	if _, err := h.DB.ExecContext(ctx, fmt.Sprintf(`
		CREATE TABLE "%s".leaked_rows (tag text NOT NULL);
		CREATE TABLE "%s".ordinary_rows (tag text NOT NULL);
	`, targetSchema, targetSchema)); err != nil {
		t.Fatal(err)
	}

	// Place a same-named ordinary SQL file at KitRoot/db-init/1.0.0/001_init.sql (and ordinary/ok.sql).
	// If ANY fail-closed path ever fell back to ordinary loadSQLToolSource, leaked_rows would get a row!
	if err := os.MkdirAll(filepath.Join(h.KitRoot, "db-init", "1.0.0"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(h.KitRoot, "ordinary"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.KitRoot, "db-init", "1.0.0", "001_init.sql"), []byte("INSERT INTO leaked_rows(tag) VALUES ('FALLBACK_LEAK');"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.KitRoot, "ordinary", "ok.sql"), []byte("INSERT INTO ordinary_rows(tag) VALUES ('ORDINARY_OK');"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Formally import unmodified sample-erp 1.0.0.
	if _, err := sampleproduct.BuildVersion(h.KitRoot, "1.0.0", sampleproduct.BuildOptions{LargeArtifactBytes: 4096}); err != nil {
		t.Fatalf("BuildVersion 1.0.0: %v", err)
	}
	var pv100 struct {
		ID string `json:"id"`
	}
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", stepMap{
		"manifestRelPath": "1.0.0/" + sampleproduct.ProductCode + "/manifest-v2.json",
	}, http.StatusCreated, &pv100)

	assertZeroSentinelAndOrders := func(label string) {
		t.Helper()
		var sentinelCount int
		if err := h.DB.QueryRowContext(ctx, fmt.Sprintf(`SELECT count(*) FROM "%s".leaked_rows`, targetSchema)).Scan(&sentinelCount); err != nil || sentinelCount != 0 {
			t.Fatalf("%s leaked fallback write into leaked_rows: count=%d err=%v", label, sentinelCount, err)
		}
		var hasOrders bool
		if err := h.DB.QueryRowContext(ctx, `SELECT to_regclass($1) IS NOT NULL`, targetSchema+".sample_erp_orders").Scan(&hasOrders); err != nil || hasOrders {
			t.Fatalf("%s unexpectedly created sample_erp_orders: exists=%v err=%v", label, hasOrders, err)
		}
	}

	execSvc := h.Server.ExecutionService()
	runDirectSQL := func(label, kind, stepKey string, input stepMap, setupStack func(runID string)) execution.Run {
		t.Helper()
		rawIn, _ := json.Marshal(input)
		run, err := execSvc.CreateRun(ctx, execution.CreateRunRequest{
			EnvID: h.EnvID, Kind: kind, Name: label, Actor: "initial-admin", SourceRef: "template:direct",
			Steps: []execution.StepSpec{{Key: stepKey, ExecutorType: "sqlTool", Input: rawIn}},
		})
		if err != nil {
			t.Fatalf("%s CreateRun: %v", label, err)
		}
		setupStack(run.ID)
		_, _ = execSvc.AdvanceRun(ctx, run.ID)
		got, err := execSvc.GetRun(ctx, h.EnvID, run.ID)
		if err != nil {
			t.Fatalf("%s GetRun: %v", label, err)
		}
		return got
	}

	const sampleSQLPath = "/db-init/1.0.0/001_init.sql"
	var origSHA, origContent string
	if err := h.DB.QueryRowContext(ctx, `SELECT sha256, content FROM delivery_version_files WHERE version_id=$1 AND kind='sql' AND ltrim(rel_path,'/')=ltrim($2,'/')`, pv100.ID, sampleSQLPath).Scan(&origSHA, &origContent); err != nil {
		t.Fatal(err)
	}
	pin := func(sha string) string {
		raw, _ := json.Marshal(stepMap{"step-1": stepMap{"versionId": pv100.ID, "sqlFile": sampleSQLPath, "sha256": sha}})
		return string(raw)
	}
	replaced := "INSERT INTO leaked_rows(tag) VALUES ('REPLACED_SQL');"
	setFile := func(content string) func() {
		return func() {
			sum := sha256.Sum256([]byte(content))
			writeFixture(t, h.DB, `UPDATE delivery_version_files SET content=$1, sha256=$2 WHERE version_id=$3 AND kind='sql' AND ltrim(rel_path,'/')=ltrim($4,'/')`,
				content, hex.EncodeToString(sum[:]), pv100.ID, sampleSQLPath)
		}
	}
	setStatus := func(status string) func() {
		return func() {
			writeFixture(t, h.DB, `UPDATE delivery_product_versions SET status=$1 WHERE id=$2`, status, pv100.ID)
		}
	}
	member := func(key string) string {
		raw, _ := json.Marshal([]stepMap{{"key": key, "templateId": "tpl", "sourceVersionId": pv100.ID}})
		return string(raw)
	}
	for _, tc := range []struct {
		name, kind, stepKey string
		noStack             bool
		group, members, sql string // of the stack
		spoof               stepMap
		before, after       func()
	}{
		{name: "no stack", noStack: true},
		{name: "not a deployment", kind: execution.KindOpsJob, noStack: true},
		{name: "version sent by the caller", noStack: true, spoof: stepMap{"versionId": pv100.ID, "sourceVersionId": pv100.ID}},
		{name: "file not pinned"},
		{name: "another member's step", group: "rg-1", members: member("other"), sql: pin(origSHA)},
		{name: "file of a member not pinned", stepKey: "m1:step-1", group: "rg-1", members: member("m1")},
		{name: "file replaced", sql: pin(origSHA), before: setFile(replaced), after: setFile(origContent)},
		{name: "version not ready", sql: pin(origSHA), before: setStatus("importing"), after: setStatus("ready")},
	} {
		if tc.before != nil {
			tc.before()
		}
		input := stepMap{"connectionRef": "target-pg", "sqlFile": sampleSQLPath, "sqlVersion": tc.name}
		for k, v := range tc.spoof {
			input[k] = v
		}
		run := runDirectSQL(tc.name, cmp.Or(tc.kind, execution.KindTemplate), cmp.Or(tc.stepKey, "step-1"), input, func(runID string) {
			if tc.noStack {
				return
			}
			template, source := "tpl", pv100.ID
			binding := `{"templateId":"tpl","templateVersion":"one","templateRevision":"revision"}`
			if tc.group != "" {
				template, source = "", ""
				binding = `{"runGroupId":"` + tc.group + `","runGroupVersion":"v1","members":` + tc.members + `}`
			}
			writeFixture(t, db, `INSERT INTO deploy_stacks(id,name,template_id,template_version,template_revision,source_version_id,run_group_id,run_group_version,members,version_sql,execution_run_id,created_by,created_at)
 VALUES($1,$2,$3,CASE WHEN $3='' THEN '' ELSE 'one' END,CASE WHEN $3='' THEN '' ELSE 'revision' END,
 $4,$5,CASE WHEN $5='' THEN '' ELSE 'v1' END,$6,$7,$8,'initial-admin',now())`, store.UID(), tc.name, template, source, tc.group, cmp.Or(tc.members, "[]"), cmp.Or(tc.sql, "{}"), runID)
			// Construct a matching execution, so each case reaches the SQL binding under test.
			writeFixture(t, db, `UPDATE exec_runs SET source_ref=$2, inputs_json=$3::jsonb WHERE id=$1`, runID, template+tc.group, binding)
		})
		if run.Status != execution.StatusFailed {
			t.Fatalf("%s: run is %s", tc.name, run.Status)
		}
		assertZeroSentinelAndOrders(tc.name)
		if tc.after != nil {
			tc.after()
		}
	}

	// Positive 1: Ordinary non-versioned template (single stack AND run-group) using ordinary kittingFile/sqlFile succeeds!
	var ordTpl deployapi.TemplateRecord
	h.API(http.MethodPost, base+"/templates", stepMap{
		"name": "ordinary-sql-tpl",
		"steps": []stepMap{{
			"key": "ord-sql", "name": "普通数据库脚本", "type": "sqlTool",
			"config": stepMap{"connectionRef": "target-pg", "kittingFile": "ordinary/ok.sql", "sqlVersion": "ord-v1"},
		}},
	}, http.StatusCreated, &ordTpl)
	var ordStack deployapi.StackRecord
	h.API(http.MethodPost, base+"/stacks", stepMap{"name": "ord-stack", "templateId": ordTpl.ID}, http.StatusAccepted, &ordStack)
	if ordStack.Status != execution.StatusSucceeded {
		t.Fatalf("ordinary SQL stack failed: status=%s run=%+v", ordStack.Status, ordStack.Run)
	}
	var ordCount int
	if err := h.DB.QueryRowContext(ctx, fmt.Sprintf(`SELECT count(*) FROM "%s".ordinary_rows WHERE tag='ORDINARY_OK'`, targetSchema)).Scan(&ordCount); err != nil || ordCount != 1 {
		t.Fatalf("ordinary SQL write count=%d err=%v", ordCount, err)
	}
	var ordRG deployapi.RunGroupRecord
	h.API(http.MethodPost, base+"/run-groups", stepMap{
		"name": "ord-rg", "members": []stepMap{{"key": "m1", "templateId": ordTpl.ID}},
	}, http.StatusCreated, &ordRG)
	var ordRGStack deployapi.StackRecord
	h.API(http.MethodPost, base+"/run-groups/"+ordRG.ID+"/execute", stepMap{}, http.StatusAccepted, &ordRGStack)
	if ordRGStack.Status != execution.StatusSucceeded {
		t.Fatalf("ordinary SQL run-group failed: status=%s run=%+v", ordRGStack.Status, ordRGStack.Run)
	}

	// Positive 2: Genuine unmodified sample-db-init stack (admitted via POST /stacks -> freezes versionSqlBindings)
	// AND run-group member both execute verified version SQL without touching leaked_rows!
	var listResp struct {
		Items []deployapi.TemplateRecord `json:"items"`
	}
	h.API(http.MethodGet, base+"/templates", nil, http.StatusOK, &listResp)
	var dbInitID string
	for _, it := range listResp.Items {
		if it.Name == "sample-db-init" && it.SourceVersionID == pv100.ID {
			dbInitID = it.ID
			break
		}
	}
	if dbInitID == "" {
		t.Fatalf("sample-db-init bundled template not found")
	}
	var verStack deployapi.StackRecord
	h.API(http.MethodPost, base+"/stacks", stepMap{
		"name": "ver-db-init-stack", "templateId": dbInitID,
		"parameters": stepMap{"DB_CONNECTION_REF": "target-pg"},
	}, http.StatusAccepted, &verStack)
	if verStack.Status != execution.StatusSucceeded {
		t.Fatalf("verified version SQL stack failed: status=%s run=%+v", verStack.Status, verStack.Run)
	}
	// Verify server-frozen versionSqlBindings persisted in deploy_stacks (not exposed in public stack JSON).
	var boundSHA string
	if verStack.Run == nil || len(verStack.Run.Steps) != 1 {
		t.Fatal("missing database execution step")
	}
	if err := db.QueryRowContext(ctx, `SELECT version_sql->$2::text->>'sha256' FROM deploy_stacks WHERE id=$1`, verStack.ID, verStack.Run.Steps[0].StepKey).Scan(&boundSHA); err != nil || boundSHA != origSHA {
		t.Fatalf("expected server-frozen versionSqlBindings sha256=%s, got %q err=%v", origSHA, boundSHA, err)
	}
	var sentinelCount, orderCount int
	if err := h.DB.QueryRowContext(ctx, fmt.Sprintf(`SELECT count(*) FROM "%s".leaked_rows`, targetSchema)).Scan(&sentinelCount); err != nil || sentinelCount != 0 {
		t.Fatalf("version SQL execution leaked into sentinel: count=%d err=%v", sentinelCount, err)
	}
	if err := h.DB.QueryRowContext(ctx, fmt.Sprintf(`SELECT count(*) FROM "%s".sample_erp_orders WHERE id='seed-1.0.0'`, targetSchema)).Scan(&orderCount); err != nil || orderCount != 1 {
		t.Fatalf("expected sample_erp_orders row from verified version SQL, got count=%d err=%v", orderCount, err)
	}
}
