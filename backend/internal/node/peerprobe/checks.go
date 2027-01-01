package peerprobe

import (
	"context"
	"database/sql"
	"errors"
	"net"
	"net/http"
	"time"

	"hiops/internal/cmdb/hostref"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/store"
)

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
	if _, ok := s.IAM.Project(w, r, perm.LevelRead); !ok {
		return
	}
	project, source := r.PathValue("environment"), r.PathValue("source")
	ctx := r.Context()
	out := PeerProbePermitList{SourceNode: source, Items: []PeerProbePermitItem{}}
	err := s.DB.QueryRowContext(ctx, `SELECT `+hostref.NodeOnline("n")+`
 FROM node_agents n WHERE environment_id=$1 AND id=$2`, project, source).Scan(&out.SourceOnline)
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
 LEFT JOIN node_agents t ON t.id=p.target_node AND t.environment_id=p.environment_id
 LEFT JOIN LATERAL (SELECT q.id,`+peerProbeStatusExpr+` AS status,coalesce(q.finished_at,q.created_at) AS at
  FROM node_peer_probes q WHERE q.environment_id=p.environment_id AND q.source_node=p.source_node
  AND q.target_node=p.target_node AND q.target_port=p.target_port
  ORDER BY q.created_at DESC,q.id DESC LIMIT 1) last ON true
 WHERE p.environment_id=$1 AND p.source_node=$2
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

// 调用方已锁定环境。不同节点可能共用同一地址，按许可的完整主键取出目标。
func queuePeerProbe(ctx context.Context, tx *sql.Tx, env, source, actor string, in PeerProbePermitRequest) (string, error) {
	var address, tokenHash, target string
	var online, current bool
	err := tx.QueryRowContext(ctx, `SELECT s.address,s.token_hash,`+hostref.NodeOnline("s")+`,host(p.target_address),
 t.disabled_at IS NULL AND t.retired_at IS NULL AND t.address=host(p.target_address)
 FROM node_peer_permits p
 JOIN node_agents s ON s.environment_id=p.environment_id AND s.id=p.source_node
 JOIN node_agents t ON t.environment_id=p.environment_id AND t.id=p.target_node
 WHERE p.environment_id=$1 AND p.source_node=$2 AND p.target_node=$3 AND p.target_port=$4
 FOR SHARE OF s,t,p`, env, source, in.TargetNode, in.Port).Scan(&address, &tokenHash, &online, &target, &current)
	if errors.Is(err, sql.ErrNoRows) {
		return "", &httpx.ReleaseError{Status: http.StatusNotFound, Message: "没有这条探测许可，请先授予许可再检查"}
	}
	if err != nil {
		return "", err
	}
	if !online || net.ParseIP(address) == nil {
		return "", &httpx.ReleaseError{Status: http.StatusConflict, Message: "源节点不在线或没有可用地址，不能发起检查"}
	}
	if !current {
		return "", &httpx.ReleaseError{Status: http.StatusConflict, Message: "许可或节点登记刚刚变更，请刷新后重试"}
	}
	var pending int
	err = tx.QueryRowContext(ctx, `SELECT count(*) FROM node_peer_probes WHERE environment_id=$1 AND source_node=$2
 AND ((status='queued' AND created_at>clock_timestamp()-interval '30 seconds') OR
 (status='leased' AND lease_until>=clock_timestamp()))`, env, source).Scan(&pending)
	if err != nil {
		return "", err
	}
	if pending >= 12 {
		return "", &httpx.ReleaseError{Status: http.StatusConflict, Message: "节点连通性任务队列已满"}
	}
	id := store.UID()
	_, err = tx.ExecContext(ctx, `INSERT INTO node_peer_probes
 (id,environment_id,actor,source_node,source_token_hash,source_address,target_node,target_address,target_port,status)
 VALUES($1,$2,$3,$4,$5,$6::inet,$7,$8::inet,$9,'queued')`, id, env, actor, source, tokenHash, address, in.TargetNode, target, in.Port)
	return id, err
}
