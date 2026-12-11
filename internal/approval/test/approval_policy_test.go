package approval_test

import (
	"testing"

	"hiops/internal/approval"
	"hiops/internal/testkit"
)

func TestHighRiskPolicyAndProtectedTargetEnforcementPostgres(t *testing.T) {
	if len(approval.AllHighRiskOperations) < 4 {
		t.Fatalf("expected built-in high-risk operation catalog, got %d", len(approval.AllHighRiskOperations))
	}

	db := testkit.Postgres(t)
	ctx := t.Context()
	if _, err := db.ExecContext(ctx, `
CREATE TABLE env_targets (
 project_id text NOT NULL,
 slug text NOT NULL,
 name text NOT NULL,
 protected boolean NOT NULL DEFAULT false,
 revision integer NOT NULL DEFAULT 1,
 PRIMARY KEY(project_id, slug)
);
CREATE TABLE release_change_plans (
 id text PRIMARY KEY,
 project_id text NOT NULL,
 environment text NOT NULL,
 state text NOT NULL
);
INSERT INTO env_targets(project_id, slug, name, protected) VALUES
 ('main', 'staging', '预发', false),
 ('main', 'prod', '生产', true);
INSERT INTO release_change_plans(id, project_id, environment, state) VALUES
 ('chg-draft', 'main', 'prod', 'submitted'),
 ('chg-ok', 'main', 'prod', 'approved');
`); err != nil {
		t.Fatal(err)
	}

	// Non-protected target passes without change plan.
	target, chg, err := approval.EnforceProtectedTargetChange(ctx, db, "main", "staging", "")
	if err != nil || target != "staging" || chg != "" {
		t.Fatalf("non-protected target failed: target=%q chg=%q err=%v", target, chg, err)
	}

	// Protected target without change plan must be rejected.
	if _, _, err := approval.EnforceProtectedTargetChange(ctx, db, "main", "prod", ""); err == nil {
		t.Fatal("expected protected target without change plan to be rejected")
	}

	// Protected target with unapproved (submitted) change plan must be rejected.
	if _, _, err := approval.EnforceProtectedTargetChange(ctx, db, "main", "prod", "chg-draft"); err == nil {
		t.Fatal("expected protected target with submitted change plan to be rejected")
	}

	// Protected target with approved change plan passes.
	target, chg, err = approval.EnforceProtectedTargetChange(ctx, db, "main", "prod", "chg-ok")
	if err != nil || target != "prod" || chg != "chg-ok" {
		t.Fatalf("protected target with approved change plan failed: target=%q chg=%q err=%v", target, chg, err)
	}

	// Dynamic hosts with protected target in environment without change plan must fail closed (Issue 10).
	if _, _, err := approval.EnforceProtectedTargetHosts(ctx, db, "main", "", "", nil, true, true); err == nil {
		t.Fatal("expected dynamic hosts in project with protected targets to require approved change plan")
	}
}
