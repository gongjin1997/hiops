package sqlfiles_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"hiops/internal/app"
	"hiops/internal/delivery/wire"
	"hiops/internal/deploy/api/sqlfiles"
	"hiops/internal/deploy/contract"
	"hiops/internal/httpx"
	"hiops/internal/objectstore"
	"hiops/internal/outbound"
	"hiops/internal/store"
	"hiops/internal/testkit"
	"hiops/internal/testkit/sampleproduct"
)

const sourcePrefix = "s3://delivery/"
const sampleKey = "migrations/upgrade.sql"
const sampleBody = "-- fixture only\n"

type fixture struct {
	admin, member *sampleproduct.ClusterHarness
	role          string
}
type document = map[string]any

func execFixture(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.ExecContext(t.Context(), query, args...); err != nil {
		t.Fatal(err)
	}
}

func request(t *testing.T, h *sampleproduct.ClusterHarness, method, path string, body any, status int, out any, headers map[string]string) []byte {
	t.Helper()
	res := h.DoRaw(method, path, body, headers)
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != status {
		t.Fatalf("request %s status %d, want %d", method, res.StatusCode, status)
	}
	for _, marker := range []string{"fixture only", "secret-marker", "software_transfer_files", "accessKey", "secretKey", "storage_location", "secret_enc", "password_hash"} {
		if bytes.Contains(data, []byte(marker)) {
			t.Fatal("unexpected source data or diagnostics")
		}
	}
	if out != nil && json.Unmarshal(data, out) != nil {
		t.Fatal("invalid JSON")
	}
	return data
}

func newFixture(t *testing.T, mode string) *fixture {
	t.Helper()
	dsn := testkit.PostgresDSN(t)
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	pass := "Example!6b" + store.UID()
	opts := app.Options{AdminPassword: pass, EnvironmentDSN: dsn, SoftwareStageDir: t.TempDir(), Delivery: wire.Options{CredentialKey: strings.Repeat("72", 32)}}
	switch mode {
	case "mount":
		opts.Delivery.VersionSourceDir = t.TempDir()
	case "injected":
		opts.Delivery.Storage = objectstore.Native(db, store.InstalledEnvironment)
	case "bucket":
		opts.Delivery.VersionSourceBucket = "other"
	case "native":
	default:
		t.Fatal("bad fixture mode")
	}
	srv, err := app.New(t.Context(), db, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		srv.Close()
		outbound.SetDefaultCache(nil)
		outbound.SetOutboundPolicyProvider(nil)
		outbound.SetPlatformRegisteredProvider(nil)
	})
	ts := httptest.NewServer(srv.Handler(nil))
	t.Cleanup(ts.Close)
	admin := &sampleproduct.ClusterHarness{T: t, DB: db, Server: srv, HTTP: ts, EnvID: "main"}
	login := func(h *sampleproduct.ClusterHarness, user, pw string) {
		h.AdminCookie, h.CSRFCookie = nil, nil
		res := h.DoRaw("POST", "/api/v1/login", document{"username": user, "password": pw}, nil)
		defer res.Body.Close()
		for _, c := range res.Cookies() {
			switch c.Name {
			case httpx.SessionCookieName:
				h.AdminCookie = c
			case httpx.CSRFCookieName:
				h.CSRFCookie = c
			}
		}
		if res.StatusCode != 200 || h.AdminCookie == nil || h.CSRFCookie == nil {
			t.Fatal("login failed")
		}
	}
	login(admin, "admin", pass)
	var account struct {
		Account           struct{ ID string }
		TemporaryPassword string
	}
	request(t, admin, "POST", "/api/v1/accounts", document{"username": "sql-editor", "name": "合成编辑人"}, 201, &account, nil)
	role := "/api/v1/system/environments/main/members/" + account.Account.ID
	request(t, admin, "PUT", role, document{"level": "operate"}, 200, nil, nil)
	member := *admin
	login(&member, "sql-editor", account.TemporaryPassword)
	replacement := "New!7a" + store.UID()
	request(t, &member, "POST", "/api/v1/me/password", document{"current": account.TemporaryPassword, "new": replacement}, 200, nil, nil)
	login(&member, "sql-editor", replacement)
	// Only register a synthetic name. The opaque placeholder cannot open a connection.
	registerName(t, admin)
	t.Cleanup(func() {
		var clean bool
		err := admin.EnvDB().QueryRow(`SELECT NOT EXISTS(SELECT FROM deploy_stacks) AND NOT EXISTS(SELECT FROM exec_runs) AND NOT EXISTS(SELECT FROM ops_jobs)`).Scan(&clean)
		if err != nil || !clean {
			t.Error("unexpected execution state")
		}
	})
	return &fixture{admin: admin, member: &member, role: role}
}

func registerName(t *testing.T, h *sampleproduct.ClusterHarness) {
	execFixture(t, h.DB, `INSERT INTO env_database_connections(id,environment_id,name,dbname,sealed,revision,updated_by)
 VALUES($1,$2,'demo-db','demo','unusable'::bytea,1,'fixture')`, store.UID(), h.EnvID)
}
func file(t *testing.T, h *sampleproduct.ClusterHarness, key, value string) {
	t.Helper()
	execFixture(t, h.EnvDB(), `INSERT INTO software_transfer_files(appid,pathname,contents,sha256,owner_id)
 VALUES($1,$2,$3::bytea,sha256($3::bytea),'fixture') ON CONFLICT(appid,pathname) DO UPDATE SET contents=excluded.contents,sha256=excluded.sha256`, h.EnvID, "/delivery/"+key, []byte(value))
}
func base(h *sampleproduct.ClusterHarness) string {
	return "/api/v1/environments/" + h.EnvID + "/deploy"
}
func template(file string) document {
	return document{"name": "test-template", "version": "one", "steps": []document{{"type": "sqlTool", "key": "s", "name": "script", "config": document{"connectionRef": "demo-db", "sqlFile": file, "sqlVersion": "v1", "forceExecute": false}}}}
}
func state(t *testing.T, h *sampleproduct.ClusterHarness) string {
	t.Helper()
	var hash string
	if err := h.EnvDB().QueryRow(`SELECT md5(jsonb_build_array(
 (SELECT jsonb_agg(to_jsonb(t) ORDER BY id) FROM deploy_templates t),
 (SELECT jsonb_agg(to_jsonb(t) ORDER BY seq) FROM deploy_template_versions t),
 (SELECT count(*) FROM audit_env_events WHERE action LIKE 'deploy.%' AND outcome='success'),
 (SELECT count(*) FROM exec_runs),(SELECT count(*) FROM deploy_stacks))::text)`).Scan(&hash); err != nil {
		t.Fatal(err)
	}
	return hash
}

func TestSQLObjectWritePostgres(t *testing.T) {
	f := newFixture(t, "native")
	h := f.member
	file(t, h, sampleKey, sampleBody)
	ref := sourcePrefix + sampleKey
	tpl := template(ref)
	url := base(h) + "/templates"
	var saved, edited struct{ ID, Revision string }
	key := map[string]string{httpx.IdempotencyKeyHeader: "sql-object-fixture-01"}
	got := request(t, h, "POST", url, tpl, 201, &saved, key)
	before := state(t, h)
	if !bytes.Equal(got, request(t, h, "POST", url, tpl, 201, nil, key)) || state(t, h) != before {
		t.Fatal("replay changed template")
	}
	path := url + "/" + saved.ID
	var reopened struct {
		Steps    []struct{ Config document }
		Revision string
	}
	request(t, h, "GET", path, nil, 200, &reopened, nil)
	if reopened.Revision != saved.Revision || len(reopened.Steps) != 1 {
		t.Fatal("round trip")
	}
	cfg := reopened.Steps[0].Config
	if len(cfg) != 4 || cfg["sqlFile"] != ref || cfg["sqlVersion"] != "v1" || cfg["forceExecute"] != false || cfg["connectionRef"] != "demo-db" {
		t.Fatal("config was rewritten")
	}
	file(t, h, sampleKey, "-- replaced\n")
	request(t, h, "POST", path+"/save-as", document{"name": "copy"}, 201, nil, nil)
	request(t, h, "POST", url+"/import", document{"formatVersion": 1, "template": tpl}, 201, nil, nil)
	execFixture(t, h.EnvDB(), `UPDATE software_transfer_files SET sha256=sha256('wrong'::bytea) WHERE pathname='/delivery/migrations/upgrade.sql'`)
	before = state(t, h)
	for _, test := range []struct {
		path string
		body any
	}{
		{url, tpl}, {url + "/import", document{"formatVersion": 1, "template": tpl}}, {path + "/save-as", document{"name": "no"}}, {path + "/versions", document{"version": "two"}},
	} {
		raw := request(t, h, "POST", test.path, test.body, 409, nil, nil)
		if !bytes.Contains(raw, []byte("steps[0].config.sqlFile")) {
			t.Fatal("missing source error location")
		}
	}
	request(t, h, "PUT", path, template(sourcePrefix+"missing.sql"), 409, nil, nil)
	if before != state(t, h) {
		t.Fatal("invalid reference saved")
	}
	// The exact old value is opaque during unrelated same-version edits.
	request(t, h, "PUT", path, document{"description": "preserve", "expectedRevision": saved.Revision}, 200, &edited, nil)
	if edited.Revision == saved.Revision {
		t.Fatal("edit not applied")
	}
	request(t, h, "PUT", path, document{"expectedRevision": saved.Revision}, 409, nil, nil)
	file(t, h, "other.sql", sampleBody)
	request(t, h, "PUT", path, template(sourcePrefix+"other.sql"), 200, nil, nil)
	request(t, h, "POST", path+"/versions", document{"version": "two"}, 201, nil, nil)
	t.Log("evidence create replay reopen edit import save-as branch, logical replacement accepted, corrupt or missing references rejected, old unchanged value and revision guard preserved")
}

func TestSQLObjectMembershipWaitPostgres(t *testing.T) {
	for _, tc := range []struct {
		name, mutation string
		status         int
	}{
		{"revoke", `DELETE FROM iam_memberships WHERE environment_id='main' AND user_id=(SELECT id FROM iam_users WHERE username='sql-editor')`, 403},
		{"remove", `DELETE FROM software_transfer_files WHERE pathname='/delivery/migrations/upgrade.sql'`, 409},
		{"override", `INSERT INTO env_integrations(scope,kind) VALUES('platform','object_store')`, 409},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, "native")
			h := f.member
			file(t, h, sampleKey, sampleBody)
			url := base(h) + "/templates"
			before := state(t, h)
			tx, err := h.EnvDB().BeginTx(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if err = contract.LockModelWrites(t.Context(), tx); err != nil {
				t.Fatal(err)
			}
			done := make(chan int, 1)
			go func() {
				res := h.DoRaw("POST", url, template(sourcePrefix+sampleKey), nil)
				res.Body.Close()
				done <- res.StatusCode
			}()
			end := time.Now().Add(15 * time.Second)
			for {
				var waiting bool
				if err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM pg_locks l JOIN pg_locks b USING(locktype,database,classid,objid,objsubid) WHERE l.locktype='advisory' AND NOT l.granted AND b.granted AND b.pid=pg_backend_pid())`).Scan(&waiting); err != nil {
					t.Fatal(err)
				}
				if waiting {
					break
				}
				if time.Now().After(end) {
					t.Fatal("no pending template lock")
				}
				time.Sleep(10 * time.Millisecond)
			}
			if _, err = tx.Exec(tc.mutation); err != nil {
				t.Fatal(err)
			}
			if err = tx.Commit(); err != nil {
				t.Fatal(err)
			}
			if status := <-done; status != tc.status || before != state(t, h) {
				t.Fatal("revoked write", status)
			}
			if tc.status == 403 {
				request(t, h, "GET", base(h)+"/sql-files/candidates", nil, 404, nil, nil)
			}
		})
	}
	t.Log("evidence after model lock membership revocation 403, file removed or platform override 409, zero template or success audit changes")
}

func TestSQLDispatchSourcePostgres(t *testing.T) {
	h := newFixture(t, "native").member
	db := h.EnvDB()
	s := sqlfiles.Source{DB: db, Env: h.EnvID}
	ref := sourcePrefix + sampleKey
	file(t, h, sampleKey, sampleBody)
	expect := func(path, want string) {
		t.Helper()
		got, err := s.LoadNative(t.Context(), path)
		if got != want || (want == "" && err != sqlfiles.ErrUnavailable) || (want != "" && err != nil) {
			t.Fatalf("unexpected SQL read for %s, length=%d err=%v", path, len(got), err)
		}
	}
	expect(ref, "")
	s.Native = func(env string, active *sql.DB) bool { return env == h.EnvID && active == db }
	expect(ref, sampleBody)
	for _, path := range []string{sampleKey, "s3://else/" + sampleKey, "object://delivery/" + sampleKey,
		"41:0:S3File:/" + sampleKey, sourcePrefix + "missing.sql", sourcePrefix + "../" + sampleKey} {
		expect(path, "")
	}
	file(t, h, sampleKey, "-- changed")
	expect(ref, "-- changed")
	execFixture(t, db, `UPDATE software_transfer_files SET sha256=sha256('other'::bytea) WHERE appid=$1`, h.EnvID)
	expect(ref, "")
	for _, body := range []string{"", "select 1\x00", "\xff", strings.Repeat("x", (4<<20)+1)} {
		file(t, h, sampleKey, body)
		expect(ref, "")
	}
	file(t, h, sampleKey, sampleBody)
	expect(ref, sampleBody)
	execFixture(t, h.DB, `INSERT INTO env_integrations(scope,kind) VALUES('platform','object_store')`)
	expect(ref, "")
}

func TestSQLObjectMissingBindingPostgres(t *testing.T) {
	f := newFixture(t, "native")
	h := f.member
	db := h.EnvDB()
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	s := sqlfiles.Source{DB: db, Env: h.EnvID, Actor: f.role[strings.LastIndex(f.role, "/")+1:]}
	if _, err := s.CheckWrites(t.Context(), tx, []string{sampleKey}); err != sqlfiles.ErrUnavailable {
		t.Fatal("missing binding")
	}
	s.Native = func(string, *sql.DB) bool { return false }
	if _, err := s.CheckWrites(t.Context(), tx, []string{sampleKey}); err != sqlfiles.ErrUnavailable {
		t.Fatal("binding mismatch")
	}
	t.Log("evidence absent and negative application binding callbacks fail closed")
}

func TestSQLObjectFieldsPostgres(t *testing.T) {
	f := newFixture(t, "native")
	h := f.member
	file(t, h, sampleKey, sampleBody)
	ref := sourcePrefix + sampleKey
	path := base(h) + "/templates"
	before := state(t, h)
	for _, tc := range []struct{ key, value, field string }{
		{"sqlVersion", "", "sqlVersion"}, {"sqlVersion", strings.Repeat("1", 65), "sqlVersion"},
		{"sqlContent", "-- inline", "sqlContent"}, {"kittingFile", "other.sql", "sqlContent"},
		{"secretExtra", "secret-marker", "connectionRef"}, {"SQLFILE", ref, "SQLFILE"},
		{"sqlFile", "object://delivery/" + sampleKey, "sqlFile"}, {"sqlFile", sampleKey, "sqlFile"},
		{"sqlFile", "file://delivery/" + sampleKey, "sqlFile"},
		{"sqlFile", "size:S3File:" + sampleKey, "sqlFile"}, {"sqlFile", "s3://other/" + sampleKey, "sqlFile"},
		{"sqlFile", "s3://user:secret-marker@delivery/" + sampleKey, "sqlFile"},
	} {
		tpl := template(ref)
		tpl["steps"].([]document)[0]["config"].(document)[tc.key] = tc.value
		body := request(t, h, "POST", path, tpl, 422, nil, nil)
		if !bytes.Contains(body, []byte("steps[0].config."+tc.field)) {
			t.Fatal("wrong field", tc.key)
		}
	}
	bad := template(sourcePrefix + "missing.sql")
	badStep := bad["steps"].([]document)[0]
	badStep["key"], badStep["disable"] = "second", true
	pair := template(ref)
	pair["steps"] = append(pair["steps"].([]document), badStep)
	if !bytes.Contains(request(t, h, "POST", path, pair, 409, nil, nil), []byte("steps[1].config.sqlFile")) {
		t.Fatal("mixed batch source")
	}
	if !bytes.Contains(request(t, h, "POST", path+"/import", document{"formatVersion": 1, "template": template(sourcePrefix + "missing.sql")}, 409, nil, nil), []byte("steps[0].config.sqlFile")) {
		t.Fatal("imported source")
	}
	if before != state(t, h) {
		t.Fatal("field validation wrote data")
	}
	t.Log("evidence original version and source validation, credential and alias rejection, import and disabled step rechecked")
}
