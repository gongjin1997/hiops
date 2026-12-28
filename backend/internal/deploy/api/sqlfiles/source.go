// Package sqlfiles lets a template author pick the SQL file of a database step:
// from the delivery file library of the environment, or from the files of a
// product version. A picked file is a reference, its bytes may change later.
package sqlfiles

import (
	"context"
	"database/sql"
	"errors"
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

// LibraryReference reports whether file is meant as a file of the library. A
// path below the kit directory never contains a colon.
func LibraryReference(file string) bool { return strings.Contains(file, ":") }

func validKey(key string) bool {
	return library.ValidKey(key) && strings.HasSuffix(strings.ToLower(key), ".sql") && !strings.Contains(key, "${") &&
		utf8.RuneCountInString(library.Scheme+key) <= maxReference
}

// Key returns the library key a step refers to.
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
	return nil
}

// usable selects files a database step can run: named like validKey asks for,
// not empty, at most $1 bytes and without a zero byte. $2 is the longest key.
const usable = `lower(right(key,4))='.sql' AND length(key)<=$2 AND strpos(key,'${')=0
 AND CASE WHEN octet_length(contents) BETWEEN 1 AND $1 THEN position(decode('00','hex') IN contents)=0 ELSE false END`

const maxKey = maxReference - len(library.Scheme)

// CheckWrites runs in the transaction that saves a template. The error belongs
// to the key at the returned index.
func (s Source) CheckWrites(ctx context.Context, tx *sql.Tx, keys []string) (int, error) {
	if err := s.checkMember(ctx, tx, true); err != nil {
		return 0, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT key FROM delivery_files WHERE key=ANY($3::text[]) AND `+usable+` ORDER BY key FOR SHARE`,
		maxBytes, maxKey, pq.Array(keys))
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	found := make(map[string]bool, len(keys))
	for rows.Next() {
		var key string
		if err = rows.Scan(&key); err != nil {
			return 0, err
		}
		found[key] = true
	}
	if err = rows.Err(); err != nil {
		return 0, err
	}
	for i, key := range keys {
		if !found[key] {
			return i, ErrUnavailable
		}
	}
	return 0, nil
}
