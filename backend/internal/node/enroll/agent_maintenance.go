package enroll

import (
	"context"
	"database/sql"
	"net/http"
	"time"

	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/release"
)

// NodeAgentCandidateView is one agent release the host supervisor has
// downloaded and verified, so install and upgrade can pick it.
type NodeAgentCandidateView struct {
	Version    string    `json:"version" label:"发行版本" desc:"节点监督器校验过、可以安装或升级到的发行版本" required:"true"`
	SHA256     string    `json:"sha256" label:"发行摘要" desc:"发行文件的 SHA-256 摘要" required:"true"`
	ReceivedAt time.Time `json:"receivedAt" label:"上报时间" desc:"节点最近一次上报这个发行版本的时间" required:"true"`
}

// NodeAgentMaintenanceView is one install, upgrade or uninstall request.
type NodeAgentMaintenanceView struct {
	ID         string     `json:"id" label:"维护编号" desc:"节点维护任务的唯一编号" required:"true"`
	Action     string     `json:"action" label:"维护动作" desc:"install 安装、upgrade 升级、uninstall 卸载" required:"true" enum:"install,upgrade,uninstall"`
	Version    string     `json:"version" label:"目标版本" desc:"安装或升级的目标发行版本，卸载时为空" required:"true"`
	Status     string     `json:"status" label:"维护状态" desc:"queued 等待节点领取、leased 节点执行中、succeeded 已完成、failed 失败、rolled_back 已回退到旧版本、expired 超时没有回执" required:"true" enum:"queued,leased,succeeded,failed,rolled_back,expired"`
	Actor      string     `json:"actor" label:"发起人" desc:"提交维护的账号显示名" required:"true"`
	CreatedAt  time.Time  `json:"createdAt" label:"提交时间" desc:"维护任务的提交时间" required:"true"`
	FinishedAt *time.Time `json:"finishedAt" label:"结束时间" desc:"维护任务的结束时间，还没结束时为空"`
}

// NodeAgentMaintenance is the response of GET
// /environments/{environment}/nodes/{node}/provision.
type NodeAgentMaintenance struct {
	NodeID     string                     `json:"nodeId" label:"节点编号" desc:"所查询的已登记节点编号" required:"true"`
	Candidates []NodeAgentCandidateView   `json:"candidates" label:"可选版本" desc:"用当前节点凭据上报过的发行版本，最近上报的在前" required:"true"`
	Items      []NodeAgentMaintenanceView `json:"items" label:"最近维护" desc:"按提交时间倒序的最近 20 次维护" required:"true"`
}

func (s *Service) registerMaintenance(m *http.ServeMux) {
	httpx.RegisterEnvAPI(m, s.Routes, httpx.RouteSpec{
		Method:     "GET",
		Pattern:    NodeProvisionPath,
		Permission: perm.PermNodeAgentRead,
		Scope:      httpx.ScopeEnvironment,
		Tag:        "node",
		Summary:    "查询节点可安装的 Agent 版本和最近的维护",
		Response:   NodeAgentMaintenance{},
	}, s.listNodeMaintenance)
}

func (s *Service) listNodeMaintenance(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.IAM.Project(w, r, perm.LevelRead); !ok {
		return
	}
	ctx, db := r.Context(), s.controlDB()
	project, node := r.PathValue("environment"), r.PathValue("node")
	var known bool
	if release.ValidReleaseText(node, 128) {
		if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM node_agents WHERE environment_id=$1 AND id=$2)`, project, node).Scan(&known); err != nil {
			httpx.InternalError(w, err)
			return
		}
	}
	if !known {
		httpx.Fail(w, http.StatusNotFound, "当前环境未登记此节点")
		return
	}
	out := NodeAgentMaintenance{NodeID: node}
	var err error
	if out.Candidates, err = nodeCandidates(ctx, db, project, node); err == nil {
		out.Items, err = nodeMaintenance(ctx, db, project, node)
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, http.StatusOK, out)
}

// Only releases reported with the current credential count, the same rule
// QueueProvisionTx applies when it picks one.
func nodeCandidates(ctx context.Context, db *sql.DB, project, node string) ([]NodeAgentCandidateView, error) {
	rows, err := db.QueryContext(ctx, `SELECT c.version,c.digest,c.received_at FROM node_agent_candidates c
 JOIN node_agents n ON n.id=c.node_id AND n.environment_id=c.environment_id AND n.token_hash=c.token_hash AND n.disabled_at IS NULL
 WHERE c.environment_id=$1 AND c.node_id=$2 ORDER BY c.received_at DESC,c.version DESC LIMIT 50`, project, node)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []NodeAgentCandidateView{}
	for rows.Next() {
		var v NodeAgentCandidateView
		if err = rows.Scan(&v.Version, &v.SHA256, &v.ReceivedAt); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// A lease that ran out and a request nobody claimed within 15 minutes both
// read as expired, the rule expireNodeProvision later writes.
func nodeMaintenance(ctx context.Context, db *sql.DB, project, node string) ([]NodeAgentMaintenanceView, error) {
	rows, err := db.QueryContext(ctx, `SELECT i.id,i.action,coalesce(i.version,''),
 CASE WHEN i.status='leased' AND i.lease_until<clock_timestamp() THEN 'expired'
      WHEN i.status='queued' AND i.created_at<clock_timestamp()-interval '15 minutes' THEN 'expired'
      ELSE i.status END,
 coalesce(nullif(u.name,''),u.username,i.actor),i.created_at,i.finished_at
 FROM node_agent_installs i LEFT JOIN iam_users u ON u.id=i.actor
 WHERE i.environment_id=$1 AND i.node_id=$2 ORDER BY i.created_at DESC,i.id LIMIT 20`, project, node)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []NodeAgentMaintenanceView{}
	for rows.Next() {
		var v NodeAgentMaintenanceView
		if err = rows.Scan(&v.ID, &v.Action, &v.Version, &v.Status, &v.Actor, &v.CreatedAt, &v.FinishedAt); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
