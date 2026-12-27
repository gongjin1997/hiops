// Package store provides PostgreSQL primitives, schema migration execution, and environment connection pooling.
package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/lib/pq"
)

// InstalledEnvironment is the environment that exists from the first start on.
// Its tables may still live in the control schema.
const InstalledEnvironment = "main"

// BaseSchema defines the core identity, environment, session, and audit tables.
const BaseSchema = `
CREATE TABLE IF NOT EXISTS users (
 id text PRIMARY KEY, username text NOT NULL UNIQUE, name text NOT NULL, password_hash text NOT NULL,
 is_admin boolean NOT NULL DEFAULT false
);
CREATE TABLE IF NOT EXISTS projects (id text PRIMARY KEY, name text NOT NULL UNIQUE);
CREATE TABLE IF NOT EXISTS memberships (
 project_id text NOT NULL REFERENCES projects(id), user_id text NOT NULL REFERENCES users(id),
 role text NOT NULL CHECK (role IN ('admin','operator','viewer')), PRIMARY KEY(project_id,user_id)
);
CREATE INDEX IF NOT EXISTS memberships_by_user ON memberships(user_id,project_id);
CREATE TABLE IF NOT EXISTS sessions (
 token_hash text PRIMARY KEY, user_id text NOT NULL REFERENCES users(id), expires_at timestamptz NOT NULL
);
CREATE INDEX IF NOT EXISTS sessions_expiry ON sessions(expires_at);
CREATE TABLE IF NOT EXISTS audit_events(
 id bigserial PRIMARY KEY, project_id text NOT NULL REFERENCES projects(id), actor text NOT NULL,
 action text NOT NULL, target text NOT NULL, created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS audit_events_project_time ON audit_events(project_id,id DESC);
`

// Migration describes one versioned DDL step recorded in relay_schema_versions.
type Migration struct {
	Version        int
	Name, DDL      string
	PerEnvironment bool
}

// ErrorText bounds an error for PostgreSQL text columns. External diagnostics
// may include NULs or invalid bytes. Never truncate inside a UTF-8 character.
func ErrorText(message string) string {
	const limit = 1000
	const suffix = "..."
	message = strings.ToValidUTF8(strings.ReplaceAll(message, "\x00", "�"), "�")
	if len(message) > limit {
		return strings.ToValidUTF8(message[:limit-len(suffix)], "") + suffix
	}
	return message
}

// UID returns a cryptographically random 32-char lowercase hex identifier.
func UID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}

// TokenDigest returns the SHA-256 hex digest of v.
func TokenDigest(v string) string {
	hash := sha256.Sum256([]byte(v))
	return hex.EncodeToString(hash[:])
}

// RoleRanks defines the ordered RBAC precedence for environment roles.
const EnvironmentAdministrationQuery = `SELECT EXISTS(SELECT 1 FROM env_environments p
 LEFT JOIN iam_memberships m ON m.project_id=p.id AND m.user_id=$2
 WHERE p.id=$1 AND p.deleted_at IS NULL AND ($3 OR m.level='manage'))`

var RoleRanks = map[string]int{"viewer": 1, "auditor": 1, "operator": 2, "admin": 3}

// LockReleaseProject acquires a transaction-scoped advisory lock for an environment.
func LockReleaseProject(ctx context.Context, tx *sql.Tx, project string) error {
	_, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "hiops:release:project:"+project)
	return err
}

// EnvSchemaPrefix is the canonical schema name prefix for isolated environment schemas (P4-12, 方案 3.6).
const EnvSchemaPrefix = "env_"

// WithEnvironmentTables restricts unqualified SQL to the requested schema
// namespace during action (for PerEnvironment DDL migrations) and restores the previous search_path afterwards.
func WithEnvironmentTables(ctx context.Context, tx *sql.Tx, namespace string, action func() error) error {
	var prior string
	if err := tx.QueryRowContext(ctx, "SHOW search_path").Scan(&prior); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "SET LOCAL search_path TO "+pq.QuoteIdentifier(namespace)+",pg_catalog"); err != nil {
		return err
	}
	err := action()
	_, restoreErr := tx.ExecContext(ctx, "SELECT pg_catalog.set_config('search_path',$1,true)", prior)
	if err != nil {
		return err
	}
	return restoreErr
}

// WithEnvironmentScope switches tx's search_path to <namespace>,<control_schema>,pg_catalog
// for runtime queries so both environment tables and control-plane tables are visible,
// then restores the previous search_path on return.
func WithEnvironmentScope(ctx context.Context, tx *sql.Tx, namespace string, action func() error) error {
	var prior, base string
	if err := tx.QueryRowContext(ctx, "SELECT current_setting('search_path'), current_schema()").Scan(&prior, &base); err != nil {
		return err
	}
	if base == namespace {
		return action()
	}
	var control string
	if err := tx.QueryRowContext(ctx, `SELECT coalesce((SELECT n.nspname FROM pg_catalog.pg_class c
 JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
 WHERE c.oid=to_regclass('env_storages')), current_schema())`).Scan(&control); err != nil {
		return err
	}
	path := pq.QuoteIdentifier(namespace) + ",pg_catalog"
	if control != "" && control != namespace {
		path = pq.QuoteIdentifier(namespace) + "," + pq.QuoteIdentifier(control) + ",pg_catalog"
	}
	if _, err := tx.ExecContext(ctx, "SET LOCAL search_path TO "+path); err != nil {
		return err
	}
	err := action()
	_, restoreErr := tx.ExecContext(ctx, "SELECT pg_catalog.set_config('search_path',$1,true)", prior)
	if err != nil {
		return err
	}
	return restoreErr
}

// WithEnvironmentTablesIfScoped switches tx to the environment's registered namespace when one
// exists in the environment storage registry, or runs action directly in the current schema otherwise.
func WithEnvironmentTablesIfScoped(ctx context.Context, tx *sql.Tx, project string, action func() error) error {
	if project == "" {
		return action()
	}
	var hasRegistry bool
	if err := tx.QueryRowContext(ctx, `SELECT to_regclass('env_storages') IS NOT NULL`).Scan(&hasRegistry); err != nil {
		return err
	}
	if !hasRegistry {
		return action()
	}
	var namespace string
	err := tx.QueryRowContext(ctx, `SELECT namespace FROM env_storages WHERE environment_id=$1`, project).Scan(&namespace)
	if errors.Is(err, sql.ErrNoRows) {
		return action()
	}
	if err != nil {
		return err
	}
	return WithEnvironmentScope(ctx, tx, namespace, action)
}

// AuthorizeChange locks the environment row and verifies that the user holds at least
// the requested environment role.
func AuthorizeChange(ctx context.Context, tx *sql.Tx, project, id, requested string, denied error) error {
	if err := LockReleaseProject(ctx, tx, project); err != nil {
		return err
	}
	var scope string
	if err := tx.QueryRowContext(ctx, "SELECT id FROM env_environments WHERE id=$1 FOR KEY SHARE", project).Scan(&scope); err != nil {
		return err
	}
	var role string
	err := tx.QueryRowContext(ctx, `
SELECT CASE WHEN u.is_admin THEN 'admin' ELSE m.role END AS role
FROM iam_users u
LEFT JOIN iam_memberships m ON m.project_id=$1 AND m.user_id=u.id
WHERE u.id=$2 AND u.account_status='active' AND (u.is_admin OR m.user_id IS NOT NULL)`, project, id).Scan(&role)
	if err != nil {
		return err
	}
	if RoleRanks[role] < RoleRanks[requested] {
		return denied
	}
	return nil
}

// ProjectRows runs a query and wraps each row via row_to_json(v).
func ProjectRows(ctx context.Context, tx *sql.Tx, query string, args ...any) ([]json.RawMessage, error) {
	rows, err := tx.QueryContext(ctx, "SELECT row_to_json(v) FROM ("+query+") v", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []json.RawMessage{}
	for rows.Next() {
		var raw json.RawMessage
		if err = rows.Scan(&raw); err != nil {
			return nil, err
		}
		out = append(out, raw)
	}
	return out, rows.Err()
}

// SchemaVersion returns the newest applied migration version, or 0 when no migration
// has been recorded yet. It reads the same version table ApplyMigrations uses.
func SchemaVersion(ctx context.Context, db *sql.DB) (int, error) {
	var hasNew, hasOld bool
	if err := db.QueryRowContext(ctx, `
SELECT EXISTS(SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname=current_schema() AND c.relname='store_schema_versions' AND c.relkind='r'),
       EXISTS(SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname=current_schema() AND c.relname='relay_schema_versions' AND c.relkind='r')`).
		Scan(&hasNew, &hasOld); err != nil {
		return 0, err
	}
	table := "store_schema_versions"
	switch {
	case hasNew:
	case hasOld:
		table = "relay_schema_versions"
	default:
		return 0, nil
	}
	var newest int
	err := db.QueryRowContext(ctx, "SELECT COALESCE(max(version),0) FROM "+table).Scan(&newest)
	return newest, err
}

// ApplyMigrations applies ordered DDL migrations inside tx and verifies recorded checksums.
func ApplyMigrations(ctx context.Context, tx *sql.Tx, migrations []Migration) error {
	versionTable := "store_schema_versions"
	var hasNew, hasOld bool
	if err := tx.QueryRowContext(ctx, `
SELECT EXISTS(SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname=current_schema() AND c.relname='store_schema_versions' AND c.relkind='r'),
       EXISTS(SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname=current_schema() AND c.relname='relay_schema_versions' AND c.relkind='r')`).
		Scan(&hasNew, &hasOld); err != nil {
		return err
	}
	if !hasNew && hasOld {
		versionTable = "relay_schema_versions"
	} else if !hasNew {
		if _, err := tx.ExecContext(ctx, "CREATE TABLE IF NOT EXISTS store_schema_versions(version integer PRIMARY KEY,name text NOT NULL,checksum text NOT NULL,applied_at timestamptz NOT NULL DEFAULT now())"); err != nil {
			return err
		}
	}
	var newest int
	if err := tx.QueryRowContext(ctx, "SELECT COALESCE(max(version),0) FROM "+versionTable).Scan(&newest); err != nil {
		return err
	}
	if len(migrations) > 0 && newest > migrations[len(migrations)-1].Version {
		return fmt.Errorf("数据库版本 %d 高于程序支持的版本", newest)
	}
	migrations, err := afterBaseline(ctx, tx, versionTable, newest, migrations)
	if err != nil {
		return err
	}
	for _, m := range migrations {
		sum := TokenDigest(m.DDL)
		var previous string
		err := tx.QueryRowContext(ctx, "SELECT checksum FROM "+versionTable+" WHERE version=$1", m.Version).Scan(&previous)
		if err == nil {
			if previous != sum {
				return fmt.Errorf("数据库迁移 %d 的校验值与已应用记录不符", m.Version)
			}
			continue
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		// After v141 (UnifyEnvSchemasDDL), per-environment tables live exclusively
		// inside env_<hash> schemas (migrated via ensureEnvironmentStorageTx), never
		// in the control-plane schema. Record the version/checksum here without
		// executing per-environment DDL on the control-plane schema.
		if !(m.Version > 141 && m.PerEnvironment) {
			if _, err = tx.ExecContext(ctx, m.DDL); err != nil {
				return fmt.Errorf("应用数据库迁移 %d (%s): %w", m.Version, m.Name, err)
			}
		}
		if versionTable == "relay_schema_versions" {
			var renamed bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname=current_schema() AND c.relname='store_schema_versions' AND c.relkind='r')`).Scan(&renamed); err != nil {
				return err
			}
			if renamed {
				versionTable = "store_schema_versions"
			}
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO "+versionTable+"(version,name,checksum) VALUES($1,$2,$3)", m.Version, m.Name, sum); err != nil {
			return err
		}
	}
	return nil
}
