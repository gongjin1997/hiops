package host

import (
	"fmt"
	"maps"
	"net"
	"regexp"
	"slices"
	"strings"

	"hiops/internal/httpx"
)

const (
	maxBatch      = 100
	maxLabels     = 64
	maxLabelValue = 256
)

// CreateHostRequest 是登记一台主机。
type CreateHostRequest struct {
	HostName        string            `json:"hostName" label:"主机名" required:"true" maxLength:"32" desc:"字母、数字、点、下划线和短横线。在用的主机不能重名。"`
	Address         string            `json:"address" label:"IP 地址" required:"true"`
	LifecycleStatus string            `json:"lifecycleStatus" label:"生命周期" required:"true" enum:"planned,active,maintenance"`
	RegionID        string            `json:"regionId" label:"区域编号" desc:"不填时按区域规则归类"`
	SecurityZoneID  string            `json:"securityZoneId" label:"安全域编号" desc:"只填安全域时，区域跟着安全域走"`
	TopologyNodeID  string            `json:"topologyNodeId" label:"业务节点编号"`
	Description     string            `json:"description" label:"说明" maxLength:"500"`
	Labels          map[string]string `json:"labels" label:"标签" desc:"最多 64 项"`
}

// UpdateHostRequest 是对一台主机的改动。没写的不动，空字符串是清空；labels 整组替换。
type UpdateHostRequest struct {
	Revision       int               `json:"revision" label:"修订号" required:"true" desc:"读到的修订号，过期返回冲突"`
	HostName       *string           `json:"hostName" label:"主机名" maxLength:"32" desc:"接入了 hiops-agent 或者写进了部署规划就不能改"`
	Address        *string           `json:"address" label:"IP 地址" desc:"接入了 hiops-agent 就不能改"`
	RegionID       *string           `json:"regionId" label:"区域编号" desc:"清空后按区域规则重新归类"`
	SecurityZoneID *string           `json:"securityZoneId" label:"安全域编号" desc:"只填安全域时，区域跟着安全域走"`
	TopologyNodeID *string           `json:"topologyNodeId" label:"业务节点编号" desc:"清空后按区域规则重新归类"`
	Description    *string           `json:"description" label:"说明" maxLength:"500"`
	Labels         map[string]string `json:"labels" label:"标签" desc:"最多 64 项"`
}

// AssignHostsRequest 是批量调整归属。没写的不动，空字符串是清空。
type AssignHostsRequest struct {
	HostsRequest
	RegionID       *string `json:"regionId" label:"区域编号"`
	SecurityZoneID *string `json:"securityZoneId" label:"安全域编号"`
	TopologyNodeID *string `json:"topologyNodeId" label:"业务节点编号"`
}

// HostsLifecycleRequest 是变更一批主机的生命周期。已退役改成别的状态就是恢复。
type HostsLifecycleRequest struct {
	HostsRequest
	Status string `json:"status" label:"改成" required:"true" enum:"planned,active,maintenance,retired"`
	Reason string `json:"reason" label:"原因" desc:"可以不填"`
}

// HostRevision 是确认操作时看到的主机和修订。
type HostRevision struct {
	ID       string `json:"id" label:"主机编号" required:"true"`
	Revision int    `json:"revision" label:"修订号" required:"true" minimum:"1"`
}

type HostsRequest struct {
	Hosts []HostRevision `json:"hosts" label:"所选主机" required:"true" desc:"最多 100 台，任一修订有变化则整批取消"`
}

// HostBatchResult 是批量操作的结果。
type HostBatchResult struct {
	Changed int `json:"changed" label:"变了的主机数" desc:"本来就是这样的不算"`
}

// patch 是对一台主机的改动，nil 的不动，空串是清空。
type patch struct {
	name, address, description *string
	region, zone, node         *string
	labels                     map[string]string
}

func (r CreateHostRequest) patch() patch {
	return patch{&r.HostName, &r.Address, &r.Description, &r.RegionID, &r.SecurityZoneID, &r.TopologyNodeID, r.Labels}
}

func (r UpdateHostRequest) patch() patch {
	return patch{r.HostName, r.Address, r.Description, r.RegionID, r.SecurityZoneID, r.TopologyNodeID, r.Labels}
}

func (r AssignHostsRequest) patch() patch {
	return patch{region: r.RegionID, zone: r.SecurityZoneID, node: r.TopologyNodeID}
}

func (p patch) empty() bool {
	return p.labels == nil && !slices.ContainsFunc([]*string{p.name, p.address, p.description, p.region, p.zone, p.node}, func(text *string) bool { return text != nil })
}

var hostName = regexp.MustCompile(`^[A-Za-z0-9._-]*$`)

// 与节点登记一致。IPv6 的全写、缩写、大小写及 IPv4 映射地址只算一个地址。
func canonicalIP(value string) string {
	if ip := net.ParseIP(strings.TrimSpace(value)); ip != nil {
		return ip.String()
	}
	return ""
}

// check 检查并整理写了的内容，所有字段的问题一次报全。归属存不存在到 place 里查。
func (p *patch) check(fields *httpx.FieldErrors) {
	if p.name != nil {
		*p.name = fields.Name("hostName", "主机名", *p.name, 32)
		if !hostName.MatchString(*p.name) {
			fields.Add("hostName", "主机名只能由字母、数字、点、下划线和短横线组成")
		}
	}
	if p.address != nil {
		if strings.TrimSpace(*p.address) == "" {
			fields.Add("address", "请填写 IP 地址")
		} else if *p.address = canonicalIP(*p.address); *p.address == "" {
			fields.Add("address", "请输入有效的 IP 地址")
		}
	}
	if p.description != nil {
		*p.description = fields.Note("description", "说明", *p.description, 500)
	}
	for _, ref := range []*string{p.region, p.zone, p.node} {
		if ref != nil {
			*ref = strings.TrimSpace(*ref)
		}
	}
	if len(p.labels) > maxLabels {
		fields.Add("labels", fmt.Sprintf("标签最多 %d 项", maxLabels))
	}
	for _, key := range slices.Sorted(maps.Keys(p.labels)) {
		if fields.Name("labels", "标签名", key, 64) != key {
			fields.Add("labels", "标签名“"+key+"”首尾不能有空格")
		}
		if value := p.labels[key]; len(value) > maxLabelValue || strings.ContainsRune(value, 0) {
			fields.Add("labels", fmt.Sprintf("标签“%s”的值不能超过 %d 字节，也不能含空字符", key, maxLabelValue))
		}
	}
}

func (in HostsRequest) check(fields *httpx.FieldErrors, verb string) {
	if len(in.Hosts) == 0 {
		fields.Add("hosts", "请选择要"+verb+"的主机")
		return
	}
	if len(in.Hosts) > maxBatch {
		fields.Add("hosts", fmt.Sprintf("一次最多%s %d 台主机", verb, maxBatch))
		return
	}
	seen := make(map[string]bool, len(in.Hosts))
	for _, h := range in.Hosts {
		if strings.TrimSpace(h.ID) == "" || strings.IndexByte(h.ID, 0) >= 0 || h.Revision < 1 {
			fields.Add("hosts", "请选择有效的主机并提供修订号")
			return
		}
		if seen[h.ID] {
			fields.Add("hosts", "同一台主机选了两次")
			return
		}
		seen[h.ID] = true
	}
}
