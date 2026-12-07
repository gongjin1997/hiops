package legacycmdb

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

const fixtureAuditSnake = `{"_index":"cmdb_log","_id":"shared-id","_source":{"id":"shared-id","ops_appid":"old-app","operation":"修改","status":"success","message":"success","created_date":"2025-05-06 12:13:14","timestamp":"1746533594000","last_updated_date":"2025-05-06 13:00:00","created_by":"historical-user","w3_account":"historical-user","X_USER_APPID":"former-client","log_id":"log-id","business_id":"task-id","business_desc":"修改模型","class_name":"com.huawei.it.roma.liveops.app.controller.ModelController","method_name":"update","ip_address":"192.0.2.70","data":"fixture-secret-body","headers":{"Authorization":"fixture-secret-header"},"_class":"fixture-secret-class"}}`

const fixtureAuditCamel = `{"id":"shared-id","opsAppid":"old-app","operation":"修改","status":"success","message":"success","createdDate":"2025-05-06 12:13:14","timestamp":1746533594000,"lastUpdatedDate":"2025-05-06 13:00:00","createdBy":"historical-user","w3Account":"historical-user","userAppid":"former-client","logId":"log-id","businessId":"task-id","businessDesc":"修改模型","className":"com.huawei.it.roma.liveops.app.controller.ModelController","methodName":"update","ipAddress":"198.51.100.123","data":{"ignored":"fixture-other-body"}}`

func TestImportAuditLogPostgres(t *testing.T) {
	alpha, beta := modelDB(t), modelDB(t)
	importRows := func(db *sql.DB, contents, destination string, commit bool, wantInserted, wantUnchanged int) {
		t.Helper()
		tx, err := db.BeginTx(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		inserted, unchanged, err := ImportAuditLog(t.Context(), tx, strings.NewReader(contents), "old-app", destination)
		if err != nil || inserted != wantInserted || unchanged != wantUnchanged {
			t.Fatalf("import=%d/%d, expected %d/%d, error %v", inserted, unchanged, wantInserted, wantUnchanged, err)
		}
		if commit {
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
		}
	}
	failed := `{"_id":"failed","_source":{"opsAppid":"old-app","operation":"/liveops/cmdb/api/process","operationType":"POST","status":400,"message":"failure for https://fixture.invalid/?token=fixture-secret-token","businessDesc":"fixture-unknown-description","timestamp":"2025-05-07 12:34:56","data":"fixture-response","ipAddress":"192.0.2.17"}}`
	importRows(alpha, fixtureAuditSnake+"\n\n"+failed, "scope-alpha", false, 2, 0)
	importRows(alpha, "\n"+fixtureAuditSnake+"\r\n"+failed, "scope-alpha", true, 2, 0)
	importRows(alpha, fixtureAuditCamel+"\n"+failed, "scope-alpha", true, 0, 2)
	importRows(beta, fixtureAuditCamel, "scope-beta", true, 1, 0)

	query := func(db *sql.DB, scope string, filters url.Values, count int) []doc {
		t.Helper()
		mux := http.NewServeMux()
		Register(mux, db, func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				r.Header.Set("ops-appid", scope)
				next.ServeHTTP(w, r)
			})
		})
		r := httptest.NewRequest("GET", Prefix+"/log?"+filters.Encode(), nil)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		var got struct {
			Status int
			Total  int
			Data   []doc
		}
		if err := json.Unmarshal(w.Body.Bytes(), &got); w.Code != 200 || err != nil || got.Status != 200 ||
			got.Total != count || len(got.Data) != count {
			t.Fatalf("original GET failed HTTP=%d status=%d count=%d, want %d", w.Code, got.Status, got.Total, count)
		}
		for _, row := range got.Data {
			if row["ipAddress"] != "****" || row["data"] != "****" {
				t.Fatal("original masks are missing")
			}
		}
		return got.Data
	}
	rows := query(alpha, "scope-alpha", nil, 2)
	if rows[0]["id"] != "failed" || rows[0]["status"] != "fail" || rows[0]["operation"] != "创建" ||
		rows[0]["message"] != "operation rejected" || rows[0]["createdDate"] != "2025-05-07 12:34:56" {
		t.Fatal("old Go path, status, date or safe text did not render")
	}
	_ = query(alpha, "scope-alpha", url.Values{"operation": {Prefix + "/process"}, "status": {"400"}}, 1)
	r := query(alpha, "scope-alpha", url.Values{
		"id": {"shared-id"}, "operation": {"修改"}, "status": {"success"}, "message": {"success"},
		"ops_appid": {"scope-alpha"}, "w3_account": {"histor*user"}, "X_USER_APPID": {"former-client"}, "businessDesc": {"修改模型"},
	}, 1)[0]
	if r["createdDate"] != "2025-05-06 12:13:14" || r["lastUpdatedDate"] != "2025-05-06 13:00:00" ||
		r["timestamp"] != "1746533594000" || r["logId"] != "log-id" || r["businessId"] != "task-id" || r["opsAppid"] != "scope-alpha" {
		t.Fatal("historical identity and date fields were not preserved")
	}
	_ = query(alpha, "scope-alpha", url.Values{"message": {"succ"}}, 0)
	_ = query(alpha, "scope-alpha", url.Values{"opsAppid": {"scope-beta"}}, 0)
	_ = query(alpha, "scope-beta", nil, 0)
	_ = query(beta, "scope-beta", url.Values{"id": {"shared-id"}}, 1)
	_ = query(beta, "scope-alpha", nil, 0)
	_ = query(beta, "old-app", nil, 0)
	var stored string
	if err := alpha.QueryRow(`SELECT string_agg(payload::text,' ') FROM legacy_cmdb_documents WHERE kind='cmdb_log'`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"fixture-secret", "fixture-response", "192.0.2", "198.51.100", "fixture-other-body",
		"fixture-unknown-description", "ipAddress", "ip_address", `"data"`, `"headers"`, `"Authorization"`} {
		if strings.Contains(stored, forbidden) {
			t.Fatal("private source value or field entered storage")
		}
	}
}

func TestImportAuditDiscardsLargeOriginalResponse(t *testing.T) {
	db := modelDB(t)
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	input := io.MultiReader(strings.NewReader(`{"id":"large","ops_appid":"prior","status":"success","data":"`),
		strings.NewReader(strings.Repeat("z", 17<<20)), strings.NewReader(`"}`))
	inserted, unchanged, err := ImportAuditLog(t.Context(), tx, input, "prior", "env")
	if err != nil || inserted != 1 || unchanged != 0 {
		t.Fatal(inserted, unchanged, err)
	}
	var size int
	if err := tx.QueryRow("SELECT octet_length(payload::text) FROM legacy_cmdb_documents WHERE kind=$1 AND id=$2", cmdbAuditCatalog, "large").Scan(&size); err != nil || size > 512 {
		t.Fatal("large original response was retained", size, err)
	}
}

func TestImportAuditLogRejectsWholeBatchPostgres(t *testing.T) {
	db := modelDB(t)
	for name, invalid := range map[string]string{
		"blank ID":       `{"id":" ","opsAppid":"old-app"}`,
		"no document ID": `{"opsAppid":"old-app","data":"private-fixture"}`,
		"bad hit":        `{"_id":"source","_source":{"id":"inner","opsAppid":"old-app"}}`,
		"foreign index":  `{"_id":"doc","_index":"other","_source":{"opsAppid":"old-app"}}`,
		"wrong app":      `{"id":"x","opsAppid":"wrong","data":"private-fixture"}`,
		"owner alias":    `{"id":"x","opsAppid":"old-app","ops_appid":"wrong"}`,
		"duplicate key":  `{"id":"x","id":"y","opsAppid":"old-app"}`,
		"invalid date":   `{"id":"x","opsAppid":"old-app","createdDate":"private-fixture"}`,
		"invalid JSON":   `{"id":"x","data":"private-fixture"`,
	} {
		t.Run(name, func(t *testing.T) {
			testAuditImportRollback(t, db, strings.NewReader(fixtureAuditCamel+"\n"+invalid), "第 2 行")
		})
	}
	testAuditImportRollback(t, db, io.MultiReader(strings.NewReader(fixtureAuditCamel+"\n"), auditImportFailure{}), "第 2 行")
	testAuditImportRollback(t, db, strings.NewReader(fixtureAuditCamel+"\n"+strings.Replace(fixtureAuditCamel, `"status":"success"`, `"status":"fail"`, 1)), "主键冲突")

	ctx := t.Context()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, _, err := ImportAuditLog(ctx, tx, strings.NewReader(fixtureAuditCamel), "old-app", "first-app"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	testAuditImportRollback(t, db, strings.NewReader(strings.ReplaceAll(fixtureAuditSnake, "shared-id", "new-id")+"\n"+fixtureAuditCamel), "主键冲突")
	var app string
	err = db.QueryRow("SELECT payload->>'opsAppid' FROM legacy_cmdb_documents WHERE kind='cmdb_log' AND id='shared-id'").Scan(&app)
	if err != nil || app != "first-app" {
		t.Fatal("import modified the existing different-application row")
	}
}

type auditImportFailure struct{}

func (auditImportFailure) Read([]byte) (int, error) { return 0, errors.New("private-fixture") }

func testAuditImportRollback(t *testing.T, db *sql.DB, input io.Reader, reason string) {
	t.Helper()
	ctx := t.Context()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	var prior int
	if err := tx.QueryRow("SELECT count(*) FROM legacy_cmdb_documents WHERE kind='cmdb_log'").Scan(&prior); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`INSERT INTO legacy_cmdb_documents(kind,id,payload) VALUES('fixture','extra','{"id":"extra"}')`); err != nil {
		t.Fatal(err)
	}
	inserted, unchanged, err := ImportAuditLog(ctx, tx, input, "old-app", "new-app")
	if inserted != 0 || unchanged != 0 || err == nil || !strings.Contains(err.Error(), reason) ||
		(strings.Contains(err.Error(), "private-fixture") || strings.Contains(err.Error(), "fixture-conflict")) {
		t.Fatalf("failure returned %d %d %v", inserted, unchanged, err)
	}
	var remaining, outerWork int
	err = tx.QueryRow(`SELECT count(*) FILTER (WHERE kind='cmdb_log'),count(*) FILTER (WHERE kind='fixture')
 FROM legacy_cmdb_documents`).Scan(&remaining, &outerWork)
	if err != nil || remaining != prior || outerWork != 1 {
		t.Fatalf("savepoint retained wrong rows: %d/%d %v", remaining, outerWork, err)
	}
}

func TestImportAuditLogPostgresRedactsDatabaseFailure(t *testing.T) {
	db := modelDB(t)
	_, err := db.Exec(`ALTER TABLE legacy_cmdb_documents ADD CONSTRAINT import_failure_fixture CHECK(id <> 'fixture-conflict')`)
	if err != nil {
		t.Fatal(err)
	}
	bad := strings.ReplaceAll(fixtureAuditCamel, "shared-id", "fixture-conflict")
	testAuditImportRollback(t, db, strings.NewReader(fixtureAuditCamel+"\n"+bad), "SQLSTATE 23514")
}

func TestImportAuditLogSerializesConcurrentBatchesPostgres(t *testing.T) {
	db := modelDB(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	second := strings.ReplaceAll(fixtureAuditCamel, "shared-id", "second-id")
	batches := []string{fixtureAuditCamel + "\n" + second, second + "\n" + fixtureAuditSnake}
	type outcome struct {
		inserted, unchanged int
		err                 error
	}
	var wait sync.WaitGroup
	start, results := make(chan struct{}), make(chan outcome, len(batches))
	for _, input := range batches {
		wait.Add(1)
		go func() {
			defer wait.Done()
			<-start
			tx, err := db.BeginTx(ctx, nil)
			if err != nil {
				results <- outcome{err: err}
				return
			}
			defer tx.Rollback()
			inserted, unchanged, err := ImportAuditLog(ctx, tx, strings.NewReader(input), "old-app", "new-app")
			if err == nil {
				err = tx.Commit()
			}
			results <- outcome{inserted, unchanged, err}
		}()
	}
	close(start)
	wait.Wait()
	close(results)
	var inserted, unchanged int
	for result := range results {
		if result.err != nil || result.inserted+result.unchanged != 2 {
			t.Fatalf("concurrent batch: %d/%d %v", result.inserted, result.unchanged, result.err)
		}
		inserted += result.inserted
		unchanged += result.unchanged
	}
	if inserted != 2 || unchanged != 2 {
		t.Fatalf("concurrent totals: %d/%d", inserted, unchanged)
	}
}

func TestImportAuditLogRejectsInstallationFallbackPostgres(t *testing.T) {
	db := modelDB(t)
	ctx := t.Context()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	var installed string
	if err := tx.QueryRow("SELECT current_schema()").Scan(&installed); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec("CREATE SCHEMA cmdb_import_unmigrated"); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec("SELECT set_config('search_path',$1,true)", "cmdb_import_unmigrated,"+installed); err != nil {
		t.Fatal(err)
	}
	if n, u, err := ImportAuditLog(ctx, tx, strings.NewReader(fixtureAuditCamel), "old-app", "target-app"); n != 0 || u != 0 || err == nil || !strings.Contains(err.Error(), "独立的 CMDB") {
		t.Fatal("environment without a CMDB table inherited the installation table")
	}
}
