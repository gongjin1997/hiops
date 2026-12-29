// Package sqlfiles checks the same SQL sources at selection and at dispatch.
// An ordinary template refers to current bytes in its own environment.
package sqlfiles

import (
	"context"
	"database/sql"
	"errors"
	"path"
	"strings"
	"unicode/utf8"

	"github.com/lib/pq"

	"hiops/internal/delivery/library"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
)

const (
	maxBytes     = 4 << 20
	maxReference = 512
)

var (
	ErrDenied      = errors.New("需要交付成员权限")
	ErrUnavailable = errors.New("SQL 文件不可用")
)

// Source reads the files of one environment for one user.
type Source struct {
	DB         *sql.DB
	Env, Actor string
}

func validKey(key string) bool {
	return library.ValidKey(key) && len(path.Base(key)) > len(".sql") && strings.HasSuffix(strings.ToLower(key), ".sql") &&
		!strings.ContainsAny(key, ":?#%@=") && !strings.Contains(key, "${") && utf8.RuneCountInString(library.Scheme+key) <= maxReference
}

func Key(file string) (string, bool) {
	key, ok := strings.CutPrefix(file, library.Scheme)
	return key, ok && validKey(key)
}

func (s Source) checkMember(ctx context.Context, tx *sql.Tx, write bool) error {
	if s.Env == "" || s.Actor == "" {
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
 WHERE m.environment_id=$1 AND m.user_id=$2 AND u.account_status='active'`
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
	var bound bool
	if err := tx.QueryRowContext(ctx, "SELECT "+registered, s.Env).Scan(&bound); err != nil {
		return err
	}
	if !bound {
		return ErrUnavailable
	}
	return nil
}

const registered = `EXISTS(SELECT 1 FROM env_storages WHERE environment_id=$1 AND namespace=current_schema())`

const eligible = `CASE WHEN octet_length(contents) BETWEEN 1 AND $1
 THEN sha256=sha256(contents) AND position(decode('00','hex') in contents)=0 ELSE false END`

// Load checks the contents in the selected environment again before dispatch.
func (s Source) Load(ctx context.Context, ref string) (string, error) {
	key, ok := Key(ref)
	if !ok || s.DB == nil || s.Env == "" {
		return "", ErrUnavailable
	}
	var data []byte
	err := s.DB.QueryRowContext(ctx, `SELECT contents FROM delivery_files WHERE key=$2 AND `+eligible+` AND EXISTS(SELECT 1 FROM env_storages WHERE environment_id=$3 AND namespace=current_schema())`, maxBytes, key, s.Env).Scan(&data)
	if err != nil || !utf8.Valid(data) {
		return "", ErrUnavailable
	}
	return string(data), nil
}

// CheckWrites is called inside the existing template transaction, after the
// model lock. A missing object, wrong environment and stale metadata are indistinguishable.
func (s Source) CheckWrites(ctx context.Context, tx *sql.Tx, keys []string) (int, error) {
	if len(keys) == 0 {
		return 0, nil
	}
	if err := s.checkMember(ctx, tx, true); err != nil {
		return 0, err
	}
	for i, key := range keys {
		if !validKey(key) {
			return i, ErrUnavailable
		}
	}
	rows, err := tx.QueryContext(ctx, `SELECT key FROM delivery_files WHERE key=ANY($2::text[]) AND `+eligible+` ORDER BY key FOR SHARE`, maxBytes, pq.Array(keys))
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
	for i, path := range keys {
		if !found[path] {
			return i, ErrUnavailable
		}
	}
	return 0, nil
}
