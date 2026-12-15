package sqlfiles_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"hiops/internal/app"
	deployapi "hiops/internal/deploy/api"
	"hiops/internal/httpx"
	"hiops/internal/openapi"
)

func TestKittingSQLAccessPostgres(t *testing.T) {
	f := newFixture(t, "native")
	h := f.member
	versionFile(t, h, kitID, kitPath, "sql", sampleBody)
	inline(t, h, kitPath, sampleBody)
	endpoint := kitURL(h, kitID, kitPath, digest(sampleBody))
	before := state(t, h)
	anon := *h
	anon.AdminCookie, anon.CSRFCookie = nil, nil
	checkKit(t, &anon, endpoint, 401)
	execFixture(t, h.DB, `DELETE FROM iam_memberships WHERE project_id='main' AND user_id=(SELECT id FROM iam_users WHERE username='admin')`)
	checkKit(t, f.admin, endpoint, 403)
	verifyKit(t, h, kitID, kitPath, sampleBody)
	var other struct{ ID string }
	request(t, f.admin, "POST", "/api/v1/system/environments", document{"name": "kit-other", "class": "staging", "stageRoot": t.TempDir() + "/stage"}, 201, &other, nil)
	b := *h
	b.EnvID = other.ID
	otherURL := kitURL(&b, kitID, kitPath, digest(sampleBody))
	checkKit(t, &b, otherURL, 404)
	request(t, f.admin, "PUT", strings.Replace(f.role, "/main/", "/"+b.EnvID+"/", 1), document{"level": "operate"}, 200, nil, nil)
	checkKit(t, &b, otherURL, 409)
	inline(t, &b, kitPath, "-- distinct")
	checkKit(t, &b, otherURL, 409)
	inline(t, &b, kitPath, sampleBody)
	verifyKit(t, &b, kitID, kitPath, sampleBody)
	execFixture(t, h.DB, `UPDATE delivery_product_versions SET scope='env_local',env_id='main',format_version=1 WHERE id=$1`, kitID)
	checkKit(t, &b, otherURL, 404)
	verifyKit(t, h, kitID, kitPath, sampleBody)
	execFixture(t, h.DB, `UPDATE delivery_product_versions SET status='importing' WHERE id=$1`, kitID)
	checkKit(t, h, endpoint, 404)
	execFixture(t, h.DB, `UPDATE delivery_product_versions SET status='ready' WHERE id=$1`, kitID)
	request(t, f.admin, "PUT", f.role, document{"level": "read"}, 200, nil, nil)
	checkKit(t, h, endpoint, 403)
	request(t, f.admin, "PUT", f.role, document{"level": "operate"}, 200, nil, nil)
	verifyKit(t, h, kitID, kitPath, sampleBody)
	execFixture(t, h.DB, `DELETE FROM iam_memberships WHERE project_id='main' AND user_id=(SELECT id FROM iam_users WHERE username='sql-editor')`)
	checkKit(t, h, endpoint, 404)
	if state(t, h) != before {
		t.Fatal("read mutated template state")
	}
	t.Log("evidence unauthenticated 401, non-member admin and read-only member 403, revoked or invisible 404, shared v2 and owner-only v1, identical paths in two distinct databases")
}

func TestKittingSQLParametersPostgres(t *testing.T) {
	f := newFixture(t, "native")
	h := f.member
	sha := digest(sampleBody)
	good := kitURL(h, kitID, kitPath, sha)
	invalid := func(endpoint, field string) {
		t.Helper()
		raw := checkKit(t, h, endpoint, 400)
		if !bytes.Contains(raw, []byte(`"field":"`+field+`"`)) {
			t.Fatal("wrong field", field)
		}
	}
	for _, field := range []string{"versionId", "relPath", "sha256"} {
		invalid(good+"&"+field+"=x", field)
	}
	for _, id := range []string{"", "  ", " version", "v\x00", "v\n1"} {
		invalid(kitURL(h, id, kitPath, sha), "versionId")
	}
	for _, s := range []string{"", strings.Repeat("z", 64), "sha256:" + sha, strings.ToUpper(sha)} {
		invalid(kitURL(h, kitID, kitPath, s), "sha256")
	}
	for _, rel := range []string{"", "/a.sql", "/tmp/secret-marker.sql", "db/../a.sql", "db\\a.sql", "./a.sql", "db//a.sql", "a.sql ", "db/ a.sql", "a\n.sql", "a\u202E.sql", "file.yaml", "a?.sql", "blob:S3File:x.sql", "s3://delivery/a.sql", httpx.LegacyStoreScheme + "delivery/a.sql", "%2e%2e/file.sql", "a%2Fb.sql", "a%255c.sql", strings.Repeat("x", 509) + ".sql"} {
		invalid(kitURL(h, kitID, rel, sha), "relPath")
	}
	versionFile(t, h, kitID, kitPath, "sql", sampleBody)
	execFixture(t, h.EnvDB(), `ALTER TABLE software_artifacts RENAME TO missing_attachments`)
	checkKit(t, h, kitURL(h, kitID, "unregistered.sql", sha), 404)
	checkKit(t, h, kitURL(h, kitID, kitPath, strings.Repeat("a", 64)), 409)
	checkKit(t, h, good, 500)
	t.Log("evidence malformed or duplicate inputs 400 by field, unregistered path 404, stale digest 409 before lookup, unexpected read error sanitized 500")
}

func TestKittingSQLReadGatePostgres(t *testing.T) {
	f := newFixture(t, "native")
	h := f.member
	db, appID := h.EnvDB(), h.EnvServer().LegacyAppID()
	actor := httpx.Actor{ID: f.role[strings.LastIndex(f.role, "/")+1:]}
	calls := 0
	svc := deployapi.NewService(deployapi.Options{
		Routes: httpx.NewRouteRegistry("", nil),
		ProjectAuth: func(_ http.ResponseWriter, _ *http.Request, role string) (httpx.Actor, bool) {
			if role != "operator" {
				t.Fatal("role")
			}
			return actor, true
		},
		OpenEnvDB: func(context.Context, string) (*sql.DB, string, error) { return db, appID, nil },
	})
	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)
	endpoint := kitURL(h, kitID, kitPath, digest(sampleBody))
	check := func(status, n int) {
		t.Helper()
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("GET", endpoint, nil))
		if w.Code != status || calls != n {
			t.Fatal("read gate", w.Code, calls)
		}
	}
	versionFile(t, h, kitID, kitPath, "sql", sampleBody)
	check(409, 0)
	svc.CheckKittingSQL = func(ctx context.Context, env string, source *sql.DB, tx *sql.Tx, app, rel string) (int64, string, error) {
		calls++
		var ro, iso string
		if err := tx.QueryRowContext(ctx, `SELECT current_setting('transaction_read_only'),current_setting('transaction_isolation')`).Scan(&ro, &iso); err != nil || ro != "on" || iso != "repeatable read" {
			t.Fatal("read snapshot")
		}
		if source != db || app != appID || env != h.EnvID || rel != kitPath {
			t.Fatal("wrong binding")
		}
		return int64(len(sampleBody)), digest(sampleBody), nil
	}
	check(200, 1)
	execFixture(t, h.DB, `UPDATE delivery_version_files SET sha256=repeat('0',64) WHERE version_id=$1`, kitID)
	check(409, 1)
	execFixture(t, h.DB, `UPDATE delivery_product_versions SET status='importing' WHERE id=$1`, kitID)
	check(404, 1)
	request(t, f.admin, "PUT", f.role, document{"level": "read"}, 200, nil, nil)
	check(403, 1)
	t.Log("evidence no callback fails closed, one verified read on read-only repeatable snapshot, zero new reads on conflict hidden version or permission loss")
}

func TestKittingSQLContractPostgres(t *testing.T) {
	f := newFixture(t, "native")
	var live openapi.Document
	f.admin.API("GET", "/api/v1/openapi.json", nil, 200, &live)
	doc, specs := app.CollectOpenAPIWithSpecs()
	const route = "/environments/{project}/deploy" + kitRoute
	n := 0
	for _, r := range specs {
		if r.Pattern != route {
			continue
		}
		n++
		if r.Method != "GET" || r.Scope != httpx.ScopeEnvironment || r.Permission != "deploy.template:write" || r.EnvParam != "project" || r.Response == nil || r.Request != nil {
			t.Fatal("route")
		}
	}
	if n != 1 {
		t.Fatal("expected one endpoint")
	}
	for _, d := range []openapi.Document{doc, live} {
		b, _ := json.Marshal(d.Paths[route]["get"])
		for _, part := range []string{`"name":"versionId"`, `"name":"relPath"`, `"name":"sha256"`, "delivery.project:read", "#/components/schemas/KittingSQLFile"} {
			if !bytes.Contains(b, []byte(part)) {
				t.Fatal("missing", part)
			}
		}
		b, _ = json.Marshal(d.Components.Schemas["KittingSQLFile"])
		var schema struct {
			Properties map[string]any
			Required   []string
		}
		if json.Unmarshal(b, &schema) != nil || len(schema.Properties) != 4 || len(schema.Required) != 4 {
			t.Fatal("shape")
		}
		for _, key := range []string{"versionId", "relPath", "sha256", "sizeBytes"} {
			if schema.Properties[key] == nil {
				t.Fatal("missing property")
			}
		}
	}
	t.Log("evidence offline and live API descriptions match the one GET and four required properties")
}
