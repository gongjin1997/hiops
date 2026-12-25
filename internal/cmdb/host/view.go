package host

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"hiops/internal/agentproto"
	"hiops/internal/cmdb/catalog"
	"hiops/internal/cmdb/topology"
	"hiops/internal/httpx"
)

// HostAssetView is the unified /api/v1 representation of a host asset combining
// CMDB identity, execution channel (Go Agent / Salt), lifecycle state, and master data.
type HostAssetView struct {
	ID                string            `json:"id" label:"主机编号" desc:"主机资产唯一标识"`
	HostName          string            `json:"hostName" label:"主机名" desc:"环境内唯一主机名"`
	Address           string            `json:"address" label:"IP 地址" desc:"主机内网或管理 IP 地址"`
	LifecycleStatus   string            `json:"lifecycleStatus" label:"生命周期" desc:"主机当前生命周期状态（planned、active、maintenance、retired）"`
	RetiredAt         string            `json:"retiredAt,omitempty" label:"退役时间" desc:"主机退役时间（RFC3339）"`
	RetireReason      string            `json:"retireReason,omitempty" label:"退役原因" desc:"主机退役原因说明"`
	Revision          int               `json:"revision" label:"修订版本" desc:"主机资产修订版本号"`
	ChannelType       string            `json:"channelType" label:"执行通道" desc:"当前有效执行通道类型（agent、salt、none）"`
	GoNodeID          string            `json:"goNodeId,omitempty" label:"Go Agent 节点编号" desc:"关联的 Go Agent 执行节点唯一编号"`
	GoNodeEnvironment string            `json:"goNodeEnvironment,omitempty" label:"节点归属目标" desc:"Go Agent 节点登记的部署目标环境"`
	GoNodeOnline      bool              `json:"goNodeOnline" label:"Go Agent 在线状态" desc:"Go Agent 节点最近两分钟内是否有有效心跳"`
	SaltMasterID      int64             `json:"saltMasterId,omitempty" label:"Salt 主控编号" desc:"关联的 Salt Master 标识"`
	SaltMinionID      string            `json:"saltMinionId,omitempty" label:"Salt Minion 标识" desc:"关联的 Salt Minion 名称"`
	EnterpriseID      string            `json:"enterpriseId,omitempty" label:"企业编号" desc:"基础数据中的所属企业标识"`
	RegionID          string            `json:"regionId,omitempty" label:"区域编号" desc:"基础数据中的所属区域标识"`
	RegionCode        string            `json:"regionCode,omitempty" label:"区域编码" desc:"所属区域编码"`
	RegionName        string            `json:"regionName,omitempty" label:"区域名称" desc:"所属区域展示名称"`
	SecurityZoneID    string            `json:"securityZoneId,omitempty" label:"安全域编号" desc:"基础数据中的所属安全域标识"`
	SecurityZoneName  string            `json:"securityZoneName,omitempty" label:"安全域名称" desc:"所属安全域展示名称"`
	TopologyNodeID    string            `json:"topologyNodeId,omitempty" label:"业务节点编号" desc:"主机挂在业务拓扑的哪个节点上，对应不到节点时为空"`
	TopologyNodeName  string            `json:"topologyNodeName,omitempty" label:"业务节点名称" desc:"业务拓扑节点的当前名称"`
	BusinessGroup     string            `json:"businessGroup,omitempty" label:"业务节点" desc:"业务节点名称；对应不到节点时是登记时写的文字"`
	TopologyNode      string            `json:"topologyNode,omitempty" label:"拓扑节点" desc:"兼容字段，主机上存的业务节点标识原文"`
	Description       string            `json:"description,omitempty" label:"说明" desc:"主机用途或备注"`
	Labels            map[string]string `json:"labels,omitempty" label:"标签" desc:"自定义键值标签"`
	OSInfo            string            `json:"osInfo,omitempty" label:"系统版本" desc:"采集到的操作系统版本信息"`
	Arch              string            `json:"arch,omitempty" label:"架构" desc:"主机 CPU 架构"`
	CPU               int64             `json:"cpu,omitempty" label:"CPU 核数" desc:"采集到的逻辑 CPU 核数"`
	MemoryBytes       int64             `json:"memoryBytes,omitempty" label:"内存字节数" desc:"采集到的物理内存总容量（字节）"`
	DiskBytes         int64             `json:"diskBytes,omitempty" label:"磁盘字节数" desc:"采集到的磁盘总容量（字节）"`
	Disks             []HostDisk        `json:"disks,omitempty" label:"磁盘分区" desc:"采集到的挂载点，只在主机详情里返回"`
	Interfaces        []HostInterface   `json:"interfaces,omitempty" label:"网卡" desc:"采集到的网卡和地址，只在主机详情里返回"`
	NativeAssetID     string            `json:"nativeAssetId,omitempty" label:"旧资产编号" desc:"兼容迁移前的原生资产编号"`
	ActiveRequest     *HostReqView      `json:"activeRequest,omitempty" label:"当前使用登记" desc:"当前生效中的主机使用登记记录"`
	FieldSources      map[string]any    `json:"fieldSources,omitempty" label:"字段来源" desc:"各字段值的维护来源（采集、手工、规则）"`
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

// facts 是主机以外、要拼到主机上的东西：节点、Salt 绑定、基础数据、业务拓扑和使用登记。
// 读一次给一批主机用。任何一样读不出来都算失败，不把读不到当成没有。
type facts struct {
	nodes    nodeIndex
	salt     map[string]saltBinding
	hasSalt  bool // 没有绑定表的旧库沿用主机上记的绑定
	master   catalog.MasterData
	topology topology.Directory
	usage    map[string]*HostReqView
}

type liveNode struct {
	id, env         string
	online, retired bool
}

type nodeIndex struct {
	byID, byAsset map[string]liveNode
	byNameIP      map[[2]string]liveNode
}

type saltBinding struct {
	master int64
	minion string
}

func loadFacts(ctx context.Context, q catalog.Reader, env, app string) (f facts, err error) {
	if f.nodes, err = loadNodes(ctx, q, env); err != nil {
		return f, err
	}
	if f.salt, f.hasSalt, err = loadSaltBindings(ctx, q, app); err != nil {
		return f, err
	}
	if f.master, err = catalog.LoadMasterData(ctx, q, app); err != nil {
		return f, err
	}
	if f.topology, err = topology.Load(ctx, q, env, app); err != nil {
		return f, err
	}
	f.usage, err = loadOpenUsage(ctx, q, env)
	return f, err
}

// 同一台主机能对上多个节点时，在用的排在后面，盖过已退役的。
func loadNodes(ctx context.Context, q catalog.Reader, env string) (nodeIndex, error) {
	index := nodeIndex{byID: map[string]liveNode{}, byAsset: map[string]liveNode{}, byNameIP: map[[2]string]liveNode{}}
	rows, err := q.QueryContext(ctx, `SELECT id,name,coalesce(address,''),environment,coalesce(host_asset_id,''),
 coalesce(disabled_at IS NULL AND retired_at IS NULL AND last_seen >= statement_timestamp() - `+agentproto.OnlineWindowSQL+`,false),
 retired_at IS NOT NULL
 FROM node_agents WHERE project_id=$1 ORDER BY (retired_at IS NULL),id`, env)
	if err != nil {
		return index, err
	}
	defer rows.Close()
	for rows.Next() {
		var node liveNode
		var name, address, asset string
		if err = rows.Scan(&node.id, &name, &address, &node.env, &asset, &node.online, &node.retired); err != nil {
			return index, err
		}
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

func loadSaltBindings(ctx context.Context, q catalog.Reader, app string) (map[string]saltBinding, bool, error) {
	const table = "node_salt_minion_bindings"
	if ok, err := catalog.TableExists(ctx, q, table); err != nil || !ok {
		return nil, false, err
	}
	rows, err := q.QueryContext(ctx, `SELECT asset_id,master_id,minion_id FROM `+table+` WHERE app_id=$1`, app)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	out := map[string]saltBinding{}
	for rows.Next() {
		var asset string
		var binding saltBinding
		if err = rows.Scan(&asset, &binding.master, &binding.minion); err != nil {
			return nil, false, err
		}
		out[asset] = binding
	}
	return out, true, rows.Err()
}

func (f facts) view(host catalog.Doc) HostAssetView {
	id := host.Str("id")
	v := HostAssetView{
		ID: id, HostName: host.Str("host_name"), Address: host.Str("host_innerip"),
		LifecycleStatus: catalog.NormalizeHostLifecycle(host.Str("lifecycle_status")),
		RetiredAt:       host.Str("retired_at"), RetireReason: host.Str("retire_reason"),
		Revision: hostRevision(host), ChannelType: catalog.HostChannelNone,
		GoNodeID: host.Str("go_node_id"), GoNodeEnvironment: host.Str("go_node_environment"),
		SaltMasterID: catalog.HostInt64(host["salt_master_id"]), SaltMinionID: host.Str("salt_minion_id"),
		EnterpriseID: host.Str("enterprise_id"),
		RegionID:     host.Str("region_id"), RegionCode: host.Str("region_code"), RegionName: host.Str("region_name"),
		SecurityZoneID:   cmp.Or(host.Str("security_area_id"), host.Str("group_id"), host.Str("security_area")),
		SecurityZoneName: host.Str("group_name"),
		BusinessGroup:    host.Str("business_group"), TopologyNode: host.Str("topology_node"),
		Description: host.Str("description"), Labels: hostLabels(host),
		OSInfo: host.Str("os_info"), Arch: host.Str("uname"),
		CPU: catalog.HostInt64(host["cpu"]), MemoryBytes: catalog.HostInt64(host["memory_size"]), DiskBytes: catalog.HostInt64(host["disk_size"]),
		NativeAssetID: host.Str("native_asset_id"),
	}
	v.FieldSources, _ = host[catalog.FieldSourcesKey].(map[string]any)
	if v.RetiredAt != "" {
		v.LifecycleStatus = catalog.HostLifecycleRetired
	}
	if node, ok := f.nodes.of(host); ok {
		v.GoNodeID, v.GoNodeEnvironment, v.GoNodeOnline = node.id, node.env, node.online
		if node.retired {
			v.LifecycleStatus = catalog.HostLifecycleRetired
		}
	}
	if f.hasSalt {
		v.SaltMasterID, v.SaltMinionID = f.salt[id].master, f.salt[id].minion
	}
	switch {
	case v.GoNodeID != "":
		v.ChannelType = catalog.HostChannelAgent
	case v.SaltMasterID > 0 && v.SaltMinionID != "":
		v.ChannelType = catalog.HostChannelSalt
	}
	if zone := f.master.Find(catalog.LevelZone, v.SecurityZoneID); zone != nil {
		v.SecurityZoneID, v.SecurityZoneName = zone.SourceID, zone.SourceName
		v.RegionID = cmp.Or(v.RegionID, zone.RegionID)
		v.EnterpriseID = cmp.Or(v.EnterpriseID, zone.EnterpriseID)
	}
	if region := f.master.Find(catalog.LevelRegion, cmp.Or(v.RegionID, v.RegionCode)); region != nil {
		v.RegionID, v.RegionName = region.SourceID, region.SourceName
		v.RegionCode = cmp.Or(v.RegionCode, region.Code)
		v.EnterpriseID = cmp.Or(v.EnterpriseID, region.EnterpriseID)
	}
	if node, ok := f.topology.Of(host); ok {
		v.TopologyNodeID, v.TopologyNodeName = node.ID, node.Name
		v.BusinessGroup = cmp.Or(v.BusinessGroup, node.Name)
	}
	v.ActiveRequest = f.usage[id]
	if v.ActiveRequest == nil && v.NativeAssetID != "" {
		v.ActiveRequest = f.usage[v.NativeAssetID]
	}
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

// All 返回一个环境的全部主机，含已退役的，最近改过的在前。别的业务要看主机也用它，
// 不自己读一遍再判断在线、退役和归属。
func All(ctx context.Context, q catalog.Reader, env, app string) ([]HostAssetView, error) {
	p := catalog.Where(catalog.HostKind)
	p.Match("appid", app)
	hosts, err := catalog.All(ctx, q, p, "(payload->>'last_updated_date') DESC NULLS LAST, seq")
	if err != nil || len(hosts) == 0 {
		return []HostAssetView{}, err
	}
	f, err := loadFacts(ctx, q, env, app)
	if err != nil {
		return nil, err
	}
	views := make([]HostAssetView, len(hosts))
	for i, host := range hosts {
		views[i] = f.view(host)
	}
	return views, nil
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
	views, err := All(r.Context(), scope.DB, scope.Env, scope.App)
	if err != nil {
		httpx.InternalError(w, err)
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
	host, err := HostRecord(r.Context(), scope.DB, scope.App, r.PathValue("hostId"))
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if host == nil {
		httpx.Fail(w, http.StatusNotFound, missingHost)
		return
	}
	respond(w, r, scope, http.StatusOK, host)
}

// respond 用一台主机的最新样子做响应。
func respond(w http.ResponseWriter, r *http.Request, scope catalog.Scope, status int, host catalog.Doc) {
	f, err := loadFacts(r.Context(), scope.DB, scope.Env, scope.App)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, status, f.detail(host))
}
