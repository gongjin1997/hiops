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

	"hiops/internal/artifact"
	"hiops/internal/environment/library"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
)

const maxReference = 512

var (
	ErrDenied      = errors.New("需要交付成员权限")
	ErrUnavailable = errors.New("SQL 文件不可用")
)

// Source reads the files of one environment for one user.
type Source struct {
	DB                        *sql.DB
	Env, Actor, CredentialKey string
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
	return nil
}

// Selection reads only the text classification computed during upload.
const sources = `delivery_files d JOIN artifact_files f ON f.id=d.file_id`
const eligible = `f.text_utf8 AND f.size_bytes>0 AND f.published_at IS NOT NULL`

// Load fixes the exact bytes for this execution before a target transaction
// begins. A file replaced during the transfer cannot change the snapshot.
func (s Source) Load(ctx context.Context, ref string) (*artifact.Snapshot, error) {
	key, ok := Key(ref)
	if !ok || s.DB == nil || s.Env == "" {
		return nil, ErrUnavailable
	}
	var id string
	if err := s.DB.QueryRowContext(ctx, `SELECT file_id FROM `+sources+` WHERE d.environment_id=$1 AND key=$2 AND `+eligible, s.Env, key).Scan(&id); err != nil {
		return nil, ErrUnavailable
	}
	reader, err := artifact.Open(ctx, s.DB, s.CredentialKey, s.Env, id)
	if err != nil {
		return nil, ErrUnavailable
	}
	snapshot, err := reader.Snapshot()
	if err != nil {
		return nil, ErrUnavailable
	}
	return snapshot, nil
}

// Available checks a batch in its environment. Preview only reads. Saving
// locks the grant and the selected files through the template write.
func (s Source) Available(ctx context.Context, tx *sql.Tx, keys []string, lock bool) (map[string]bool, error) {
	if err := s.checkMember(ctx, tx, lock); err != nil {
		return nil, err
	}
	query := `SELECT key FROM ` + sources + ` WHERE d.environment_id=$1 AND key=ANY($2::text[]) AND ` + eligible + ` ORDER BY key`
	if lock {
		query += " FOR SHARE OF d"
	}
	rows, err := tx.QueryContext(ctx, query, s.Env, pq.Array(keys))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	found := make(map[string]bool, len(keys))
	for rows.Next() {
		var path string
		if err = rows.Scan(&path); err != nil {
			return nil, err
		}
		found[path] = true
	}
	return found, rows.Err()
}
