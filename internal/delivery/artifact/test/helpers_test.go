package artifact_test

import (
	"database/sql"
	"net/http"
	"strings"
	"testing"

	"hiops/internal/delivery/artifact"
	"hiops/internal/delivery/wire"
	"hiops/internal/testkit"
)

func isolatedDB(t *testing.T) *sql.DB {
	t.Helper()
	db := testkit.Postgres(t)
	if _, err := db.Exec(wire.ProjectSchema + wire.LogSchema); err != nil {
		t.Fatal(err)
	}
	return db
}

func registerArtifactMux(mux *http.ServeMux, db *sql.DB, configured ...wire.Options) {
	var opts wire.Options
	if len(configured) > 0 {
		opts = configured[0]
	}
	projectID := strings.TrimSpace(opts.ProjectID)
	if projectID == "" {
		projectID = "main"
	}
	base := wire.Service{DB: db, CredentialKey: opts.CredentialKey, ProjectID: projectID}
	artifact.RegisterProjectVersions(mux, nil, opts)
	artifact.RegisterTemplateQueries(mux, base, nil, opts)
	artifact.RegisterRules(mux, base, nil, opts)
	artifact.RegisterRepositories(mux, base, nil, opts)
	artifact.RegisterPackages(mux, base, nil, opts)
	artifact.RegisterObjectTransfer(mux, base, nil, opts)
	artifact.RegisterProjectFiles(mux, nil, opts)
}
