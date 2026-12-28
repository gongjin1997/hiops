package sampleproduct

import (
	"database/sql"
	"testing"

	deployapi "hiops/internal/deploy/api"
)

// SaveTemplate stores a deployment template without the checks of the API, as
// an import of a product version does.
func SaveTemplate(t *testing.T, db *sql.DB, tpl deployapi.TemplateRecord) deployapi.TemplateRecord {
	t.Helper()
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	saved, err := deployapi.SaveTemplate(t.Context(), tx, "fixture", tpl)
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		t.Fatal(err)
	}
	return saved
}
