package platform

import (
	"net/http"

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
