package host

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"time"

	"github.com/lib/pq"

	"hiops/internal/agentproto"
	"hiops/internal/cmdb/hostref"
	"hiops/internal/cmdb/region"
	"hiops/internal/httpx"
	"hiops/internal/store"
)

// 主机的生命周期。
const (
	Planned     = "planned"
	Active      = "active"
	Maintenance = "maintenance"
	Retired     = "retired"
)

// HostTarget 是分组和主机详情共用的目标信息。
type HostTarget struct {
	ID              string `json:"id" label:"主机编号"`
	HostName        string `json:"hostName" label:"主机名" desc:"在用的主机里唯一"`
	Address         string `json:"address" label:"IP 地址" desc:"在用的主机里唯一"`
	LifecycleStatus string `json:"lifecycleStatus" label:"生命周期" enum:"planned,active,maintenance,retired"`
	NodeID          string `json:"nodeId,omitempty" label:"执行节点编号" desc:"接入了 hiops-agent 才有"`
	NodeOnline      bool   `json:"nodeOnline" label:"执行节点是否在线" desc:"最近两分钟内有心跳"`
	NodeDisabled    bool   `json:"nodeDisabled,omitempty" label:"执行节点已停用"`
}

// HostAssetView 是一台主机：登记的内容、归属、接入的节点和最近一次采集到的配置。
type HostAssetView struct {
	HostTarget
	region.Placement
	RetiredAt        *time.Time               `json:"retiredAt,omitempty" label:"退役时间"`
	RetireReason     string                   `json:"retireReason,omitempty" label:"退役原因"`
	Revision         int                      `json:"revision" label:"修订号" desc:"修改时要带上，过期返回冲突"`
	RegionName       string                   `json:"regionName,omitempty" label:"区域"`
	SecurityZoneName string                   `json:"securityZoneName,omitempty" label:"安全域"`
	TopologyNodeName string                   `json:"topologyNodeName,omitempty" label:"业务节点"`
	RuleName         string                   `json:"ruleName,omitempty" label:"命中的区域规则"`
	Description      string                   `json:"description,omitempty" label:"说明"`
	Labels           map[string]string        `json:"labels" label:"标签" required:"true"`
	OSInfo           string                   `json:"osInfo,omitempty" label:"系统"`
	Distribution     *agentproto.LinuxRelease `json:"distribution,omitempty" label:"Linux 发行版"`
	Arch             string                   `json:"arch,omitempty" label:"架构"`
	CPU              int64                    `json:"cpu,omitempty" label:"CPU 核数"`
	MemoryBytes      int64                    `json:"memoryBytes,omitempty" label:"内存字节数"`
	DiskBytes        int64                    `json:"diskBytes,omitempty" label:"磁盘字节数"`
	Disks            []HostDisk               `json:"disks,omitempty" label:"磁盘分区" desc:"只在主机详情里返回"`
	Interfaces       []HostInterface          `json:"interfaces,omitempty" label:"网卡" desc:"只在主机详情里返回"`
	ActiveUse        *HostUse                 `json:"activeUse,omitempty" label:"当前的使用登记"`
}

// HostDisk 是采集到的一个挂载点。
type HostDisk struct {
	MountPoint string `json:"mountPoint" label:"挂载点"`
	TotalBytes int64  `json:"totalBytes" label:"总字节数"`
	FreeBytes  int64  `json:"freeBytes" label:"剩余字节数"`
}

// HostInterface 是采集到的一块网卡。
type HostInterface struct {
	Name      string   `json:"name" label:"网卡名"`
	Addresses []string `json:"addresses" label:"IP 地址"`
}

type HostList struct {
	Items []HostAssetView `json:"items" label:"全部主机" required:"true"`
}

// $1 环境编号，$2 主机编号（NULL 是全部），$3 要不要分区和网卡。
// 退役主机的节点跟着退役了，照样带上，看得到退役前的配置。
var selectHosts = `SELECT h.id,h.name,h.address,h.lifecycle,h.retired_at,h.retire_reason,h.revision,
 coalesce(n.id,''),` + hostref.NodeOnline("n") + `,n.disabled_at IS NOT NULL,
 coalesce(h.region_id,''),coalesce(r.name,''),coalesce(h.zone_id,''),coalesce(z.name,''),h.location_manual,
 coalesce(h.topology_node_id,''),coalesce(t.name,''),h.topology_manual,coalesce(l.name,''),h.description,h.labels,
 coalesce(p.os,''),p.distribution,coalesce(p.arch,''),coalesce(p.cpu_count,0),coalesce(p.memory_bytes,0),coalesce(p.disk_bytes,0),
 CASE WHEN $3 THEN p.disks END,CASE WHEN $3 THEN p.interfaces END,
 coalesce(u.id,''),coalesce(u.user_id,''),coalesce(nullif(iu.name,''),iu.username,u.user_id,''),coalesce(u.purpose,''),u.started_at
 FROM cmdb_hosts h
 LEFT JOIN LATERAL (` + hostref.NodeForHost + `) n ON true
 LEFT JOIN node_reports p ON p.node_id=n.id
 LEFT JOIN config_master_data r ON r.environment_id=h.environment_id AND r.id=h.region_id LEFT JOIN config_master_data z ON z.environment_id=h.environment_id AND z.id=h.zone_id
 LEFT JOIN cmdb_topology_nodes t ON t.environment_id=h.environment_id AND t.id=h.topology_node_id LEFT JOIN cmdb_region_rules l ON l.environment_id=h.environment_id AND l.id=h.rule_id
 LEFT JOIN cmdb_host_uses u ON u.environment_id=h.environment_id AND u.host_id=h.id AND u.returned_at IS NULL LEFT JOIN iam_users iu ON iu.id=u.user_id
 WHERE h.environment_id=$1 AND h.deleted_at IS NULL AND ($2::text[] IS NULL OR h.id=ANY($2)) ORDER BY h.name,h.updated_at DESC,h.id`

func scanHost(row *sql.Rows, v *HostAssetView) error {
	var labels, disks, interfaces, distribution []byte
	var use HostUse
	var started sql.NullTime
	if err := row.Scan(&v.ID, &v.HostName, &v.Address, &v.LifecycleStatus, &v.RetiredAt, &v.RetireReason, &v.Revision, &v.NodeID, &v.NodeOnline, &v.NodeDisabled,
		&v.RegionID, &v.RegionName, &v.SecurityZoneID, &v.SecurityZoneName, &v.LocationManual,
		&v.TopologyNodeID, &v.TopologyNodeName, &v.TopologyManual, &v.RuleName, &v.Description, &labels,
		&v.OSInfo, &distribution, &v.Arch, &v.CPU, &v.MemoryBytes, &v.DiskBytes, &disks, &interfaces,
		&use.ID, &use.UserID, &use.UserName, &use.Purpose, &started); err != nil {
		return err
	}
	if use.ID != "" {
		use.StartedAt, v.ActiveUse = started.Time, &use
	}
	for _, part := range []struct {
		raw []byte
		to  any
	}{{distribution, &v.Distribution}, {labels, &v.Labels}, {disks, &v.Disks}, {interfaces, &v.Interfaces}} {
		if part.raw != nil {
			if err := json.Unmarshal(part.raw, part.to); err != nil {
				return err
			}
		}
	}
	if v.Distribution != nil {
		v.OSInfo = v.Distribution.String()
	}
	return nil
}

// nil 表示全部在册主机。空选只导出表头，不展开任何主机。
func readHosts(ctx context.Context, q store.Queryer, env string, ids []string, detail bool) ([]HostAssetView, error) {
	return store.Rows(ctx, q, scanHost, selectHosts, env, pq.Array(ids), detail)
}

// one 读一台主机的最新样子，不存在时返回 sql.ErrNoRows。
func one(ctx context.Context, q store.Queryer, env, id string) (HostAssetView, error) {
	hosts, err := readHosts(ctx, q, env, []string{id}, true)
	if err == nil && len(hosts) == 0 {
		err = sql.ErrNoRows
	}
	if err != nil {
		return HostAssetView{}, err
	}
	return hosts[0], nil
}

func (a API) list(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Read(w, r)
	if !ok {
		return
	}
	hosts, err := readHosts(r.Context(), scope.DB, scope.Env, nil, false)
	if err != nil {
		httpx.ReadError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, HostList{Items: hosts})
}

func (a API) get(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Read(w, r)
	if !ok {
		return
	}
	host, err := one(r.Context(), scope.DB, scope.Env, r.PathValue("id"))
	if err != nil {
		httpx.ReadOneError(w, r, err, missing)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, host)
}
