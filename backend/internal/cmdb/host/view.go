package host

import (
	"context"
	"encoding/json"
	"hiops/internal/cmdb/masterdata"
	"hiops/internal/envapi"
	"net/http"
	"strings"

	"hiops/internal/cmdb/catalog"
	"hiops/internal/cmdb/hostref"
	"hiops/internal/cmdb/topology"
	"hiops/internal/httpx"
)

// HostTarget 是主机身份、生命周期和接入状态。进程核对和动态分组不需要完整资产详情。
type HostTarget struct {
	ID              string `json:"id" label:"主机编号" desc:"主机资产唯一标识"`
	HostName        string `json:"hostName" label:"主机名" desc:"环境内唯一主机名"`
	Address         string `json:"address" label:"IP 地址" desc:"主机内网或管理 IP 地址"`
	LifecycleStatus string `json:"lifecycleStatus" label:"生命周期" desc:"主机当前生命周期状态（planned、active、maintenance、retired）"`
	ChannelType     string `json:"channelType" label:"接入状态" desc:"agent 表示已接入 hiops-agent，none 表示未接入"`
	GoNodeID        string `json:"goNodeId,omitempty" label:"hiops-agent 节点编号" desc:"关联的 hiops-agent 执行节点唯一编号"`
	GoNodeDisabled  bool   `json:"goNodeDisabled,omitempty" label:"节点已停用" desc:"已停用的节点不能接收作业，和暂时离线的节点不同"`
	GoNodeOnline    bool   `json:"goNodeOnline" label:"hiops-agent 在线状态" desc:"hiops-agent 节点最近两分钟内是否有有效心跳"`
}

// HostAssetView is the unified /api/v1 representation of a host asset combining
// CMDB identity, hiops-agent state, lifecycle state, and master data.
type HostAssetView struct {
	HostTarget
	RetiredAt        string                             `json:"retiredAt,omitempty" label:"退役时间" desc:"主机退役时间（RFC3339）"`
	RetireReason     string                             `json:"retireReason,omitempty" label:"退役原因" desc:"主机退役原因说明"`
	Revision         int                                `json:"revision" label:"修订版本" desc:"主机资产修订版本号"`
	EnterpriseID     string                             `json:"enterpriseId,omitempty" label:"企业编号" desc:"基础数据中的所属企业标识"`
	RegionID         string                             `json:"regionId,omitempty" label:"区域编号" desc:"基础数据中的所属区域标识"`
	RegionCode       string                             `json:"regionCode,omitempty" label:"区域编码" desc:"所属区域编码"`
	RegionName       string                             `json:"regionName,omitempty" label:"区域名称" desc:"所属区域展示名称"`
	SecurityZoneID   string                             `json:"securityZoneId,omitempty" label:"安全域编号" desc:"基础数据中的所属安全域标识"`
	SecurityZoneName string                             `json:"securityZoneName,omitempty" label:"安全域名称" desc:"所属安全域展示名称"`
	TopologyNodeID   string                             `json:"topologyNodeId,omitempty" label:"业务节点编号" desc:"主机挂在业务拓扑的哪个节点上，对应不到节点时为空"`
	TopologyNodeName string                             `json:"topologyNodeName,omitempty" label:"业务节点名称" desc:"业务拓扑节点的当前名称"`
	Description      string                             `json:"description,omitempty" label:"说明" desc:"主机用途或备注"`
	Labels           map[string]string                  `json:"labels,omitempty" label:"标签" desc:"自定义键值标签"`
	OSInfo           string                             `json:"osInfo,omitempty" label:"系统版本" desc:"采集到的操作系统版本信息"`
	Arch             string                             `json:"arch,omitempty" label:"架构" desc:"主机 CPU 架构"`
	CPU              int64                              `json:"cpu,omitempty" label:"CPU 核数" desc:"采集到的逻辑 CPU 核数"`
	MemoryBytes      int64                              `json:"memoryBytes,omitempty" label:"内存字节数" desc:"采集到的物理内存总容量（字节）"`
	DiskBytes        int64                              `json:"diskBytes,omitempty" label:"磁盘字节数" desc:"采集到的磁盘总容量（字节）"`
	Disks            []HostDisk                         `json:"disks,omitempty" label:"磁盘分区" desc:"采集到的挂载点，只在主机详情里返回"`
	Interfaces       []HostInterface                    `json:"interfaces,omitempty" label:"网卡" desc:"采集到的网卡和地址，只在主机详情里返回"`
	ActiveUsage      *HostUsage                         `json:"activeUsage,omitempty" label:"当前使用登记" desc:"当前生效中的主机使用登记记录"`
	FieldSources     map[string]catalog.FieldProvenance `json:"fieldSources,omitempty" label:"字段来源" desc:"各字段值的维护来源（采集、手工、规则）"`
}

// HostDisk 是采集到的一个挂载点。
type HostDisk struct {
	MountPoint string `json:"mountPoint" label:"挂载点" desc:"文件系统挂载路径"`
	TotalBytes int64  `json:"totalBytes" label:"总容量" desc:"字节数"`
	FreeBytes  int64  `json:"freeBytes" label:"剩余容量" desc:"采集时的剩余字节数"`
}

// HostInterface 是采集到的一块网卡。
type HostInterface struct {
	Name      string   `json:"name" label:"网卡名" desc:"网卡在系统里的名称"`
	Addresses []string `json:"addresses" label:"地址" desc:"网卡上的 IP 地址"`
}

// HostListResult 是主机列表。
type HostListResult struct {
	Items []HostAssetView `json:"items" label:"主机" desc:"符合条件的全部主机"`
	Total int             `json:"total" label:"总数" desc:"符合条件的主机数量"`
}

// facts 是主机以外、要拼到主机上的东西：节点、基础数据、业务拓扑和使用登记。
// 读一次给一批主机用。任何一样读不出来都算失败，不把读不到当成没有。
type facts struct {
	nodes nodeIndex
	places
	usage map[string]*HostUsage
}

type liveNode struct {
	id                        string
	online, disabled, retired bool
}

type nodeIndex struct {
	byID, byAsset map[string]liveNode
	byNameIP      map[[2]string]liveNode
}

func loadFacts(ctx context.Context, q catalog.Reader, scope envapi.Scope, withUsage bool, ids ...string) (f facts, err error) {
	if f.nodes, err = loadNodes(ctx, q, scope.Env); err != nil {
		return f, err
	}
	if f.places, err = loadPlaces(ctx, q, scope); err != nil {
		return f, err
	}
	if withUsage {
		f.usage, err = loadOpenUsage(ctx, q, scope.Env, ids)
	}
	return f, err
}

// 同一台主机能对上多个节点时，在用且启用的排在最后，盖过已退役或停用的。
func loadNodes(ctx context.Context, q catalog.Reader, env string) (nodeIndex, error) {
	index := nodeIndex{byID: map[string]liveNode{}, byAsset: map[string]liveNode{}, byNameIP: map[[2]string]liveNode{}}
	rows, err := q.QueryContext(ctx, `SELECT id,name,coalesce(address,''),coalesce(host_asset_id,''),
 `+hostref.AgentResponding("n")+`,disabled_at IS NOT NULL,`+hostref.NodeRetired("n")+` AS retired
 FROM node_agents n WHERE environment_id=$1 ORDER BY retired DESC,(disabled_at IS NULL),id`, env)
	if err != nil {
		return index, err
	}
	defer rows.Close()
	for rows.Next() {
		var node liveNode
		var name, address, asset string
		if err = rows.Scan(&node.id, &name, &address, &asset, &node.online, &node.disabled, &node.retired); err != nil {
			return index, err
		}
		node.online = node.online && !node.retired
		index.byID[node.id] = node
		if asset != "" {
			index.byAsset[asset] = node
		} else if name != "" {
			index.byNameIP[nameIP(name, address)] = node
		}
	}
	return index, rows.Err()
}

func nameIP(name, address string) [2]string {
	return [2]string{strings.ToLower(strings.TrimSpace(name)), strings.TrimSpace(address)}
}

func (n nodeIndex) of(host catalog.Doc) (liveNode, bool) {
	if node, ok := n.byID[host.Str("go_node_id")]; ok {
		return node, true
	}
	if node, ok := n.byAsset[host.Str("id")]; ok {
		return node, true
	}
	// 名称和地址会让给新机器：退役主机不认新机器的节点，新主机也不认旧机器的。
	node, ok := n.byNameIP[nameIP(host.Str("host_name"), host.Str("host_innerip"))]
	return node, ok && node.retired == catalog.IsHostDocRetired(host)
}

func (nodes nodeIndex) target(host catalog.Doc) HostTarget {
	v := HostTarget{
		ID: host.Str("id"), HostName: host.Str("host_name"), Address: host.Str("host_innerip"),
		LifecycleStatus: catalog.NormalizeHostLifecycle(host.Str("lifecycle_status")),
		GoNodeID:        host.Str("go_node_id"), ChannelType: catalog.HostChannelNone,
	}
	if host.Str("retired_at") != "" {
		v.LifecycleStatus = catalog.HostLifecycleRetired
	}
	if node, ok := nodes.of(host); ok {
		v.GoNodeID, v.GoNodeOnline = node.id, node.online
		v.GoNodeDisabled = node.disabled && !node.retired
		if node.retired {
			v.LifecycleStatus = catalog.HostLifecycleRetired
		}
	}
	if v.GoNodeID != "" {
		v.ChannelType = catalog.HostChannelAgent
	}
	return v
}

func (f facts) groupView(host catalog.Doc) HostAssetView {
	v := HostAssetView{HostTarget: f.nodes.target(host), RegionID: host.Str("region_id"), SecurityZoneID: host.Str("security_zone_id"), Labels: hostLabels(host)}
	if zone := f.master[masterdata.Zone][v.SecurityZoneID]; zone != nil {
		v.SecurityZoneName = zone.Name
	}
	if region := f.master[masterdata.Region][v.RegionID]; region != nil {
		v.RegionName, v.RegionCode, v.EnterpriseID = region.Name, region.Code, region.ParentID
	}
	if node, ok := f.topology[host.Str("topology_node")]; ok {
		v.TopologyNodeID, v.TopologyNodeName = node.ID, node.Name
	}
	return v
}

func (f facts) view(host catalog.Doc) HostAssetView {
	v := f.groupView(host)
	v.RetiredAt, v.RetireReason = host.Str("retired_at"), host.Str("retire_reason")
	v.Description = host.Str("description")
	v.Revision = catalog.HostRevision(host)
	v.OSInfo, v.Arch = host.Str("os_info"), host.Str("uname")
	v.CPU, v.MemoryBytes, v.DiskBytes = catalog.HostInt64(host["cpu"]), catalog.HostInt64(host["memory_size"]), catalog.HostInt64(host["disk_size"])
	v.FieldSources = catalog.HostFieldSources(host)
	v.ActiveUsage = f.usage[v.ID]
	return v
}

func hostLabels(host catalog.Doc) map[string]string {
	stored, _ := host["labels"].(map[string]any)
	labels := make(map[string]string, len(stored))
	for key, value := range stored {
		if text, ok := value.(string); ok {
			labels[key] = text
		}
	}
	return labels
}

// detail 是主机详情，比列表多了分区和网卡。
func (f facts) detail(host catalog.Doc) HostAssetView {
	v := f.view(host)
	readList(host["disks"], &v.Disks)
	readList(host["interfaces"], &v.Interfaces)
	return v
}

// readList 把采集时原样存下的列表读成固定结构，读不懂的旧内容当没有。
func readList[T any](stored any, out *[]T) {
	if stored == nil {
		return
	}
	raw, err := json.Marshal(stored)
	if err != nil {
		return
	}
	var items []T
	if json.Unmarshal(raw, &items) == nil {
		*out = items
	}
}

// ProcessHosts 不读拓扑、区域规则和使用登记，只匹配主机及其采集节点。
func ProcessHosts(ctx context.Context, q catalog.Reader, scope envapi.Scope, ids []string) (map[string]HostTarget, error) {
	rows, err := catalog.HostRows(ctx, q, scope.Env, ids, "id")
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	nodes, err := loadNodes(ctx, q, scope.Env)
	if err != nil {
		return nil, err
	}
	book := make(map[string]HostTarget, len(rows))
	for _, doc := range rows {
		v := nodes.target(doc)
		book[v.ID] = v
	}
	return book, nil
}

// ForGroups 用同一份拓扑展示分组成员和校验分组条件。
func ForGroups(ctx context.Context, q catalog.Reader, scope envapi.Scope) ([]HostAssetView, topology.Directory, error) {
	rows, err := catalog.HostRows(ctx, q, scope.Env, nil, `lower(payload->>'host_name') COLLATE "C",id COLLATE "C"`)
	if err != nil {
		return nil, nil, err
	}
	f, err := loadFacts(ctx, q, scope, false)
	if err != nil {
		return nil, nil, err
	}
	views := make([]HostAssetView, 0, len(rows))
	for _, doc := range rows {
		v := f.groupView(doc)
		if v.HostName != "" && v.LifecycleStatus != catalog.HostLifecycleRetired {
			views = append(views, v)
		}
	}
	return views, f.topology, nil
}

// loadViews 按编号读取选中的主机，nil 表示全部。表格沿用生成视图时的名称和路径。
func loadViews(ctx context.Context, q catalog.Reader, scope envapi.Scope, ids []string) ([]HostAssetView, places, error) {
	hosts, err := catalog.HostRows(ctx, q, scope.Env, ids, "(payload->>'last_updated_date') DESC NULLS LAST, seq")
	if err != nil || ids != nil && len(hosts) == 0 {
		return []HostAssetView{}, places{}, err
	}
	if len(hosts) == 0 {
		at, err := loadPlaces(ctx, q, scope)
		return []HostAssetView{}, at, err
	}
	f, err := loadFacts(ctx, q, scope, true, ids...)
	if err != nil {
		return nil, places{}, err
	}
	views := make([]HostAssetView, len(hosts))
	for i, host := range hosts {
		views[i] = f.view(host)
	}
	return views, f.places, nil
}

type listFilter struct{ lifecycle, channel, region, zone, text string }

func (f listFilter) keeps(v HostAssetView) bool {
	return (f.lifecycle == "" || v.LifecycleStatus == f.lifecycle) &&
		(f.channel == "" || v.ChannelType == f.channel) &&
		(f.region == "" || v.RegionID == f.region || v.RegionCode == f.region) &&
		(f.zone == "" || v.SecurityZoneID == f.zone) &&
		(f.text == "" || strings.Contains(strings.ToLower(v.HostName), f.text) || strings.Contains(strings.ToLower(v.Address), f.text))
}

func (a API) list(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Read(w, r)
	if !ok {
		return
	}
	views, _, err := loadViews(r.Context(), scope.DB, scope, nil)
	if err != nil {
		httpx.ReadError(w, r, err)
		return
	}
	param := func(name string) string { return strings.TrimSpace(r.URL.Query().Get(name)) }
	filter := listFilter{
		lifecycle: strings.ToLower(param("lifecycle")), channel: strings.ToLower(param("channel")),
		region: param("regionId"), zone: param("securityZoneId"), text: strings.ToLower(param("q")),
	}
	items := make([]HostAssetView, 0, len(views))
	for _, v := range views {
		if filter.keeps(v) {
			items = append(items, v)
		}
	}
	httpx.WriteJSON(w, http.StatusOK, HostListResult{Items: items, Total: len(items)})
}

func (a API) get(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Read(w, r)
	if !ok {
		return
	}
	host, err := HostRecord(r.Context(), scope.DB, scope.Env, r.PathValue("hostId"))
	if err != nil {
		httpx.ReadError(w, r, err)
		return
	}
	if host == nil {
		httpx.Fail(w, http.StatusNotFound, missingHost)
		return
	}
	respond(w, r, scope, http.StatusOK, host)
}

// respond 用一台主机的最新样子做响应。
func respond(w http.ResponseWriter, r *http.Request, scope envapi.Scope, status int, host catalog.Doc) {
	f, err := loadFacts(r.Context(), scope.DB, scope, true, host.Str("id"))
	if err != nil {
		httpx.ReadError(w, r, err)
		return
	}
	httpx.WriteJSON(w, status, f.detail(host))
}
