package stack_test

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/stack"
	"hiops/internal/software"
	"hiops/internal/testkit"
)

func modelDB(t *testing.T) *sql.DB {
	t.Helper()
	db := testkit.Postgres(t)
	if _, err := db.Exec(contract.SplitSchema + software.UnifiedArtifactSchema); err != nil {
		t.Fatal(err)
	}
	return db
}

func registerStackMux(m *http.ServeMux, db *sql.DB, access func(http.Handler) http.Handler, audit func(*http.Request, string, string)) {
	base := contract.NewService(db, audit, nil, contract.StorageSources{})
	stack.New(base).RegisterStacks(m, access)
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
