package previous_test

import (
	"hiops/internal/migrate/previous"
	"testing"

	"hiops/internal/deploy/apicall"
)

func TestMigrateLegacySendAPIInSteps(t *testing.T) {
	steps := []any{
		map[string]any{
			"stepType":    "sendAPI",
			"stepName":    "signed-call",
			"apiUrl":      "https://api.example.invalid/v1/deploy",
			"apigSign":    true,
			"apigSignKey": "old-key",
		},
		map[string]any{
			"stepType": "sendAPI",
			"stepName": "unsigned-call",
			"apiUrl":   "https://api.example.invalid/v1/health",
			"apigSign": false,
		},
	}
	changed, flagged := previous.MigrateLegacySendAPIInSteps(steps)
	if !changed || flagged != 1 {
		t.Fatalf("expected changed=true flagged=1, got changed=%v flagged=%d", changed, flagged)
	}
	first := steps[0].(map[string]any)
	if first["authMigrationStatus"] != apicall.SendAPIAuthMigrationRequired {
		t.Fatalf("expected authMigrationStatus=%q, got %+v", apicall.SendAPIAuthMigrationRequired, first)
	}
	if _, exists := first["apigSign"]; exists {
		t.Fatal("retired signing flag should be removed")
	}
	if _, exists := first["apigSignKey"]; exists {
		t.Fatal("retired signing key should be removed")
	}
	second := steps[1].(map[string]any)
	if _, exists := second["authMigrationStatus"]; exists {
		t.Fatalf("unsigned step should not be flagged for auth reconfiguration: %+v", second)
	}
}
