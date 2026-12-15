package version

import (
	"context"
	"database/sql"
)

// RegisteredSQLFile checks one selection from the version file picker in the
// caller's read-only snapshot. Only a SQL or rollback registration counts.
// Include all other picker records for this exact path in collision checks.
// A nil size means that metadata supplied no reliable byte count. Return
// sql.ErrNoRows for both hidden versions and paths without SQL registration.
func RegisteredSQLFile(ctx context.Context, tx *sql.Tx, env, id, rel, digest string) (size *int64, matches bool, err error) {
	if env == "" || !validVersionID(id) || rel == "" {
		return nil, false, sql.ErrNoRows
	}
	// The file picker strips exactly one leading slash. Do not clean or
	// normalize paths into aliases, or load version contents as a fallback.
	err = tx.QueryRowContext(ctx, `WITH visible AS MATERIALIZED (
 SELECT id FROM delivery_product_versions WHERE id=$2 AND `+environmentVersionFilter+`
 ), registered AS (
 SELECT f.kind IN ('sql','sql_rollback') AS is_sql, f.sha256, NULL::bigint AS bytes
 FROM visible v JOIN delivery_version_files f ON f.version_id=v.id
 WHERE f.rel_path IN ($3,'/'||$3) AND f.kind IN ('sql','sql_rollback','container_manifest')
 UNION ALL
 SELECT false,s.sha256,NULL
 FROM visible v JOIN delivery_version_scripts s ON s.version_id=v.id
 WHERE s.script_path IN ($3,'/'||$3)
 UNION ALL
 SELECT false,a.sha256,CASE WHEN a.size_bytes<>0 OR a.transferred THEN a.size_bytes END
 FROM visible v JOIN delivery_version_artifacts a ON a.version_id=v.id
 WHERE a.rel_path IN ($3,'/'||$3)
 )
 SELECT min(bytes),bool_and(coalesce(lower(sha256)=$4,false)) AND min(bytes) IS NOT DISTINCT FROM max(bytes)
 FROM registered HAVING bool_or(is_sql)`, env, id, rel, digest).Scan(&size, &matches)
	return
}
