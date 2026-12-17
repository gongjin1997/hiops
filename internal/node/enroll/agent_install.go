package enroll

import (
	"context"
	"database/sql"
	"errors"
	"net/http"

	"hiops/internal/agentproto"
	auditpkg "hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
	"hiops/internal/release"
	"hiops/internal/store"
)

const nodeProvisionPath = "/nodes/{node}/provision"

// NodeProvisionRequest is the request payload for POST
// /environments/{project}/nodes/{node}/provision (P5-24 G01/G05).
type NodeProvisionRequest struct {
	Action  string `json:"action" label:"维护动作" desc:"Agent 安装、升级或卸载动作" required:"true" enum:"install,upgrade,uninstall"`
	Version string `json:"version,omitempty" label:"目标发行版本" desc:"安装或升级时可选指定的候选发行版本，卸载时必须留空" maxLength:"64" pattern:"^[0-9A-Za-z][0-9A-Za-z._-]{0,63}$"`
}

func (s *Service) RegisterProvision(m *http.ServeMux) {
	s.registerEnvironmentAlias(m, "POST", nodeProvisionPath, perm.PermNodeAgentWrite, "提交节点 Agent 安装维护任务", NodeProvisionRequest{}, s.submitNodeProvision)
	s.registerEnvironmentAlias(m, "GET", nodeProvisionPath+"/{id}", perm.PermNodeAgentRead, "查询节点 Agent 安装维护任务状态", nil, s.readNodeProvision)
	s.handleAgentRoute(m, "POST", agentproto.ProvisionCandidatePath, s.receiveNodeAgentCandidate)
	s.handleAgentRoute(m, "POST", agentproto.ProvisionClaimPath, s.claimNodeProvision)
	s.handleAgentRoute(m, "POST", agentproto.ProvisionObservePath, s.observeNodeAgentBoot)
	s.handleAgentRoute(m, "POST", agentproto.ProvisionResultPath+"{id}", s.finishNodeProvision)
}

// ValidateNodeProvisionRequest validates POST /nodes/{node}/provision form fields (P5-24 G05).
func ValidateNodeProvisionRequest(node string, in NodeProvisionRequest) *httpx.FieldErrors {
	var fe httpx.FieldErrors
	if !release.ValidReleaseText(node, 128) {
		fe.Add("node", "节点编号无效")
	}
	if !agentproto.ValidProvisionAction(in.Action) {
		fe.Add("action", "节点维护动作仅支持 install、upgrade 或 uninstall")
	} else if in.Action == "uninstall" && in.Version != "" {
		fe.Add("version", "卸载操作不能指定目标版本")
	} else if in.Action != "uninstall" && in.Version != "" && !agentproto.ValidProvisionVersion(in.Version) {
		fe.Add("version", "目标发行版本格式无效")
	}
	return &fe
}

func (s *Service) submitNodeProvision(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.IAM.Project(w, r, "admin")
	if !ok {
		return
	}
	var input NodeProvisionRequest
	if !httpx.Decode(w, r, &input) {
		return
	}
	nodeID := r.PathValue("node")
	if fe := ValidateNodeProvisionRequest(nodeID, input); fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}
	id, err := s.queueNodeProvision(r, r.PathValue("project"), actor.ID, nodeID, input.Action, input.Version)
	if err != nil {
		httpx.ChangeHTTP(w, err)
		return
	}
	httpx.WriteJSON(w, 202, httpx.PortalInput{"id": id, "status": "queued"})
}

func (s *Service) QueueAgentProvisionByHost(r *http.Request, action, version, hostname, address string) (string, bool, error) {
	tx, err := s.controlDB().BeginTx(r.Context(), nil)
	if err != nil {
		return "", false, err
	}
	defer tx.Rollback()
	project, actor := r.PathValue("project"), r.Header.Get("userid")
	if _, err = iam.LockProjectSession(r, tx, actor, project, "admin"); err != nil {
		return "", true, err
	}
	var node string
	err = tx.QueryRowContext(r.Context(), `SELECT n.id FROM node_agents n WHERE n.project_id=$1 AND n.disabled_at IS NULL
 AND ($2='' OR n.name=$2) AND ($3='' OR n.address=$3) AND ($2<>'' OR $3<>'')
 AND EXISTS(SELECT 1 FROM node_agent_candidates c WHERE c.node_id=n.id AND c.project_id=n.project_id AND c.token_hash=n.token_hash)
 AND (SELECT count(*) FROM node_agents other WHERE other.project_id=n.project_id AND other.disabled_at IS NULL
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

func (s *Service) queueNodeProvision(r *http.Request, project, actor, node, action, version string) (string, error) {
	if !agentproto.ValidProvisionAction(action) || (action == "uninstall" && version != "") ||
		(action != "uninstall" && version != "" && !agentproto.ValidProvisionVersion(version)) || !release.ValidReleaseText(node, 128) {
		return "", &httpx.ReleaseError{Status: 422, Message: "节点安装动作或版本无效"}
	}
	ctx := r.Context()
	tx, err := s.controlDB().BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	if _, err = iam.LockProjectSession(r, tx, actor, project, "admin"); err != nil {
		return "", err
	}
	if err = store.LockReleaseProject(ctx, tx, project); err != nil {
		return "", err
	}
	id, err := s.QueueProvisionTx(ctx, tx, project, actor, node, action, version, "")
	if err != nil {
		return "", err
	}
	return id, tx.Commit()
}

func (s *Service) QueueProvisionTx(ctx context.Context, tx *sql.Tx, project, actor, node, action, version, requestedID string) (string, error) {
	var name, address, environment, token string
	err := tx.QueryRowContext(ctx, `SELECT name,coalesce(address,''),environment,token_hash FROM node_agents
 WHERE id=$1 AND project_id=$2 AND disabled_at IS NULL FOR NO KEY UPDATE`, node, project).Scan(&name, &address, &environment, &token)
	if errors.Is(err, sql.ErrNoRows) {
		return "", &httpx.ReleaseError{Status: 404, Message: "当前环境未登记此节点"}
	}
	if err != nil {
		return "", err
	}
	var spec agentproto.ProvisionCandidate
	if action != "uninstall" {
		err = tx.QueryRowContext(ctx, `SELECT version,digest FROM node_agent_candidates WHERE node_id=$1 AND project_id=$2
 AND token_hash=$3 AND ($4='' OR version=$4) ORDER BY received_at DESC,version DESC LIMIT 1`, node, project, token, version).
			Scan(&spec.Version, &spec.Digest)
		if errors.Is(err, sql.ErrNoRows) {
			return "", &httpx.ReleaseError{Status: 422, Message: "节点没有验证过的候选发行"}
		}
		if err != nil {
			return "", err
		}
	}
	if err = s.expireNodeProvision(ctx, tx, project, node); err != nil {
		return "", err
	}
	var previous, existingAction, existingDigest string
	err = tx.QueryRowContext(ctx, `SELECT id,action,coalesce(digest,'') FROM node_agent_installs WHERE node_id=$1
 AND status IN('queued','leased')`, node).Scan(&previous, &existingAction, &existingDigest)
	if err == nil {
		if requestedID != "" || s.isIACInstallProvision(previous) || existingAction != action || existingDigest != spec.Digest {
			return "", &httpx.ReleaseError{Status: 409, Message: "节点已有待完成的安装维护"}
		}
		return previous, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	id := requestedID
	if id == "" {
		id = store.UID()
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO node_agent_installs(id,node_id,project_id,actor,node_name,node_address,
 node_environment,node_token_hash,action,version,digest,status)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,nullif($10,''),nullif($11,''),'queued')`, id, node, project, actor, name, address, environment, token, action, spec.Version, spec.Digest)
	if err == nil {
		err = auditpkg.Record(ctx, tx, project, actor, "node.provision."+action, node)
	}
	if err != nil {
		return "", err
	}
	return id, nil
}

func (s *Service) readNodeProvision(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.IAM.Project(w, r, "viewer"); !ok {
		return
	}
	ctx, id, project, node := r.Context(), r.PathValue("id"), r.PathValue("project"), r.PathValue("node")
	var action, state, version, digest, observed string
	err := s.DB.QueryRowContext(ctx, `SELECT action,CASE WHEN status='leased' AND lease_until<clock_timestamp()
 THEN 'expired' ELSE status END,coalesce(version,''),coalesce(digest,''),coalesce(observed_digest,'')
 FROM node_agent_installs
 WHERE id=$1 AND project_id=$2 AND node_id=$3`, id, project, node).
		Scan(&action, &state, &version, &digest, &observed)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, 404, "当前环境不存在此节点任务")
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, 200, httpx.PortalInput{"action": action, "status": state, "version": version, "sha256": digest, "observedSha256": observed})
}

func (s *Service) receiveNodeAgentCandidate(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	var in agentproto.ProvisionCandidate
	if !httpx.Decode(w, r, &in) {
		return
	}
	if !agentproto.ValidProvisionVersion(in.Version) || !agentproto.ValidProvisionDigest(in.Digest) {
		httpx.Fail(w, 422, "节点发行候选无效")
		return
	}
	ctx := r.Context()
	tx, agent, err := s.Release.ReleaseAgentTransaction(ctx, r)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `INSERT INTO node_agent_candidates(node_id,project_id,token_hash,version,digest)
 SELECT n.id,n.project_id,n.token_hash,$2,$3 FROM node_agents n WHERE n.id=$1
 ON CONFLICT(node_id,version) DO UPDATE SET token_hash=excluded.token_hash,received_at=clock_timestamp()
 WHERE node_agent_candidates.digest=excluded.digest`, agent.ID, in.Version, in.Digest)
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
		httpx.Fail(w, 409, "同一节点发行版本已登记不同摘要")
		return
	}
	if err = tx.Commit(); err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	httpx.WriteJSON(w, 200, httpx.PortalInput{"ok": true})
}

const validProvisionTarget = `
 EXISTS(SELECT 1 FROM node_agents n
  JOIN iam_users u ON u.id=q.actor AND u.account_status='active'
  LEFT JOIN iam_memberships m ON m.project_id=n.project_id AND m.user_id=u.id
 WHERE n.id=q.node_id AND n.project_id=q.project_id AND n.disabled_at IS NULL AND n.name=q.node_name
 AND coalesce(n.address,'')=q.node_address AND n.environment=q.node_environment AND n.token_hash=q.node_token_hash
 AND (u.is_admin OR m.role='admin'))`

const provisionInFlight = `status='leased' AND lease_until>=clock_timestamp()`

func ProvisionInFlight(ctx context.Context, tx *sql.Tx, node string) (bool, error) {
	var active bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM node_agent_installs
 WHERE node_id=$1 AND `+provisionInFlight+`)`, node).Scan(&active)
	return active, err
}

func (s *Service) expireNodeProvision(ctx context.Context, tx *sql.Tx, project, node string) error {
	_, err := tx.ExecContext(ctx, `UPDATE node_agent_installs SET status='expired',finished_at=clock_timestamp()
 WHERE project_id=$1 AND node_id=$2
 AND ((status='queued' AND created_at<clock_timestamp()-interval '15 minutes')
 OR (status='leased' AND lease_until<clock_timestamp()))`, project, node)
	return err
}

func (s *Service) claimNodeProvision(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tx, agent, err := s.Release.ReleaseAgentTransaction(ctx, r)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	defer tx.Rollback()
	if err = s.expireNodeProvision(ctx, tx, agent.Project, agent.ID); err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	lease, err := release.RandomReleaseLease()
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	leaseHash := release.ReleaseHash([]byte(lease))
	var work agentproto.ProvisionWork
	err = tx.QueryRowContext(ctx, `UPDATE node_agent_installs q SET status='leased',lease_hash=$3,
 claimed_at=clock_timestamp(),lease_until=clock_timestamp()+interval '75 seconds'
 WHERE q.node_id=$1 AND q.project_id=$2 AND q.status='queued'
 AND `+validProvisionTarget+`
 AND NOT EXISTS(SELECT 1 FROM release_tasks t WHERE t.node_id=q.node_id AND t.status='running')
 AND NOT EXISTS(SELECT 1 FROM node_service_operations l WHERE l.node_id=q.node_id AND l.status IN ('queued','leased'))
 RETURNING q.id,q.action,coalesce(q.version,''),coalesce(q.digest,'')`, agent.ID, agent.Project, leaseHash).
		Scan(&work.ID, &work.Action, &work.Version, &work.Digest)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		httpx.RespondReleaseError(w, err)
		return
	}
	if s.isIACInstallProvision(work.ID) {
		allowed, expired, err := true, false, error(nil)
		if s.AuthorizeIACInstallClaim != nil {
			allowed, expired, err = s.AuthorizeIACInstallClaim(ctx, tx, agent, work.ID)
		}
		if errors.Is(err, ErrIACInstallClaimBusy) {
			httpx.WriteJSON(w, 200, httpx.PortalInput{"work": nil})
			return
		}
		if err != nil {
			httpx.RespondReleaseError(w, err)
			return
		}
		if !allowed {
			state := "failed"
			if expired {
				state = "expired"
			}
			if _, err := tx.ExecContext(ctx, "UPDATE node_agent_installs SET status=$2,finished_at=clock_timestamp() WHERE id=$1", work.ID, state); err != nil {
				httpx.RespondReleaseError(w, err)
				return
			}
			work.ID = ""
		}
	}
	if err = tx.Commit(); err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	out := httpx.PortalInput{"work": nil}
	if work.ID != "" {
		work.Lease = lease
		out["work"] = work
	}
	httpx.WriteJSON(w, 200, out)
}

func (s *Service) observeNodeAgentBoot(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	var in agentproto.ProvisionBoot
	if !httpx.Decode(w, r, &in) {
		return
	}
	if !agentproto.ValidProvisionDigest(in.Nonce) || !agentproto.ValidProvisionDigest(in.Digest) {
		httpx.Fail(w, 422, "节点启动观察无效")
		return
	}
	ctx := r.Context()
	tx, agent, err := s.Release.ReleaseAgentTransaction(ctx, r)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `INSERT INTO node_agent_boot_observations(node_id,project_id,token_hash,nonce_hash,digest)
 SELECT n.id,n.project_id,n.token_hash,$2,$3 FROM node_agents n WHERE n.id=$1
 ON CONFLICT(node_id,nonce_hash) DO NOTHING`, agent.ID, release.ReleaseHash([]byte(in.Nonce)), in.Digest)
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	httpx.WriteJSON(w, 200, httpx.PortalInput{"ok": true})
}

func (s *Service) finishNodeProvision(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	var in agentproto.ProvisionResult
	if !httpx.Decode(w, r, &in) {
		return
	}
	if len(in.Lease) != 64 || (in.Status != "succeeded" && in.Status != "failed" && in.Status != "rolled_back") ||
		(in.Digest != "" && !agentproto.ValidProvisionDigest(in.Digest)) || (in.Nonce != "" && !agentproto.ValidProvisionDigest(in.Nonce)) {
		httpx.Fail(w, 422, "节点安装回执无效")
		return
	}
	ctx := r.Context()
	tx, agent, err := s.Release.ReleaseAgentTransaction(ctx, r)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	defer tx.Rollback()
	id, nonce := r.PathValue("id"), bootObservationKey(in.Nonce)
	res, err := tx.ExecContext(ctx, `UPDATE node_agent_installs q SET status=$5,observed_digest=nullif($6,''),finished_at=clock_timestamp()
 WHERE id=$1 AND node_id=$2 AND project_id=$3 AND status='leased' AND lease_hash=$4 AND lease_until>=clock_timestamp()
 AND `+validProvisionTarget+`
 AND (($5='failed' AND $6='' AND $7='') OR ($5='succeeded' AND q.action='uninstall' AND $6='' AND $7='') OR
 ((($5='succeeded' AND q.action IN('install','upgrade') AND $6=q.digest) OR
 ($5='rolled_back' AND q.action='upgrade' AND $6<>q.digest AND EXISTS(
 SELECT 1 FROM node_agent_boot_observations old WHERE old.node_id=q.node_id AND old.project_id=q.project_id
 AND old.token_hash=q.node_token_hash AND old.digest=$6 AND old.observed_at<q.claimed_at)))
 AND $7<>'' AND EXISTS(SELECT 1 FROM node_agent_boot_observations b
 WHERE b.node_id=q.node_id AND b.project_id=q.project_id AND b.token_hash=q.node_token_hash
 AND b.nonce_hash=$7 AND b.digest=$6 AND b.observed_at>=q.claimed_at)))`, id, agent.ID, agent.Project, release.ReleaseHash([]byte(in.Lease)), in.Status, in.Digest, nonce)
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
		httpx.Fail(w, 409, "节点任务、租约或运行回执不匹配")
		return
	}
	if in.Status == "succeeded" && in.Digest == "" {
		if _, err = tx.ExecContext(ctx, "UPDATE node_agents SET last_seen=NULL WHERE id=$1 AND project_id=$2", agent.ID, agent.Project); err != nil {
			httpx.RespondReleaseError(w, err)
			return
		}
	}
	if err = tx.Commit(); err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	httpx.WriteJSON(w, 200, httpx.PortalInput{"ok": true})
}

func bootObservationKey(nonce string) string {
	if nonce == "" {
		return ""
	}
	return release.ReleaseHash([]byte(nonce))
}
