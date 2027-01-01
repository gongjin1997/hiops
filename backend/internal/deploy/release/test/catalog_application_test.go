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
	"hiops/internal/delivery/wire"
	"hiops/internal/deploy/release"
	"hiops/internal/httpx"
	"hiops/internal/store"
	"hiops/internal/testkit"
)

func TestReleaseConfigApplicationPostgres(t *testing.T) {
	dsn := os.Getenv(testkit.DatabaseEnv)
	if dsn == "" {
		t.Skip("requires isolated Postgres")
	}
	db := testkit.FreshDB(t, dsn)
	s, err := app.New(t.Context(), db, app.Options{Delivery: wire.Options{CredentialKey: testkit.FileKey}, AdminPassword: rand.Text() + "-Aa2", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}

	env := s.DB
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
	if _, err = db.Exec(`INSERT INTO env_apps(environment_id,slug,name) VALUES('main','app-a','A'),('main','app-b','B')`); err != nil {
		t.Fatal(err)
	}
	testkit.SeedArtifact(t, env, testkit.Artifact{ID: "sample", Env: "main", Name: "fixture", Version: "1", Content: []byte("data")})
	upload := func(body string) string {
		return testkit.ConfigUpload(t, db, "main", "initial-admin", s.IAM.CredentialKey, body)
	}
	data := obj{"application": "app-a", "name": "settings", "uploadId": upload("first")}
	cfg := call("POST", "config-center/files", data, 201)
	data["uploadId"] = upload("second")
	data["application"] = "app-b"
	call("POST", "config-center/files", data, 409)
	data["application"] = "unknown"
	call("POST", "config-center/files", data, 422)
	path := "config-center/files/" + cfg["id"].(string)
	second := call("PUT", path, obj{"expectedVersion": 1, "uploadId": upload("next")}, 200)
	call("PUT", path, obj{"expectedVersion": 1, "uploadId": upload("stale")}, 409)
	call("PUT", path, obj{"expectedVersion": 2, "uploadId": upload("other"), "application": "app-b"}, 400)
	if cfg["application"] != "app-a" || second["application"] != "app-a" || len(call("GET", path+"/versions", nil, 200)["items"].([]any)) != 2 {
		t.Fatal("file binding")
	}
	for _, id := range []any{cfg["versionId"], second["versionId"]} {
		for _, slug := range []string{"app-a", "app-b"} {
			tx, err := db.BeginTx(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			_, err = release.ReadReleasePayload(t.Context(), tx, "main", release.ReleaseInput{Application: slug, ConfigVersionID: id.(string), ArtifactID: "sample"}, testkit.FileKey)
			tx.Rollback()
			if (err == nil) != (slug == "app-a") {
				t.Fatal("wrong application match", slug, err)
			}
		}
	}
}
