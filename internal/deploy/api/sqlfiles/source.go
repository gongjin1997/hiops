// Package sqlfiles exposes read-only metadata for the delivery and kit
// SQL readers. A reference identifies a logical key, not frozen bytes.
package sqlfiles

import (
	"context"
	"database/sql"
	"errors"
	"hiops/internal/recordformat"
	"path"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/lib/pq"

	"hiops/internal/deploy/sqlstep"
	"hiops/internal/environment"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
	"hiops/internal/objectstore"
	"hiops/internal/store"
)

const (
	prefix   = "s3://" + objectstore.NativeBucket + "/"
	root     = "/" + objectstore.NativeBucket + "/"
	maxBytes = 4 << 20
)

var (
	ErrDenied      = errors.New("需要交付成员权限")
	ErrUnavailable = errors.New("原生 SQL 来源不可用")
)

// Native is injected by the application which owns the open environment.
// No storage object, client, endpoint or credentials cross this boundary.
type Native func(env string, db *sql.DB, app string) bool

type Source struct {
	DB              *sql.DB
	Env, App, Actor string
	Native          Native
}

// ObjectReference recognizes the dispatcher's object forms, including the
// aliases which otherwise could reinterpret a user-provided string as a key.
func ObjectReference(file string) bool {
	return strings.HasPrefix(file, "s3://") || (strings.HasPrefix(file, httpx.LegacyStoreScheme) || strings.HasPrefix(file, recordformat.V1().Reference.Object)) || strings.Contains(file, ":S3File:")
}

// Relative keys must round-trip literally through loadSQLToolSource. In
// particular its :S3File: branch takes precedence over the explicit bucket.
func validKey(key string) bool {
	if len(path.Base(key)) <= len(".sql") || !utf8.ValidString(key) || utf8.RuneCountInString(prefix+key) > 512 || !strings.HasSuffix(strings.ToLower(key), ".sql") ||
		strings.ContainsAny(key, "\\:?#%@=") || strings.Contains(key, "${") || sqlstep.HasParentPathSegment(key) ||
		strings.IndexFunc(key, unicode.IsControl) >= 0 || strings.IndexFunc(key, func(r rune) bool { return unicode.Is(unicode.Cf, r) }) >= 0 {
		return false
	}
	for part := range strings.SplitSeq(key, "/") {
		if part == "" || part == "." || part == ".." || strings.TrimSpace(part) != part {
			return false
		}
	}
	return true
}

func Key(file string) (string, bool) {
	key, ok := strings.CutPrefix(file, prefix)
	return key, ok && validKey(key)
}

func (s Source) authorize(ctx context.Context, tx *sql.Tx, write bool) error {
	if err := s.checkMember(ctx, tx, write); err != nil {
		return err
	}
	return s.available(ctx, tx)
}

// checkMember is shared by the two SQL file selectors. Each verifies
// its own storage binding only after this membership and permission gate.
func (s Source) checkMember(ctx context.Context, tx *sql.Tx, write bool) error {
	if store.SubjectTypeFromContext(ctx) == store.SubjectTypeServiceAccount || s.Env == "" || s.App == "" || s.Actor == "" {
		return ErrDenied
	}
	for _, grant := range []string{perm.PermDeployTemplateWrite, perm.PermDeliveryProjectRead} {
		d, err := iam.Evaluate(ctx, tx, iam.AuthzRequest{SubjectID: s.Actor, EnvID: s.Env, ScopeType: perm.ScopeEnvironment, Permission: grant})
		if err != nil {
			return err
		}
		if !d.Allowed {
			return ErrDenied
		}
	}
	// Even a platform admin must be an actual member to select a new source.
	memberQuery := `SELECT m.level FROM iam_memberships m JOIN iam_users u ON u.id=m.user_id
 WHERE m.project_id=$1 AND m.user_id=$2 AND u.account_status='active'`
	if write {
		memberQuery += " FOR SHARE OF m,u"
	}
	var member string
	if err := tx.QueryRowContext(ctx, memberQuery, s.Env, s.Actor).Scan(&member); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrDenied
		}
		return err
	}
	if _, ok := perm.ParseMemberLevel(member); !ok {
		return ErrDenied
	}
	return nil
}

func (s Source) available(ctx context.Context, tx *sql.Tx) error {
	if s.Native == nil || !s.Native(s.Env, s.DB, s.App) {
		return ErrUnavailable
	}
	// Reject external overrides even if broken configuration would cause a
	// resolver to fall back. Never read integration settings or secret data.
	var available bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(
  SELECT FROM env_storages WHERE environment_id=$1 AND namespace=current_schema()
 ) AND NOT EXISTS (
  SELECT FROM env_integrations WHERE scope IN ($1,$2) AND kind IN ($3,$4) AND enabled
 )`, s.Env, environment.IntegrationScopePlatform, environment.IntegrationKindObjectStore, environment.IntegrationKindDeliveryStorage).Scan(&available)
	if err != nil {
		return err
	}
	if !available {
		return ErrUnavailable
	}
	return nil
}

// Check the real byte length and digest inside PostgreSQL. Neither listing
// nor saving sends the object body to the API process.
const eligible = `CASE WHEN octet_length(contents) BETWEEN 1 AND $2
 THEN sha256=sha256(contents) AND position(decode('00','hex') in contents)=0 ELSE false END`

// CheckWrites is called inside the existing template transaction, after the
// model lock. A missing object, wrong app and stale metadata are indistinguishable.
func (s Source) CheckWrites(ctx context.Context, tx *sql.Tx, keys []string) (int, error) {
	if len(keys) == 0 {
		return 0, nil
	}
	if err := s.authorize(ctx, tx, true); err != nil {
		return 0, err
	}
	paths := make([]string, len(keys))
	for i, key := range keys {
		if !validKey(key) {
			return i, ErrUnavailable
		}
		paths[i] = root + key
	}
	rows, err := tx.QueryContext(ctx, `SELECT pathname FROM software_transfer_files WHERE appid=$1 AND pathname=ANY($3::text[]) AND `+eligible+` ORDER BY pathname FOR SHARE`, s.App, maxBytes, pq.Array(paths))
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	found := make(map[string]bool, len(keys))
	for rows.Next() {
		var path string
		if err = rows.Scan(&path); err != nil {
			return 0, err
		}
		found[path] = true
	}
	if err = rows.Err(); err != nil {
		return 0, err
	}
	for i, path := range paths {
		if !found[path] {
			return i, ErrUnavailable
		}
	}
	// A transfer row may itself have been locked while the override changed.
	return 0, s.available(ctx, tx)
}
