package platform

import (
	"database/sql"
	"errors"
	"net/http"

	"liveops/internal/nodeprovision"
	"liveops/internal/noderoleevidence"
)

func (s *Server) requestNodeRoleEvent(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	var in nodeprovision.RoleEvent
	if !decode(w, r, &in) {
		return
	}
	if (in.Role != "router" && in.Role != "master") || !nodeprovision.ValidDigest(in.ID) {
		fail(w, 422, "节点角色事件格式无效")
		return
	}
	ctx := r.Context()
	tx, agent, err := s.releaseAgentTransaction(ctx, r)
	if err != nil {
		respondReleaseError(w, err)
		return
	}
	defer tx.Rollback()
	var parent int
	var app, parentEndpoint string
	err = tx.QueryRowContext(ctx, `WITH authorized AS (
 SELECT role_config AS cfg,digest FROM relay_node_agent_installs q
 WHERE node_id=$1 AND project_id=$2 AND role=$3 AND status='leased' AND lease_until>=clock_timestamp()
 AND ((action IN('install','upgrade') AND `+validProvisionTarget+`) OR (action='start' AND `+validLifecycleTarget+`))
 UNION ALL
 SELECT config,digest FROM relay_node_role_active WHERE node_id=$1 AND project_id=$2 AND role=$3 AND stopped_at IS NULL
 )
 SELECT (cfg->>'parentId')::integer,cfg->>'application',coalesce(cfg->>'parentAddress','') FROM authorized
 WHERE EXISTS(SELECT 1 FROM relay_node_agent_boot_observations b JOIN nodes n ON n.id=b.node_id AND n.token_hash=b.token_hash
 WHERE b.node_id=$1 AND b.project_id=$2 AND b.role=$3 AND b.nonce_hash=$4 AND b.digest=authorized.digest AND `+noderoleevidence.LatestChildBoot("b")+`)
 LIMIT 1`, agent.ID, agent.Project, in.Role, bootObservationKey(in.ID)).Scan(&parent, &app, &parentEndpoint)
	if errors.Is(err, sql.ErrNoRows) || err == nil && parent < 1 {
		fail(w, 409, "缺少当前启动或已登记父路由")
		return
	}
	if err != nil {
		respondReleaseError(w, err)
		return
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM relay_node_role_events
 WHERE id IN (SELECT id FROM relay_node_role_events WHERE expires_at<clock_timestamp()-interval '7 days'
 ORDER BY expires_at LIMIT 100 FOR UPDATE SKIP LOCKED)`); err != nil {
		respondReleaseError(w, err)
		return
	}
	var event string
	err = tx.QueryRowContext(ctx, `SELECT e.id FROM relay_node_role_events e
 JOIN (`+noderoleevidence.CurrentRouter+`) p ON p.project_id=e.project_id AND p.node_id=e.parent_node
 AND p.directory_id=e.parent_directory AND p.app_id=$6 AND p.endpoint=$7
 WHERE e.child_node=$1 AND e.child_role=$2 AND e.child_nonce=$3 AND e.project_id=$4
 AND e.parent_directory=$5 AND e.expires_at>clock_timestamp() AND e.received_at IS NULL
 ORDER BY e.expires_at DESC LIMIT 1`, agent.ID, in.Role, bootObservationKey(in.ID), agent.Project, parent, app, parentEndpoint).Scan(&event)
	if errors.Is(err, sql.ErrNoRows) {
		event, err = randomReleaseLease()
		if err == nil {
			var result sql.Result
			result, err = tx.ExecContext(ctx, `INSERT INTO relay_node_role_events(id,project_id,child_node,child_role,child_nonce,parent_node,parent_directory)
 SELECT $4,$1,$2,$3,$5,p.node_id,p.directory_id FROM (`+noderoleevidence.CurrentRouter+`) p
 WHERE p.project_id=$1 AND p.app_id=$6 AND p.directory_id=$7 AND (p.node_id<>$2 OR $3='master') AND p.endpoint=$8`,
				agent.Project, agent.ID, in.Role, event, bootObservationKey(in.ID), app, parent, parentEndpoint)
			if err == nil {
				if count, e := result.RowsAffected(); e != nil || count != 1 {
					err = &releaseError{409, "当前环境父路由未就绪"}
				}
			}
		}
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		respondReleaseError(w, err)
		return
	}
	writeJSON(w, 200, nodeprovision.RoleEvent{ID: event})
}

func (s *Server) receiveNodeRoleEvent(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	var in nodeprovision.RoleEvent
	if !decode(w, r, &in) {
		return
	}
	nonce := r.Header.Get(nodeprovision.ParentBootHeader)
	if !nodeprovision.ValidDigest(in.ID) || in.Role != "" || nonce != "" && !nodeprovision.ValidDigest(nonce) {
		fail(w, 422, "路由事件编号无效")
		return
	}
	ctx := r.Context()
	tx, agent, err := s.releaseAgentTransaction(ctx, r)
	if err != nil {
		respondReleaseError(w, err)
		return
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `UPDATE relay_node_role_events e SET received_at=coalesce(received_at,clock_timestamp())
 WHERE e.id=$1 AND e.project_id=$2 AND e.parent_node=$3 AND e.expires_at>clock_timestamp()
 AND EXISTS(SELECT 1 FROM (`+noderoleevidence.CurrentRouter+`) p WHERE p.project_id=e.project_id
  AND p.node_id=e.parent_node AND p.directory_id=e.parent_directory
 AND ((e.parent_node<>e.child_node AND $4='') OR EXISTS(
  SELECT 1 FROM relay_node_agent_boot_observations b
  JOIN relay_node_role_active a ON a.node_id=b.node_id AND a.project_id=b.project_id AND a.role=b.role AND a.digest=b.digest
  JOIN nodes n ON n.id=b.node_id AND n.project_id=b.project_id AND n.token_hash=b.token_hash
  WHERE b.node_id=p.node_id AND b.project_id=p.project_id AND b.role='router' AND b.observed_at=p.boot_at
  AND b.nonce_hash=$4 AND `+noderoleevidence.LatestChildBoot("b")+`))
  AND (e.received_at IS NULL OR e.received_at>=p.boot_at))
 AND EXISTS(SELECT 1 FROM nodes n JOIN relay_node_agent_boot_observations b ON b.node_id=n.id AND b.project_id=n.project_id AND b.token_hash=n.token_hash
  WHERE n.id=e.child_node AND n.project_id=e.project_id AND n.disabled_at IS NULL
  AND b.role=e.child_role AND b.nonce_hash=e.child_nonce AND `+noderoleevidence.LatestChildBoot("b")+`)`,
		in.ID, agent.Project, agent.ID, bootObservationKey(nonce))
	if err == nil {
		if n, e := result.RowsAffected(); e != nil || n != 1 {
			err = &releaseError{409, "路由事件已过期或不属于此节点"}
		}
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		respondReleaseError(w, err)
		return
	}
	writeJSON(w, 200, portalInput{"ok": true})
}

func (s *Server) observeNodeRoleHealth(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	var in nodeprovision.RoleEvent
	if !decode(w, r, &in) {
		return
	}
	if (in.Role != "router" && in.Role != "master") || !nodeprovision.ValidDigest(in.ID) {
		fail(w, 422, "角色健康回执无效")
		return
	}
	ctx := r.Context()
	tx, agent, err := s.releaseAgentTransaction(ctx, r)
	if err != nil {
		respondReleaseError(w, err)
		return
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `UPDATE relay_node_role_active a SET observed_at=clock_timestamp()
 WHERE a.node_id=$1 AND a.project_id=$2 AND a.role=$3 AND a.stopped_at IS NULL
 AND EXISTS(SELECT 1 FROM relay_node_agent_boot_observations b JOIN nodes n ON n.id=b.node_id AND n.token_hash=b.token_hash
 WHERE b.node_id=$1 AND b.project_id=$2 AND b.role=$3 AND b.digest=a.digest AND b.nonce_hash=$4 AND `+noderoleevidence.LatestChildBoot("b")+`)
 AND (((a.config->>'parentId')::integer<1 AND a.role='router') OR EXISTS(SELECT 1 FROM relay_node_role_events e
 JOIN (`+noderoleevidence.CurrentRouter+`) p ON p.project_id=e.project_id AND p.app_id=a.app_id
 AND p.node_id=e.parent_node AND p.directory_id=e.parent_directory AND p.endpoint=a.config->>'parentAddress'
 WHERE e.project_id=a.project_id AND e.child_node=a.node_id AND e.child_role=a.role AND e.child_nonce=$4
 AND e.parent_directory=(a.config->>'parentId')::integer AND e.received_at>=p.boot_at
 AND e.received_at>=clock_timestamp()-interval '2 minutes'))`,
		agent.ID, agent.Project, in.Role, bootObservationKey(in.ID))
	if err == nil {
		if n, e := result.RowsAffected(); e != nil || n != 1 {
			err = &releaseError{409, "角色尚无匹配的运行回执"}
		}
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		respondReleaseError(w, err)
		return
	}
	writeJSON(w, 200, portalInput{"ok": true})
}
