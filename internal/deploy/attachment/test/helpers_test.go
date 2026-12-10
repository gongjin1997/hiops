package attachment_test

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"hiops/internal/deploy/attachment"
	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/model"
	"hiops/internal/objectstore"
	"hiops/internal/software"
	"hiops/internal/store"
	"hiops/internal/testkit"
)

func modelDB(t *testing.T) *sql.DB {
	t.Helper()
	db := testkit.Postgres(t)
	const deployDocDDL = `CREATE TABLE IF NOT EXISTS ` + store.LegacyTablePrefix + `deployment_doc (
 family text NOT NULL, id text NOT NULL, payload jsonb NOT NULL CHECK(jsonb_typeof(payload)='object'), seq bigint GENERATED ALWAYS AS IDENTITY, PRIMARY KEY(family,id)
);`
	if _, err := db.Exec(deployDocDDL + contract.Schema + software.UnifiedArtifactSchema); err != nil {
		t.Fatal(err)
	}
	return db
}

func registerAttachmentMux(m *http.ServeMux, db *sql.DB, access func(http.Handler) http.Handler, audit func(*http.Request, string, string)) {
	registerAttachmentMuxWithSources(m, db, access, audit, nil, contract.StorageSources{})
}

func registerAttachmentMuxWithStorage(m *http.ServeMux, db *sql.DB, access func(http.Handler) http.Handler, audit func(*http.Request, string, string), provider *contract.Provider, objects objectstore.ObjectStore, key ...string) {
	sources := contract.StorageSources{Objects: objects}
	if len(key) > 0 {
		sources.CredentialKey = key[0]
	}
	registerAttachmentMuxWithSources(m, db, access, audit, provider, sources)
}

func registerAttachmentMuxWithSources(m *http.ServeMux, db *sql.DB, access func(http.Handler) http.Handler, audit func(*http.Request, string, string), provider *contract.Provider, sources contract.StorageSources) {
	base := contract.NewService(db, audit, provider, sources)
	mdl := model.New(base)
	mdl.RegisterModels(m, access)
	mdl.RegisterVersionedModels(m, access)
	mdl.RegisterGroups(m, access)
	mdl.RegisterConfigQueries(m, access)
	att := attachment.New(base)
	att.RegisterArchives(m, access)
	att.RegisterUploads(m, access)
	att.RegisterGroupArchives(m, access)
	att.RegisterObjectPush(m, access)
}

func modelRequest(m http.Handler, action, app, body string) (contract.Document, error) {
	r := httptest.NewRequest(http.MethodPost, contract.Prefix+"/"+action, strings.NewReader(body))
	r.Header.Set("appid", app)
	r.Header.Set("userid", "trusted-account")
	w := httptest.NewRecorder()
	m.ServeHTTP(w, r)
	var out contract.Document
	if w.Code != http.StatusOK {
		return nil, fmt.Errorf("unexpected HTTP %d: %s", w.Code, w.Body)
	}
	return out, json.Unmarshal(w.Body.Bytes(), &out)
}

func appDeployRequest(m http.Handler, method, path, app, body string) (contract.Document, error) {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("appid", app)
	r.Header.Set("userid", "trusted-account")
	w := httptest.NewRecorder()
	m.ServeHTTP(w, r)
	var out contract.Document
	if w.Code != http.StatusOK {
		return nil, fmt.Errorf("unexpected HTTP %d: %s", w.Code, w.Body)
	}
	return out, json.Unmarshal(w.Body.Bytes(), &out)
}

func appDeployFixture(t *testing.T, mux http.Handler) func(string, string, string, string, string) contract.Document {
	t.Helper()
	return func(method, path, app, body, code string) contract.Document {
		t.Helper()
		out, err := appDeployRequest(mux, method, path, app, body)
		if err != nil || out.String("code") != code {
			t.Fatalf("%s: got %v, %v, want %s", path, out, err, code)
		}
		return out
	}
}
