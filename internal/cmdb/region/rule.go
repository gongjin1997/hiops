// Package region 按网段、主机名和标签把主机归到区域、安全域和业务节点。
package region

import (
	"context"
	"encoding/json"
	"time"

	"hiops/internal/cmdb/catalog"
)

// Schema defines the cmdb_region_rules table for automated host classification (方案 5.2).
const Schema = `
CREATE TABLE IF NOT EXISTS cmdb_region_rules(
 id text PRIMARY KEY,
 project_id text NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
 name text NOT NULL,
 priority int NOT NULL DEFAULT 100 CHECK(priority BETWEEN 1 AND 100000),
 enabled boolean NOT NULL DEFAULT true,
 cidrs jsonb NOT NULL DEFAULT '[]'::jsonb,
 hostname_patterns jsonb NOT NULL DEFAULT '[]'::jsonb,
 labels jsonb NOT NULL DEFAULT '{}'::jsonb,
 target_region text NOT NULL DEFAULT '',
 target_security_zone text NOT NULL DEFAULT '',
 target_topology_node text NOT NULL DEFAULT '',
 description text NOT NULL DEFAULT '',
 created_by text NOT NULL DEFAULT '',
 created_at timestamptz NOT NULL DEFAULT now(),
 updated_by text NOT NULL DEFAULT '',
 updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS cmdb_region_rules_project_order ON cmdb_region_rules(project_id, enabled, priority ASC, created_at ASC, id ASC);
`

// RegionRuleInput is the request payload for creating or updating an environment region classification rule (P5-24 G01/G05).
type RegionRuleInput struct {
	ID                 string            `json:"id,omitempty" label:"规则编号" desc:"可选规则编号；新建时省略、为 null 或为空串由服务端自动生成（不超过 128 个字符，不含换行或空字符，不可仅为空白），更新时以路径参数 {ruleId} 为准" maxLength:"128"`
	Name               string            `json:"name" label:"规则名称" desc:"区域自动归类规则名称，去首尾空白后不能为空，长度不超过 128 个字符，不含空字符" required:"true" minLength:"1" maxLength:"128"`
	Priority           int               `json:"priority,omitempty" label:"优先级" desc:"匹配优先级（数值越小越优先），有效范围 1 至 100000；省略、为 null 或为 0 时默认 100" minimum:"0" maximum:"100000"`
	Enabled            *bool             `json:"enabled,omitempty" label:"启用状态" desc:"是否启用该区域自动归类规则；省略或为 null 时默认 true"`
	CIDRs              []string          `json:"cidrs,omitempty" label:"网段 CIDR 列表" desc:"匹配主机的 IPv4/IPv6 网段 CIDR 列表，最多 64 条非空项，保存时归一化为规范网段前缀；与主机名通配符、标签条件至少配置一项"`
	HostnamePatterns   []string          `json:"hostnamePatterns,omitempty" label:"主机名通配符列表" desc:"匹配主机名的通配符列表（支持 * 与 ?），最多 64 条非空项，单条去首尾空白后 UTF-8 不超过 255 字节且不含换行或空字符"`
	Labels             map[string]string `json:"labels,omitempty" label:"标签条件" desc:"匹配主机标签的键值条件，最多 32 项，键值去首尾空白后均非空且不含换行或空字符，键 UTF-8 不超过 64 字节、值 UTF-8 不超过 255 字节"`
	TargetRegion       string            `json:"targetRegion,omitempty" label:"目标区域" desc:"命中后归属的目标区域标识（不含换行或空字符；环境启用基础数据时须匹配现有区域并归一化为标准 sourceId）；与目标安全域、目标业务拓扑节点至少配置一项"`
	TargetSecurityZone string            `json:"targetSecurityZone,omitempty" label:"目标安全域" desc:"命中后归属的目标安全域标识（不含换行或空字符；环境启用基础数据时须匹配现有安全域并归一化为标准 sourceId）"`
	TargetTopologyNode string            `json:"targetTopologyNode,omitempty" label:"目标业务拓扑节点" desc:"命中后归属的目标业务拓扑节点标识（不含换行或空字符）"`
	Description        string            `json:"description,omitempty" label:"规则说明" desc:"规则用途或备注说明，长度不超过 500 个字符，不含空字符" maxLength:"500"`
}

// RegionRule describes an ordered host classification rule (conditions -> region, security zone, topology node).
type RegionRule struct {
	ID                 string            `json:"id" label:"规则编号" desc:"区域自动归类规则唯一编号" required:"true"`
	ProjectID          string            `json:"projectId" label:"环境编号" desc:"所属环境标识" required:"true"`
	Name               string            `json:"name" label:"规则名称" desc:"区域自动归类规则名称" required:"true" minLength:"1" maxLength:"128"`
	Priority           int               `json:"priority" label:"优先级" desc:"匹配优先级（数值越小越优先），范围 1 至 100000" required:"true" minimum:"1" maximum:"100000"`
	Enabled            *bool             `json:"enabled,omitempty" label:"启用状态" desc:"是否启用该区域自动归类规则"`
	CIDRs              []string          `json:"cidrs,omitempty" label:"网段 CIDR 列表" desc:"匹配主机的 IPv4/IPv6 网段 CIDR 列表，最多 64 项"`
	HostnamePatterns   []string          `json:"hostnamePatterns,omitempty" label:"主机名通配符列表" desc:"匹配主机名的通配符列表，单条 UTF-8 不超过 255 字节，最多 64 项"`
	Labels             map[string]string `json:"labels,omitempty" label:"标签条件" desc:"匹配主机标签的键值条件，最多 32 项，键不超过 64 字节、值不超过 255 字节"`
	TargetRegion       string            `json:"targetRegion,omitempty" label:"目标区域" desc:"命中后归属的目标区域标识"`
	TargetSecurityZone string            `json:"targetSecurityZone,omitempty" label:"目标安全域" desc:"命中后归属的目标安全域标识"`
	TargetTopologyNode string            `json:"targetTopologyNode,omitempty" label:"目标业务拓扑节点" desc:"命中后归属的目标业务拓扑节点标识"`
	Description        string            `json:"description,omitempty" label:"规则说明" desc:"规则用途或备注说明，不超过 500 个字符" maxLength:"500"`
	CreatedBy          string            `json:"createdBy,omitempty" label:"创建人" desc:"创建规则的操作者编号"`
	CreatedAt          time.Time         `json:"createdAt" label:"创建时间" desc:"规则创建时间（RFC3339）" required:"true"`
	UpdatedBy          string            `json:"updatedBy,omitempty" label:"更新人" desc:"最近一次修改规则的操作者编号"`
	UpdatedAt          time.Time         `json:"updatedAt" label:"更新时间" desc:"规则最近更新时间（RFC3339）" required:"true"`
}

const columns = `id,project_id,name,priority,enabled,cidrs,hostname_patterns,labels,
 target_region,target_security_zone,target_topology_node,description,created_by,created_at,updated_by,updated_at`

// scan 读一条规则，列的顺序是 columns。
func (r *RegionRule) scan(row interface{ Scan(...any) error }) error {
	var enabled bool
	var cidrs, patterns, labels []byte
	if err := row.Scan(&r.ID, &r.ProjectID, &r.Name, &r.Priority, &enabled, &cidrs, &patterns, &labels,
		&r.TargetRegion, &r.TargetSecurityZone, &r.TargetTopologyNode, &r.Description,
		&r.CreatedBy, &r.CreatedAt, &r.UpdatedBy, &r.UpdatedAt); err != nil {
		return err
	}
	r.Enabled, r.CIDRs, r.HostnamePatterns, r.Labels = &enabled, []string{}, []string{}, map[string]string{}
	for _, part := range []struct {
		raw []byte
		dst any
	}{{cidrs, &r.CIDRs}, {patterns, &r.HostnamePatterns}, {labels, &r.Labels}} {
		if err := json.Unmarshal(part.raw, part.dst); err != nil {
			return err
		}
	}
	return nil
}

// Rules 按匹配顺序读出一个环境的规则：优先级小的在前，相同时先建的在前。
func Rules(ctx context.Context, q catalog.Reader, env string, enabledOnly bool) ([]RegionRule, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+columns+` FROM cmdb_region_rules
 WHERE project_id=$1 AND (enabled OR NOT $2) ORDER BY priority,created_at,id`, env, enabledOnly)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RegionRule{}
	for rows.Next() {
		var rule RegionRule
		if err = rule.scan(rows); err != nil {
			return nil, err
		}
		out = append(out, rule)
	}
	return out, rows.Err()
}
