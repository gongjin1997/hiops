package release_test

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"hiops/internal/app"
	"hiops/internal/httpx"
	"hiops/internal/release"
	"hiops/internal/store"
	"hiops/internal/testkit"
)

func TestReleaseConfigApplicationPostgres(t *testing.T) {
	dsn := os.Getenv(testkit.DatabaseEnv)
	if dsn == "" {
		t.Skip("requires isolated Postgres")
	}
	db := testkit.FreshDB(t, dsn)
	s, err := app.New(t.Context(), db, app.Options{AdminPassword: rand.Text() + "-Aa2", EnvironmentDSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	env, err := s.OpenEnvironmentDB(t.Context(), "main")
	if err != nil {
		t.Fatal(err)
	}
	session := rand.Text()
	if _, err = db.Exec(`INSERT INTO iam_sessions(token_hash,user_id,expires_at) VALUES($1,'initial-admin',now()+interval '1 hour')`, store.TokenDigest(session)); err != nil {
		t.Fatal(err)
	}
	h := s.Handler(nil)
	type obj = map[string]any
	call := func(method, path string, body obj, status int) obj {
		t.Helper()
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(method, "/api/v1/environments/main/"+path, bytes.NewReader(raw))
		r.Header.Set("Content-Type", "application/json")
		r.AddCookie(&http.Cookie{Name: httpx.SessionCookieName, Value: session})
		r.Header.Set("Idempotency-Key", store.UID())
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		var out obj
		if w.Code != status || json.Unmarshal(w.Body.Bytes(), &out) != nil {
			t.Fatalf("%s %s got %d want %d", method, path, w.Code, status)
		}
		return out
	}
	if _, err = db.Exec(`INSERT INTO env_apps(project_id,slug,name) VALUES('main','app-a','A'),('main','app-b','B')`); err != nil {
		t.Fatal(err)
	}
	if _, err = env.Exec(`INSERT INTO software_artifacts(id,project_id,app_id,artifact_type,name,version,digest,body,storage_kind)
 VALUES('sample','main','main','release','fixture','1',$1,$2,'inline')`, release.ReleaseHash([]byte("data")), []byte("data")); err != nil {
		t.Fatal(err)
	}
	data := obj{"application": "app-a", "environment": "staging", "name": "settings", "content": "first"}
	cfg := call("POST", "configs", data, 201)
	data["application"] = "app-b"
	call("POST", "configs", data, 409)
	data["application"] = "unknown"
	call("POST", "configs", data, 422)
	path := "configs/" + cfg["id"].(string)
	second := call("PUT", path, obj{"expectedVersion": 1, "content": "next"}, 200)
	call("PUT", path, obj{"expectedVersion": 1, "content": "stale"}, 409)
	call("PUT", path, obj{"expectedVersion": 2, "content": "other", "application": "app-b"}, 400)
	if cfg["application"] != "app-a" || second["application"] != "app-a" || len(call("GET", path+"/versions", nil, 200)["items"].([]any)) != 2 {
		t.Fatal("file binding")
	}
	for _, id := range []any{cfg["versionId"], second["versionId"]} {
		for _, slug := range []string{"app-a", "app-b"} {
			tx, err := db.BeginTx(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			_, err = release.ReadReleasePayloadWithKey(t.Context(), tx, "main", release.ReleaseInput{Application: slug, ConfigVersionID: id.(string), ArtifactID: "sample", Environment: "staging"}, "")
			tx.Rollback()
			if (err == nil) != (slug == "app-a") {
				t.Fatal("wrong application match", slug, err)
			}
		}
	}
	call("POST", "settings/commands", obj{"action": "parameters", "environment": "staging", "tag": "params", "revision": 0, "body": obj{"pool": 4}}, 200)
	mat := call("POST", "settings/commands", obj{"action": "materialize", "environment": "staging", "tag": "params", "sourceRevision": 1, "name": "materialized", "revision": 0}, 200)
	call("POST", "settings/commands", obj{"action": "promote", "environment": "production", "sourceVersion": mat["id"], "name": "materialized", "revision": 0}, 200)
	var n int
	if err = env.QueryRow(`SELECT count(*) FROM config_files f JOIN config_file_revisions r ON r.file_id=f.id WHERE f.release_application='' AND r.source_kind IN('materialize','promote')`).Scan(&n); err != nil || n != 2 {
		t.Fatal("provenance", n, err)
	}
}
