// Package store provides PostgreSQL primitives and environment connection pooling.
package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"

	"github.com/lib/pq"
)

// InstalledEnvironment is the environment that exists from the first start on.
const InstalledEnvironment = "main"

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
 LEFT JOIN iam_memberships m ON m.environment_id=p.id AND m.user_id=$2
 WHERE p.id=$1 AND p.deleted_at IS NULL AND ($3 OR m.level='manage'))`

var RoleRanks = map[string]int{"viewer": 1, "auditor": 1, "operator": 2, "admin": 3}

// LockReleaseProject acquires a transaction-scoped advisory lock for an environment.
func LockReleaseProject(ctx context.Context, tx *sql.Tx, project string) error {
	_, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "hiops:release:project:"+project)
	return err
}

// EnvSchemaPrefix starts the name of every environment schema.
const EnvSchemaPrefix = "env_"

// EnvironmentNamespace names the PostgreSQL schema that holds the tables of
// the environment id, for a platform whose own tables are in schema base.
func EnvironmentNamespace(base, id string) string {
	return EnvSchemaPrefix + TokenDigest(base + "\x00" + id)[:32]
}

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
LEFT JOIN iam_memberships m ON m.environment_id=$1 AND m.user_id=u.id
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
