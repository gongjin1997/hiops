package platform

import (
	"context"
	"database/sql"
	"errors"
	"net/http"

	"liveops/internal/nodeprovision"
)

const nodeProvisionPath = "/nodes/{node}/provision"

func (s *Server) registerNodeProvision(m *http.ServeMux) {
	s.registerAgentTopology(m)
	registerEnvironmentAlias(m, "GET", "/agent-directory/{id}/maintenance", s.readDirectoryAgentMaintenance)
	registerEnvironmentAlias(m, "GET", "/agent-maintenance/logs/{id}", s.readDirectoryAgentMaintenanceLog)
	registerEnvironmentAlias(m, "POST", nodeProvisionPath, s.submitNodeProvision)
	registerEnvironmentAlias(m, "GET", nodeProvisionPath+"/{id}", s.readNodeProvision)
	registerEnvironmentAlias(m, "GET", roleLifecyclePath, s.readRoleLifecycle)
	registerEnvironmentAlias(m, "POST", roleLifecyclePath+"/review", s.reviewSiteRoleLifecycle)
	m.HandleFunc("POST "+nodeprovision.CandidatePath, s.receiveNodeAgentCandidate)
	m.HandleFunc("POST "+nodeprovision.ClaimPath, s.claimNodeProvision)
	m.HandleFunc("POST "+nodeprovision.ObservePath, s.observeNodeAgentBoot)
	m.HandleFunc("POST "+nodeprovision.ResultPath+"{id}", s.finishNodeProvision)
	m.HandleFunc("POST "+nodeprovision.RoleEventRequestPath, s.requestNodeRoleEvent)
	m.HandleFunc("POST "+nodeprovision.RoleEventReceivePath, s.receiveNodeRoleEvent)
	m.HandleFunc("POST "+nodeprovision.RoleHealthPath, s.observeNodeRoleHealth)
}

func (s *Server) submitNodeProvision(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.project(w, r, "admin")
	if !ok {
		return
	}
	var input struct {
		Action  string `json:"action"`
		Version string `json:"version"`
	}
	if !decode(w, r, &input) {
		return
	}
	id, err := s.queueNodeProvision(r, r.PathValue("project"), actor.ID, r.PathValue("node"), input.Action, input.Version)
	if err != nil {
		changeHTTP(w, err)
		return
	}
	writeJSON(w, 202, portalInput{"id": id, "status": "queued"})
}

func (s *Server) queueNodeProvision(r *http.Request, project, actor, node, action, version string) (string, error) {
	if !nodeprovision.ValidAction(action) || (action == "uninstall" && version != "") ||
		(action != "uninstall" && version != "" && !nodeprovision.ValidVersion(version)) || !validReleaseText(node, 128) {
		return "", &releaseError{422, "节点安装动作或版本无效"}
	}
	ctx := r.Context()
	tx, err := s.agentControlDB().BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	if _, err = riskProjectSession(r, tx, actor, project, "admin"); err != nil {
		return "", err
	}
	if err = lockReleaseProject(ctx, tx, project); err != nil {
		return "", err
	}
	id, err := s.queueNodeProvisionTx(ctx, tx, project, actor, node, action, version, "")
	if err != nil {
		return "", err
	}
	return id, tx.Commit()
}

func (s *Server) queueNodeProvisionTx(ctx context.Context, tx *sql.Tx, project, actor, node, action, version, requestedID string) (string, error) {
	var name, address, environment, token string
	err := tx.QueryRowContext(ctx, `SELECT name,coalesce(address,''),environment,token_hash FROM nodes
 WHERE id=$1 AND project_id=$2 AND disabled_at IS NULL FOR NO KEY UPDATE`, node, project).Scan(&name, &address, &environment, &token)
	if errors.Is(err, sql.ErrNoRows) {
		return "", &releaseError{404, "当前环境未登记此节点"}
	}
	if err != nil {
		return "", err
	}
	var spec nodeprovision.Candidate
	if action != "uninstall" {
		err = tx.QueryRowContext(ctx, `SELECT version,digest FROM relay_node_agent_candidates WHERE node_id=$1 AND project_id=$2
 AND token_hash=$3 AND role='agent' AND ($4='' OR version=$4) ORDER BY received_at DESC,version DESC LIMIT 1`, node, project, token, version).
			Scan(&spec.Version, &spec.Digest)
		if errors.Is(err, sql.ErrNoRows) {
			return "", &releaseError{422, "节点没有验证过的候选发行"}
		}
		if err != nil {
			return "", err
		}
	}
	if err = s.expireNodeProvision(ctx, tx, project, node); err != nil {
		return "", err
	}
	var previous, existingRole, existingAction, existingDigest string
	err = tx.QueryRowContext(ctx, `SELECT id,role,action,coalesce(digest,'') FROM relay_node_agent_installs WHERE node_id=$1
 AND status IN('queued','leased')`, node).Scan(&previous, &existingRole, &existingAction, &existingDigest)
	if err == nil {
		if requestedID != "" || isIACInstallProvision(previous) || isBasementProvision(previous) || existingRole != "agent" || existingAction != action || existingDigest != spec.Digest {
			return "", &releaseError{409, "节点已有待完成的安装维护"}
		}
		return previous, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	id := requestedID
	if id == "" {
		id = uid()
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO relay_node_agent_installs(id,node_id,project_id,actor,node_name,node_address,
 node_environment,node_token_hash,action,version,digest,status)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,nullif($10,''),nullif($11,''),'queued')`,
		id, node, project, actor, name, address, environment, token, action, spec.Version, spec.Digest)
	if err == nil {
		_, err = tx.ExecContext(ctx, "INSERT INTO audit_events(project_id,actor,action,target) VALUES($1,$2,$3,$4)", project, actor, "node.provision."+action, node)
	}
	if err != nil {
		return "", err
	}
	return id, nil
}

func (s *Server) readNodeProvision(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.project(w, r, "admin"); !ok {
		return
	}
	ctx, id, project, node := r.Context(), r.PathValue("id"), r.PathValue("project"), r.PathValue("node")
	var role, action, state, version, digest, observed string
	var logID sql.NullInt32
	var applied sql.NullString
	const query = `SELECT q.role,q.action,CASE WHEN b.job_id IS NULL AND q.status='leased' AND q.lease_until<clock_timestamp()
 THEN 'expired' ELSE q.status END,coalesce(q.version,''),coalesce(q.digest,''),coalesce(q.observed_digest,''),b.log_id,b.applied_version
 FROM relay_node_agent_installs q LEFT JOIN relay_legacy_agent_maintenance b ON b.job_id=q.id
 WHERE q.id=$1 AND q.project_id=$2 AND q.node_id=$3 AND q.action IN ('install','upgrade','uninstall')`
	scan := func(row *sql.Row) error {
		return row.Scan(&role, &action, &state, &version, &digest, &observed, &logID, &applied)
	}
	err := scan(s.DB.QueryRowContext(ctx, query, id, project, node))
	if err == nil && logID.Valid && (state == "queued" || state == "leased") {
		tx, beginErr := s.agentControlDB().BeginTx(ctx, nil)
		if beginErr != nil {
			internalError(w, beginErr)
			return
		}
		defer tx.Rollback()
		err = lockReleaseProject(ctx, tx, project)
		if err == nil {
			err = s.reconcileLegacyAgentMaintenance(ctx, tx, project, node)
		}
		if err == nil {
			err = scan(tx.QueryRowContext(ctx, query, id, project, node))
		}
		if err == nil {
			err = tx.Commit()
		}
	}
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, 404, "当前环境不存在此节点任务")
		return
	}
	if err != nil {
		internalError(w, err)
		return
	}
	out := portalInput{"role": role, "action": action, "status": state, "version": version, "sha256": digest, "observedSha256": observed}
	if logID.Valid {
		out["operateLogId"], out["appliedVersion"] = logID.Int32, applied.String
	}
	writeJSON(w, 200, out)
}

func (s *Server) receiveNodeAgentCandidate(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	var in nodeprovision.Candidate
	if !decode(w, r, &in) {
		return
	}
	role := nodeprovision.NormalizeRole(in.Role)
	if !nodeprovision.ValidRole(role) || !nodeprovision.ValidVersion(in.Version) || !nodeprovision.ValidDigest(in.Digest) {
		fail(w, 422, "节点发行候选无效")
		return
	}
	ctx := r.Context()
	tx, agent, err := s.releaseAgentTransaction(ctx, r)
	if err != nil {
		respondReleaseError(w, err)
		return
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `INSERT INTO relay_node_agent_candidates(node_id,project_id,token_hash,version,digest,role)
 SELECT n.id,n.project_id,n.token_hash,$2,$3,$4 FROM nodes n WHERE n.id=$1
 ON CONFLICT(node_id,role,version) DO UPDATE SET token_hash=excluded.token_hash,received_at=clock_timestamp()
 WHERE relay_node_agent_candidates.digest=excluded.digest`, agent.ID, in.Version, in.Digest, role)
	if err != nil {
		respondReleaseError(w, err)
		return
	}
	n, err := res.RowsAffected()
	if err != nil {
		respondReleaseError(w, err)
		return
	}
	if n != 1 {
		fail(w, 409, "同一节点发行版本已登记不同摘要")
		return
	}
	if err = tx.Commit(); err != nil {
		respondReleaseError(w, err)
		return
	}
	writeJSON(w, 200, portalInput{"ok": true})
}

const validProvisionTarget = `
 EXISTS(SELECT 1 FROM nodes n JOIN memberships m ON m.project_id=n.project_id AND m.user_id=q.actor AND m.role='admin'
 WHERE n.id=q.node_id AND n.project_id=q.project_id AND n.disabled_at IS NULL AND n.name=q.node_name
 AND coalesce(n.address,'')=q.node_address AND n.environment=q.node_environment AND n.token_hash=q.node_token_hash)`

const provisionInFlight = `(status='leased' OR (status='unknown' AND (action IN ('start','stop') OR
 id IN (SELECT job_id FROM relay_legacy_agent_maintenance))))
 AND lease_until>=clock_timestamp()`

func nodeProvisionInFlight(ctx context.Context, tx *sql.Tx, node string) (bool, error) {
	var active bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM relay_node_agent_installs
 WHERE node_id=$1 AND `+provisionInFlight+`)`, node).Scan(&active)
	return active, err
}

func (s *Server) expireNodeProvision(ctx context.Context, tx *sql.Tx, project, node string) error {
	if err := s.reconcileLegacyAgentMaintenance(ctx, tx, project, node); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE relay_node_agent_installs q SET status='expired',finished_at=clock_timestamp()
 WHERE project_id=$1 AND node_id=$2 AND action IN ('install','upgrade','uninstall')
 AND NOT EXISTS(SELECT 1 FROM relay_legacy_agent_maintenance b WHERE b.job_id=q.id)
 AND ((status='queued' AND created_at<clock_timestamp()-interval '15 minutes')
 OR (status='leased' AND lease_until<clock_timestamp()))`, project, node)
	if err != nil {
		return err
	}
	return s.expireRoleLifecycle(ctx, tx, project, node)
}

func (s *Server) claimNodeProvision(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tx, agent, err := s.releaseAgentTransaction(ctx, r)
	if err != nil {
		respondReleaseError(w, err)
		return
	}
	defer tx.Rollback()
	if err = s.expireNodeProvision(ctx, tx, agent.Project, agent.ID); err != nil {
		respondReleaseError(w, err)
		return
	}
	selector := r.URL.Query().Get("role")
	if selector != "" && !nodeprovision.ValidRole(selector) {
		fail(w, 422, "未知节点角色")
		return
	}
	role := nodeprovision.NormalizeRole(selector)
	lifecycle := r.Header.Get(nodeprovision.LifecycleHeader) == "1"
	lease := r.Header.Get(nodeprovision.ClaimLeaseHeader)
	replayable := lease != ""
	if replayable && (role == "agent" && !lifecycle || !nodeprovision.ValidDigest(lease)) {
		fail(w, 422, "无效的角色任务领取凭据")
		return
	}
	if !replayable {
		lease, err = randomReleaseLease()
		if err != nil {
			respondReleaseError(w, err)
			return
		}
	}
	leaseHash := releaseHash([]byte(lease))
	if lifecycle {
		work, err := s.claimRoleLifecycle(ctx, tx, agent, role, lease, leaseHash, replayable)
		if err != nil {
			respondReleaseError(w, err)
			return
		}
		if work != nil {
			respondLifecycleClaim(w, tx, work)
			return
		}
	}
	var work nodeprovision.Work
	var config []byte
	err = sql.ErrNoRows
	if replayable {
		err = tx.QueryRowContext(ctx, `SELECT q.id,q.action,coalesce(q.version,''),coalesce(q.digest,''),q.role_config
 FROM relay_node_agent_installs q
 WHERE q.node_id=$1 AND q.project_id=$2 AND q.lease_hash=$3 AND q.role=$4
 AND q.status='leased' AND q.lease_until>=clock_timestamp() AND q.action IN ('install','upgrade','uninstall') AND `+validProvisionTarget,
			agent.ID, agent.Project, leaseHash, role).Scan(&work.ID, &work.Action, &work.Version, &work.Digest, &config)
	}
	alreadyLeased := replayable && err == nil && work.ID != ""
	if errors.Is(err, sql.ErrNoRows) {
		err = tx.QueryRowContext(ctx, `UPDATE relay_node_agent_installs q SET status='leased',lease_hash=$3,
 claimed_at=clock_timestamp(),lease_until=clock_timestamp()+interval '75 seconds'
 WHERE q.node_id=$1 AND q.project_id=$2 AND q.role=$4 AND q.status='queued' AND q.action IN ('install','upgrade','uninstall')
 AND NOT EXISTS(SELECT 1 FROM relay_node_agent_installs WHERE node_id=q.node_id AND status='unknown' AND `+provisionInFlight+`)
 AND `+validProvisionTarget+`
 AND NOT EXISTS(SELECT 1 FROM relay_release_tasks t WHERE t.node_id=q.node_id AND t.status='running')
 AND NOT EXISTS(SELECT 1 FROM relay_node_lifecycle l WHERE l.node_id=q.node_id AND l.status IN ('queued','leased'))
 RETURNING q.id,q.action,coalesce(q.version,''),coalesce(q.digest,''),q.role_config`, agent.ID, agent.Project, leaseHash, role).
			Scan(&work.ID, &work.Action, &work.Version, &work.Digest, &config)
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		respondReleaseError(w, err)
		return
	}
	if isBasementProvision(work.ID) {
		allowed, expired, err := s.authorizeBasementClaim(ctx, tx, agent, role, work.ID)
		if errors.Is(err, errIACInstallClaimBusy) {
			writeJSON(w, 200, portalInput{"work": nil})
			return
		}
		if err != nil {
			respondReleaseError(w, err)
			return
		}
		if !allowed {
			if !alreadyLeased {
				state := "failed"
				if expired {
					state = "expired"
				}
				if role != "agent" {
					if bind, e := decodeRoleBinding(config); e == nil {
						err = s.recordRoleDirectoryResult(ctx, tx, agent.Project, agent.ID, work.ID, work.Action, state, work.Version, "", bind)
					}
				}
				if err == nil {
					_, err = tx.ExecContext(ctx, "UPDATE relay_node_agent_installs SET status=$2,finished_at=clock_timestamp() WHERE id=$1", work.ID, state)
				}
				if err != nil {
					respondReleaseError(w, err)
					return
				}
			}
			work.ID = ""
		}
	} else if isIACInstallProvision(work.ID) {
		allowed, expired, err := s.authorizeIACInstallClaim(ctx, tx, agent, work.ID)
		if errors.Is(err, errIACInstallClaimBusy) {
			writeJSON(w, 200, portalInput{"work": nil})
			return
		}
		if err != nil {
			respondReleaseError(w, err)
			return
		}
		if !allowed {
			state := "failed"
			if expired {
				state = "expired"
			}
			if _, err := tx.ExecContext(ctx, "UPDATE relay_node_agent_installs SET status=$2,finished_at=clock_timestamp() WHERE id=$1", work.ID, state); err != nil {
				respondReleaseError(w, err)
				return
			}
			work.ID = ""
		}
	}
	if work.ID != "" && role == "agent" {
		if err := s.guardAgentMaintenanceClaim(ctx, tx, agent, &work, alreadyLeased); err != nil {
			respondReleaseError(w, err)
			return
		}
	}
	if work.ID != "" && role != "agent" {
		work.Role = role
		work.Config, err = s.validateRoleWork(ctx, tx, agent.Project, agent.ID, role, work.Action, config)
		if err != nil {
			if bind, decodeErr := decodeRoleBinding(config); decodeErr == nil {
				err = s.recordRoleDirectoryResult(ctx, tx, agent.Project, agent.ID, work.ID, work.Action, "failed", work.Version, "", bind)
			}
			if err == nil {
				_, err = tx.ExecContext(ctx, "UPDATE relay_node_agent_installs SET status='failed',finished_at=clock_timestamp() WHERE id=$1", work.ID)
			}
			if err != nil {
				respondReleaseError(w, err)
				return
			}
			work.ID = ""
		}
	}
	if err = tx.Commit(); err != nil {
		respondReleaseError(w, err)
		return
	}
	out := portalInput{"work": nil}
	if work.ID != "" {
		work.Lease = lease
		out["work"] = work
	}
	writeJSON(w, 200, out)
}

func (s *Server) observeNodeAgentBoot(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	var in nodeprovision.Boot
	if !decode(w, r, &in) {
		return
	}
	role := nodeprovision.NormalizeRole(in.Role)
	if !nodeprovision.ValidRole(role) || !nodeprovision.ValidDigest(in.Nonce) || !nodeprovision.ValidDigest(in.Digest) {
		fail(w, 422, "节点启动观察无效")
		return
	}
	ctx := r.Context()
	tx, agent, err := s.releaseAgentTransaction(ctx, r)
	if err != nil {
		respondReleaseError(w, err)
		return
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `INSERT INTO relay_node_agent_boot_observations(node_id,project_id,token_hash,nonce_hash,digest,role)
 SELECT n.id,n.project_id,n.token_hash,$2,$3,$4 FROM nodes n WHERE n.id=$1
 ON CONFLICT(node_id,nonce_hash) DO NOTHING`, agent.ID, releaseHash([]byte(in.Nonce)), in.Digest, role)
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		respondReleaseError(w, err)
		return
	}
	writeJSON(w, 200, portalInput{"ok": true})
}

func (s *Server) finishNodeProvision(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	var in nodeprovision.Result
	if !decode(w, r, &in) {
		return
	}
	role := nodeprovision.NormalizeRole(in.Role)
	if !nodeprovision.ValidRole(role) || len(in.Lease) != 64 || (in.Status != "succeeded" && in.Status != "failed" && in.Status != "rolled_back" && in.Status != "unknown") ||
		(in.Digest != "" && !nodeprovision.ValidDigest(in.Digest)) || (in.Nonce != "" && !nodeprovision.ValidDigest(in.Nonce)) {
		fail(w, 422, "节点安装回执无效")
		return
	}
	ctx := r.Context()
	tx, agent, err := s.releaseAgentTransaction(ctx, r)
	if err != nil {
		respondReleaseError(w, err)
		return
	}
	defer tx.Rollback()
	if handled, err := s.finishRoleLifecycle(ctx, tx, agent, r.PathValue("id"), role, in); handled {
		if err != nil {
			respondReleaseError(w, err)
		} else {
			writeJSON(w, 200, portalInput{"ok": true})
		}
		return
	}
	if in.Status == "unknown" {
		fail(w, 422, "节点安装回执无效")
		return
	}
	if role != "agent" {
		if err = s.finishNodeRoleProvision(ctx, tx, agent, r.PathValue("id"), role, in); err != nil {
			respondReleaseError(w, err)
			return
		}
		writeJSON(w, 200, portalInput{"ok": true})
		return
	}
	id, nonce := r.PathValue("id"), bootObservationKey(in.Nonce)
	bridge, err := loadAgentMaintenance(ctx, tx, agent.Project, agent.ID, id)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		respondReleaseError(w, err)
		return
	}
	if err == nil {
		if err = s.reconcileLegacyAgentMaintenance(ctx, tx, agent.Project, agent.ID); err == nil {
			err = tx.QueryRowContext(ctx, "SELECT status FROM relay_node_agent_installs WHERE id=$1", id).Scan(&bridge.status)
		}
		if err != nil {
			respondReleaseError(w, err)
			return
		}
		replay, err := s.checkAgentMaintenanceReceipt(ctx, tx, agent, bridge, in, nonce)
		if err != nil && !errors.Is(err, errMaintenanceTargetChanged) {
			respondReleaseError(w, err)
			return
		}
		if !bridge.pending() || err != nil {
			if err = tx.Commit(); err != nil {
				respondReleaseError(w, err)
				return
			}
			if replay {
				writeJSON(w, 200, portalInput{"ok": true})
			} else {
				fail(w, 409, "节点任务、租约或运行回执不匹配")
			}
			return
		}
	}
	res, err := tx.ExecContext(ctx, `UPDATE relay_node_agent_installs q SET status=$5,observed_digest=nullif($6,''),finished_at=clock_timestamp()
 WHERE id=$1 AND node_id=$2 AND project_id=$3 AND status='leased' AND role='agent' AND lease_hash=$4 AND lease_until>=clock_timestamp()
 AND q.action IN ('install','upgrade','uninstall') AND `+validProvisionTarget+`
 AND (($5='failed' AND $6='' AND $7='') OR ($5='succeeded' AND q.action='uninstall' AND $6='' AND $7='') OR
 ((($5='succeeded' AND q.action IN('install','upgrade') AND $6=q.digest) OR
 ($5='rolled_back' AND q.action='upgrade' AND $6<>q.digest AND EXISTS(
 SELECT 1 FROM relay_node_agent_boot_observations old WHERE old.node_id=q.node_id AND old.project_id=q.project_id
 AND old.token_hash=q.node_token_hash AND old.role=q.role AND old.digest=$6 AND old.observed_at<q.claimed_at)))
 AND $7<>'' AND EXISTS(SELECT 1 FROM relay_node_agent_boot_observations b
 WHERE b.node_id=q.node_id AND b.project_id=q.project_id AND b.token_hash=q.node_token_hash
 AND b.role=q.role AND b.nonce_hash=$7 AND b.digest=$6 AND b.observed_at>=q.claimed_at
 AND (NOT $8 OR NOT EXISTS(SELECT 1 FROM relay_node_agent_boot_observations later
 WHERE later.node_id=b.node_id AND later.project_id=b.project_id AND later.role=b.role
 AND (later.observed_at,later.nonce_hash)>(b.observed_at,b.nonce_hash))))))`,
		id, agent.ID, agent.Project, releaseHash([]byte(in.Lease)), in.Status, in.Digest, nonce, bridge.id != "")
	if err != nil {
		respondReleaseError(w, err)
		return
	}
	n, err := res.RowsAffected()
	if err != nil {
		respondReleaseError(w, err)
		return
	}
	if n != 1 {
		fail(w, 409, "节点任务、租约或运行回执不匹配")
		return
	}
	if bridge.id != "" {
		if err := s.completeAgentMaintenance(ctx, tx, agent, bridge, in, nonce); err != nil {
			respondReleaseError(w, err)
			return
		}
	}
	if in.Status == "succeeded" && in.Digest == "" {
		if _, err = tx.ExecContext(ctx, "UPDATE nodes SET last_seen=NULL WHERE id=$1 AND project_id=$2", agent.ID, agent.Project); err != nil {
			respondReleaseError(w, err)
			return
		}
	}
	if err = tx.Commit(); err != nil {
		respondReleaseError(w, err)
		return
	}
	writeJSON(w, 200, portalInput{"ok": true})
}

func bootObservationKey(nonce string) string {
	if nonce == "" {
		return ""
	}
	return releaseHash([]byte(nonce))
}
