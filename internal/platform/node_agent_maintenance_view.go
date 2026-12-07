package platform

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"liveops/internal/legacyagent"
)

var errDirectoryAgentExternal = errors.New("Agent directory target is external")

func (s *Server) resolveDirectoryAgent(ctx context.Context, tx *sql.Tx, project string, b *agentMaintenance) (string, error) {
	err := s.roleEnvironmentSQL(ctx, tx, project, func() error {
		if _, err := tx.ExecContext(ctx, "LOCK TABLE ap_agent_t IN SHARE ROW EXCLUSIVE MODE"); err != nil {
			return err
		}
		return tx.QueryRowContext(ctx, `SELECT d.host_name,d.host_ip,d.created_date FROM ap_agent_t d
 WHERE d.app_id=$1 AND d.id=$2 AND d.host_name<>'' AND d.host_ip<>'' AND NOT EXISTS (
 SELECT 1 FROM ap_agent_t other WHERE other.app_id=d.app_id AND other.id<>d.id AND
 (lower(other.host_name)=lower(d.host_name) OR other.host_ip=d.host_ip)) FOR SHARE OF d`,
			b.app, b.directory).Scan(&b.name, &b.address, &b.created)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return "", releaseConflict("当前应用缺少唯一的 Agent 目录绑定")
	}
	if err != nil {
		return "", err
	}
	var token string
	err = tx.QueryRowContext(ctx, `SELECT n.id,n.environment,n.token_hash FROM nodes n WHERE n.project_id=$1 AND n.name=$2 AND n.address=$3
 AND n.disabled_at IS NULL AND n.token_hash<>'' AND NOT EXISTS(SELECT 1 FROM nodes other WHERE other.project_id=n.project_id
 AND other.id<>n.id AND other.disabled_at IS NULL AND (lower(other.name)=lower(n.name) OR other.address=n.address)) FOR NO KEY UPDATE OF n`,
		project, b.name, b.address).Scan(&b.node, &b.environment, &token)
	if errors.Is(err, sql.ErrNoRows) {
		var tracked bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM nodes WHERE project_id=$1 AND (lower(name)=lower($2) OR address=$3))
 OR EXISTS(SELECT 1 FROM relay_legacy_agent_maintenance WHERE project_id=$1 AND app_id=$4 AND directory_id=$5)
 OR EXISTS(SELECT 1 FROM relay_node_agent_installs WHERE project_id=$1 AND role='agent' AND (lower(node_name)=lower($2) OR node_address=$3))`,
			project, b.name, b.address, b.app, b.directory).Scan(&tracked)
		if err != nil {
			return "", err
		}
		if !tracked {
			return "", errDirectoryAgentExternal
		}
		return "", releaseConflict("Agent 目录没有匹配的唯一已登记节点")
	}
	return token, err
}

func directoryAgentBinding(project string, b agentMaintenance, token string) string {
	return releaseHash([]byte(fmt.Sprintf("%q/%q/%d/%q/%q/%q/%q/%v/%q", project, b.app, b.directory, b.node, b.environment, b.name, b.address, b.created, token)))
}

type directoryAgentCandidate struct {
	Version string `json:"version"`
	Digest  string `json:"sha256"`
}

func (s *Server) readDirectoryAgentMaintenance(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.project(w, r, "admin")
	if !ok {
		return
	}
	ctx, project := r.Context(), r.PathValue("project")
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 32)
	if err != nil || id < 1 {
		fail(w, 422, "Agent 目录编号无效")
		return
	}
	b := agentMaintenance{directory: int(id), actor: actor.ID}
	tx, err := s.agentControlDB().BeginTx(ctx, nil)
	if err != nil {
		internalError(w, err)
		return
	}
	defer tx.Rollback()
	if err := lockReleaseProject(ctx, tx, project); err != nil {
		internalError(w, err)
		return
	}
	if _, err := riskProjectSession(r, tx, actor.ID, project, "admin"); err != nil {
		changeHTTP(w, err)
		return
	}
	b.app, err = s.agentMaintenanceApp(ctx, tx, project)
	if err != nil {
		internalError(w, err)
		return
	}
	token, err := s.resolveDirectoryAgent(ctx, tx, project, &b)
	if errors.Is(err, errDirectoryAgentExternal) {
		site := s.platformServer().options.HeartbeatProviders[project]
		writeJSON(w, 200, portalInput{"directoryId": b.directory, "hostName": b.name, "hostIp": b.address,
			"legacySite": legacyagent.HasSiteAgentMaintenance(site, project, b.app, b.directory, b.name, b.address)})
		return
	}
	if err != nil {
		changeHTTP(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	candidates := []directoryAgentCandidate{}
	rows, err := tx.QueryContext(ctx, `SELECT version,digest FROM relay_node_agent_candidates
 WHERE project_id=$1 AND node_id=$2 AND role='agent' AND token_hash=$3 ORDER BY received_at DESC,version DESC LIMIT 100`,
		project, b.node, token)
	if err != nil {
		internalError(w, err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var item directoryAgentCandidate
		if err := rows.Scan(&item.Version, &item.Digest); err != nil {
			internalError(w, err)
			return
		}
		candidates = append(candidates, item)
	}
	if err := rows.Err(); err != nil {
		internalError(w, err)
		return
	}
	var uninstall bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM relay_node_agent_installs WHERE project_id=$1 AND node_id=$2
 AND role='agent' AND node_token_hash=$3 AND action IN ('install','upgrade') AND status IN ('succeeded','rolled_back'))`,
		project, b.node, token).Scan(&uninstall)
	if err != nil {
		internalError(w, err)
		return
	}
	out := portalInput{"directoryId": b.directory, "hostName": b.name, "hostIp": b.address,
		"binding": directoryAgentBinding(project, b, token), "deploymentEnvironment": b.environment, "candidates": candidates, "canUninstall": uninstall || len(candidates) > 0}
	prior, err := scanAgentMaintenance(tx.QueryRowContext(ctx, "SELECT "+maintenanceColumns+maintenanceJoin+`
 WHERE b.project_id=$1 AND b.app_id=$2 AND b.directory_id=$3 AND q.node_id=$4
 AND q.node_name=$5 AND q.node_address=$6 AND b.directory_created IS NOT DISTINCT FROM $7::timestamp
 ORDER BY q.created_at DESC,q.id DESC LIMIT 1`, project, b.app, b.directory, b.node, b.name, b.address, b.created))
	if err == nil {
		out["latest"] = prior.result(project)
	} else if !errors.Is(err, sql.ErrNoRows) {
		internalError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, 200, out)
}

func (s *Server) readDirectoryAgentMaintenanceLog(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.project(w, r, "admin"); !ok {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 32)
	if err != nil || id < 1 {
		fail(w, 422, "维护日志编号无效")
		return
	}
	ctx, project := r.Context(), r.PathValue("project")
	tx, err := s.agentControlDB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		internalError(w, err)
		return
	}
	defer tx.Rollback()
	app, err := s.bindSiteRoleDirectory(ctx, tx, project)
	if err != nil {
		internalError(w, err)
		return
	}
	var node, job, action, state string
	var directory int
	err = tx.QueryRowContext(ctx, `SELECT q.node_id,q.id,l.operate_type,l.operate_result,l.target_id
 FROM relay_legacy_agent_maintenance b JOIN relay_node_agent_installs q ON q.id=b.job_id AND q.project_id=b.project_id
 JOIN ap_operate_log_t l ON l.id=b.log_id AND l.app_id=b.app_id AND l.target_id=b.directory_id
 AND l.operate_log='agent-maintenance:'||b.job_id AND l.target_type='agent'
 WHERE b.project_id=$1 AND b.app_id=$2 AND b.log_id=$3`, project, app, id).Scan(&node, &job, &action, &state, &directory)
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, 404, "当前环境不存在此 Agent 维护日志")
		return
	}
	if err != nil {
		internalError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, portalInput{"operateLogId": id, "agentId": directory, "requestId": job, "operateType": action, "operateResult": state})
}

func (s *Server) agentMaintenanceApp(ctx context.Context, tx *sql.Tx, project string) (string, error) {
	root := s.platformServer()
	if project == root.legacyProject() {
		return root.legacyAppID(), nil
	}
	var found bool
	err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM liveops_environment_storage WHERE environment_id=$1)", project).Scan(&found)
	if err == nil && !found {
		err = sql.ErrNoRows
	}
	return project, err
}
