// Package migration shows three rules for schema migrations (audit
// 2026-12-09, problem 13, and the P4-12, P4-14 supplements).
//
//   - The ledger stores a checksum per migration. A migration that has run
//     may never change; Apply refuses to start when one did.
//   - Upgrade tests build the real old schema: apply the migrations up to
//     version N on an empty schema, load data typical of N, then upgrade.
//     Resetting the ledger on the current schema replays old DDL against
//     tables it never saw (a unique index on a table that is partitioned by
//     now) and fails; see TestReplayOnCurrentSchemaIsNotAnUpgradeTest.
//   - A migration that merges tables and drops one copies the conflicts and
//     the rows it discards into upgrade_leftovers first, in the same
//     transaction, so the upgrade report (P4-14) can show them.
package migration

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
)

// Migration is one schema version.
type Migration struct {
	Version int
	Name    string
	SQL     string
}

// ErrChanged is returned when an applied migration's text changed.
var ErrChanged = errors.New("已执行的迁移被修改过；历史迁移不能改，改动写成新迁移")

const ledger = `CREATE TABLE IF NOT EXISTS schema_migrations (
 version int PRIMARY KEY,
 name text NOT NULL,
 checksum text NOT NULL,
 applied_at timestamptz NOT NULL DEFAULT now())`

func checksum(m Migration) string {
	sum := sha256.Sum256([]byte(m.SQL))
	return hex.EncodeToString(sum[:])
}

// Apply runs, in order, the migrations above the ledger's version and up to
// target (0 for all), each in one transaction with its ledger row. It
// returns the versions it applied.
func Apply(ctx context.Context, db *sql.DB, migrations []Migration, target int) ([]int, error) {
	if _, err := db.ExecContext(ctx, ledger); err != nil {
		return nil, err
	}
	recorded := map[int]string{}
	rows, err := db.QueryContext(ctx, `SELECT version, checksum FROM schema_migrations`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var v int
		var sum string
		if err := rows.Scan(&v, &sum); err != nil {
			rows.Close()
			return nil, err
		}
		recorded[v] = sum
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var applied []int
	for i, m := range migrations {
		if i > 0 && m.Version <= migrations[i-1].Version {
			return applied, fmt.Errorf("迁移版本必须递增：%d 在 %d 之后", m.Version, migrations[i-1].Version)
		}
		if sum, ok := recorded[m.Version]; ok {
			if sum != checksum(m) {
				return applied, fmt.Errorf("%w：v%d %s", ErrChanged, m.Version, m.Name)
			}
			continue
		}
		if target > 0 && m.Version > target {
			break
		}
		if err := applyOne(ctx, db, m); err != nil {
			return applied, fmt.Errorf("v%d %s：%w", m.Version, m.Name, err)
		}
		applied = append(applied, m.Version)
	}
	return applied, nil
}

func applyOne(ctx context.Context, db *sql.DB, m Migration) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, m.SQL); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations (version, name, checksum) VALUES ($1, $2, $3)`,
		m.Version, m.Name, checksum(m)); err != nil {
		return err
	}
	return tx.Commit()
}
