package kitting_test

import (
	"database/sql"
	"net/http"
	"strings"
	"testing"

	"hiops/internal/delivery/artifact"
	"hiops/internal/delivery/kitting"
	"hiops/internal/delivery/kitting/catalog"
	"hiops/internal/delivery/wire"
	"hiops/internal/testkit"
	"hiops/internal/testkit/trackone"
)

func isolatedDB(t *testing.T) *sql.DB {
	t.Helper()
	db := testkit.Postgres(t)
	if _, err := db.Exec(wire.ProjectSchema + wire.LogSchema); err != nil {
		t.Fatal(err)
	}
	return db
}

func registerKittingMux(mux *http.ServeMux, db *sql.DB, wrap func(http.Handler) http.Handler, configured ...wire.Options) {
	var opts wire.Options
	if len(configured) > 0 {
		opts = configured[0]
	}
	projectID := strings.TrimSpace(opts.ProjectID)
	if projectID == "" {
		projectID = "main"
	}
	base := wire.Service{DB: db, CredentialKey: opts.CredentialKey, ProjectID: projectID}
	artifact.RegisterRules(mux, base, wrap, opts)
	artifact.RegisterRepositories(mux, base, wrap, opts)
	artifact.RegisterPackages(mux, base, wrap, opts)
	kitting.RegisterPackageWork(mux, base, wrap, opts)
	catalog.Register(mux, base, wrap, opts)
	kitting.RegisterKittingMove(mux, base, wrap, opts)
	kitting.RegisterImagePublication(mux, base, wrap, opts)
	trackone.RegisterKittingServicePush(mux, base, wrap, opts)
	artifact.RegisterObjectTransfer(mux, base, wrap, opts)
}
