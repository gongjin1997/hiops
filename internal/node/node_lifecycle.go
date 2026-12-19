package node

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"hiops/internal/agentproto"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/node/enroll"
	"hiops/internal/release"
	"hiops/internal/store"
)

// The queue lives in the same schema as the node identity. A queued request
// records the registered node address, environment, name and credential hash
// so a reassignment or token rotation cannot authorize stale work.
const nodeLifecycleSchema = `
CREATE TABLE relay_node_lifecycle (
 id text PRIMARY KEY, project_id text NOT NULL REFERENCES projects(id),
 node_id text NOT NULL REFERENCES nodes(id), application text NOT NULL,
 environment text NOT NULL, target_name text NOT NULL, target_address text NOT NULL,
 target_token_hash text NOT NULL, actor text NOT NULL,
 action text NOT NULL CHECK (action IN ('start','stop','reload','status')),
 status text NOT NULL CHECK (status IN ('queued','leased','succeeded','failed','unknown','expired')),
 lease_hash text, lease_until timestamptz, observed_state text,
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 finished_at timestamptz
);
CREATE UNIQUE INDEX relay_node_lifecycle_pending
 ON relay_node_lifecycle(node_id) WHERE status IN ('queued','leased');
CREATE INDEX relay_node_lifecycle_project ON relay_node_lifecycle(project_id,created_at DESC,id);
`

var errNodeLifecycleBusy = errors.New("节点已有待处理的服务动作")
var errNodeLifecycleChanged = errors.New("原节点登记已变更，需要重新授权作业")
var errNodeLifecycleAuthority = errors.New("本地服务控制需要当前环境管理员权限")
var errNodeLifecycleUnavailable = errors.New("已登记节点停用或主机绑定不唯一")

// nodeLifecycleRejection 把排队时的已知拒绝原因换成固定的业务提示和状态码，响应里只写这几句固定文字，不写错误原文。
func nodeLifecycleRejection(err error) (int, string, bool) {
	for _, known := range []struct {
		err    error
		status int
	}{
		{errNodeLifecycleAuthority, http.StatusForbidden},
		{errNodeLifecycleBusy, http.StatusConflict},
		{errNodeLifecycleChanged, http.StatusConflict},
		{errNodeLifecycleUnavailable, http.StatusConflict},
	} {
		if errors.Is(err, known.err) {
			return known.status, known.err.Error(), true
		}
	}
	return 0, "", false
}

func (s *Service) QueueLegacyNodeAction(r *http.Request, action, hostname, address string) (string, bool, error) {
	return s.QueueNodeAction(r, action, hostname, address, "")
}

func (s *Service) QueueNodeAction(r *http.Request, action, hostname, address, nodeID string) (string, bool, error) {
	return s.QueueCorrelatedNodeAction(r, action, hostname, address, nodeID, "")
}

func (s *Service) QueueCorrelatedNodeAction(r *http.Request, action, hostname, address, nodeID, correlationID string) (string, bool, error) {
	if !agentproto.ValidLifecycleAction(action) || nodeID == "" && hostname == "" && address == "" {
		return "", false, nil
	}
	root := s.rootService()
	ctx := r.Context()
	project, app := r.PathValue("project"), r.Header.Get("ops-appid")
	actor := r.Header.Get("userid")
	if project == "" || app == "" || actor == "" {
		return "", false, nil
	}
	if !release.ValidReleaseText(app, 128) {
		return "", true, errors.New("本地服务应用标识无效")
	}
	tx, err := root.DB.BeginTx(ctx, nil)
	if err != nil {
		return "", false, err
	}
	defer tx.Rollback()
	if err := store.LockReleaseProject(ctx, tx, project); err != nil {
		return "", false, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,environment,name,coalesce(address,''),token_hash,
 disabled_at IS NULL FROM node_agents
 WHERE project_id=$1 AND (($4<>'' AND id=$4) OR
 ($4='' AND (($2<>'' AND name=$2) OR ($3<>'' AND address=$3))))
 ORDER BY id LIMIT 2 FOR NO KEY UPDATE`, project, hostname, address, nodeID)
	if err != nil {
		return "", false, err
	}
	type enrolledTarget struct {
		id, environment, name, address, tokenHash string
		enabled                                   bool
	}
	var targets []enrolledTarget
	for rows.Next() {
		var target enrolledTarget
		if err := rows.Scan(&target.id, &target.environment, &target.name, &target.address, &target.tokenHash, &target.enabled); err != nil {
			rows.Close()
			return "", false, err
		}
		targets = append(targets, target)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return "", false, err
	}
	if err := rows.Close(); err != nil {
		return "", false, err
	}
	if len(targets) == 0 {
		return "", false, nil
	}
	if len(targets) != 1 || !targets[0].enabled {
		return "", true, errNodeLifecycleUnavailable
	}
	var isAdmin bool
	var role string
	err = tx.QueryRowContext(ctx, `SELECT u.is_admin, coalesce(m.role,'')
 FROM iam_users u LEFT JOIN iam_memberships m ON m.project_id=$1 AND m.user_id=u.id
 WHERE u.id=$2 AND u.account_status='active' FOR SHARE OF u`, project, actor).Scan(&isAdmin, &role)
	if errors.Is(err, sql.ErrNoRows) || err == nil && !isAdmin && role != "admin" {
		return "", true, errNodeLifecycleAuthority
	}
	if err != nil {
		return "", true, err
	}
	target := targets[0]
	if err := expireNodeLifecycle(ctx, tx, target.id); err != nil {
		return "", true, err
	}
	if correlationID != "" {
		var existing bool
		err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM node_service_operations WHERE id=$1 AND project_id=$2 AND installed_task_id IS NULL AND node_id=$3 AND application=$4 AND actor=$5 AND action=$6 AND environment=$7 AND target_name=$8 AND target_address=$9 AND target_token_hash=$10)", correlationID, project, target.id, app, actor, action, target.environment, target.name, target.address, target.tokenHash).Scan(&existing)
		if err != nil {
			return "", true, err
		}
		if existing {
			return correlationID, true, tx.Commit()
		}
		var occupied bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM node_service_operations WHERE id=$1)", correlationID).Scan(&occupied); err != nil {
			return "", true, err
		}
		if occupied {
			return "", true, errNodeLifecycleChanged
		}
	}
	var pending, priorAction, priorApp string
	var installed bool
	err = tx.QueryRowContext(ctx, `SELECT id,action,application,installed_task_id IS NOT NULL FROM node_service_operations
 WHERE node_id=$1 AND status IN ('queued','leased')`, target.id).Scan(&pending, &priorAction, &priorApp, &installed)
	if err == nil {
		if installed || correlationID != "" || priorAction != action || priorApp != app {
			return "", true, errNodeLifecycleBusy
		}
		return pending, true, tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", true, err
	}
	id := correlationID
	if id == "" {
		id = store.UID()
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO node_service_operations
 (id,project_id,node_id,application,environment,target_name,target_address,target_token_hash,actor,action,status)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,'queued')`, id, project, target.id, app, target.environment, target.name, target.address, target.tokenHash, actor, action)
	if err != nil {
		return "", true, err
	}
	if err = tx.Commit(); err != nil {
		return "", true, err
	}
	return id, true, nil
}

func NodeLifecycleInFlight(ctx context.Context, tx *sql.Tx, node string) (bool, error) {
	if err := expireNodeLifecycle(ctx, tx, node); err != nil {
		return false, err
	}
	var leased bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM node_service_operations
 WHERE node_id=$1 AND status='leased' AND lease_until>=clock_timestamp())`, node).Scan(&leased)
	return leased, err
}

func expireNodeLifecycle(ctx context.Context, tx *sql.Tx, node string) error {
	_, err := tx.ExecContext(ctx, `UPDATE node_service_operations
 SET status=CASE WHEN status='queued' THEN 'expired' ELSE 'unknown' END,
     finished_at=CASE WHEN installed_task_id IS NULL THEN clock_timestamp()
       WHEN status='queued' THEN created_at+interval '5 minutes' ELSE lease_until END,
     observed_health=CASE WHEN installed_task_id IS NOT NULL AND status='leased' THEN 'unknown' ELSE observed_health END,
     result_reason=CASE WHEN installed_task_id IS NOT NULL AND status='leased' THEN 'action-unconfirmed' ELSE result_reason END
 WHERE node_id=$1 AND ((status='queued' AND created_at<clock_timestamp()-interval '5 minutes')
    OR (status='leased' AND lease_until<clock_timestamp()))`, node)
	return err
}

func (s *Service) claimNodeLifecycle(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tx, agent, err := s.Release.ReleaseAgentTransaction(ctx, r)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	defer tx.Rollback()
	if err = expireNodeLifecycle(ctx, tx, agent.ID); err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	lease, err := release.RandomReleaseLease()
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	var request agentproto.LifecycleWork
	err = tx.QueryRowContext(ctx, `UPDATE node_service_operations d
 SET status='leased',lease_hash=$3,lease_until=clock_timestamp()+interval '45 seconds'
 FROM node_agents n,iam_users u
 WHERE d.node_id=$1 AND d.project_id=$2 AND d.status='queued' AND d.installed_task_id IS NULL
   AND n.id=d.node_id AND n.project_id=d.project_id AND n.disabled_at IS NULL
   AND n.name=d.target_name AND coalesce(n.address,'')=d.target_address
   AND n.environment=d.environment AND n.token_hash=d.target_token_hash
   AND u.id=d.actor AND u.account_status='active'
   AND (u.is_admin OR EXISTS(SELECT 1 FROM iam_memberships m WHERE m.project_id=d.project_id AND m.user_id=d.actor AND m.role='admin'))
   AND NOT EXISTS(SELECT 1 FROM release_tasks t WHERE t.node_id=n.id AND t.status='running')
   AND NOT EXISTS(SELECT 1 FROM node_agent_installs q WHERE q.node_id=n.id AND `+enroll.ProvisionInFlightClause+`)
 RETURNING d.id,d.action,d.application,d.environment`, agent.ID, agent.Project, release.ReleaseHash([]byte(lease))).
		Scan(&request.ID, &request.Action, &request.Application, &request.Environment)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		httpx.RespondReleaseError(w, err)
		return
	}
	if err = tx.Commit(); err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	out := struct {
		Work *agentproto.LifecycleWork `json:"work"`
	}{}
	if request.ID != "" {
		request.Lease = lease
		out.Work = &request
	}
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (s *Service) reportNodeLifecycle(w http.ResponseWriter, r *http.Request) {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10))
	decoder.DisallowUnknownFields()
	var report agentproto.LifecycleResult
	if decoder.Decode(&report) != nil || decoder.Decode(new(any)) != io.EOF ||
		len(report.Lease) != 64 || len(report.State) > 32 || report.Success && report.Uncertain {
		httpx.Fail(w, http.StatusBadRequest, "本地服务回执无效")
		return
	}
	ctx := r.Context()
	tx, agent, err := s.Release.ReleaseAgentTransaction(ctx, r)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	defer tx.Rollback()
	id := r.PathValue("id")
	var action, hash, status string
	var leaseActive, installed bool
	err = tx.QueryRowContext(ctx, `SELECT action,coalesce(lease_hash,''),status,coalesce(lease_until>=clock_timestamp(),false),
 installed_task_id IS NOT NULL
 FROM node_service_operations d WHERE d.id=$1 AND d.node_id=$2 AND d.project_id=$3
 AND EXISTS(SELECT 1 FROM node_agents n WHERE n.id=d.node_id AND n.project_id=d.project_id
  AND n.name=d.target_name AND coalesce(n.address,'')=d.target_address
  AND n.environment=d.environment AND n.token_hash=d.target_token_hash AND n.disabled_at IS NULL)
 FOR UPDATE`, id, agent.ID, agent.Project).
		Scan(&action, &hash, &status, &leaseActive, &installed)
	if errors.Is(err, sql.ErrNoRows) || err == nil && (!installed && status != "leased" || !leaseActive ||
		subtle.ConstantTimeCompare([]byte(hash), []byte(release.ReleaseHash([]byte(report.Lease)))) != 1) {
		httpx.Fail(w, http.StatusConflict, "本地服务动作已结束或租约无效")
		return
	}
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	if installed {
		if err := finishInstalledService(ctx, tx, id, action, status, report); err != nil {
			httpx.RespondReleaseError(w, err)
			return
		}
		if err := tx.Commit(); err != nil {
			httpx.RespondReleaseError(w, err)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]bool{"accepted": true})
		return
	}
	if report.Health != "" || report.Reason != "" {
		httpx.Fail(w, http.StatusBadRequest, "本地服务回执无效")
		return
	}
	state := ""
	end := "failed"
	if report.Uncertain {
		end = "unknown"
	}
	if report.Success {
		if !agentproto.ValidLifecycleState(action, report.State) {
			httpx.Fail(w, http.StatusBadRequest, "本地服务回执状态无效")
			return
		}
		state, end = report.State, "succeeded"
	}
	if _, err = tx.ExecContext(ctx, `UPDATE node_service_operations SET status=$2,observed_state=nullif($3,''),finished_at=clock_timestamp() WHERE id=$1`, id, end, state); err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	if err = tx.Commit(); err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]bool{"accepted": true})
}

// NodeLifecycleOperationRequest is the request payload for POST
// /environments/{project}/node-lifecycle (P5-24 G01).
type NodeLifecycleOperationRequest struct {
	NodeID string `json:"nodeId" label:"节点编号" desc:"目标执行节点编号" required:"true" minLength:"1" maxLength:"128"`
	Action string `json:"action" label:"服务动作" desc:"节点本地服务控制动作" required:"true" enum:"start,stop,reload,status"`
}

func (s *Service) submitNodeLifecycle(w http.ResponseWriter, r *http.Request) {
	member, ok := s.IAM.Project(w, r, "operator")
	if !ok {
		return
	}
	var input NodeLifecycleOperationRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&input) != nil || decoder.Decode(new(any)) != io.EOF ||
		!release.ValidReleaseText(input.NodeID, 128) || !agentproto.ValidLifecycleAction(input.Action) {
		httpx.Fail(w, http.StatusBadRequest, "本地服务动作无效")
		return
	}
	project := r.PathValue("project")
	application := project
	if project == s.LegacyProject() {
		application = s.LegacyAppID()
	}
	trusted := r.Clone(r.Context())
	trusted.Header.Set("userid", member.ID)
	trusted.Header.Set("ops-appid", application)
	id, matched, err := s.QueueNodeAction(trusted, input.Action, "", "", input.NodeID)
	if status, message, known := nodeLifecycleRejection(err); known {
		httpx.Fail(w, status, message)
		return
	}
	if err != nil {
		httpx.Fail(w, http.StatusConflict, "当前环境未能受理本地服务动作")
		return
	}
	if !matched {
		httpx.Fail(w, http.StatusNotFound, "当前环境没有此登记节点")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, http.StatusAccepted, map[string]string{"id": id})
}

// NodeLifecycleOperationView is one local service action of a node, as
// returned by GET /environments/{project}/node-lifecycle/{id} and listed by
// GET /environments/{project}/nodes/{node}/lifecycle (P6-09).
type NodeLifecycleOperationView struct {
	ID          string     `json:"id" label:"动作编号" desc:"本地服务动作的唯一编号" required:"true"`
	NodeID      string     `json:"nodeId" label:"节点编号" desc:"执行动作的已登记节点编号" required:"true"`
	Application string     `json:"application" label:"应用标识" desc:"节点本地服务策略里的应用标识，原生环境为环境编号" required:"true"`
	Action      string     `json:"action" label:"服务动作" desc:"start 启动、stop 停止、reload 重载、status 查询状态" required:"true" enum:"start,stop,reload,status"`
	Status      string     `json:"status" label:"动作状态" desc:"queued 等待节点领取、leased 节点执行中、succeeded 已完成、failed 失败、unknown 结果待确认（节点报告无法确认或领取后租约过期）、expired 排队超过 5 分钟没人领取" required:"true" enum:"queued,leased,succeeded,failed,unknown,expired"`
	State       *string    `json:"state" label:"服务状态" desc:"节点回执的本地服务单元状态：active、inactive、activating、deactivating、failed、reloading、maintenance；动作没成功时为空"`
	Actor       string     `json:"actor" label:"发起人" desc:"提交动作的账号显示名" required:"true"`
	CreatedAt   time.Time  `json:"createdAt" label:"提交时间" desc:"动作提交时间" required:"true"`
	FinishedAt  *time.Time `json:"finishedAt" label:"结束时间" desc:"动作结束时间，还没结束时为空"`
}

// NodeLifecycleOperationList is the response of GET
// /environments/{project}/nodes/{node}/lifecycle (P6-09).
type NodeLifecycleOperationList struct {
	NodeID string                       `json:"nodeId" label:"节点编号" desc:"所查询的已登记节点编号" required:"true"`
	Items  []NodeLifecycleOperationView `json:"items" label:"最近动作" desc:"按提交时间倒序的最近 20 次本地服务动作，不含已安装服务的操作" required:"true"`
}

// nodeLifecycleViewSQL reads node_service_operations rows aliased d; a lease
// that ran out reads as unknown and work queued for over 5 minutes as expired,
// the same rule expireNodeLifecycle later writes.
const nodeLifecycleViewSQL = `SELECT d.id,d.node_id,d.application,d.action,
 CASE WHEN d.status='leased' AND d.lease_until<clock_timestamp() THEN 'unknown'
      WHEN d.status='queued' AND d.created_at<clock_timestamp()-interval '5 minutes' THEN 'expired'
      ELSE d.status END,
 d.observed_state,coalesce(nullif(u.name,''),u.username,d.actor),d.created_at,d.finished_at
 FROM node_service_operations d LEFT JOIN iam_users u ON u.id=d.actor`

func scanNodeLifecycle(row interface{ Scan(...any) error }) (NodeLifecycleOperationView, error) {
	var v NodeLifecycleOperationView
	err := row.Scan(&v.ID, &v.NodeID, &v.Application, &v.Action, &v.Status, &v.State, &v.Actor, &v.CreatedAt, &v.FinishedAt)
	return v, err
}

func (s *Service) readNodeLifecycle(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.IAM.Project(w, r, "viewer"); !ok {
		return
	}
	view, err := scanNodeLifecycle(s.controlDB().QueryRowContext(r.Context(), nodeLifecycleViewSQL+`
 WHERE d.project_id=$1 AND d.id=$2 AND d.installed_task_id IS NULL`, r.PathValue("project"), r.PathValue("id")))
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, http.StatusNotFound, "本地服务动作不存在")
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, http.StatusOK, view)
}

func (s *Service) listNodeLifecycle(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.IAM.Project(w, r, "viewer"); !ok {
		return
	}
	ctx, db := r.Context(), s.controlDB()
	project, node := r.PathValue("project"), r.PathValue("node")
	var known bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM node_agents WHERE project_id=$1 AND id=$2)`, project, node).Scan(&known); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if !known {
		httpx.Fail(w, http.StatusNotFound, "当前环境没有此登记节点")
		return
	}
	rows, err := db.QueryContext(ctx, nodeLifecycleViewSQL+`
 WHERE d.project_id=$1 AND d.node_id=$2 AND d.installed_task_id IS NULL
 ORDER BY d.created_at DESC,d.id DESC LIMIT 20`, project, node)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer rows.Close()
	out := NodeLifecycleOperationList{NodeID: node, Items: []NodeLifecycleOperationView{}}
	for rows.Next() {
		view, err := scanNodeLifecycle(rows)
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		out.Items = append(out.Items, view)
	}
	if err := rows.Err(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (s *Service) RegisterNodeLifecycle(mux *http.ServeMux) {
	s.handleAgentRoute(mux, "POST", agentproto.LifecycleClaimPath, s.claimNodeLifecycle)
	s.registerInstalledServices(mux)
	s.handleAgentRoute(mux, "POST", agentproto.LifecycleResultPath+"{id}", s.reportNodeLifecycle)
	s.registerEnvironmentAlias(mux, "POST", "/node-lifecycle", perm.PermNodeServiceControl, "提交节点本地服务控制动作", NodeLifecycleOperationRequest{}, s.submitNodeLifecycle)
	for _, read := range []struct {
		pattern, summary string
		response         any
		handler          http.HandlerFunc
	}{
		{"/node-lifecycle/{id}", "查询节点本地服务控制动作状态", NodeLifecycleOperationView{}, s.readNodeLifecycle},
		{"/nodes/{node}/lifecycle", "列出节点最近的本地服务控制动作", NodeLifecycleOperationList{}, s.listNodeLifecycle},
	} {
		httpx.RegisterEnvAPI(mux, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{
			Method:     "GET",
			Pattern:    read.pattern,
			Permission: perm.PermNodeAgentRead,
			Scope:      httpx.ScopeEnvironment,
			EnvParam:   "project",
			Tag:        "node",
			Summary:    read.summary,
			Response:   read.response,
		}, read.handler)
	}
	s.registerEnvironmentAlias(mux, "GET", "/nodes/{node}/managed-files", perm.PermNodeAgentRead, "查询节点近期受管文件状态", nil, s.readManagedNodeFiles)
}
