package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// The 0.9.0 release (c3882d22) created 179 ledger rows through v197.
// Its source DDL is retired. Its ordered version/checksum pairs remain frozen
// in app/test/testdata/migration_digests.txt. An existing database must match
// that entire release or the separate clean-install plan, never a mix.
const (
	BaselineVersion       = 197
	Release09LedgerDigest = "60b7db2843d68fd9f3946c88862a4569c3f921bf15137269974e90a76af23f3b"
	bootstrapLedgerDigest = "352d6d7a5613e61ae4f2c2cf67fe8513fb1c0525f18f70dab1d9a361eb3b6b52"
)

// CheckUpgradeSource guards CLI startup before it writes to an older database.
func CheckUpgradeSource(ctx context.Context, db *sql.DB) error {
	version, err := SchemaVersion(ctx, db)
	if err != nil {
		return err
	}
	if version >= BaselineVersion {
		return nil
	}
	if version == 0 {
		var initialized bool
		err = db.QueryRowContext(ctx, `SELECT EXISTS (
 SELECT 1 FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
 WHERE n.nspname=current_schema() AND c.relkind IN ('r','p')
 AND c.relname IN ('store_schema_versions','relay_schema_versions','iam_users','users','env_environments','projects')
)`).Scan(&initialized)
		if err != nil || !initialized {
			return err
		}
	}
	return errors.New("请先使用 0.9 过渡版完成升级并核对 v197 迁移记录")
}

// A clean install executes its own DDL and records the checksum of every
// statement as usual. A completed baseline is read-only. Later migrations use
// the ordinary per-step checks, including on subsequent starts.
func afterBaseline(ctx context.Context, tx *sql.Tx, table string, newest int, plan []Migration) ([]Migration, error) {
	if len(plan) == 0 || plan[0].Version != 1 || plan[len(plan)-1].Version < BaselineVersion {
		return plan, nil
	}
	var compiled strings.Builder
	end := 0
	for end < len(plan) && plan[end].Version <= BaselineVersion {
		m := plan[end]
		fmt.Fprintf(&compiled, "%d %s\n", m.Version, TokenDigest(m.DDL))
		end++
	}
	if TokenDigest(compiled.String()) != bootstrapLedgerDigest {
		return nil, errors.New("初始化结构与冻结的 v197 基线不符")
	}
	if newest < BaselineVersion {
		return plan, nil
	}
	rows, err := tx.QueryContext(ctx, "SELECT version, checksum FROM "+table+" WHERE version <= $1 ORDER BY version", BaselineVersion)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var actual strings.Builder
	count := 0
	for rows.Next() {
		var version int
		var checksum string
		if err := rows.Scan(&version, &checksum); err != nil {
			return nil, err
		}
		if count >= end || plan[count].Version != version || len(checksum) != 64 {
			return nil, fmt.Errorf("数据库迁移 %d 的记录或校验值与 v197 基线不符", version)
		}
		fmt.Fprintf(&actual, "%d %s\n", version, checksum)
		count++
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if count != end {
		return nil, errors.New("数据库缺少 v197 基线迁移记录")
	}
	switch TokenDigest(actual.String()) {
	case Release09LedgerDigest, bootstrapLedgerDigest:
		return plan[end:], nil
	default:
		return nil, errors.New("数据库迁移校验值与 0.9 或新装基线不符，请核对原库备份")
	}
}
