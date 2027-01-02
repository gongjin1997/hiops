package version_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"
	"time"

	"hiops/internal/delivery/version"
	"hiops/internal/httpx"
	"hiops/internal/testkit"
	"hiops/internal/testkit/sampleproduct"

	"github.com/lib/pq"
)

const n06System = "/api/v1/system/product-versions"

func n06List(env string) string        { return "/api/v1/environments/" + env + "/product-versions" }
func n06Detail(id string) string       { return n06System + "/" + url.PathEscape(id) }
func n06Scripts(env, id string) string { return n06List(env) + "/" + url.PathEscape(id) + "/scripts" }
func n06Diff(from, to string) string {
	return n06System + "/diff?from=" + url.QueryEscape(from) + "&to=" + url.QueryEscape(to)
}

// Use production session and token middleware. Never log response bodies or credentials.
type versionClient struct {
	h       *sampleproduct.ClusterHarness
	headers map[string]string
}

func (c versionClient) get(t *testing.T, path string, status int, out any) []byte {
	t.Helper()
	res := c.h.DoRaw("GET", path, nil, c.headers)
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal("read response")
	}
	if res.StatusCode != status {
		t.Errorf("GET status %d, want %d", res.StatusCode, status)
		return nil
	}
	if status == 404 {
		var env httpx.ErrorEnvelope
		if json.Unmarshal(raw, &env) != nil || env.Error.Code != httpx.ErrCodeNotFound {
			t.Error("expected generic NOT_FOUND envelope")
		}
	}
	if out != nil && json.Unmarshal(raw, out) != nil {
		t.Error("invalid response shape")
	}
	return raw
}

func (c versionClient) hidden(t *testing.T, path, missing string) {
	t.Helper()
	if !bytes.Equal(c.get(t, path, 404, nil), c.get(t, missing, 404, nil)) {
		t.Error("response differs from absent version")
	}
}

func (c versionClient) visible(t *testing.T, path string, want ...string) {
	t.Helper()
	var list struct {
		Items []version.ProductVersion
		Total int
	}
	c.get(t, path, 200, &list)
	ids := make([]string, 0, len(list.Items))
	for _, item := range list.Items {
		ids = append(ids, item.ID)
	}
	slices.Sort(ids)
	slices.Sort(want)
	if !slices.Equal(ids, want) || list.Total != len(want) {
		t.Error("unexpected version list scope")
	}
}

func n06Account(t *testing.T, h *sampleproduct.ClusterHarness, name, env, level string) (versionClient, string) {
	t.Helper()
	var account struct {
		Account           struct{ ID string }
		TemporaryPassword string
	}
	h.API("POST", "/api/v1/accounts", map[string]string{"username": name, "name": name}, 201, &account)
	if env != "" {
		h.API("PUT", "/api/v1/system/environments/"+env+"/members/"+account.Account.ID, map[string]string{"level": level}, 200, nil)
	}
	user := *h
	login := func(pass string) {
		t.Helper()
		user.AdminCookie, user.CSRFCookie = nil, nil
		res := user.DoRaw("POST", "/api/v1/login", map[string]string{"username": name, "password": pass}, nil)
		defer res.Body.Close()
		for _, c := range res.Cookies() {
			switch c.Name {
			case httpx.SessionCookieName:
				user.AdminCookie = c
			case httpx.CSRFCookieName:
				user.CSRFCookie = c
			}
		}
		if res.StatusCode != 200 || user.AdminCookie == nil || user.CSRFCookie == nil {
			t.Fatal("test login failed")
		}
	}
	login(account.TemporaryPassword)
	password := "Viewer!8" + rand.Text()
	user.API("POST", "/api/v1/me/password", map[string]string{"current": account.TemporaryPassword, "new": password}, 200, nil)
	login(password)
	return versionClient{h: &user}, account.Account.ID
}

// Versions are shared by the whole platform. Environment routes still need membership.
func TestVersionReadersPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	a, b := h.EnvID, "main"
	if _, err := sampleproduct.BuildVersion(h.KitRoot, "1.0.0", sampleproduct.BuildOptions{}); err != nil {
		t.Fatal("build local manifest")
	}
	var pv version.ProductVersion
	h.API("POST", n06System+"/import", map[string]string{"sourcePath": "1.0.0/" + sampleproduct.ProductCode + "/manifest-v2.json"}, 201, &pv)
	reader, _ := n06Account(t, h, "n06-viewer", a, "read")
	outsider, _ := n06Account(t, h, "n06-unbound", "", "")
	guest := *h
	guest.AdminCookie, guest.CSRFCookie = nil, nil
	anon := versionClient{h: &guest}
	shared := []string{n06System, n06Detail(pv.ID), n06Diff(pv.ID, pv.ID)}
	inEnv := func(env string) []string { return []string{n06List(env), n06Scripts(env, pv.ID)} }
	for _, path := range append(shared, inEnv(a)...) {
		anon.get(t, path, 401, nil)
		res := reader.h.DoRaw("GET", path, nil, nil)
		res.Body.Close()
		if res.StatusCode != 200 || res.Header.Get("Cache-Control") != "no-store" {
			t.Error("version response requires no-store", path)
		}
	}
	for _, path := range shared {
		outsider.get(t, path, 200, nil)
	}
	for _, path := range inEnv(a) {
		outsider.get(t, path, 404, nil)
	}
	for _, path := range inEnv(b) {
		reader.get(t, path, 404, nil)
	}
	var token struct {
		Token string
		Item  struct{ ID string }
	}
	reader.h.API("POST", "/api/v1/me/tokens", map[string]any{"name": "n06-personal", "expiresInDays": 1}, 201, &token)
	bearer := versionClient{h: &guest, headers: map[string]string{"Authorization": "Bearer " + token.Token}}
	bearer.get(t, n06Detail(pv.ID), 200, nil)
	reader.h.API("DELETE", "/api/v1/me/tokens/"+token.Item.ID, nil, 200, nil)
	bearer.get(t, n06Detail(pv.ID), 401, nil)
}

// A transaction publishes the version and its scripts together.
func TestVersionAtomicVisibilityPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedVisibleVersions(t, h)
	admin := versionClient{h: h}
	env := h.EnvID
	execVersionFixture(t, h.DB, `INSERT INTO delivery_version_scripts(id,version_id,script_name,script_type,script_path,file_id,sha256)
 SELECT 'n06-platform','platform','check','shell','bin/test',id,sha256 FROM artifact_files WHERE id=$1`, testkit.ScriptFile(t, h.DB, "", "sample-platform"))
	execVersionFixture(t, h.DB, `UPDATE delivery_product_versions SET upgrade_from=ARRAY['v3'] WHERE id='platform'`)
	incoming := testkit.ScriptFile(t, h.DB, "", "sample-incoming")
	tx, err := h.DB.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(t.Context(), `INSERT INTO delivery_product_versions(id,product,version,manifest_sha256)
 VALUES('incoming','sample','v3','sample')`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(t.Context(), `INSERT INTO delivery_version_scripts(id,version_id,script_name,script_type,script_path,file_id,sha256)
 SELECT 'n06-incoming','incoming','check','shell','bin/test',id,sha256 FROM artifact_files WHERE id=$1`, incoming); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{n06System, n06List(env)} {
		admin.visible(t, path, "platform", "local", "other", "empty")
	}
	for _, id := range []string{"incoming", "\x00"} {
		admin.hidden(t, n06Detail(id), n06Detail("absent"))
		admin.hidden(t, n06Diff(id, "platform"), n06Diff("absent", "platform"))
		admin.hidden(t, n06Diff("platform", id), n06Diff("platform", "absent"))
		admin.hidden(t, n06Scripts(env, id), n06Scripts(env, "absent"))
	}
	admin.get(t, n06System+"/diff?from=platform", 400, nil)
	// A version still being imported is not a change baseline.
	check := func(changed bool) {
		t.Helper()
		var view version.VersionScriptsView
		raw := admin.get(t, n06Scripts(env, "platform"), 200, &view)
		for _, key := range []string{`"contentPreview"`, `"prevContentSample"`, `"previousSha256"`} {
			if bytes.Contains(raw, []byte(key)) {
				t.Errorf("registration returns %s instead of only the change marker", key)
			}
		}
		if len(view.Items) != 1 || view.Items[0].ScriptName != "check" || view.Items[0].ChangedFromPrev != changed {
			t.Errorf("expected one script, changed=%v", changed)
		}
	}
	check(false)
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	admin.get(t, n06Detail("incoming"), 200, nil)
	admin.get(t, n06Scripts(env, "incoming"), 200, nil)
	check(true)

	// The registration tab needs the scripts, their parameters and the
	// registry. Unrelated version data must not stall a status refresh.
	lock, err := h.DB.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback()
	if _, err = lock.ExecContext(t.Context(), `LOCK TABLE delivery_version_services,delivery_version_files,delivery_version_artifacts IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	view, err := h.Server.Versions.GetVersionScriptsForEnv(ctx, env, "platform")
	if err != nil || len(view.Items) != 1 || !view.Items[0].ChangedFromPrev {
		t.Fatalf("read version scripts: count=%d err=%v", len(view.Items), err)
	}
}

// No version child tables exist. An absent second endpoint must be rejected
// even when the first endpoint would fail while loading its body.
func TestVersionCheckedBeforeExpansionPostgres(t *testing.T) {
	db := testkit.Postgres(t)
	db.SetMaxOpenConns(1)
	execVersionFixture(t, db, `CREATE TABLE delivery_product_versions(id text);
 INSERT INTO delivery_product_versions VALUES ('ready');
 SET default_transaction_read_only = on`)
	mux := http.NewServeMux()
	version.NewService(version.Options{DB: db, ActorAuth: func(http.ResponseWriter, *http.Request) (httpx.Actor, bool) { return httpx.Actor{ID: "reader"}, true }}).RegisterRoutes(mux)
	for _, tc := range []struct {
		path   string
		status int
	}{
		{n06Detail("missing"), 404}, {n06Diff("missing", "ready"), 404}, {n06Detail("ready"), 500}, {n06Diff("ready", "ready"), 500},
	} {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("GET", tc.path, nil))
		if w.Code != tc.status || bytes.Contains(w.Body.Bytes(), []byte("delivery_version")) || bytes.Contains(w.Body.Bytes(), []byte("pq:")) {
			t.Errorf("response status %d, expected sanitized %d", w.Code, tc.status)
		}
	}
}

func TestAvailableVersionsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedVisibleVersions(t, h)
	execVersionFixture(t, h.DB, `INSERT INTO delivery_version_services(id,version_id,service_name,position,checks)
 VALUES('a','platform','api',2,'[]'),('b','platform','worker',1,'[]'),('c','local','api',1,'[]');
 UPDATE delivery_product_versions SET disabled_at=now() WHERE id='local'`)
	ids := []string{"platform", "local", "platform", "absent", "", "\x00"}
	got, err := h.Server.Versions.AvailableVersions(t.Context(), ids)
	if err != nil {
		t.Fatal(err)
	}
	a, b := got["platform"], got["local"]
	if len(got) != 2 || len(a.Services) != 2 || a.Services[0].Name != "worker" || a.Services[1].Name != "api" || b.DisabledAt == nil || len(b.Services) != 1 || b.Services[0].Name != "api" {
		t.Fatal("versions not isolated or services out of order")
	}
	if _, err := h.Server.Versions.RequireVersions(t.Context(), "platform", "missing"); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("incomplete version set: %v", err)
	}
}

func TestVersionManifestShapePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedVisibleVersions(t, h)
	admin := versionClient{h: h}
	execVersionFixture(t, h.DB, `INSERT INTO delivery_version_services(id,version_id,service_name,checks)
 VALUES('svc','platform','api','{}');
 UPDATE delivery_product_versions SET connections='{}' WHERE id='local'`)
	for _, id := range []string{"platform", "local"} {
		admin.get(t, n06Detail(id), 500, nil)
		admin.get(t, n06Diff("other", id), 500, nil)
	}
	admin.get(t, n06Detail("other"), 200, nil)
	admin.get(t, n06System, 200, nil)
	admin.get(t, n06List(h.EnvID), 200, nil)
}

func TestVersionTextListsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedVisibleVersions(t, h)
	execVersionFixture(t, h.DB, `INSERT INTO delivery_version_services(id,version_id,service_name) VALUES('svc','platform','api')`)
	execVersionFixture(t, h.DB, `INSERT INTO delivery_version_scripts(id,version_id,script_name,script_type,file_id,sha256) SELECT 'script','platform','start','shell',id,sha256 FROM artifact_files WHERE id=$1`, testkit.ScriptFile(t, h.DB, "", "sample"))
	for _, column := range []string{
		"delivery_product_versions SET upgrade_from",
		"delivery_version_services SET depends_on",
		"delivery_version_services SET artifact_refs",
		"delivery_version_scripts SET params",
	} {
		for _, invalid := range []string{`[null]`, `[["x"]]`, `{x,NULL}`, `{{a,b}}`, `[0:1]={x,y}`} {
			if _, err := h.DB.ExecContext(t.Context(), "UPDATE "+column+"=$1", invalid); err == nil {
				t.Errorf("%s accepted %s", column, invalid)
			}
		}
	}
	refs := []string{`data,api`, `包含"引号`, `a\b`, "NULL"}
	execVersionFixture(t, h.DB, `UPDATE delivery_product_versions SET upgrade_from=ARRAY['1.1','1.0'] WHERE id='platform';
    UPDATE delivery_version_scripts SET params=ARRAY['port','team'];
    UPDATE delivery_version_services SET depends_on=ARRAY['cache','db']`)
	execVersionFixture(t, h.DB, `UPDATE delivery_version_services SET artifact_refs=$1`, pq.Array(refs))
	pv, err := h.Server.Versions.GetVersion(t.Context(), "platform")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(pv.UpgradeFrom, []string{"1.1", "1.0"}) || len(pv.Services) != 1 || len(pv.Scripts) != 1 ||
		!slices.Equal(pv.Services[0].DependsOn, []string{"cache", "db"}) || !slices.Equal(pv.Services[0].ArtifactRefs, refs) ||
		!slices.Equal(pv.Scripts[0].Params, []string{"port", "team"}) {
		t.Error("version text lists changed during read")
	}
}

func TestPlanVersionBatchPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedVisibleVersions(t, h)
	execVersionFixture(t, h.DB, `INSERT INTO delivery_version_services(id,version_id,service_name,checks)
 VALUES ('a','platform','api','[]'), ('b','other','worker','{}')`)
	ctx := t.Context()
	resolve := func(product string, ids ...string) (map[string]version.ProductVersion, error) {
		tx, err := h.DB.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		batch, err := version.LockPlanVersions(ctx, tx, h.EnvID, "", httpx.Actor{ID: "initial-admin", Username: "tester"}, false, nil)
		if err != nil {
			t.Fatal(err)
		}
		versions, err := batch.Resolve(ctx, product, ids, false)
		if err == nil {
			for _, id := range []string{"platform", "local", "empty"} {
				_, lockErr := h.DB.ExecContext(ctx, "SELECT id FROM delivery_product_versions WHERE id=$1 FOR UPDATE NOWAIT", id)
				var pgErr *pq.Error
				if _, read := versions[id]; read {
					if !errors.As(lockErr, &pgErr) || pgErr.Code != "55P03" {
						t.Errorf("version %q was not locked: %v", id, lockErr)
					}
				} else if lockErr != nil {
					t.Errorf("unrelated version %q locked: %v", id, lockErr)
				}
			}
		}
		return versions, err
	}
	got, err := resolve("sample", "platform", "local", "platform")
	if err != nil || len(got) != 2 || len(got["platform"].Services) != 1 || len(got["local"].Services) != 0 {
		t.Fatalf("batch: n=%d err=%v", len(got), err)
	}
	for _, tc := range []struct {
		product string
		ids     []string
		status  int
	}{
		{"sample", []string{"other"}, 500},
		{"sample", []string{"other", "missing"}, 404},
		{"sample", []string{"platform", "absent"}, 404},
		{"sample", []string{"platform", "\x00"}, 404},
		{"different", []string{"platform"}, 404},
	} {
		got, err := resolve(tc.product, tc.ids...)
		var e *httpx.ReleaseError
		if got != nil || !errors.As(err, &e) || e.Status != tc.status {
			t.Errorf("ids=%q want %d got %v", tc.ids, tc.status, err)
		}
	}
}

func TestVersionScriptChangeBaselinePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedVisibleVersions(t, h)
	admin := versionClient{h: h}
	execVersionFixture(t, h.DB, `INSERT INTO delivery_product_versions(id,product,version,name,manifest_sha256) VALUES ('same','sample','v5','sample','fixture')`)
	execVersionFixture(t, h.DB, `INSERT INTO delivery_version_scripts(id,version_id,script_name,script_type,script_path,file_id,sha256)
 SELECT 'diff-'||v.id,v.id,CASE WHEN v.id='other' THEN 'different' ELSE 'check' END,'shell','bin/test',f.id,f.sha256
 FROM delivery_product_versions v JOIN artifact_files f ON f.id=CASE WHEN v.id='local' THEN $1::text ELSE $2 END
 WHERE v.id IN ('local','other','platform','same')`, testkit.ScriptFile(t, h.DB, "", "sample-local"), testkit.ScriptFile(t, h.DB, "", "sample-platform"))
	for _, tc := range []struct {
		label   string
		changed bool
	}{
		{"v3", false}, // 缺少基线版本。
		{"unknown", false},
		{"v4", true}, // 已就绪，尚无脚本。
		{"v0", true}, // 只有其他脚本。
		{"v1", true},
		{"v5", false},
	} {
		if _, err := h.DB.ExecContext(t.Context(), "UPDATE delivery_product_versions SET upgrade_from=ARRAY[$1::text] WHERE id='platform'", tc.label); err != nil {
			t.Fatal(err)
		}
		var view version.VersionScriptsView
		admin.get(t, n06Scripts(h.EnvID, "platform"), http.StatusOK, &view)
		if len(view.Items) != 1 {
			t.Fatalf("%s: unexpected script count %d", tc.label, len(view.Items))
		}
		if got := view.Items[0].ChangedFromPrev; got != tc.changed {
			t.Errorf("%s: changed=%v, want %v", tc.label, got, tc.changed)
		}
	}
}
