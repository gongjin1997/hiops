package platform

import (
	"context"
	"database/sql"
	"liveops/internal/legacyappmodel"
	"maps"
	"net/http"
	"net/netip"
	"slices"
	"strings"

	"github.com/lib/pq"
)

func (s *Server) checkLegacyAppDeployTargets(r *http.Request, hosts []string) (bool, error) {
	project, actor := r.PathValue("project"), r.Header.Get("userid")
	if project == "" || actor == "" || r.Header.Get("LiveOps-Role") != "admin" || len(hosts) == 0 {
		return false, nil
	}
	root := s.platformServer()
	var valid bool
	err := root.DB.QueryRowContext(r.Context(),
		"SELECT count(*)=$4 AND count(DISTINCT n.name)=$4 FROM nodes n"+
			" JOIN memberships m ON m.project_id=n.project_id AND m.user_id=$2 AND m.role='admin'"+
			" WHERE n.project_id=$1 AND n.name=ANY($3) AND n.disabled_at IS NULL AND n.token_hash<>''",
		project, actor, pq.Array(hosts), len(hosts)).Scan(&valid)
	return valid, err
}

// The original package endpoint names nodes and supplies their addresses.
// A valid node name alone cannot authorize creating an inventory row at a
// different address. Hold the member, account and matched node rows through
// the local admission or stage handoff.
func (s *Server) bindIACPackageNodes(ctx context.Context, tx *sql.Tx, environment, actor string, requested map[string]string) (map[string]string, error) {
	if environment != s.legacyProject() || actor == "" || len(requested) == 0 {
		return nil, nil
	}
	allowed, err := s.authorizeDeploymentAction(ctx, tx, actor, legacyappmodel.IACJobPrefix+"/execJob", true)
	if err != nil || !allowed {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT n.id,n.name,coalesce(n.address,''),n.token_hash FROM nodes n
 JOIN memberships m ON m.project_id=n.project_id AND m.user_id=$2 AND m.role='admin'
 WHERE n.project_id=$1 AND n.name=ANY($3) AND n.disabled_at IS NULL AND n.token_hash<>''
 ORDER BY n.id FOR SHARE OF n`, environment, actor, pq.Array(slices.Sorted(maps.Keys(requested))))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	bindings := make(map[string]string, len(requested))
	for rows.Next() {
		var id, name, address, tokenHash string
		if err := rows.Scan(&id, &name, &address, &tokenHash); err != nil {
			return nil, err
		}
		actual, a := netip.ParseAddr(address)
		want, b := netip.ParseAddr(requested[name])
		if a != nil || b != nil || actual.Unmap() != want.Unmap() || actual.Zone() != "" || bindings[name] != "" {
			return nil, nil
		}
		bindings[name] = tokenDigest(strings.Join([]string{"iac-package-node-v1", environment, id, name, actual.Unmap().String(), tokenHash}, "\x00"))
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(bindings) != len(requested) {
		return nil, nil
	}
	return bindings, nil
}
