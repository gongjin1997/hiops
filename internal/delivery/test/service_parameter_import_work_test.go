package delivery_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/lib/pq"
	"hiops/internal/configcenter"
	"hiops/internal/delivery"
	"hiops/internal/delivery/parameter"
	"hiops/internal/delivery/wire"
	"hiops/internal/objectstore"
	"hiops/internal/store"
)

func TestParameterImportLeaseProjectOrderAndReplacement(t *testing.T) {
	db := isolatedDB(t)
	if _, err := db.Exec(delivery.PreparationSchema + configcenter.UnifiedDictionarySchema + delivery.ParameterImportSchema + delivery.ParameterImportWorkSchema + `
INSERT INTO legacy_deploy_project(id,name,version) VALUES('serial','fixture','v1'),('other','fixture','v1');
INSERT INTO legacy_deploy_progress(id,deploy_preparation)
 VALUES('serial','{"8":{"retained":true}}'),('other','{"8":{"retained":true}}');`); err != nil {
		t.Fatal(err)
	}
	opts := delivery.Options{VersionSourceDir: t.TempDir(), ParameterImport: parameterImportFixtureScope()}
	mux := http.NewServeMux()
	delivery.Register(mux, db, nil, opts)
	request := func(project, actor string, count string, files ...string) {
		t.Helper()
		rows := make([]wire.Object, len(files))
		for i, file := range files {
			rows[i] = wire.Object{"filePath": file + ".json"}
		}
		req := httptest.NewRequest(http.MethodPost, delivery.ServiceParameterImportPath+"?projectId="+project, strings.NewReader(wire.Document(rows)))
		req.Header.Set("userid", actor)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		var out wire.Object
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || out["data"] != "成功导入"+count+"个文件" {
			t.Fatalf("fixture admission failed for %s", project)
		}
	}
	claim := func(want string) parameter.ParameterImportWork {
		t.Helper()
		job, rejected, err := parameter.ClaimParameterImport(t.Context(), db, opts)
		if !strings.HasSuffix(job.File(), want) || err != nil || rejected != nil || (want == "") != (job.ID() == 0) {
			t.Fatalf("claim expected %q, got %q, rejection=%v DB=%v", want, job.File(), rejected, err)
		}
		return job
	}
	finish := func(job parameter.ParameterImportWork, value string, want bool) {
		t.Helper()
		rows := []wire.Object{{"mapping": job.Project(), "appid": "app", "keyName": "test", "keyValue": value}}
		did, err := parameter.FinishParameterImport(t.Context(), db, opts, job, rows, nil)
		if err != nil || did != want {
			t.Fatalf("finish expected %t, got %t (%v)", want, did, err)
		}
	}
	request("serial", "first-user", "2", "head", "next")
	request("other", "other-user", "1", "another")
	old := claim("/head.json")
	request("serial", "different-user", "0", "head")
	other := claim("/another.json")
	claim("") // The second file of serial is blocked by its live first lease.
	finish(other, "other", true)
	if _, err := db.Exec(`UPDATE `+store.LegacyTablePrefix+`service_parameter_import_work SET expires=clock_timestamp()-interval '1 second' WHERE id=$1`, old.ID()); err != nil {
		t.Fatal(err)
	}
	racing := make(chan parameter.ParameterImportWork, 2)
	for range 2 {
		go func() {
			job, rejected, err := parameter.ClaimParameterImport(t.Context(), db, opts)
			if err != nil || rejected != nil {
				t.Errorf("racing claim rejected=%v DB=%v", rejected, err)
			}
			racing <- job
		}()
	}
	first, second := <-racing, <-racing
	if first.ID() == 0 {
		first, second = second, first
	}
	if first.ID() != old.ID() || first.Lease() == old.Lease() || first.User() != "first-user" || second.ID() != 0 {
		t.Fatal("expired work did not rotate exactly one lease on the original head and actor")
	}
	finish(old, "expired", false)
	finish(first, "renewed", true)
	finish(first, "repeated", false)
	stale := claim("/next.json")
	if _, err := db.Exec(`DELETE FROM `+store.LegacyTablePrefix+`service_parameter_import_work WHERE id=$1`, stale.ID()); err != nil {
		t.Fatal(err)
	}
	request("serial", "new-user", "1", "next")
	replaced := claim("/next.json")
	if replaced.ID() == stale.ID() || replaced.User() != "new-user" {
		t.Fatal("replacement did not receive a fresh identity and actor")
	}
	finish(stale, "obsolete", false)
	finish(replaced, "replacement", true)
	claim("")
	var output, progress string
	if err := db.QueryRow(`SELECT key_value FROM legacy_deploy_parameter_version WHERE mapping='serial'`).Scan(&output); err != nil || output != "replacement" {
		t.Fatal("lease winner did not supply the final parameter", err)
	}
	if err := db.QueryRow(`SELECT deploy_preparation FROM legacy_deploy_progress WHERE id='serial'`).Scan(&progress); err != nil {
		t.Fatal(err)
	}
	if strings.Count(progress, `"status":"success"`) != 2 || !strings.Contains(progress, `"8":{"retained":true}`) ||
		strings.Contains(progress, "expired") || strings.Contains(progress, "obsolete") || strings.Contains(progress, "repeated") {
		t.Fatal("stale work or unrelated engineering state reached the stage-six receipt")
	}
}

func TestParameterImportRefusesChangedBindingBeforeGETAndVersionAfterGET(t *testing.T) {
	db := isolatedDB(t)
	if _, err := db.Exec(delivery.PreparationSchema + configcenter.UnifiedDictionarySchema + delivery.ParameterImportSchema + delivery.ParameterImportWorkSchema + `
INSERT INTO legacy_deploy_project(id,name,version) VALUES('binding','fixture','v1');
INSERT INTO legacy_deploy_progress(id,deploy_preparation) VALUES('binding','{"8":{"retained":true}}');`); err != nil {
		t.Fatal(err)
	}
	started, release := make(chan struct{}, 1), make(chan struct{})
	storage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || !strings.HasSuffix(r.URL.Path, "/v1/service_config/during.json") {
			t.Error("invalid or mismatched binding entered object storage")
			http.NotFound(w, r)
			return
		}
		started <- struct{}{}
		select {
		case <-release:
			io.WriteString(w, `[{"mapping":"fixture","name":"must-not-write","value":"fixture","appid":"app"}]`)
		case <-r.Context().Done():
		}
	}))
	defer storage.Close()
	opts := delivery.Options{VersionSourceBucket: "vers", Storage: objectstore.ObjectStore{Endpoint: storage.URL, AccessKey: "fixture", SecretKey: "fixture"},
		ParameterImport: parameterImportFixtureScope(), ParameterImportSourceID: "source-a"}
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, delivery.ServiceParameterImportPath+"?projectId=binding", nil)
	r.Header.Set("userid", "fixture")
	accepted, err := parameter.QueueParameterFiles(tx, r, opts, []wire.Object{{"filePath": "scope.json"}, {"filePath": "remap.json"}, {"filePath": "during.json"}})
	if err != nil || accepted.Code != "200" || tx.Commit() != nil {
		t.Fatal("fixture was not accepted", err)
	}
	changed := opts
	changed.VersionSourceBucket = "different"
	if did, err := delivery.ProcessParameterImport(t.Context(), db, changed); !did || err != nil {
		t.Fatal("source change was not consumed as a failure", did, err)
	}
	changed = opts
	changed.ParameterImportSourceID = "source-b"
	if did, err := delivery.ProcessParameterImport(t.Context(), db, changed); !did || err != nil {
		t.Fatal("source identity change was not consumed as a failure", did, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	type outcome struct {
		did bool
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		did, err := delivery.ProcessParameterImport(ctx, db, opts)
		done <- outcome{did, err}
	}()
	select {
	case <-started:
	case <-time.After(4 * time.Second):
		t.Fatal("read did not start")
	}
	if _, err := db.Exec(`UPDATE legacy_deploy_project SET version='v2' WHERE id='binding'`); err != nil {
		t.Fatal(err)
	}
	close(release)
	result := <-done
	if result.err != nil || !result.did {
		t.Fatal("stale version was not consumed as a failure", result)
	}
	var count int
	var progress string
	if err := db.QueryRow(`SELECT (SELECT count(*) FROM legacy_deploy_parameter_version),deploy_preparation FROM legacy_deploy_progress WHERE id='binding'`).Scan(&count, &progress); err != nil || count != 0 ||
		strings.Count(progress, "环境、应用或文件源已变更") != 2 || !strings.Contains(progress, "工程版本已变更") ||
		strings.Contains(progress, "source-a") || strings.Contains(progress, "source-b") {
		t.Fatal("version or source rebound into a successful file import", err)
	}
}

func TestParameterImportHeadAcrossConcurrentAdmissionAndLostCommit(t *testing.T) {
	db := isolatedDB(t)
	if _, err := db.Exec(delivery.PreparationSchema + configcenter.UnifiedDictionarySchema + delivery.ParameterImportSchema + `
INSERT INTO legacy_deploy_project(id,name,version) VALUES('serial','fixture','v1'),('legacy','fixture','v1');
INSERT INTO legacy_deploy_progress(id,deploy_preparation) VALUES('serial','{}'),('legacy','{}');
INSERT INTO ` + store.LegacyTablePrefix + `service_parameter_import(project,file_path,version,actor) VALUES
 ('legacy','v1/service_config/legacy1.json','v1','old-user'),('legacy','v1/service_config/legacy2.json','v1','old-user');` + delivery.ParameterImportWorkSchema); err != nil {
		t.Fatal(err)
	}
	head := func(project, file string, total int) {
		t.Helper()
		var got *string
		var count, heads int
		err := db.QueryRow(`SELECT count(*),count(*) FILTER (WHERE is_head),min(file_path) FILTER (WHERE is_head AND id=(
 SELECT min(id) FROM `+store.LegacyTablePrefix+`service_parameter_import_work WHERE project=$1))
 FROM `+store.LegacyTablePrefix+`service_parameter_import_work WHERE project=$1`, project).Scan(&count, &heads, &got)
		if count != total || err != nil || (total != 0 && (heads != 1 || got == nil || *got != "v1/service_config/"+file)) ||
			(total == 0 && heads != 0) {
			t.Fatalf("queue head invariant failed for %s (rows=%d heads=%d db=%v)", project, count, heads, err)
		}
	}
	head("legacy", "legacy1.json", 2)
	if _, err := db.Exec(`DELETE FROM ` + store.LegacyTablePrefix + `service_parameter_import_work WHERE project='legacy' AND is_head`); err != nil {
		t.Fatal(err)
	}
	head("legacy", "legacy2.json", 1)
	for _, want := range []int64{1, 0} {
		res, err := db.Exec(`INSERT INTO ` + store.LegacyTablePrefix + `service_parameter_import(project,file_path,version,actor)
 VALUES('legacy','v1/service_config/bridged.json','v1','old-user') ON CONFLICT(project,file_path) DO NOTHING`)
		if err != nil {
			t.Fatal(err)
		}
		n, err := res.RowsAffected()
		if err != nil || n != want {
			t.Fatal("bridge changed the original duplicate count", n, err)
		}
	}
	head("legacy", "legacy2.json", 2)
	var oldCount int
	if err := db.QueryRow(`SELECT count(*) FROM ` + store.LegacyTablePrefix + `service_parameter_import`).Scan(&oldCount); err != nil || oldCount != 0 {
		t.Fatal("bridge exposed a work row to v80", oldCount, err)
	}

	opts := delivery.Options{VersionSourceDir: t.TempDir(), ParameterImport: parameterImportFixtureScope()}
	mux := http.NewServeMux()
	delivery.Register(mux, db, nil, opts)
	call := func(method, path string, body io.Reader) (wire.Object, error) {
		r := httptest.NewRequest(method, path, body)
		r.Header.Set("userid", "fixture-user")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		var out wire.Object
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			return nil, err
		}
		if w.Code != 200 || out["code"] != "200" {
			return nil, errors.New("fixture HTTP request failed")
		}
		return out, nil
	}
	if _, err := call(http.MethodDelete, delivery.Prefix+"?id=legacy", nil); err != nil {
		t.Fatal(err)
	}
	head("legacy", "", 0)

	start := make(chan struct{})
	counts := make(chan string, 2)
	for range 2 {
		go func() {
			<-start
			reply, err := call(http.MethodPost, delivery.ServiceParameterImportPath+"?projectId=serial",
				strings.NewReader(`[{"filePath":"1.json"},{"filePath":"1.json"},{"filePath":"2.json"}]`))
			if err != nil {
				t.Error(err)
			}
			counts <- wire.Str(reply["data"])
		}()
	}
	close(start)
	accepted := map[string]int{<-counts: 1}
	accepted[<-counts]++
	if accepted["成功导入2个文件"] != 1 || accepted["成功导入0个文件"] != 1 {
		t.Fatal("concurrent batched duplicates were not suppressed")
	}
	head("serial", "1.json", 2)
	claim := func(file string) parameter.ParameterImportWork {
		t.Helper()
		job, reject, err := parameter.ClaimParameterImport(t.Context(), db, opts)
		if err != nil || reject != nil || job.File() != "v1/service_config/"+file {
			t.Fatal("unexpected claimant", job.File(), reject, err)
		}
		return job
	}
	first := claim("1.json")
	rows := func(name string) []wire.Object {
		return []wire.Object{{"mapping": "fixture", "appid": "app", "keyName": name, "keyValue": "fixture"}}
	}
	missingAck := parameterImportLostCommitDB(t, db)
	if _, err := parameter.FinishParameterImport(t.Context(), missingAck, opts, first, rows("initial"), nil); !errors.Is(err, driver.ErrBadConn) {
		t.Fatal("fixture failed to lose the successful commit acknowledgement", err)
	}
	head("serial", "2.json", 1)
	if did, err := parameter.FinishParameterImport(t.Context(), db, opts, first, rows("duplicate"), nil); did || err != nil {
		t.Fatal("receipt was rewritten after a committed response was lost", did, err)
	}
	second := claim("2.json")
	if did, err := parameter.FinishParameterImport(t.Context(), db, opts, second, rows("subsequent"), nil); !did || err != nil {
		t.Fatal("next file did not complete after first commit acknowledgement was lost", did, err)
	}
	head("serial", "", 0)
	var writes int
	var stage string
	if err := db.QueryRow(`SELECT (SELECT count(*) FROM legacy_deploy_parameter_version), deploy_preparation
 FROM legacy_deploy_progress WHERE id='serial'`).Scan(&writes, &stage); err != nil || writes != 2 ||
		strings.Count(stage, `"status":"success"`) != 2 || strings.Contains(stage, "duplicate") {
		t.Fatal("storage or phase-six receipts did not commit once per file", writes, err)
	}
}

type parameterImportDisconnectConnector struct{ driver.Connector }
type parameterImportDisconnectConn struct{ driver.Conn }
type parameterImportDisconnectTx struct{ driver.Tx }

func (c parameterImportDisconnectConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return parameterImportDisconnectConn{conn}, nil
}

func (c parameterImportDisconnectConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	tx, err := c.Conn.(driver.ConnBeginTx).BeginTx(ctx, opts)
	return parameterImportDisconnectTx{tx}, err
}

func (tx parameterImportDisconnectTx) Commit() error {
	if err := tx.Tx.Commit(); err != nil {
		return err
	}
	return driver.ErrBadConn
}

func parameterImportLostCommitDB(t *testing.T, db *sql.DB) *sql.DB {
	t.Helper()
	var schema string
	if err := db.QueryRow(`SELECT current_schema()`).Scan(&schema); err != nil {
		t.Fatal(err)
	}
	dsn, err := url.Parse(os.Getenv("HIOPS_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal("invalid fixture database URL")
	}
	query := dsn.Query()
	query.Set("search_path", schema)
	dsn.RawQuery = query.Encode()
	connector, err := pq.NewConnector(dsn.String())
	if err != nil {
		t.Fatal("could not bind fixture database connector")
	}
	wired := sql.OpenDB(parameterImportDisconnectConnector{connector})
	t.Cleanup(func() { wired.Close() })
	return wired
}
