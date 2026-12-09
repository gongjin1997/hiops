package node

import (
	"database/sql"
	"errors"
	"net"
	"net/http"
	"time"

	"hiops/internal/agentproto"
	"hiops/internal/iam"
)

const peerProbePermitPath = "/nodes/{source}/peer-permits"
const peerProbeStatusPath = "/peer-probes/{id}"

func (s *Service) registerPeerProbeAPI(m *http.ServeMux) {
	s.registerEnvironmentAlias(m, "PUT", peerProbePermitPath, iam.PermNodeAgentWrite, s.changePeerProbePermit)
	s.registerEnvironmentAlias(m, "DELETE", peerProbePermitPath, iam.PermNodeAgentWrite, s.changePeerProbePermit)
	s.registerEnvironmentAlias(m, "GET", peerProbeStatusPath, iam.PermNodeAgentRead, s.readPeerProbe)
	s.handleAgentRoute(m, "POST", agentproto.PeerProbeClaimPath, s.claimPeerProbe)
	s.handleAgentRoute(m, "POST", agentproto.PeerProbeResultPath+"{id}", s.reportPeerProbe)
}

func (s *Service) changePeerProbePermit(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.project(w, r, "admin")
	if !ok {
		return
	}
	var input struct {
		Target string `json:"targetNode"`
		Port   int    `json:"port"`
	}
	if !decode(w, r, &input) {
		return
	}
	source, project := r.PathValue("source"), r.PathValue("project")
	if source == input.Target || !agentproto.ValidPeerProbeTarget(input.Target) || !agentproto.ValidPeerProbeTarget(source) || input.Port < 1 || input.Port > 65535 {
		fail(w, 422, "节点连接许可无效")
		return
	}
	ctx := r.Context()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		internalError(w, err)
		return
	}
	defer tx.Rollback()
	if _, err = riskProjectSession(r, tx, actor.ID, project, "admin"); err != nil {
		changeHTTP(w, err)
		return
	}
	if err = lockReleaseProject(ctx, tx, project); err != nil {
		internalError(w, err)
		return
	}
	if r.Method == http.MethodDelete {
		_, err = tx.ExecContext(ctx, "DELETE FROM relay_node_peer_permits WHERE project_id=$1 AND source_node=$2 AND target_node=$3 AND target_port=$4", project, source, input.Target, input.Port)
	} else {
		var address string
		err = tx.QueryRowContext(ctx, `SELECT coalesce(t.address,'') FROM nodes s JOIN nodes t ON t.project_id=s.project_id
 WHERE s.project_id=$1 AND s.id=$2 AND t.id=$3 AND s.disabled_at IS NULL AND t.disabled_at IS NULL FOR SHARE OF s,t`,
			project, source, input.Target).Scan(&address)
		if errors.Is(err, sql.ErrNoRows) || err == nil && net.ParseIP(address) == nil {
			fail(w, 404, "当前环境没有两个已登记且可用的节点")
			return
		}
		if err == nil {
			_, err = tx.ExecContext(ctx, `INSERT INTO relay_node_peer_permits(project_id,source_node,target_node,target_port,target_address,created_by)
 VALUES($1,$2,$3,$4,$5::inet,$6) ON CONFLICT(project_id,source_node,target_node,target_port)
 DO UPDATE SET target_address=excluded.target_address,created_by=excluded.created_by,created_at=clock_timestamp()`,
				project, source, input.Target, input.Port, address, actor.ID)
		}
	}
	if err == nil {
		_, err = tx.ExecContext(ctx, "INSERT INTO audit_events(project_id,actor,action,target) VALUES($1,$2,$3,$4)",
			project, actor.ID, "node.peer.permit."+r.Method, source+"/"+input.Target)
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, 200, portalInput{"sourceNode": source, "targetNode": input.Target, "port": input.Port, "enabled": r.Method == http.MethodPut})
}

func (s *Service) readPeerProbe(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.project(w, r, "admin"); !ok {
		return
	}
	var result struct {
		Source string `json:"sourceNode"`
		Target string `json:"targetNode"`
		Port   int    `json:"port"`
		Status string `json:"status"`
	}
	err := s.DB.QueryRowContext(r.Context(), `SELECT source_node,target_node,target_port,
 CASE WHEN (status='queued' AND created_at<clock_timestamp()-interval '30 seconds') OR
 (status='leased' AND lease_until<clock_timestamp()) THEN 'expired' ELSE status END
 FROM relay_node_peer_probes WHERE id=$1 AND project_id=$2`, r.PathValue("id"), r.PathValue("project")).
		Scan(&result.Source, &result.Target, &result.Port, &result.Status)
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, 404, "当前环境不存在此连接回执")
		return
	}
	if err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, 200, result)
}

const validPeerProbeTargets = `
 EXISTS(SELECT 1 FROM nodes src JOIN nodes dst ON dst.project_id=src.project_id
 JOIN relay_node_peer_permits p ON p.project_id=src.project_id AND p.source_node=src.id AND p.target_node=dst.id
 JOIN memberships m ON m.project_id=src.project_id AND m.user_id=q.actor AND m.role='admin'
 WHERE src.id=q.source_node AND dst.id=q.target_node AND src.project_id=q.project_id
 AND src.disabled_at IS NULL AND dst.disabled_at IS NULL
 AND src.token_hash=q.source_token_hash AND src.address=host(q.source_address) AND src.environment=q.source_environment
 AND dst.address=host(q.target_address) AND p.target_address=q.target_address AND p.target_port=q.target_port)`

func (s *Service) claimPeerProbe(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tx, agent, err := s.releaseAgentTransaction(ctx, r)
	if err != nil {
		respondReleaseError(w, err)
		return
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `UPDATE relay_node_peer_probes SET status='expired',finished_at=clock_timestamp()
 WHERE source_node=$1 AND ((status='queued' AND created_at<clock_timestamp()-interval '30 seconds')
 OR (status='leased' AND lease_until<clock_timestamp()))`, agent.ID); err != nil {
		respondReleaseError(w, err)
		return
	}
	lease, err := randomReleaseLease()
	if err != nil {
		respondReleaseError(w, err)
		return
	}
	var job agentproto.PeerProbeWork
	err = tx.QueryRowContext(ctx, `WITH next AS (SELECT q.id FROM relay_node_peer_probes q
 WHERE q.source_node=$1 AND q.project_id=$2 AND q.status='queued' AND `+validPeerProbeTargets+`
 AND NOT EXISTS(SELECT 1 FROM relay_node_agent_installs u WHERE u.node_id=q.source_node AND u.status='leased' AND u.lease_until>=clock_timestamp())
 ORDER BY q.created_at,q.id LIMIT 1 FOR UPDATE SKIP LOCKED)
 UPDATE relay_node_peer_probes p SET status='leased',lease_hash=$3,lease_until=clock_timestamp()+interval '10 seconds'
 FROM next WHERE p.id=next.id RETURNING p.id,p.target_node,host(p.target_address),p.target_port`,
		agent.ID, agent.Project, releaseHash([]byte(lease))).Scan(&job.ID, &job.TargetNode, &job.Address, &job.Port)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		respondReleaseError(w, err)
		return
	}
	if err = tx.Commit(); err != nil {
		respondReleaseError(w, err)
		return
	}
	out := portalInput{"work": nil}
	if job.ID != "" {
		job.Lease = lease
		out["work"] = job
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, out)
}

func (s *Service) reportPeerProbe(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	var input agentproto.PeerProbeResult
	if !decode(w, r, &input) {
		return
	}
	if len(input.Lease) != 64 || !agentproto.ValidPeerProbeReceipt(input.Status) {
		fail(w, 422, "连通性回执无效")
		return
	}
	ctx := r.Context()
	tx, agent, err := s.releaseAgentTransaction(ctx, r)
	if err != nil {
		respondReleaseError(w, err)
		return
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE relay_node_peer_probes q SET status=$5,finished_at=clock_timestamp(),lease_hash=NULL
 WHERE q.id=$1 AND q.source_node=$2 AND q.project_id=$3 AND q.status='leased'
 AND q.lease_hash=$4 AND q.lease_until>=clock_timestamp() AND `+validPeerProbeTargets,
		r.PathValue("id"), agent.ID, agent.Project, releaseHash([]byte(input.Lease)), input.Status)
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
		fail(w, 409, "连通性任务或租约已经变更")
		return
	}
	if err = tx.Commit(); err != nil {
		respondReleaseError(w, err)
		return
	}
	writeJSON(w, 200, portalInput{"ok": true})
}

func (a originalAgentAPI) queueOriginalPeerProbe(r *http.Request, source agentTarget, target originalConnectionTarget) (string, error) {
	if !source.Online || net.ParseIP(source.Address) == nil {
		return "", nil
	}
	ctx := r.Context()
	tx, err := a.originalAgentTx(r)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	project, actor := r.PathValue("project"), r.Header.Get("userid")
	if _, err = riskProjectSession(r, tx, actor, project, "admin"); err != nil {
		return "", err
	}
	if err = lockReleaseProject(ctx, tx, project); err != nil {
		return "", err
	}
	var pending int
	err = tx.QueryRowContext(ctx, `SELECT count(*) FROM relay_node_peer_probes WHERE project_id=$1 AND source_node=$2
 AND ((status='queued' AND created_at>clock_timestamp()-interval '30 seconds') OR
 (status='leased' AND lease_until>=clock_timestamp()))`, project, source.ID).Scan(&pending)
	if err != nil {
		return "", err
	}
	if pending >= 12 {
		return "", &releaseError{Status: 409, Message: "节点连通性任务队列已满"}
	}
	id := uid()
	res, err := tx.ExecContext(ctx, `INSERT INTO relay_node_peer_probes
 (id,project_id,actor,source_node,source_token_hash,source_address,source_environment,target_node,target_address,target_port,status)
 SELECT $1,src.project_id,$2,src.id,src.token_hash,src.address::inet,src.environment,dst.id,p.target_address,p.target_port,'queued'
 FROM nodes src JOIN relay_node_peer_permits p ON p.project_id=src.project_id AND p.source_node=src.id
 JOIN nodes dst ON dst.id=p.target_node AND dst.project_id=p.project_id
 WHERE src.project_id=$3 AND src.id=$4 AND src.disabled_at IS NULL AND dst.disabled_at IS NULL
 AND src.address=$5 AND dst.address=host(p.target_address) AND p.target_address=$6::inet AND p.target_port=$7`,
		id, actor, project, source.ID, source.Address, target.IP, target.Port)
	if err != nil {
		return "", err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return "", err
	}
	if n != 1 {
		return "", nil
	}
	if err = tx.Commit(); err != nil {
		return "", err
	}
	return id, nil
}

func (a originalAgentAPI) waitOriginalPeerProbes(r *http.Request, ids []string) (map[string]string, error) {
	results := map[string]string{}
	if len(ids) == 0 {
		return results, nil
	}
	poll := time.NewTicker(120 * time.Millisecond)
	defer poll.Stop()
	limit := time.NewTimer(5 * time.Second)
	defer limit.Stop()
	for {
		complete := true
		for _, id := range ids {
			st := results[id]
			if st != "" && st != "queued" && st != "leased" {
				continue
			}
			err := a.server.agentControlDB().QueryRowContext(r.Context(), `SELECT status FROM relay_node_peer_probes
 WHERE id=$1 AND project_id=$2`, id, r.PathValue("project")).Scan(&st)
			if err != nil {
				return nil, err
			}
			results[id] = st
			complete = complete && st != "queued" && st != "leased"
		}
		if complete {
			return results, nil
		}
		select {
		case <-r.Context().Done():
			return nil, r.Context().Err()
		case <-limit.C:
			return results, nil
		case <-poll.C:
		}
	}
}
