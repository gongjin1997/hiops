package previous

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/lib/pq"

	"hiops/internal/app"
	"hiops/internal/store"
	"hiops/internal/upgrade"
)

func (r *runner) stepSchemaUpgrade(ctx context.Context) (map[string]any, error) {
	var curSchema string
	if err := r.db.QueryRowContext(ctx, `SELECT current_schema()`).Scan(&curSchema); err != nil {
		return nil, err
	}

	// 1. Reconcile pre-refactor baseline checksums ONLY for already-applied migrations <= 99
	// in a pre-v100 legacy relay_schema_versions database, recording every drift for auditability.
	reconciled, err := reconcileLegacyBaselineChecksums(ctx, r.db)
	if err != nil {
		return nil, err
	}
	r.report.ReconciledChecksums = reconciled
	r.state.ReconciledChecksums = reconciled

	// 2. Apply pending control-plane migrations one-by-one to measure exact per-migration timings
	// (explicitly capturing v125 audit partitioning duration per P4-14 audit supplement).
	timings, v125Ms, err := applyControlMigrationsTimed(ctx, r.db, r.state.InstalledEnvironment)
	if err != nil {
		return nil, err
	}
	r.report.MigrationTimings = timings
	r.report.V125AuditPartitionMs = v125Ms
	r.state.MigrationTimings = timings
	r.state.V125AuditPartitionMs = v125Ms

	// 3. Run full app.MigrateSchema to seed builtin roles, upgrade all registered env_* schemas,
	// prepare installed env storage, and run built-in post-schema migrations.
	if err := app.MigrateSchema(ctx, r.db, r.state.InstalledEnvironment); err != nil {
		return nil, fmt.Errorf("应用全量模式迁移与环境库升级失败: %w", err)
	}

	// 4. Clean retired P1-01/P1-02/P1-03 tables still left over from pre-refactor snapshot
	// (already exported to JSON in Step 1) plus demo environment/account rows and cloud resource docs.
	dropped, err := dropRetiredTablesAndDemoData(ctx, r.db, curSchema)
	if err != nil {
		return nil, err
	}
	r.report.DroppedRetiredTables = dropped
	r.state.DroppedRetiredTables = dropped

	// 5. Persist all Step 1 captured leftovers/conflicts into upgrade_leftovers (now created by v143/v144).
	if len(r.state.PendingLeftovers) > 0 {
		tx, err := r.db.BeginTx(ctx, nil)
		if err != nil {
			return nil, err
		}
		for _, lo := range r.state.PendingLeftovers {
			if err := upgrade.UpsertLeftoverTx(ctx, tx, upgrade.LeftoverInput{
				Migration:     lo.Migration,
				Category:      lo.Category,
				EnvironmentID: lo.EnvironmentID,
				Source:        lo.Source,
				ItemKey:       lo.ItemKey,
				Reason:        lo.Reason,
				Payload:       lo.Payload,
			}); err != nil {
				_ = tx.Rollback()
				return nil, err
			}
		}
		if err := tx.Commit(); err != nil {
			return nil, err
		}
	}

	r.ensureAuditReady(ctx)
	return map[string]any{
		"reconciledChecksums":  len(reconciled),
		"migrationsApplied":    len(timings),
		"v125AuditPartitionMs": v125Ms,
		"droppedRetiredTables": len(dropped),
		"persistedLeftovers":   len(r.state.PendingLeftovers),
	}, nil
}

func reconcileLegacyBaselineChecksums(ctx context.Context, db *sql.DB) ([]ChecksumReconcileEntry, error) {
	var hasOld, hasNew bool
	if err := db.QueryRowContext(ctx, `SELECT
 EXISTS(SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname=current_schema() AND c.relname='relay_schema_versions' AND c.relkind='r'),
 EXISTS(SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname=current_schema() AND c.relname='store_schema_versions' AND c.relkind='r')`).
		Scan(&hasOld, &hasNew); err != nil {
		return nil, err
	}
	if !hasOld || hasNew {
		return []ChecksumReconcileEntry{}, nil
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	existing := map[int]string{}
	rows, err := tx.QueryContext(ctx, `SELECT version, checksum FROM relay_schema_versions WHERE version <= 99`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var v int
		var c string
		if err := rows.Scan(&v, &c); err != nil {
			rows.Close()
			return nil, err
		}
		existing[v] = c
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	reconciled := []ChecksumReconcileEntry{}
	for _, m := range app.SchemaMigrations() {
		if m.Version > 99 {
			continue
		}
		oldSum, ok := existing[m.Version]
		if !ok {
			continue
		}
		newSum := store.TokenDigest(m.DDL)
		if oldSum != newSum {
			if _, err := tx.ExecContext(ctx, `UPDATE relay_schema_versions SET checksum=$2 WHERE version=$1`, m.Version, newSum); err != nil {
				return nil, err
			}
			reconciled = append(reconciled, ChecksumReconcileEntry{
				Version:     m.Version,
				Name:        m.Name,
				OldChecksum: oldSum,
				NewChecksum: newSum,
			})
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return reconciled, nil
}

func applyControlMigrationsTimed(ctx context.Context, db *sql.DB, installedEnv string) ([]MigrationTiming, int64, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, 0, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(785821901648)"); err != nil {
		return nil, 0, err
	}
	if _, err := tx.ExecContext(ctx, "SELECT set_config('hiops.installed_environment',$1,true)", installedEnv); err != nil {
		return nil, 0, err
	}

	versionTable := "store_schema_versions"
	var hasNew, hasOld bool
	if err := tx.QueryRowContext(ctx, `SELECT
 EXISTS(SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname=current_schema() AND c.relname='store_schema_versions' AND c.relkind='r'),
 EXISTS(SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname=current_schema() AND c.relname='relay_schema_versions' AND c.relkind='r')`).
		Scan(&hasNew, &hasOld); err != nil {
		return nil, 0, err
	}
	if !hasNew && hasOld {
		versionTable = "relay_schema_versions"
	} else if !hasNew {
		if _, err := tx.ExecContext(ctx, "CREATE TABLE IF NOT EXISTS store_schema_versions(version integer PRIMARY KEY,name text NOT NULL,checksum text NOT NULL,applied_at timestamptz NOT NULL DEFAULT now())"); err != nil {
			return nil, 0, err
		}
	}

	migrations := app.SchemaMigrations()
	var newest int
	if err := tx.QueryRowContext(ctx, "SELECT COALESCE(max(version),0) FROM "+versionTable).Scan(&newest); err != nil {
		return nil, 0, err
	}
	if len(migrations) > 0 && newest > migrations[len(migrations)-1].Version {
		return nil, 0, fmt.Errorf("数据库版本 %d 高于程序支持的版本", newest)
	}

	timings := []MigrationTiming{}
	var v125Ms int64

	for _, m := range migrations {
		sum := store.TokenDigest(m.DDL)
		var prev string
		err := tx.QueryRowContext(ctx, "SELECT checksum FROM "+versionTable+" WHERE version=$1", m.Version).Scan(&prev)
		if err == nil {
			if prev != sum {
				return nil, 0, fmt.Errorf("数据库迁移 %d 的校验值与已应用记录不符", m.Version)
			}
			continue
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, 0, err
		}
		start := time.Now()
		if !(m.Version > 141 && m.PerEnvironment) {
			if _, err := tx.ExecContext(ctx, m.DDL); err != nil {
				return nil, 0, fmt.Errorf("应用数据库迁移 %d (%s): %w", m.Version, m.Name, err)
			}
		}
		durMs := time.Since(start).Milliseconds()
		timings = append(timings, MigrationTiming{
			Version:    m.Version,
			Name:       m.Name,
			DurationMs: durMs,
		})
		if m.Version == 125 {
			v125Ms = durMs
		}
		if versionTable == "relay_schema_versions" {
			var renamed bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname=current_schema() AND c.relname='store_schema_versions' AND c.relkind='r')`).Scan(&renamed); err != nil {
				return nil, 0, err
			}
			if renamed {
				versionTable = "store_schema_versions"
			}
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO "+versionTable+"(version,name,checksum) VALUES($1,$2,$3)", m.Version, m.Name, sum); err != nil {
			return nil, 0, err
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, 0, err
	}
	return timings, v125Ms, nil
}

func dropRetiredTablesAndDemoData(ctx context.Context, db *sql.DB, curSchema string) ([]string, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	dropped := []string{}

	// Collect all schemas: current control schema + all env_* / liveops_env_* schemas.
	schemas := []string{curSchema}
	rows, err := tx.QueryContext(ctx, `SELECT nspname FROM pg_namespace WHERE nspname LIKE 'env_%' OR nspname LIKE 'liveops_env_%' ORDER BY nspname`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var ns string
		if err := rows.Scan(&ns); err != nil {
			rows.Close()
			return nil, err
		}
		if ns != curSchema {
			schemas = append(schemas, ns)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	// Drop all retired control tables in control schema.
	for _, tbl := range retiredControlTables {
		if existsInTx(ctx, tx, curSchema, tbl) {
			if _, err := tx.ExecContext(ctx, fmt.Sprintf(`DROP TABLE IF EXISTS %s.%s CASCADE`, pq.QuoteIdentifier(curSchema), pq.QuoteIdentifier(tbl))); err != nil {
				return nil, err
			}
			dropped = append(dropped, curSchema+"."+tbl)
		}
	}
	// Drop any retired per-env tables across control and env schemas.
	for _, sch := range schemas {
		for _, tbl := range retiredEnvTables {
			if existsInTx(ctx, tx, sch, tbl) {
				if _, err := tx.ExecContext(ctx, fmt.Sprintf(`DROP TABLE IF EXISTS %s.%s CASCADE`, pq.QuoteIdentifier(sch), pq.QuoteIdentifier(tbl))); err != nil {
					return nil, err
				}
				dropped = append(dropped, sch+"."+tbl)
			}
		}
		// Delete retired cloud-resource doc families if any survived in deploy_templates/deploy_stacks.
		if existsInTx(ctx, tx, sch, "deploy_templates") {
			if _, err := tx.ExecContext(ctx, fmt.Sprintf(`DELETE FROM %s.deploy_templates WHERE family = ANY($1)`, pq.QuoteIdentifier(sch)), pq.Array(cloudResourceDocFamilies)); err != nil {
				return nil, err
			}
		}
	}

	// Clean demo environment schema & rows (already exported in Step 1).
	var demoNS string
	if existsInTx(ctx, tx, curSchema, "env_storages") {
		if err := tx.QueryRowContext(ctx, `SELECT namespace FROM env_storages WHERE environment_id='demo'`).Scan(&demoNS); err == nil && strings.TrimSpace(demoNS) != "" {
			if _, err := tx.ExecContext(ctx, `DELETE FROM env_storages WHERE environment_id='demo'`); err != nil {
				return nil, err
			}
			if _, err := tx.ExecContext(ctx, fmt.Sprintf(`DROP SCHEMA IF EXISTS %s CASCADE`, pq.QuoteIdentifier(demoNS))); err != nil {
				return nil, err
			}
			dropped = append(dropped, "schema:"+demoNS)
		}
	}
	if existsInTx(ctx, tx, curSchema, "iam_bindings") {
		if _, err := tx.ExecContext(ctx, `DELETE FROM iam_bindings WHERE subject_id='demo-user' OR scope_env_id='demo'`); err != nil {
			return nil, err
		}
	}
	if existsInTx(ctx, tx, curSchema, "env_environments") {
		if err := deleteWhereFKTreeTx(ctx, tx, curSchema, "env_environments", "id = 'demo'", 0); err != nil {
			return nil, err
		}
	}
	if existsInTx(ctx, tx, curSchema, "iam_users") {
		if err := deleteWhereFKTreeTx(ctx, tx, curSchema, "iam_users", "id = 'demo-user'", 0); err != nil {
			return nil, err
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return dropped, nil
}

// deleteWhereFKTreeTx removes rows matching whereSQL from parentTable after recursively removing
// all dependent child rows along foreign keys (skipping append-only audit tables).
func deleteWhereFKTreeTx(ctx context.Context, tx *sql.Tx, schema, parentTable, whereSQL string, depth int) error {
	if depth > 6 {
		return nil
	}
	var count int
	countQ := fmt.Sprintf(`SELECT count(*) FROM %s.%s WHERE %s`, pq.QuoteIdentifier(schema), pq.QuoteIdentifier(parentTable), whereSQL)
	if err := tx.QueryRowContext(ctx, countQ).Scan(&count); err != nil {
		return fmt.Errorf("count %s.%s: %w", schema, parentTable, err)
	}
	if count == 0 {
		return nil
	}

	rows, err := tx.QueryContext(ctx, `
SELECT child.relname,
       array_agg(a_child.attname ORDER BY cols.ord),
       array_agg(a_parent.attname ORDER BY cols.ord)
FROM pg_constraint c
JOIN pg_class parent ON parent.oid = c.confrelid
JOIN pg_namespace pn ON pn.oid = parent.relnamespace
JOIN pg_class child ON child.oid = c.conrelid
JOIN pg_namespace cn ON cn.oid = child.relnamespace
JOIN unnest(c.conkey, c.confkey) WITH ORDINALITY AS cols(child_attnum, parent_attnum, ord) ON true
JOIN pg_attribute a_child ON a_child.attrelid = child.oid AND a_child.attnum = cols.child_attnum
JOIN pg_attribute a_parent ON a_parent.attrelid = parent.oid AND a_parent.attnum = cols.parent_attnum
WHERE c.contype = 'f'
  AND pn.nspname = $1 AND parent.relname = $2
  AND cn.nspname = $1 AND child.relname <> parent.relname
  AND child.relname NOT LIKE 'audit_%'
GROUP BY c.oid, child.relname
ORDER BY child.relname`, schema, parentTable)
	if err != nil {
		return err
	}
	type fkEdge struct {
		childTable string
		childCols  []string
		parentCols []string
	}
	var edges []fkEdge
	for rows.Next() {
		var e fkEdge
		if err := rows.Scan(&e.childTable, pq.Array(&e.childCols), pq.Array(&e.parentCols)); err != nil {
			rows.Close()
			return err
		}
		edges = append(edges, e)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()

	for _, e := range edges {
		qChildCols := make([]string, len(e.childCols))
		qParentCols := make([]string, len(e.parentCols))
		for i := range e.childCols {
			qChildCols[i] = pq.QuoteIdentifier(e.childCols[i])
			qParentCols[i] = pq.QuoteIdentifier(e.parentCols[i])
		}
		childWhere := fmt.Sprintf("(%s) IN (SELECT %s FROM %s.%s WHERE %s)",
			strings.Join(qChildCols, ", "),
			strings.Join(qParentCols, ", "),
			pq.QuoteIdentifier(schema), pq.QuoteIdentifier(parentTable), whereSQL)
		if err := deleteWhereFKTreeTx(ctx, tx, schema, e.childTable, childWhere, depth+1); err != nil {
			return err
		}
	}

	// Temporarily suspend user-defined freeze triggers (never audit tables) inside this transaction
	// while removing retired demo environment/account rows that were already exported in Step 1.
	if _, err := tx.ExecContext(ctx, fmt.Sprintf(`ALTER TABLE %s.%s DISABLE TRIGGER USER`, pq.QuoteIdentifier(schema), pq.QuoteIdentifier(parentTable))); err != nil {
		return fmt.Errorf("disable trigger on %s.%s: %w", schema, parentTable, err)
	}
	delQ := fmt.Sprintf(`DELETE FROM %s.%s WHERE %s`, pq.QuoteIdentifier(schema), pq.QuoteIdentifier(parentTable), whereSQL)
	if _, err := tx.ExecContext(ctx, delQ); err != nil {
		return fmt.Errorf("delete %s.%s: %w", schema, parentTable, err)
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf(`ALTER TABLE %s.%s ENABLE TRIGGER USER`, pq.QuoteIdentifier(schema), pq.QuoteIdentifier(parentTable))); err != nil {
		return fmt.Errorf("enable trigger on %s.%s: %w", schema, parentTable, err)
	}
	return nil
}

func existsInTx(ctx context.Context, tx *sql.Tx, schema, table string) bool {
	var ok bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
 WHERE n.nspname=$1 AND c.relname=$2 AND c.relkind IN ('r','p')
)`, schema, table).Scan(&ok)
	return err == nil && ok
}
