// Package store provides PostgreSQL primitives and environment connection pooling.
package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"hiops/internal/iam/perm"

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
func TokenDigest(v string) string { return SHA256Hex([]byte(v)) }

// SHA256Hex 生成制品、配置和操作记录使用的小写摘要。
func SHA256Hex(v []byte) string {
	hash := sha256.Sum256(v)
	return hex.EncodeToString(hash[:])
}

// EnvironmentAdministrationQuery reports whether user $2 may manage environment $1.
const EnvironmentAdministrationQuery = `SELECT EXISTS(SELECT 1 FROM env_environments p
 LEFT JOIN iam_memberships m ON m.environment_id=p.id AND m.user_id=$2
 WHERE p.id=$1 AND p.deleted_at IS NULL AND ($3 OR m.level='manage'))`

// LockReleaseProject acquires a transaction-scoped advisory lock for an environment.
func LockReleaseProject(ctx context.Context, tx *sql.Tx, project string) error {
	_, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "hiops:release:project:"+project)
	return err
}

// LockActiveEnvironment 在删除环境使用的同一把事务锁下确认环境仍可写入。
func LockActiveEnvironment(ctx context.Context, tx *sql.Tx, id string) error {
	if err := LockReleaseProject(ctx, tx, id); err != nil {
		return err
	}
	return tx.QueryRowContext(ctx, `SELECT id FROM env_environments WHERE id=$1 AND deleted_at IS NULL FOR KEY SHARE`, id).Scan(&id)
}

// EnvironmentNamespace names the PostgreSQL schema that holds the tables of
// the environment id, for a platform whose own tables are in schema base.
func EnvironmentNamespace(base, id string) string {
	return "env_" + TokenDigest(base + "\x00" + id)[:32]
}

// Both the connection pool and a transaction must resolve the same environment.
func checkNamespace(id, platform, namespace string, err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("环境 %s 没有登记数据表", id)
	}
	if err != nil {
		return err
	}
	if id == "" || namespace != EnvironmentNamespace(platform, id) {
		return fmt.Errorf("环境 %s 的数据表登记不一致", id)
	}
	return nil
}

// InEnvironment runs action with the tables of one environment in front of the
// platform tables, then puts the search path of tx back. A transaction that
// was opened on the pool of this environment already is in that state.
func InEnvironment(ctx context.Context, tx *sql.Tx, id string, action func() error) error {
	var namespace, platform, current, prior string
	err := tx.QueryRowContext(ctx, `SELECT s.namespace,n.nspname,current_schema(),current_setting('search_path') FROM env_storages s
 JOIN pg_catalog.pg_class c ON c.oid=s.tableoid JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
 WHERE s.environment_id=$1`, id).Scan(&namespace, &platform, &current, &prior)
	if err := checkNamespace(id, platform, namespace, err); err != nil {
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
// the requested environment level.
func AuthorizeChange(ctx context.Context, tx *sql.Tx, project, id string, minimum perm.Level, denied error) error {
	if err := LockReleaseProject(ctx, tx, project); err != nil {
		return err
	}
	// 删除环境也会取得上面的事务锁。等锁结束后再读取有效环境和成员，
	// 不能用软删除保留的成员行批准新的写入。
	var raw string
	var isAdmin bool
	err := tx.QueryRowContext(ctx, `
SELECT u.is_admin, coalesce(m.level,'')
FROM env_environments e
JOIN iam_users u ON u.id=$2 AND u.account_status='active'
LEFT JOIN iam_memberships m ON m.environment_id=e.id AND m.user_id=u.id
WHERE e.id=$1 AND e.deleted_at IS NULL AND (u.is_admin OR m.user_id IS NOT NULL)
FOR KEY SHARE OF e`, project, id).Scan(&isAdmin, &raw)
	if err != nil {
		return err
	}
	level, member := perm.ParseMemberLevel(raw)
	if !perm.Decide(isAdmin, level, member, minimum) {
		return denied
	}
	return nil
}
