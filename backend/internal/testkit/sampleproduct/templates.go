package sampleproduct

import (
	"database/sql"
	"testing"

	deployapi "hiops/internal/deploy/api"
)

// SaveTemplate creates one test template directly in an environment.
func SaveTemplate(t *testing.T, db *sql.DB, env string, tpl deployapi.TemplateRecord) deployapi.TemplateRecord {
	t.Helper()
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	saved, err := deployapi.SaveTemplate(t.Context(), tx, env, "fixture", tpl)
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		t.Fatal(err)
	}
	return saved
}
