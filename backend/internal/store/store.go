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
	"fmt"

	"github.com/lib/pq"
)

// InstalledEnvironment is the environment that exists from the first start on.
const InstalledEnvironment = "main"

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

// EnvironmentAdministrationQuery reports whether user $2 may manage environment $1.
const EnvironmentAdministrationQuery = `SELECT EXISTS(SELECT 1 FROM env_environments p
 LEFT JOIN iam_memberships m ON m.environment_id=p.id AND m.user_id=$2
 WHERE p.id=$1 AND p.deleted_at IS NULL AND ($3 OR m.level='manage'))`

// RoleRanks defines the ordered RBAC precedence for environment roles.
var RoleRanks = map[string]int{"viewer": 1, "auditor": 1, "operator": 2, "admin": 3}

// LockReleaseProject acquires a transaction-scoped advisory lock for an environment.
func LockReleaseProject(ctx context.Context, tx *sql.Tx, project string) error {
	_, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "hiops:release:project:"+project)
	return err
}

// EnvironmentNamespace names the PostgreSQL schema that holds the tables of
// the environment id, for a platform whose own tables are in schema base.
func EnvironmentNamespace(base, id string) string {
	return "env_" + TokenDigest(base + "\x00" + id)[:32]
}

// InEnvironment runs action with the tables of one environment in front of the
// platform tables, then puts the search path of tx back. A transaction that
// was opened on the pool of this environment already is in that state.
func InEnvironment(ctx context.Context, tx *sql.Tx, id string, action func() error) error {
	var namespace, platform, current, prior string
	err := tx.QueryRowContext(ctx, `SELECT s.namespace,n.nspname,current_schema(),current_setting('search_path') FROM env_storages s
 JOIN pg_catalog.pg_class c ON c.oid=s.tableoid JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
 WHERE s.environment_id=$1`, id).Scan(&namespace, &platform, &current, &prior)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("环境 %s 没有登记数据表", id)
	}
	if err != nil {
		return err
	}
	if current == namespace {
		return action()
	}
	if _, err = tx.ExecContext(ctx, "SET LOCAL search_path TO "+pq.QuoteIdentifier(namespace)+","+pq.QuoteIdentifier(platform)); err != nil {
		return err
	}
	// Put the path back after an error too: the caller may go on with tx, for
	// example when no row was found.
	err = action()
	_, restoreErr := tx.ExecContext(ctx, "SELECT pg_catalog.set_config('search_path',$1,true)", prior)
	if err != nil {
		return err
	}
	return restoreErr
}

// LockScripts makes changes of the script library of one environment wait for
// each other. Readers that need a script to stay as it is take the lock
// shared. tx must see the tables of that environment.
func LockScripts(ctx context.Context, tx *sql.Tx, shared bool) error {
	lock := "pg_advisory_xact_lock"
	if shared {
		lock = "pg_advisory_xact_lock_shared"
	}
	_, err := tx.ExecContext(ctx, "SELECT "+lock+"(hashtextextended('scripts:'||current_schema(),0))")
	return err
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
