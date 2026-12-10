package deploy_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"hiops/internal/deploy"
	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/group"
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
	if _, err := db.Exec(deployDocDDL + deploy.Schema + software.UnifiedArtifactSchema); err != nil {
		t.Fatal(err)
	}
	return db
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

type runtimeStepFixture struct {
	t       *testing.T
	s       contract.Service
	call    func(string, string, string, string, string) contract.Document
	allowed atomic.Bool
}

func (f *runtimeStepFixture) tick() error {
	ctx := f.t.Context()
	if _, err := f.s.DB.ExecContext(ctx, `UPDATE `+store.LegacyTablePrefix+`deployment_doc SET payload=payload-'controlCheckedAt' WHERE payload ? 'controlCheckedAt'`); err != nil {
		return err
	}
	return group.New(f.s).ReconcileLocalControls(ctx, "owner", func(context.Context, string) (bool, error) { return true, nil })
}

func (f *runtimeStepFixture) state(id string) string {
	f.t.Helper()
	var v string
	if err := f.s.DB.QueryRow("SELECT payload->>'status' FROM "+store.LegacyTablePrefix+"deployment_doc WHERE id=$1", id).Scan(&v); err != nil {
		f.t.Fatal(err)
	}
	return v
}

func (f *runtimeStepFixture) task(job, name string) string {
	f.t.Helper()
	var id string
	if err := f.s.DB.QueryRow("SELECT id FROM "+store.LegacyTablePrefix+"deployment_doc WHERE family=$1 AND payload->>'jobId'=$2 AND payload->>'taskName'=$3", contract.TaskFamily, job, name).Scan(&id); err != nil {
		f.t.Fatal(err)
	}
	return id
}

func modelSourceTestRegistry(t *testing.T, rule deploy.IACFileRule) deploy.IACFileRegistry {
	t.Helper()
	raw, err := json.Marshal([]deploy.IACFileRule{rule})
	if err != nil {
		t.Fatal(err)
	}
	registry, err := deploy.ParseIACFileRegistry(string(raw))
	if err != nil {
		t.Fatal(err)
	}
	return registry
}

func modelSourceTestDigest(content string) string {
	digest := sha256.Sum256([]byte(content))
	return hex.EncodeToString(digest[:])
}
