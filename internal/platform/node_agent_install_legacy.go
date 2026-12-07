package platform

import (
	"database/sql"
	"errors"
	"net/http"
)

func (s *Server) queueLegacyAgentProvision(r *http.Request, action, version, hostname, address string) (string, bool, error) {
	tx, err := s.agentControlDB().BeginTx(r.Context(), nil)
	if err != nil {
		return "", false, err
	}
	defer tx.Rollback()
	project, actor := r.PathValue("project"), r.Header.Get("userid")
	if _, err = riskProjectSession(r, tx, actor, project, "admin"); err != nil {
		return "", true, err
	}
	// Both pieces of a legacy directory's identity must match the same
	// current node. A candidate signed by the node distinguishes the
	// native supervisor from an external-only legacy node.
	var node string
	err = tx.QueryRowContext(r.Context(), `SELECT n.id FROM nodes n WHERE n.project_id=$1 AND n.disabled_at IS NULL
 AND ($2='' OR n.name=$2) AND ($3='' OR n.address=$3) AND ($2<>'' OR $3<>'')
 AND EXISTS(SELECT 1 FROM relay_node_agent_candidates c WHERE c.node_id=n.id AND c.project_id=n.project_id AND c.token_hash=n.token_hash)
 AND (SELECT count(*) FROM nodes other WHERE other.project_id=n.project_id AND other.disabled_at IS NULL
  AND ($2='' OR other.name=$2) AND ($3='' OR other.address=$3))=1`, project, hostname, address).Scan(&node)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if err = tx.Commit(); err != nil {
		return "", true, err
	}
	if action == "uninstall" {
		version = ""
	}
	id, err := s.queueNodeProvision(r, project, actor, node, action, version)
	return id, true, err
}
