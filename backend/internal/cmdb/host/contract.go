package host

import (
	"hiops/internal/cmdb/catalog"
	"hiops/internal/httpx"
	"hiops/internal/openapi"
)

// CreateHostRequest is the request payload for POST /environments/{environment}/hosts (P5-24 G01/G05).
type CreateHostRequest struct {
	HostName        string            `json:"hostName" label:"主机名" desc:"环境内唯一主机名，仅支持字母、数字、点、下划线和短横线，长度 1 至 32 个字符" required:"true" minLength:"1" maxLength:"32" pattern:"^[A-Za-z0-9_.-]+$"`
	Address         string            `json:"address" label:"IP 地址" desc:"有效的 IPv4 或 IPv6 地址，在当前环境内唯一" required:"true" minLength:"1" maxLength:"64"`
	LifecycleStatus string            `json:"lifecycleStatus,omitempty" label:"生命周期" desc:"初始生命周期状态，省略时默认 active；新建主机仅支持 planned、active、maintenance" enum:"planned,active,maintenance"`
	RegionID        string            `json:"regionId,omitempty" label:"区域" desc:"基础数据中的区域标识或编码；省略时按区域规则自动归类" maxLength:"128"`
	SecurityZoneID  string            `json:"securityZoneId,omitempty" label:"安全域" desc:"基础数据中的安全域标识或编码" maxLength:"128"`
	BusinessGroup   string            `json:"businessGroup,omitempty" label:"业务节点" desc:"所属业务节点的编号；兼容节点名称，名称对应不到唯一节点时按文字保存" maxLength:"128"`
	Description     string            `json:"description,omitempty" label:"说明" desc:"主机用途或备注说明，长度不超过 500 个字符" maxLength:"500"`
	Labels          map[string]string `json:"labels,omitempty" label:"标签" desc:"可选自定义键值标签（键值均为字符串，最多 64 项）"`
}

// UpdateHostRequest 修改一台主机。没写的字段不动；写空串是清空。
type UpdateHostRequest struct {
	Revision       int                `json:"revision" label:"当前主机修订" desc:"提交前读取的主机修订号，过期返回冲突" required:"true" minimum:"1"`
	HostName       *string            `json:"hostName,omitempty" label:"主机名" desc:"接入了 hiops-agent 的主机不能改" minLength:"1" maxLength:"32" pattern:"^[A-Za-z0-9_.-]+$"`
	Address        *string            `json:"address,omitempty" label:"IP 地址" desc:"接入了 hiops-agent 的主机不能改" minLength:"1" maxLength:"64"`
	RegionID       *string            `json:"regionId,omitempty" label:"区域" desc:"清空后按区域规则自动归类" maxLength:"128"`
	SecurityZoneID *string            `json:"securityZoneId,omitempty" label:"安全域" desc:"清空后按区域规则自动归类" maxLength:"128"`
	TopologyNodeID *string            `json:"topologyNodeId,omitempty" label:"业务节点" desc:"业务拓扑节点编号，清空后从业务拓扑里拿下来" maxLength:"128"`
	Description    *string            `json:"description,omitempty" label:"说明" maxLength:"500"`
	Labels         *map[string]string `json:"labels,omitempty" label:"标签" desc:"整组替换"`
}

// AssignHostsRequest 把一批主机放到同一个业务节点、区域或安全域。没写的字段不动；写空串是清空。
type AssignHostsRequest struct {
	IDs            []string `json:"ids" label:"主机编号" desc:"1 至 100 个，不能重复；有一台不能改时整批都不改" required:"true"`
	RegionID       *string  `json:"regionId,omitempty" label:"区域" desc:"清空后按区域规则自动归类" maxLength:"128"`
	SecurityZoneID *string  `json:"securityZoneId,omitempty" label:"安全域" desc:"清空后按区域规则自动归类" maxLength:"128"`
	TopologyNodeID *string  `json:"topologyNodeId,omitempty" label:"业务节点" desc:"业务拓扑节点编号，清空后从业务拓扑里拿下来" maxLength:"128"`
}

// HostsLifecycleRequest 把一批主机改成同一个生命周期状态。
type HostsLifecycleRequest struct {
	IDs    []string `json:"ids" label:"主机编号" desc:"1 至 100 个，不能重复；有一台不能变时整批都不变" required:"true"`
	Status string   `json:"status" label:"生命周期状态" desc:"目标生命周期状态，已退役主机改回其他状态就是恢复" required:"true" enum:"planned,active,maintenance,retired"`
	Reason string   `json:"reason,omitempty" label:"变更原因" desc:"变更依据选填，记入审计，不超过 2400 字节且不能含空字符" maxLength:"2400"`
}

// HostBatchResult 是一次批量改动的结果。
type HostBatchResult struct {
	Changed int      `json:"changed" label:"改动台数" desc:"内容真的变了的主机数量，本来就是目标状态的不算"`
	IDs     []string `json:"ids" label:"主机编号" desc:"请求里的主机编号，顺序不变"`
}

// UpdateHostLifecycleRequest is the request payload for PUT /environments/{environment}/hosts/{hostId}/lifecycle (P5-24 G01/G05).
type UpdateHostLifecycleRequest struct {
	Revision int    `json:"revision,omitempty" label:"当前主机修订" desc:"提交前读取的主机修订号，过期返回冲突。兼容旧请求省略。" minimum:"1"`
	Status   string `json:"status" label:"生命周期状态" desc:"目标生命周期状态，可选 planned、active、maintenance、retired；已退役主机可改回其他状态恢复" required:"true" enum:"planned,active,maintenance,retired"`
	Reason   string `json:"reason,omitempty" label:"变更原因" desc:"变更依据选填，记入审计，不超过 2400 字节且不能含空字符" maxLength:"2400"`
}

// DeleteHostsRequest is the request payload for POST /environments/{environment}/hosts/batch-delete (P6-09).
type DeleteHostsRequest struct {
	IDs []string `json:"ids" label:"主机编号" desc:"要删除的主机编号，1 至 100 个，不能重复；有一台不能删时整批都不删" required:"true"`
}

// DeleteHostsResult is the response of POST /environments/{environment}/hosts/batch-delete (P6-09).
type DeleteHostsResult struct {
	Deleted int      `json:"deleted" label:"删除台数" desc:"本次标记删除的主机数量"`
	IDs     []string `json:"ids" label:"主机编号" desc:"已标记删除的主机编号，顺序同请求"`
}

// CreateHostUsageRequest is the request payload for POST /environments/{environment}/hosts/{hostId}/requests (P5-24 G01/G05).
type CreateHostUsageRequest struct {
	User      string `json:"user,omitempty" label:"使用人" desc:"实际使用人姓名或账号标识（可选，默认记录当前操作人）" maxLength:"128"`
	Purpose   string `json:"purpose,omitempty" label:"使用用途" desc:"主机使用用途说明，与 reason 至少填写一项，不超过 2400 字节且不能含空字符" maxLength:"2400"`
	ExpiresAt string `json:"expiresAt,omitempty" label:"预计到期时间" desc:"可选预计归还或使用到期时间说明" maxLength:"64"`
	Reason    string `json:"reason,omitempty" label:"使用依据" desc:"兼容字段；当 purpose 留空时作为使用用途与审计依据" maxLength:"2400"`
}

// ReturnHostUsageRequest is the optional request payload for POST /environments/{environment}/hosts/{hostId}/requests/{requestId}/return (P5-24 G01/G05).
type ReturnHostUsageRequest struct {
	Reason string `json:"reason,omitempty" label:"归还原因" desc:"归还主机说明（可选；可省略请求体或传空对象，留空时默认记录“归还主机使用登记”，不超过 2400 字节）" maxLength:"2400"`
}

func init() {
	const base = "/environments/{environment}/hosts"
	c := catalog.NewContract("cmdb_host_manage_v1", CreateHostRequest{}, UpdateHostRequest{}, AssignHostsRequest{}, HostsLifecycleRequest{},
		HostBatchResult{}, UpdateHostLifecycleRequest{}, CreateHostUsageRequest{}, ReturnHostUsageRequest{}, HostAssetView{},
		DeleteHostsRequest{}, DeleteHostsResult{}, HostListResult{}, HostUsageList{})
	retryKey := []map[string]any{{"name": httpx.IdempotencyKeyHeader, "in": "header", "required": false,
		"description": "同一用户对同一路径带同键同正文重试时返回原成功结果，换正文返回冲突。旧调用可省略。",
		"schema":      map[string]any{"type": "string", "minLength": 1, "maxLength": 128}}}
	c.Ops["POST "+base] = openapi.OperationOverride{
		SuccessStatus: "201", RequestSchema: "CreateHostRequest", ResponseSchema: "HostAssetView",
		Description: "在当前环境登记主机资产；未指定区域时按区域规则自动归类，新建主机仅支持 planned、active 或 maintenance 状态。",
	}
	c.Ops["PUT "+base+"/{hostId}"] = openapi.OperationOverride{
		RequestSchema: "UpdateHostRequest", ResponseSchema: "HostAssetView",
		Description: "修改主机资产。没写的字段不动，写空串是清空；区域、安全域清空后按区域规则重新归类。手工填的归属之后不会被采集和规则改掉。接入了 hiops-agent、或者写进了部署规划的主机不能改主机名，前者也不能改 IP。",
	}
	c.Ops["POST "+base+"/batch-assign"] = openapi.OperationOverride{
		RequestSchema: "AssignHostsRequest", ResponseSchema: "HostBatchResult",
		Description: "把一批主机（1 至 100 台）放到同一个业务节点、区域或安全域，至少写一项。有主机不存在或已退役时整批都不改。",
	}
	c.Ops["POST "+base+"/batch-lifecycle"] = openapi.OperationOverride{
		RequestSchema: "HostsLifecycleRequest", ResponseSchema: "HostBatchResult",
		Description: "把一批主机（1 至 100 台）改成同一个生命周期状态。检查和单台变更一样，有一台不能变时整批都不变（409，写明主机和原因）。",
	}
	c.Ops["POST "+base+"/batch-delete"] = openapi.OperationOverride{
		RequestSchema: "DeleteHostsRequest", ResponseSchema: "DeleteHostsResult",
		Description: "标记删除一批主机（1 至 100 台）：主机从列表、业务树和执行目标里移除，数据保留，名称和地址可以再登记；绑定的 hiops-agent 节点一起标记退役。有未结束的使用登记或在途作业的主机不能删，一台不能删时整批都不删（409，写明主机和原因）；有主机不存在或已删除时 404。",
	}
	c.Ops["PUT "+base+"/{hostId}/lifecycle"] = openapi.OperationOverride{
		RequestSchema: "UpdateHostLifecycleRequest", ResponseSchema: "HostAssetView",
		Description: "变更主机生命周期状态（planned、active、maintenance、retired）；退役原因选填，须无未归还使用登记或在途任务；退役主机可改回其他状态恢复使用（同名或同地址已有在用主机时不能恢复）。",
	}
	c.Ops["POST "+base+"/{hostId}/requests"] = openapi.OperationOverride{
		QueryParameters: retryKey, SuccessStatus: "201", RequestSchema: "CreateHostUsageRequest", ResponseSchema: "HostReqView",
		Description: "直接登记主机使用并即时生效为 assigned（无审批环节），已退役主机不可登记使用。",
	}
	c.Ops["POST "+base+"/{hostId}/requests/{requestId}/return"] = openapi.OperationOverride{
		QueryParameters: retryKey, RequestSchema: "ReturnHostUsageRequest", RequestBodyOptional: true, ResponseSchema: "HostReqView",
		Description: "归还当前主机指定的使用登记记录（状态由 assigned 转为 returned 并记审计）；请求体可选，省略或留空 reason 时记录默认归还说明。",
	}
	c.Sheets("/hosts", "主机资产")
	c.Register()
}
