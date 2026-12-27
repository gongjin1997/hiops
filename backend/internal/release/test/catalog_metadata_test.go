package release_test

import (
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"hiops/internal/app"
	"hiops/internal/httpx"
	"hiops/internal/store"
	"hiops/internal/testkit"
)

func TestReleaseCatalogMetadataPostgres(t *testing.T) {
	dsn := os.Getenv(testkit.DatabaseEnv)
	if dsn == "" {
		t.Skip("requires isolated Postgres")
	}
	db := testkit.FreshDB(t, dsn)
	s, err := app.New(t.Context(), db, app.Options{AdminPassword: rand.Text() + "-2Aa", EnvironmentDSN: dsn})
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
	manifest := `{"kind":"elasticsearch","version":"8.7.1","sha512":"` + strings.Repeat("a", 128) + `"}`
	for version, raw := range map[string]string{"elf": "\x7fELFfixture", "manifest": manifest, "large": manifest + strings.Repeat(" ", 4096), "legacy": "unrecognized"} {
		creator := "initial-admin"
		if version == "legacy" {
			creator = "migration"
		}
		if _, err = env.Exec(`INSERT INTO software_artifacts(id,environment_id,artifact_type,name,version,filename,body,storage_kind,created_by)
 VALUES($1,'main','release','fixture',$1,'misleading.tar.gz',$2,'inline',$3)`, version, []byte(raw), creator); err != nil {
			t.Fatal(err)
		}
	}
	req := httptest.NewRequest("GET", "/api/v1/environments/main/artifacts", nil)
	req.AddCookie(&http.Cookie{Name: httpx.SessionCookieName, Value: session})
	w := httptest.NewRecorder()
	s.Handler(nil).ServeHTTP(w, req)
	var list struct {
		Items []struct{ Version, CreatedBy, CreatedAt, PackageFormat string }
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &list) != nil || len(list.Items) != 4 {
		t.Fatal("artifact list", w.Code)
	}
	for _, v := range list.Items {
		if v.PackageFormat != map[string]string{"elf": "executable", "manifest": "elasticsearch-tar"}[v.Version] {
			t.Fatal("incorrect format", v.Version)
		}
		if v.Version == "legacy" {
			if v.CreatedBy != "" || v.CreatedAt != "" {
				t.Fatal("migration attributed as upload")
			}
		} else if v.CreatedBy != "initial-admin" || v.CreatedAt == "" {
			t.Fatal("missing upload metadata")
		}
	}
}
