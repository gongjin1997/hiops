package app

import (
	"hiops/internal/httpx"
	"net/http"

	"github.com/lib/pq"
)

func (s *Server) checkLegacyAppDeployTargets(r *http.Request, hosts []string) (bool, error) {
	project, actor := r.PathValue("project"), r.Header.Get("userid")
	if project == "" || actor == "" || r.Header.Get(httpx.CanonicalRoleHeader) != "admin" || len(hosts) == 0 {
		return false, nil
	}
	root := s.platformServer()
	var valid bool
	err := root.DB.QueryRowContext(r.Context(), `SELECT count(*)=$4 AND count(DISTINCT n.name)=$4
 FROM node_agents n
 JOIN iam_users u ON u.id=$2 AND u.account_status='active'
 LEFT JOIN iam_memberships m ON m.project_id=n.project_id AND m.user_id=u.id
 WHERE n.project_id=$1 AND n.name=ANY($3) AND n.disabled_at IS NULL AND n.retired_at IS NULL AND n.token_hash<>''
   AND (u.is_admin OR m.role='admin')`, project, actor, pq.Array(hosts), len(hosts)).Scan(&valid)
	return valid, err
}
