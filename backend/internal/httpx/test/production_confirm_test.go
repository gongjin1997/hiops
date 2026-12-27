package httpx_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"hiops/internal/httpx"
	"hiops/internal/testkit"
)

func TestCheckProductionConfirm(t *testing.T) {
	// Non-production classes never require confirmation.
	for _, cls := range []string{"", "development", "staging", "custom"} {
		if err := httpx.CheckProductionConfirm(cls, "演示预发", ""); err != nil {
			t.Errorf("class=%q should not require confirm, got %v", cls, err)
		}
	}

	// Production with missing or wrong name returns 422 production_confirm_required.
	for _, input := range []string{"", "   ", "wrong-env", "核心生产环境-extra"} {
		err := httpx.CheckProductionConfirm("production", "核心生产环境", input)
		if err == nil {
			t.Fatalf("production with confirm=%q should fail", input)
		}
		var re *httpx.ReleaseError
		if !errors.As(err, &re) || re.Status != http.StatusUnprocessableEntity || re.Code != httpx.ErrCodeProductionConfirmRequired {
			t.Fatalf("confirm=%q: expected 422 %s, got %+v", input, httpx.ErrCodeProductionConfirmRequired, err)
		}
		if !strings.Contains(re.Message, "核心生产环境") {
			t.Fatalf("expected env name in message, got %q", re.Message)
		}
		w := httptest.NewRecorder()
		httpx.RespondReleaseError(w, err)
		if w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), httpx.ErrCodeProductionConfirmRequired) {
			t.Fatalf("RespondReleaseError got %d %s", w.Code, w.Body.String())
		}
	}

	// Exact match (with optional surrounding whitespace) passes.
	if err := httpx.CheckProductionConfirm("production", "核心生产环境", " 核心生产环境 "); err != nil {
		t.Fatalf("exact production confirm should pass, got %v", err)
	}
}

func TestRequireProductionConfirmPostgres(t *testing.T) {
	dsn := os.Getenv("HIOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set HIOPS_TEST_DATABASE_URL to run PostgreSQL test")
	}
	db := testkit.FreshDB(t, dsn)
	if _, err := db.Exec(`
CREATE TABLE env_environments (
  id text PRIMARY KEY,
  name text NOT NULL,
  environment_class text NOT NULL
);
INSERT INTO env_environments(id, name, environment_class) VALUES
  ('env-prod', '华东核心生产', 'production'),
  ('env-stg', '预发演练环境', 'staging');
`); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := httpx.RequireProductionConfirm(ctx, db, "env-stg", ""); err != nil {
		t.Fatalf("staging should pass without confirm, got %v", err)
	}
	if err := httpx.RequireProductionConfirm(ctx, db, "env-prod", ""); err == nil {
		t.Fatal("production without confirm must fail")
	}
	if err := httpx.RequireProductionConfirm(ctx, db, "env-prod", "错误的名称"); err == nil {
		t.Fatal("production with wrong confirm must fail")
	}
	if err := httpx.RequireProductionConfirm(ctx, db, "env-prod", "华东核心生产"); err != nil {
		t.Fatalf("production with exact name must pass, got %v", err)
	}
}
