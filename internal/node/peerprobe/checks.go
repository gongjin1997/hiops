package peerprobe

import (
	"database/sql"
	"errors"
	"net"
	"net/http"
	"time"

	"hiops/internal/agentproto"
	"hiops/internal/httpx"
)

// 节点间连通性检查的页面接口（P6-09）：列出源节点的探测许可和每条许可最近一次的结果，按许可发起一次检查。
// 检查沿用旧兼容接口的排队方式（QueueOriginalProbe），源节点领取后在本机连接目标端口并回执。

const peerProbeStartPath = "/nodes/{source}/peer-probes"

// 排队超过 30 秒没人领取、或领取后租约过期的探测按超时显示，与 readPeerProbe 相同。
const peerProbeStatusExpr = `CASE WHEN (q.status='queued' AND q.created_at<clock_timestamp()-interval '30 seconds') OR
 (q.status='leased' AND q.lease_until<clock_timestamp()) THEN 'expired' ELSE q.status END`

// PeerProbeStatusView is one node-to-node probe as the console reads it.
type PeerProbeStatusView struct {
	ID         string `json:"id" label:"探测编号" desc:"节点间连通性探测任务编号" required:"true"`
	SourceNode string `json:"sourceNode" label:"源节点编号" desc:"发起探测的源节点编号" required:"true"`
	TargetNode string `json:"targetNode" label:"目标节点编号" desc:"被探测的目标节点编号" required:"true"`
	Port       int    `json:"port" label:"目标端口" desc:"探测的目标 TCP 端口号（1 至 65535）" required:"true" minimum:"1" maximum:"65535"`
	Status     string `json:"status" label:"探测状态" desc:"queued 排队中，leased 源节点已领取，reachable 可达，unreachable 不可达，refused 源节点本地没有对应许可，expired 超时没有回执" required:"true" enum:"queued,leased,reachable,unreachable,refused,expired"`
}

// PeerProbePermitItem is one stored permit of a source node with its latest probe.
type PeerProbePermitItem struct {
	TargetNode    string     `json:"targetNode" label:"目标节点编号" desc:"被允许探测的目标节点编号" required:"true"`
	TargetName    string     `json:"targetName" label:"目标节点名称" desc:"目标节点登记的名称；节点已删除时为空" required:"true"`
	TargetAddress string     `json:"targetAddress" label:"目标地址" desc:"授予许可时记下的目标节点地址，检查连接这个地址" required:"true"`
	Port          int        `json:"port" label:"目标端口" desc:"允许探测的目标 TCP 端口号（1 至 65535）" required:"true" minimum:"1" maximum:"65535"`
	CreatedBy     string     `json:"createdBy" label:"授予人" desc:"最近一次授予这条许可的用户编号" required:"true"`
	CreatedAt     time.Time  `json:"createdAt" label:"授予时间" desc:"最近一次授予这条许可的时间" required:"true"`
	LastProbeID   string     `json:"lastProbeId,omitempty" label:"最近探测编号" desc:"这条许可最近一次检查的探测编号；没检查过时省略"`
	LastStatus    string     `json:"lastStatus,omitempty" label:"最近探测状态" desc:"最近一次检查的状态，取值同探测状态；没检查过时省略" enum:"queued,leased,reachable,unreachable,refused,expired"`
	LastCheckedAt *time.Time `json:"lastCheckedAt,omitempty" label:"最近检查时间" desc:"最近一次检查结束的时间，还没结束时为发起时间；没检查过时省略"`
}

// PeerProbePermitList lists the permits of one source node.
type PeerProbePermitList struct {
	SourceNode   string                `json:"sourceNode" label:"源节点编号" desc:"发起探测的源节点编号" required:"true"`
	SourceOnline bool                  `json:"sourceOnline" label:"源节点在线" desc:"源节点两分钟内上报过心跳且未停用；不在线时不能发起检查" required:"true"`
	Items        []PeerProbePermitItem `json:"items" label:"探测许可" desc:"源节点的全部探测许可，按目标节点名称和端口排序" required:"true"`
}

func (s *Service) listPeerProbePermits(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.IAM.Project(w, r, "viewer"); !ok {
		return
	}
	project, source := r.PathValue("project"), r.PathValue("source")
	ctx := r.Context()
	out := PeerProbePermitList{SourceNode: source, Items: []PeerProbePermitItem{}}
	err := s.DB.QueryRowContext(ctx, `SELECT disabled_at IS NULL AND coalesce(last_seen>clock_timestamp()-`+agentproto.OnlineWindowSQL+`,false)
 FROM node_agents WHERE project_id=$1 AND id=$2`, project, source).Scan(&out.SourceOnline)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, http.StatusNotFound, "当前环境没有这个登记节点")
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT p.target_node,coalesce(t.name,''),host(p.target_address),p.target_port,p.created_by,p.created_at,
 coalesce(last.id,''),coalesce(last.status,''),last.at
 FROM node_peer_permits p
 LEFT JOIN node_agents t ON t.id=p.target_node AND t.project_id=p.project_id
 LEFT JOIN LATERAL (SELECT q.id,`+peerProbeStatusExpr+` AS status,coalesce(q.finished_at,q.created_at) AS at
  FROM node_peer_probes q WHERE q.project_id=p.project_id AND q.source_node=p.source_node
  AND q.target_node=p.target_node AND q.target_port=p.target_port
  ORDER BY q.created_at DESC,q.id DESC LIMIT 1) last ON true
 WHERE p.project_id=$1 AND p.source_node=$2
 ORDER BY coalesce(t.name,p.target_node),p.target_node,p.target_port`, project, source)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var item PeerProbePermitItem
		var at sql.NullTime
		if err := rows.Scan(&item.TargetNode, &item.TargetName, &item.TargetAddress, &item.Port, &item.CreatedBy, &item.CreatedAt,
			&item.LastProbeID, &item.LastStatus, &at); err != nil {
			httpx.InternalError(w, err)
			return
		}
		if at.Valid {
			checked := at.Time
			item.LastCheckedAt = &checked
		}
		out.Items = append(out.Items, item)
	}
	if err := rows.Err(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (s *Service) startPeerProbe(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.IAM.Project(w, r, "admin")
	if !ok {
		return
	}
	input, fe, skip, ok := decodePeerProbePermitRequest(w, r)
	if !ok {
		return
	}
	project, source := r.PathValue("project"), r.PathValue("source")
	validatePeerProbePermitRequest(&fe, source, &input, skip)
	if fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}
	var address, target string
	var enabled, online bool
	err := s.DB.QueryRowContext(r.Context(), `SELECT coalesce(s.address,''),s.disabled_at IS NULL,
 coalesce(s.last_seen>clock_timestamp()-`+agentproto.OnlineWindowSQL+`,false),host(p.target_address)
 FROM node_agents s JOIN node_peer_permits p ON p.project_id=s.project_id AND p.source_node=s.id
 WHERE s.project_id=$1 AND s.id=$2 AND p.target_node=$3 AND p.target_port=$4`, project, source, input.TargetNode, input.Port).
		Scan(&address, &enabled, &online, &target)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, http.StatusNotFound, "没有这条探测许可，请先授予许可再检查")
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if !enabled || !online || net.ParseIP(address) == nil {
		httpx.Fail(w, http.StatusConflict, "源节点不在线或没有可用地址，不能发起检查")
		return
	}
	trusted := r.Clone(r.Context())
	trusted.Header.Set("userid", actor.ID)
	id, err := s.QueueOriginalProbe(trusted, source, address, online, target, input.Port)
	if err != nil {
		httpx.ChangeHTTP(w, err)
		return
	}
	if id == "" {
		httpx.Fail(w, http.StatusConflict, "许可或节点登记刚刚变更，请刷新后重试")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, http.StatusAccepted, PeerProbeStatusView{ID: id, SourceNode: source, TargetNode: input.TargetNode, Port: input.Port, Status: "queued"})
}
