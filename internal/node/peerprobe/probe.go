package peerprobe

import (
	"database/sql"
	"errors"
	"net"
	"net/http"
	"time"

	"hiops/internal/agentproto"
	auditpkg "hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
	"hiops/internal/release"
	"hiops/internal/store"
)

const peerProbePermitPath = "/nodes/{source}/peer-permits"
const peerProbeStatusPath = "/peer-probes/{id}"

func (s *Service) RegisterAPI(m *http.ServeMux) {
	httpx.RegisterEnvAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{
		Method:     "PUT",
		Pattern:    peerProbePermitPath,
		Permission: perm.PermNodeAgentWrite,
		Scope:      httpx.ScopeEnvironment,
		EnvParam:   "project",
		Tag:        "node",
		Summary:    "授予节点间连通性探测许可",
		Request:    PeerProbePermitRequest{},
		Response:   PeerProbePermitView{},
	}, s.changePeerProbePermit)
	httpx.RegisterEnvAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{
		Method:     "DELETE",
		Pattern:    peerProbePermitPath,
		Permission: perm.PermNodeAgentWrite,
		Scope:      httpx.ScopeEnvironment,
		EnvParam:   "project",
		Tag:        "node",
		Summary:    "撤销节点间连通性探测许可",
		Request:    PeerProbePermitRequest{},
		Response:   PeerProbePermitView{},
	}, s.changePeerProbePermit)
	httpx.RegisterEnvAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{
		Method:     "GET",
		Pattern:    peerProbePermitPath,
		Permission: perm.PermNodeAgentRead,
		Scope:      httpx.ScopeEnvironment,
		EnvParam:   "project",
		Tag:        "node",
		Summary:    "列出源节点的连通性探测许可",
		Response:   PeerProbePermitList{},
	}, s.listPeerProbePermits)
	httpx.RegisterEnvAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{
		Method:        "POST",
		Pattern:       peerProbeStartPath,
		Permission:    perm.PermNodeAgentWrite,
		Scope:         httpx.ScopeEnvironment,
		EnvParam:      "project",
		Tag:           "node",
		Summary:       "按许可发起一次节点间连通性检查",
		AsyncAccepted: true,
		Request:       PeerProbePermitRequest{},
		Response:      PeerProbeStatusView{},
	}, s.startPeerProbe)
	httpx.RegisterEnvAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{
		Method:     "GET",
		Pattern:    peerProbeStatusPath,
		Permission: perm.PermNodeAgentRead,
		Scope:      httpx.ScopeEnvironment,
		EnvParam:   "project",
		Tag:        "node",
		Summary:    "查询节点间连通性探测结果",
		Response:   PeerProbeStatusView{},
	}, s.readPeerProbe)
	s.handleAgentRoute(m, "POST", agentproto.PeerProbeClaimPath, s.claimPeerProbe)
	s.handleAgentRoute(m, "POST", agentproto.PeerProbeResultPath+"{id}", s.reportPeerProbe)
}

func (s *Service) changePeerProbePermit(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.IAM.Project(w, r, "admin")
	if !ok {
		return
	}
	input, fe, skip, ok := decodePeerProbePermitRequest(w, r)
	if !ok {
		return
	}
	source, project := r.PathValue("source"), r.PathValue("project")
	validatePeerProbePermitRequest(&fe, source, &input, skip)
	if fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}
	ctx := r.Context()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	if _, err = iam.LockProjectSession(r, tx, actor.ID, project, "admin"); err != nil {
		httpx.ChangeHTTP(w, err)
		return
	}
	if err = store.LockReleaseProject(ctx, tx, project); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if r.Method == http.MethodDelete {
		_, err = tx.ExecContext(ctx, "DELETE FROM node_peer_permits WHERE project_id=$1 AND source_node=$2 AND target_node=$3 AND target_port=$4", project, source, input.TargetNode, input.Port)
	} else {
		var address string
		err = tx.QueryRowContext(ctx, `SELECT coalesce(t.address,'') FROM node_agents s JOIN node_agents t ON t.project_id=s.project_id
 WHERE s.project_id=$1 AND s.id=$2 AND t.id=$3 AND s.disabled_at IS NULL AND t.disabled_at IS NULL FOR SHARE OF s,t`, project, source, input.TargetNode).Scan(&address)
		if errors.Is(err, sql.ErrNoRows) || err == nil && net.ParseIP(address) == nil {
			httpx.Fail(w, 404, "当前环境没有两个已登记且可用的节点")
			return
		}
		if err == nil {
			_, err = tx.ExecContext(ctx, `INSERT INTO node_peer_permits(project_id,source_node,target_node,target_port,target_address,created_by)
 VALUES($1,$2,$3,$4,$5::inet,$6) ON CONFLICT(project_id,source_node,target_node,target_port)
 DO UPDATE SET target_address=excluded.target_address,created_by=excluded.created_by,created_at=clock_timestamp()`, project, source, input.TargetNode, input.Port, address, actor.ID)
		}
	}
	if err == nil {
		err = auditpkg.Record(ctx, tx, project, actor.ID, "node.peer.permit."+r.Method, source+"/"+input.TargetNode)
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, 200, PeerProbePermitView{
		SourceNode: source,
		TargetNode: input.TargetNode,
		Port:       input.Port,
		Enabled:    r.Method == http.MethodPut,
	})
}

func (s *Service) readPeerProbe(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.IAM.Project(w, r, "viewer"); !ok {
		return
	}
	result := PeerProbeStatusView{ID: r.PathValue("id")}
	err := s.DB.QueryRowContext(r.Context(), `SELECT q.source_node,q.target_node,q.target_port,`+peerProbeStatusExpr+`
 FROM node_peer_probes q WHERE q.id=$1 AND q.project_id=$2`, result.ID, r.PathValue("project")).
		Scan(&result.SourceNode, &result.TargetNode, &result.Port, &result.Status)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, 404, "当前环境不存在此连接回执")
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, 200, result)
}

const validPeerProbeTargets = `
 EXISTS(SELECT 1 FROM node_agents src JOIN node_agents dst ON dst.project_id=src.project_id
 JOIN node_peer_permits p ON p.project_id=src.project_id AND p.source_node=src.id AND p.target_node=dst.id
 JOIN iam_users u ON u.id=q.actor AND u.account_status='active'
 LEFT JOIN iam_memberships m ON m.project_id=src.project_id AND m.user_id=u.id
 WHERE src.id=q.source_node AND dst.id=q.target_node AND src.project_id=q.project_id
 AND src.disabled_at IS NULL AND dst.disabled_at IS NULL
 AND src.token_hash=q.source_token_hash AND src.address=host(q.source_address) AND src.environment=q.source_environment
 AND dst.address=host(q.target_address) AND p.target_address=q.target_address AND p.target_port=q.target_port
 AND (u.is_admin OR m.role='admin'))`

func (s *Service) claimPeerProbe(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tx, agent, err := s.Release.ReleaseAgentTransaction(ctx, r)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `UPDATE node_peer_probes SET status='expired',finished_at=clock_timestamp()
 WHERE source_node=$1 AND ((status='queued' AND created_at<clock_timestamp()-interval '30 seconds')
 OR (status='leased' AND lease_until<clock_timestamp()))`, agent.ID); err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	lease, err := release.RandomReleaseLease()
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	var job agentproto.PeerProbeWork
	err = tx.QueryRowContext(ctx, `WITH next AS (SELECT q.id FROM node_peer_probes q
 WHERE q.source_node=$1 AND q.project_id=$2 AND q.status='queued' AND `+validPeerProbeTargets+`
 AND NOT EXISTS(SELECT 1 FROM node_agent_installs u WHERE u.node_id=q.source_node AND u.status='leased' AND u.lease_until>=clock_timestamp())
 ORDER BY q.created_at,q.id LIMIT 1 FOR UPDATE SKIP LOCKED)
 UPDATE node_peer_probes p SET status='leased',lease_hash=$3,lease_until=clock_timestamp()+interval '10 seconds'
 FROM next WHERE p.id=next.id RETURNING p.id,p.target_node,host(p.target_address),p.target_port`, agent.ID, agent.Project, release.ReleaseHash([]byte(lease))).Scan(&job.ID, &job.TargetNode, &job.Address, &job.Port)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		httpx.RespondReleaseError(w, err)
		return
	}
	if err = tx.Commit(); err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	out := httpx.PortalInput{"work": nil}
	if job.ID != "" {
		job.Lease = lease
		out["work"] = job
	}
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, 200, out)
}

func (s *Service) reportPeerProbe(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	var input agentproto.PeerProbeResult
	if !httpx.Decode(w, r, &input) {
		return
	}
	if len(input.Lease) != 64 || !agentproto.ValidPeerProbeReceipt(input.Status) {
		httpx.Fail(w, 422, "连通性回执无效")
		return
	}
	ctx := r.Context()
	tx, agent, err := s.Release.ReleaseAgentTransaction(ctx, r)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE node_peer_probes q SET status=$5,finished_at=clock_timestamp(),lease_hash=NULL
 WHERE q.id=$1 AND q.source_node=$2 AND q.project_id=$3 AND q.status='leased'
 AND q.lease_hash=$4 AND q.lease_until>=clock_timestamp() AND `+validPeerProbeTargets, r.PathValue("id"), agent.ID, agent.Project, release.ReleaseHash([]byte(input.Lease)), input.Status)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	n, err := res.RowsAffected()
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	if n != 1 {
		httpx.Fail(w, 409, "连通性任务或租约已经变更")
		return
	}
	if err = tx.Commit(); err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	httpx.WriteJSON(w, 200, httpx.PortalInput{"ok": true})
}

func (s *Service) QueueOriginalProbe(r *http.Request, sourceID, sourceAddress string, sourceOnline bool, targetIP string, targetPort int) (string, error) {
	if !sourceOnline || net.ParseIP(sourceAddress) == nil {
		return "", nil
	}
	ctx := r.Context()
	tx, err := s.controlDB().BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	project, actor := r.PathValue("project"), r.Header.Get("userid")
	if _, err = iam.LockProjectSession(r, tx, actor, project, "admin"); err != nil {
		return "", err
	}
	if err = store.LockReleaseProject(ctx, tx, project); err != nil {
		return "", err
	}
	var pending int
	err = tx.QueryRowContext(ctx, `SELECT count(*) FROM node_peer_probes WHERE project_id=$1 AND source_node=$2
 AND ((status='queued' AND created_at>clock_timestamp()-interval '30 seconds') OR
 (status='leased' AND lease_until>=clock_timestamp()))`, project, sourceID).Scan(&pending)
	if err != nil {
		return "", err
	}
	if pending >= 12 {
		return "", &httpx.ReleaseError{Status: 409, Message: "节点连通性任务队列已满"}
	}
	id := store.UID()
	res, err := tx.ExecContext(ctx, `INSERT INTO node_peer_probes
 (id,project_id,actor,source_node,source_token_hash,source_address,source_environment,target_node,target_address,target_port,status)
 SELECT $1,src.project_id,$2,src.id,src.token_hash,src.address::inet,src.environment,dst.id,p.target_address,p.target_port,'queued'
 FROM node_agents src JOIN node_peer_permits p ON p.project_id=src.project_id AND p.source_node=src.id
 JOIN node_agents dst ON dst.id=p.target_node AND dst.project_id=p.project_id
 WHERE src.project_id=$3 AND src.id=$4 AND src.disabled_at IS NULL AND dst.disabled_at IS NULL
 AND src.address=$5 AND dst.address=host(p.target_address) AND p.target_address=$6::inet AND p.target_port=$7`, id, actor, project, sourceID, sourceAddress, targetIP, targetPort)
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

func (s *Service) WaitOriginalProbes(r *http.Request, ids []string) (map[string]string, error) {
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
			err := s.controlDB().QueryRowContext(r.Context(), `SELECT status FROM node_peer_probes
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
