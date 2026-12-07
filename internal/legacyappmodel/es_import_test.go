package legacyappmodel

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"liveops/internal/legacyobject"
)

func TestAppDeployESImportOriginalHits(t *testing.T) {
	db := modelDB(t)
	source, err := os.ReadFile("testdata/es_import_fixture.ndjson")
	if err != nil {
		t.Fatal(err)
	}
	scope := AppDeployESImportScope{App: "fixture-app"}
	if result, err := ImportAppDeployES(t.Context(), db, scope, bytes.NewReader(source)); err == nil || result.Imported != 0 {
		t.Fatalf("unmapped source accepted: %+v %v", result, err)
	}
	scope.SourceApps = []string{"fixture-historical-model-app"}
	var remoteCount atomic.Int32
	remote := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		remoteCount.Add(1)
		http.Error(w, "unexpected provider call", 500)
	}))
	defer remote.Close()
	raw, _ := json.Marshal(map[string]tenantRuntimeBinding{scope.App: {Endpoint: remote.URL, TokenKey: "token", EC2JobKey: "job", EC2DetailKey: "detail"}})
	providers, err := DecodeTenantResourceProviders(string(raw))
	if err != nil {
		t.Fatal(err)
	}
	provider := providers[scope.App]
	provider.cloudRuntime.client.Transport = remote.Client().Transport
	mux := http.NewServeMux()
	RegisterWithStorage(mux, db, func(h http.Handler) http.Handler { return h }, nil, provider, legacyobject.ObjectStore{}, strings.Repeat("13", 32))
	var wg sync.WaitGroup
	type attempt struct {
		result AppDeployESImportResult
		err    error
	}
	results := make(chan attempt, 2)
	for range 2 {
		wg.Go(func() {
			out, e := ImportAppDeployES(t.Context(), db, scope, bytes.NewReader(source))
			results <- attempt{out, e}
		})
	}
	wg.Wait()
	close(results)
	var imported, existing int
	for a := range results {
		if a.err != nil {
			t.Fatal(a.err)
		}
		imported += a.result.Imported
		existing += a.result.Existing
	}
	if imported != 11 || existing != 11 {
		t.Fatalf("got %d imported and %d existing", imported, existing)
	}
	query := appDeployFixture(t, mux)
	reply := query("POST", ResourceStackPrefix+"/queryService", scope.App, "{\"operation\":\"querytask\",\"id\":\"fixture-init-order\"}", "200")
	rows := reply.objects("data")
	if len(rows) != 1 || rows[0].string("esImportState") != esImportPending || len(rows[0].objects("tasks")) != 3 {
		t.Fatal("original order and tasks were not searchable", reply)
	}
	other := query("POST", ResourceStackPrefix+"/queryService", "other-env", "{\"operation\":\"querytask\",\"id\":\"fixture-init-order\"}", "200")
	if len(other.objects("data")) != 0 {
		t.Fatal("foreign environment saw original order", other)
	}
	var view []byte
	if err := db.QueryRow("SELECT payload FROM liveops_deployment_doc WHERE family=$1 AND id='fixture-init-deploy'", resourceTaskFamily).Scan(&view); err != nil {
		t.Fatal(err)
	}
	task, err := decodeDocument(view)
	if err != nil || objectField(task, "execBody").string("appid") != scope.App || task.string("esImportModelSourceApp") != "fixture-historical-model-app" {
		t.Fatal("model application mapping was not recorded", err)
	}
	if err := db.QueryRow("SELECT payload FROM liveops_deployment_doc WHERE family=$1 AND id='fixture-init-ec2'", ec2TaskFamily).Scan(&view); err != nil {
		t.Fatal(err)
	}
	provision, err := decodeDocument(view)
	if err != nil || provision.string("appid") != "fixture-cloud-project" || provision.string("appId") != scope.App {
		t.Fatal("cloud project was conflated with local application", err)
	}
	if err := db.QueryRow("SELECT payload FROM liveops_deployment_doc WHERE family=$1 AND id='fixture-app-step'", esModelTaskFamily).Scan(&view); err != nil {
		t.Fatal(err)
	}
	step, err := decodeDocument(view)
	if err != nil || step.string("execBody") != "{}" {
		t.Fatal("model executable text was retained", err)
	}
	worker := service{db: db, provider: provider}
	batch, err := worker.claimEnvironmentBatch(t.Context(), scope.App, scope.App)
	if err != nil || len(batch) != 0 {
		t.Fatalf("pending documents entered worker: %d %v", len(batch), err)
	}
	if err := worker.refreshCloudEC2Task(t.Context(), scope.App, "fixture-init-ec2"); err != nil {
		t.Fatal(err)
	}
	if remoteCount.Load() != 0 {
		t.Fatal("read or import called provider")
	}
	newRow := "{\"_index\":\"op_service_t\",\"_id\":\"will-roll-back\",\"_source\":{\"appId\":\"fixture-app\",\"status\":\"create\"}}\n"
	conflict := bytes.Replace(source, []byte("fixture-old-display-name"), []byte("another-display-name"), 1)
	if out, err := ImportAppDeployES(t.Context(), db, scope, strings.NewReader(newRow+string(conflict))); err == nil || out.Imported != 0 {
		t.Fatalf("conflict did not roll back transaction: %+v %v", out, err)
	}
	if got := historicalTenantDocumentCount(t, db, resourceOrderFamily); got != 3 {
		t.Fatal("conflict left a partial order", got)
	}
	if out, err := ImportAppDeployES(t.Context(), db, scope, strings.NewReader(newRow+newRow)); err == nil || out.Imported != 0 {
		t.Fatalf("duplicate batch accepted: %+v %v", out, err)
	}
	injected := strings.Replace(newRow, "\"status\":\"create\"", "\"status\":\"create\",\"executor\":\"local-control\"", 1)
	if out, err := ImportAppDeployES(t.Context(), db, scope, strings.NewReader(injected)); err == nil || out.Imported != 0 {
		t.Fatalf("runtime field accepted: %+v %v", out, err)
	}
	clash := bytes.Replace(source, []byte("\"groupId\":\"fixture-init-order\""), []byte("\"groupId\":\"another-group\""), 1)
	if out, err := ImportAppDeployES(t.Context(), db, scope, bytes.NewReader(clash)); err == nil || out.Imported != 0 {
		t.Fatalf("unrelated group accepted: %+v %v", out, err)
	}
}

func TestAppDeployESImportExplicitTenantRecovery(t *testing.T) {
	db := modelDB(t)
	const app = "fixture-app"
	const order = "recovery-order"
	var calls atomic.Int32
	remote := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Error(w, "unexpected provider call", 500)
	}))
	defer remote.Close()
	raw, _ := json.Marshal(map[string]tenantRuntimeBinding{app: {Endpoint: remote.URL, TokenKey: "token", EC2JobKey: "job", EC2DetailKey: "detail"}})
	providers, err := DecodeTenantResourceProviders(string(raw))
	if err != nil {
		t.Fatal(err)
	}
	provider := providers[app]
	provider.cloudRuntime.client.Transport = remote.Client().Transport
	mux := http.NewServeMux()
	RegisterWithStorage(mux, db, func(h http.Handler) http.Handler { return h }, nil, provider, legacyobject.ObjectStore{}, strings.Repeat("13", 32))
	api := appDeployFixture(t, mux)
	api("POST", CloudAccountPrefix+"/save", app, "{\"useCommission\":false,\"enterprise\":\"fixture-enterprise\",\"project\":\"fixture-cloud-project\",\"account\":\"fixture-account\",\"secret\":\"synthetic-test\"}", "200")
	profile := "{\"appId\":\"fixture-app\",\"enterpriseId\":\"fixture-enterprise\",\"projectId\":\"fixture-cloud-project\",\"projectName\":\"renamed\",\"account\":\"fixture-account\"}"
	if _, err := db.Exec("INSERT INTO liveops_deployment_doc(family,id,payload) VALUES($1,'profile',$2)", tenantFamily, profile); err != nil {
		t.Fatal(err)
	}
	var file bytes.Buffer
	add := func(family, id string, doc document) {
		t.Helper()
		if err := json.NewEncoder(&file).Encode(document{"_index": family, "_id": id, "_source": doc}); err != nil {
			t.Fatal(err)
		}
	}
	add(resourceOrderFamily, order, document{"appId": app, "enterpriseId": "fixture-enterprise", "projectId": "old-display", "account": "fixture-account", "createBy": "old-operator", "status": "running"})
	for i, kind := range []string{"resouce_apply_E4x", "resouce_apply_Master", "intstall_initEnv", "check_InitEnv", "check_Master_Status", "report_CMDB"} {
		step := document{"opsId": order, "taskType": kind, "orderBy": i + 1, "status": "create"}
		if i < 2 {
			receipt := kind + "-receipt"
			step["execBody"], step["status"] = document{"taskId": receipt}, "running"
			add(ec2TaskFamily, receipt, document{"appid": "fixture-cloud-project", "enterprise": "fixture-enterprise", "account": "fixture-account", "createdAppid": app, "status": "fail"})
		}
		add(resourceTaskFamily, kind, step)
	}
	original := bytes.Clone(file.Bytes())
	if _, err := ImportAppDeployES(t.Context(), db, AppDeployESImportScope{App: app}, &file); err != nil {
		t.Fatal(err)
	}
	out := api("POST", TenantPrefix+"/createSubTenant", app, profile, "200")
	accepted := objectField(out, "data")
	if accepted.string("id") != order || accepted.string("esImportState") != "accepted" || accepted.string("lastUpdateBy") != "trusted-account" {
		t.Fatal("existing accepted receipt was not retained for authorized recovery", out)
	}
	result := api("POST", ResourceStackPrefix+"/queryService", app, "{\"operation\":\"querytask\",\"id\":\"recovery-order\"}", "200")
	if rs := result.objects("data"); len(rs) != 1 || rs[0].string("status") != "fail" {
		t.Fatal("accepted original failure did not reach resource terminal state", result)
	}
	if calls.Load() != 0 {
		t.Fatal("failed historical receipt was resubmitted")
	}
	if out, err := ImportAppDeployES(t.Context(), db, AppDeployESImportScope{App: app}, bytes.NewReader(original)); err != nil || out.Existing != 9 {
		t.Fatalf("retry reverted or lost runtime state: %+v %v", out, err)
	}
}

func TestAppDeployESImportUsesOuterSchemaRollback(t *testing.T) {
	db := modelDB(t)
	ctx := t.Context()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	var parentSchema string
	if err := tx.QueryRowContext(ctx, "SELECT current_schema()").Scan(&parentSchema); err != nil {
		t.Fatal(err)
	}
	env := "env_" + strings.ReplaceAll(uuid(), "-", "")
	if _, err := tx.ExecContext(ctx, "CREATE SCHEMA "+env); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, "CREATE TABLE "+env+".liveops_deployment_doc (LIKE "+parentSchema+".liveops_deployment_doc INCLUDING ALL)"); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, "SET LOCAL search_path TO "+env+",pg_catalog"); err != nil {
		t.Fatal(err)
	}
	s := AppDeployESImportScope{App: "fixture-app"}
	line := "{\"_index\":\"op_service_t\",\"_id\":\"fixture-one\",\"_source\":{\"appId\":\"fixture-app\",\"status\":\"create\"}}\n"
	if out, err := ImportAppDeployESTx(ctx, tx, s, strings.NewReader(line)); err != nil || out.Imported != 1 {
		t.Fatalf("transaction import: %+v %v", out, err)
	}
	newRow := strings.Replace(line, "fixture-one", "fixture-two", 1)
	conflict := strings.Replace(line, "create", "running", 1)
	if out, err := ImportAppDeployESTx(ctx, tx, s, strings.NewReader(newRow+conflict)); err == nil || out.Imported != 0 {
		t.Fatalf("transaction conflict: %+v %v", out, err)
	}
	var count int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM liveops_deployment_doc").Scan(&count); err != nil || count != 1 {
		t.Fatalf("import savepoint did not roll back only failed batch: %d %v", count, err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	var left bool
	if err := db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM pg_namespace WHERE nspname=$1)", env).Scan(&left); err != nil || left {
		t.Fatalf("dry run left schema: %t %v", left, err)
	}
}

func TestAppDeployESImportLateReceiptValidation(t *testing.T) {
	db := modelDB(t)
	ctx := t.Context()
	scope := AppDeployESImportScope{App: "fixture-app", SourceApps: []string{"model-source"}}
	put := func(lines string, expected int) {
		t.Helper()
		got, err := ImportAppDeployES(ctx, db, scope, strings.NewReader(lines))
		if expected < 0 {
			if err == nil {
				t.Fatalf("receipt mismatch accepted: %+v", got)
			}
			return
		}
		if err != nil || got.Imported != expected {
			t.Fatalf("import expected %d: %+v %v", expected, got, err)
		}
	}
	const order = "{\"_index\":\"op_service_t\",\"_id\":\"fixture-ops\",\"_source\":{\"appId\":\"fixture-app\",\"status\":\"running\"}}\n"
	const step = "{\"_index\":\"op_service_task_t\",\"_id\":\"fixture-step\",\"_source\":{\"opsId\":\"fixture-ops\",\"taskType\":\"deployApp\",\"orderBy\":5,\"execBody\":\"{\\\"job_id\\\":\\\"fixture-job\\\",\\\"appid\\\":\\\"model-source\\\",\\\"appModuleId\\\":\\\"model-template\\\",\\\"secret\\\":\\\"do-not-store\\\"}\"}}\n"
	const job = "{\"_index\":\"dp_appmodel_job_t\",\"_id\":\"fixture-job\",\"_source\":{\"appId\":\"model-source\",\"amId\":\"model-template\",\"groupId\":\"fixture-ops\",\"opsId\":\"fixture-ops\",\"status\":\"success\"}}\n"
	put(step+order, 2)
	put(strings.Replace(job, "model-template", "wrong", 1), -1)
	put(job, 1)
	put(step+order+job, 0)
	var raw []byte
	if err := db.QueryRowContext(ctx, "SELECT payload FROM liveops_deployment_doc WHERE family=$1 AND id='fixture-step'", resourceTaskFamily).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	d, err := decodeDocument(raw)
	if err != nil {
		t.Fatal(err)
	}
	if src, ok := d["execBody"].(string); !ok || strings.Contains(src, "do-not-store") || !strings.Contains(src, "fixture-app") {
		t.Fatal("historical resource request body redaction or type mismatch")
	}
}

func TestAppDeployESImportLargeBatchAndLateConflict(t *testing.T) {
	db := modelDB(t)
	scope := AppDeployESImportScope{App: "fixture-app"}
	const count = 17
	const fieldBytes = 2<<20 + 4096
	discarded := strings.Repeat("z", fieldBytes)
	line := func(id, status string) string {
		return fmt.Sprintf("{\"_index\":\"op_service_t\",\"_id\":%q,\"_source\":{\"appId\":\"fixture-app\",\"status\":%q}}\n", id, status)
	}
	batch := func(prefix, suffix string) io.Reader {
		readers := make([]io.Reader, 0, count*3+1)
		for i := 0; i < count; i++ {
			start := fmt.Sprintf("{\"_index\":\"op_service_t\",\"_id\":%q,\"_source\":{\"appId\":\"fixture-app\",\"status\":\"running\",\"description\":\"", fmt.Sprintf("%s-%02d", prefix, i))
			readers = append(readers, strings.NewReader(start), strings.NewReader(discarded), strings.NewReader("\"}}\n"))
		}
		readers = append(readers, strings.NewReader(suffix))
		return io.MultiReader(readers...)
	}
	if count*len(discarded) <= 32<<20 || len(discarded) <= 2<<20 {
		t.Fatal("fixture does not exercise both prior limits")
	}
	if got, err := ImportAppDeployES(t.Context(), db, scope, batch("large", "")); err != nil || got.Imported != count {
		t.Fatalf("valid input above both former limits: %+v %v", got, err)
	}
	var largest int
	if err := db.QueryRow("SELECT max(length(payload::text)) FROM liveops_deployment_doc").Scan(&largest); err != nil || largest > 4096 {
		t.Fatalf("raw discarded field was retained: %d %v", largest, err)
	}
	// Simulate a conflict following a complete >32 MiB input with no final
	// newline, after the transaction has received all preceding valid rows.
	last := strings.TrimSuffix(line("large-00", "fail"), "\n")
	got, err := ImportAppDeployES(t.Context(), db, scope, batch("would-roll-back", last))
	if err == nil || got != (AppDeployESImportResult{}) || !strings.Contains(err.Error(), "第 18 行") {
		t.Fatalf("late conflict did not reject the full batch: %+v %v", got, err)
	}
	if remaining := historicalTenantDocumentCount(t, db, resourceOrderFamily); remaining != count {
		t.Fatalf("late conflict wrote %d rows, want original %d", remaining, count)
	}
}

func TestAppDeployESImportSuppressesDatabasePayload(t *testing.T) {
	db := modelDB(t)
	ctx := t.Context()
	// PostgreSQL produces these synthetic values in distinct diagnostics.
	if _, err := db.ExecContext(ctx, `
CREATE FUNCTION es_import_fixture_failure() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF NEW.id='fixture-reject' THEN
  RAISE EXCEPTION 'fixture-private-message' USING
   DETAIL='fixture-private-detail ' || NEW.payload::text,
   HINT='fixture-private-hint';
 END IF;
 RETURN NEW;
END;
$$;
CREATE TRIGGER es_import_fixture_failure BEFORE INSERT ON liveops_deployment_doc
 FOR EACH ROW EXECUTE FUNCTION es_import_fixture_failure();
`); err != nil {
		t.Fatal(err)
	}
	scope := AppDeployESImportScope{App: "fixture-app"}
	body := strings.NewReader(`{"_index":"op_service_t","_id":"fixture-first","_source":{"appId":"fixture-app","status":"running"}}
{"_index":"op_service_t","_id":"fixture-reject","_source":{"appId":"fixture-app","projectName":"fixture-private-payload","status":"running"}}`)
	got, err := ImportAppDeployES(ctx, db, scope, body)
	if err == nil || got != (AppDeployESImportResult{}) {
		t.Fatalf("expected transactional database failure: %+v", got)
	}
	text := fmt.Sprintf("%+v", err)
	if !strings.Contains(text, "SQLSTATE P0001") || strings.Contains(text, "fixture-private") {
		t.Fatalf("unexpected sanitized diagnostic: %q", text)
	}
	if _, raw := esImportSQLState(err); raw {
		t.Fatal("raw PostgreSQL error remained in the returned chain")
	}
	if count := historicalTenantDocumentCount(t, db, resourceOrderFamily); count != 0 {
		t.Fatalf("database failure left %d imported rows", count)
	}
}
