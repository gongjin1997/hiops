// Package store provides PostgreSQL primitives and environment-scoped locks.
package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"strings"

	"hiops/internal/iam/perm"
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

// LockCatalog 只串行化指定环境内的同类写入。跨环境同名对象可以同时修改。
func LockCatalog(ctx context.Context, tx *sql.Tx, env, catalog string) error {
	_, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,0))", catalogKey(env, catalog))
	return err
}

// TryReadCatalog 在最终确认后防止来源被替换。已有写入时由调用方提示重试。
func TryReadCatalog(ctx context.Context, tx *sql.Tx, env, catalog string) (bool, error) {
	var acquired bool
	err := tx.QueryRowContext(ctx, "SELECT pg_try_advisory_xact_lock_shared(hashtextextended($1,0))", catalogKey(env, catalog)).Scan(&acquired)
	return acquired, err
}

func catalogKey(env, catalog string) string { return "hiops:catalog:" + catalog + ":" + env }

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

// LockScripts makes changes of the script library of one environment wait for
// each other. Readers that need a script to stay as it is take the lock
// shared.
func LockScripts(ctx context.Context, tx *sql.Tx, env string, shared bool) error {
	if !shared {
		return LockCatalog(ctx, tx, env, "scripts")
	}
	_, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock_shared(hashtextextended($1,0))", catalogKey(env, "scripts"))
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
