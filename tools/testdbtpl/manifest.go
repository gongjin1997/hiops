//go:build testdbtpl

// Package testdbtpl provides explicit, disposable schema-only PostgreSQL 16
// clones for tests. It never reads external test DSNs. Run the opt-in checks
// with a local postgres:16 image and an unprivileged Linux user with Docker:
//
//	go test -tags=testdbtpl -p 1 -parallel 2 -count=1 ./tools/testdbtpl/test
//
// Pass internal/app/test/testdata/bootstrap_digests.txt to Start. Request
// Pool.Clone for business tests only. Use Pool.Empty for startup, migrations,
// replay and upgrade cases. Always close auxiliary sessions and the database
// before closing the pool. There is no default CI or production entry point.
package testdbtpl

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"

	"hiops/internal/app"
	"hiops/internal/store"
)

// Manifest describes the version ledger, including the checksums for migrations
// whose DDL is deferred to individual environment schemas.
type Manifest struct {
	Latest, Entries, Control int
	Deferred                 []int
	SHA256                   string
}

// CheckManifest recomputes the complete ordered ledger from the linked app and
// requires an exact match against app/test/testdata/bootstrap_digests.txt.
func CheckManifest(frozen []byte) (Manifest, error) {
	var buf bytes.Buffer
	var m Manifest
	for _, step := range app.SchemaMigrations() {
		if step.Version <= m.Latest {
			return Manifest{}, fmt.Errorf("migration order at %d", step.Version)
		}
		fmt.Fprintf(&buf, "%d %s\n", step.Version, store.TokenDigest(step.DDL))
		m.Latest = step.Version
		m.Entries++
		if step.Version > 141 && step.PerEnvironment {
			m.Deferred = append(m.Deferred, step.Version)
		} else {
			m.Control++
		}
	}
	if m.Entries == 0 || !bytes.Equal(buf.Bytes(), frozen) {
		return Manifest{}, fmt.Errorf("frozen migration manifest mismatch")
	}
	m.SHA256 = store.TokenDigest(buf.String())
	return m, nil
}

// verifyLedger checks actual rows, not just the last version or a database comment.
func verifyLedger(ctx context.Context, db *sql.DB) error {
	rows, err := db.QueryContext(ctx, "SELECT version,name,checksum FROM public.store_schema_versions ORDER BY version")
	if err != nil {
		return err
	}
	defer rows.Close()
	plan := app.SchemaMigrations()
	i := 0
	for rows.Next() {
		var v int
		var name, checksum string
		if err := rows.Scan(&v, &name, &checksum); err != nil {
			return err
		}
		if i >= len(plan) || v != plan[i].Version || name != plan[i].Name || checksum != store.TokenDigest(plan[i].DDL) {
			return fmt.Errorf("unexpected migration record at version %d", v)
		}
		i++
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if i != len(plan) {
		return fmt.Errorf("incomplete migration ledger: %d/%d", i, len(plan))
	}
	return nil
}
