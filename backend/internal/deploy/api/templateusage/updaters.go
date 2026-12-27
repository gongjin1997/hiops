package templateusage

import (
	"context"
	"database/sql"
	"regexp"
	"strings"
	"unicode"

	"github.com/lib/pq"

	"hiops/internal/iam"
	"hiops/internal/iam/perm"
)

// CurrentUpdater uses only the selected, scope-checked version. The bridge
// and the table can describe the same revision but disagree on the editor.
// A conflicting or malformed claim cannot be repaired by a creator fallback.
func CurrentUpdater(app string, current, original map[string]any) string {
	if app == "" || (current["appId"] != app && current["appid"] != app) {
		return ""
	}
	var id string
	for _, doc := range []map[string]any{current, original} {
		for _, key := range []string{"updatedBy", "lastUpdateBy", "lasteUpdateBy"} {
			value, ok := doc[key]
			if !ok || value == "" {
				continue
			}
			candidate, ok := value.(string)
			if !ok || strings.TrimSpace(candidate) != candidate || strings.IndexFunc(candidate, unicode.IsControl) >= 0 ||
				id != "" && id != candidate {
				return ""
			}
			id = candidate
		}
		// The table may corroborate the current snapshot, never supply a missing claim.
		if id == "" {
			return ""
		}
	}
	return id
}

var internalName = regexp.MustCompile(`(?i)^[0-9]+$|[a-f0-9]{32}|[a-f0-9]{8}(?:-[a-f0-9]{4}){3}-[a-f0-9]{12}|\p{Cc}|\p{Cf}`)

// MemberNames resolves only requested IDs in the same environment and
// snapshot as the template list. Directory-wide account access is unnecessary.
func MemberNames(ctx context.Context, tx *sql.Tx, env, viewer string, ids []string) (map[string]string, error) {
	if len(ids) == 0 || env == "" || viewer == "" {
		return nil, nil
	}
	decision, err := iam.Evaluate(ctx, tx, iam.AuthzRequest{
		SubjectID: viewer, EnvID: env, ScopeType: perm.ScopeEnvironment, Permission: perm.PermEnvMemberRead,
	})
	if err != nil || !decision.Allowed {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT u.id,u.name
 FROM iam_memberships m JOIN iam_users u ON u.id=m.user_id
 WHERE m.environment_id=$1 AND m.user_id=ANY($2::text[])
 AND EXISTS(SELECT 1 FROM env_storages WHERE environment_id=$1 AND namespace=current_schema())
 AND u.account_status='active' AND u.name IS NOT NULL
 AND lower(btrim(u.name))<>lower(btrim(u.username))`, env, pq.Array(ids))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	names := make(map[string]string, len(ids))
	for rows.Next() {
		var id, name string
		if err = rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		// Trim the same padding as the SQL comparison with the login.
		// Omit ambiguous labels, including embedded IDs and invisible controls.
		name = strings.Trim(name, " ")
		if name == "" || len(name) > 150 || name != strings.TrimSpace(name) || strings.EqualFold(name, id) ||
			internalName.MatchString(name) || strings.ContainsAny(name, "@:/\\=") {
			continue
		}
		names[id] = name
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	return names, nil
}
