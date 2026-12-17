package catalog

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/lib/pq"

	"hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/openapi"
	"hiops/internal/store"
)

const (
	maxRegionRuleBodyBytes  = 2 << 20
	maxRegionRuleInt32      = 2147483647
	minRegionRuleInt32      = -2147483648
	maxRegionRuleIDRunes    = 128
	maxRegionRuleNameRunes  = 128
	maxRegionRuleDescRunes  = 500
	maxRegionRulePriority   = 100000
	maxRegionRuleCIDRs      = 64
	maxRegionRulePatterns   = 64
	maxRegionRuleLabels     = 32
	maxRegionRulePatternLen = 255
	maxRegionRuleLabelKey   = 64
	maxRegionRuleLabelVal   = 255
)

var safeRegionRuleFieldName = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,64}$`)

func init() {
	const p = "/environments/{project}/region-rules"
	schemas := map[string]any{}
	openapi.ReflectSchema(RegionRuleInput{}, schemas)
	openapi.ReflectSchema(RegionRule{}, schemas)
	openapi.ReflectSchema(CMDBRegionReclassifyRequest{}, schemas)
	if inSchema, ok := schemas["RegionRuleInput"].(map[string]any); ok {
		if props, ok := inSchema["properties"].(map[string]any); ok {
			for field, baseType := range map[string]string{
				"id":       "string",
				"priority": "integer",
				"enabled":  "boolean",
			} {
				if pm, ok := props[field].(map[string]any); ok {
					pm["type"] = []string{baseType, "null"}
				}
			}
		}
	}
	openapi.RegisterFragment(openapi.Fragment{
		Name:    "cmdb_region_rules_v1",
		Schemas: schemas,
		Operations: map[string]openapi.OperationOverride{
			"POST " + p: {
				SuccessStatus:  "201",
				RequestSchema:  "RegionRuleInput",
				ResponseSchema: "RegionRule",
				Description:    "在当前环境新建主机区域自动归类规则；至少需配置网段 CIDR、主机名通配符或标签条件中的一项，以及目标区域、目标安全域或目标业务拓扑节点中的一项。优先级省略、为 null 或为 0 时默认 100，启用状态省略或为 null 时默认 true。",
			},
			"PUT " + p + "/{ruleId}": {
				SuccessStatus:  "200",
				RequestSchema:  "RegionRuleInput",
				ResponseSchema: "RegionRule",
				Description:    "按路径参数 {ruleId} 更新当前环境已有区域自动归类规则，保留原创建人与创建时间；至少需配置一项匹配条件与一项归类目标。优先级省略、为 null 或为 0 时默认 100，启用状态省略或为 null 时默认 true。",
			},
			"POST " + p + "/reclassify/preview": {
				RequestSchema:       "CMDBRegionReclassifyRequest",
				RequestBodyOptional: true,
			},
			"POST " + p + "/reclassify/apply": {
				RequestSchema:       "CMDBRegionReclassifyRequest",
				RequestBodyOptional: true,
			},
		},
	})
}

// RegionRuleSchema defines the cmdb_region_rules table for automated host classification (方案 5.2).
const RegionRuleSchema = `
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

// HostMatchInput carries host attributes evaluated against RegionRules.
type HostMatchInput struct {
	Hostname  string
	Addresses []string
	Labels    map[string]string
}

// ReclassifyHostDiff describes the dry-run or applied change for one host during reclassification.
type ReclassifyHostDiff struct {
	HostID              string            `json:"hostId"`
	HostName            string            `json:"hostName"`
	Address             string            `json:"address"`
	MatchedRuleID       string            `json:"matchedRuleId,omitempty"`
	MatchedRuleName     string            `json:"matchedRuleName,omitempty"`
	Before              map[string]string `json:"before"`
	After               map[string]string `json:"after"`
	ChangedFields       []string          `json:"changedFields,omitempty"`
	SkippedManualFields []string          `json:"skippedManualFields,omitempty"`
	WillChange          bool              `json:"willChange"`
}

// ReclassifyReport summarizes a region-rule reclassification preview or apply run.
type ReclassifyReport struct {
	Preview      bool                 `json:"preview"`
	TotalHosts   int                  `json:"totalHosts"`
	MatchedHosts int                  `json:"matchedHosts"`
	UpdatedHosts int                  `json:"updatedHosts"`
	Items        []ReclassifyHostDiff `json:"items"`
}

// RegionRuleValidationError marks invalid region rule configuration.
type RegionRuleValidationError struct {
	Message string
}

func (e *RegionRuleValidationError) Error() string { return e.Message }

func regionRuleEnabled(r RegionRule) bool {
	return r.Enabled == nil || *r.Enabled
}

// NormalizeAndValidateRegionRule normalizes and validates a RegionRule definition.
func NormalizeAndValidateRegionRule(rule *RegionRule) error {
	if rule == nil {
		return &RegionRuleValidationError{Message: "区域规则不能为空"}
	}
	rule.Name = strings.TrimSpace(rule.Name)
	if rule.Name == "" || len([]rune(rule.Name)) > 128 {
		return &RegionRuleValidationError{Message: "规则名称不能为空且不能超过 128 个字符"}
	}
	if rule.Priority == 0 {
		rule.Priority = 100
	}
	if rule.Priority < 1 || rule.Priority > 100000 {
		return &RegionRuleValidationError{Message: "规则优先级须在 1 至 100000 之间"}
	}
	if rule.Enabled == nil {
		t := true
		rule.Enabled = &t
	}
	cleanedCIDRs := make([]string, 0, len(rule.CIDRs))
	for _, raw := range rule.CIDRs {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		prefix, err := netip.ParsePrefix(raw)
		if err != nil {
			return &RegionRuleValidationError{Message: fmt.Sprintf("网段 CIDR 格式无效：%s", raw)}
		}
		cleanedCIDRs = append(cleanedCIDRs, prefix.Masked().String())
	}
	if len(cleanedCIDRs) > 64 {
		return &RegionRuleValidationError{Message: "单条规则最多配置 64 个网段 CIDR"}
	}
	rule.CIDRs = cleanedCIDRs

	cleanedPatterns := make([]string, 0, len(rule.HostnamePatterns))
	for _, raw := range rule.HostnamePatterns {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		if len(raw) > 255 || strings.ContainsAny(raw, "\x00\r\n") {
			return &RegionRuleValidationError{Message: "主机名通配符格式无效"}
		}
		cleanedPatterns = append(cleanedPatterns, raw)
	}
	if len(cleanedPatterns) > 64 {
		return &RegionRuleValidationError{Message: "单条规则最多配置 64 个主机名通配符"}
	}
	rule.HostnamePatterns = cleanedPatterns

	cleanedLabels := map[string]string{}
	for k, v := range rule.Labels {
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		if k == "" || v == "" || len(k) > 64 || len(v) > 255 || strings.ContainsAny(k+v, "\x00\r\n") {
			return &RegionRuleValidationError{Message: "规则标签键值对格式无效"}
		}
		cleanedLabels[k] = v
	}
	if len(cleanedLabels) > 32 {
		return &RegionRuleValidationError{Message: "单条规则最多配置 32 个标签条件"}
	}
	rule.Labels = cleanedLabels

	if len(rule.CIDRs) == 0 && len(rule.HostnamePatterns) == 0 && len(rule.Labels) == 0 {
		return &RegionRuleValidationError{Message: "区域规则至少需配置网段 CIDR、主机名通配符或标签中的一项条件"}
	}
	rule.TargetRegion = strings.TrimSpace(rule.TargetRegion)
	rule.TargetSecurityZone = strings.TrimSpace(rule.TargetSecurityZone)
	rule.TargetTopologyNode = strings.TrimSpace(rule.TargetTopologyNode)
	if rule.TargetRegion == "" && rule.TargetSecurityZone == "" && rule.TargetTopologyNode == "" {
		return &RegionRuleValidationError{Message: "区域规则至少需配置目标区域、安全域或业务拓扑节点中的一项"}
	}
	if len([]rune(rule.Description)) > 500 {
		return &RegionRuleValidationError{Message: "规则说明不能超过 500 个字符"}
	}
	return nil
}

// MatchHostnamePattern performs case-insensitive glob matching (* matches any sequence, ? matches any single rune).
func MatchHostnamePattern(pattern, value string) bool {
	p := []rune(strings.ToLower(strings.TrimSpace(pattern)))
	s := []rune(strings.ToLower(strings.TrimSpace(value)))
	pi, si := 0, 0
	starIdx, matchIdx := -1, 0
	for si < len(s) {
		if pi < len(p) && (p[pi] == '?' || p[pi] == s[si]) {
			pi++
			si++
		} else if pi < len(p) && p[pi] == '*' {
			starIdx = pi
			matchIdx = si
			pi++
		} else if starIdx != -1 {
			pi = starIdx + 1
			matchIdx++
			si = matchIdx
		} else {
			return false
		}
	}
	for pi < len(p) && p[pi] == '*' {
		pi++
	}
	return pi == len(p)
}

// MatchRegionRule checks whether one enabled RegionRule matches host.
func MatchRegionRule(rule RegionRule, host HostMatchInput) bool {
	if !regionRuleEnabled(rule) {
		return false
	}
	if len(rule.CIDRs) == 0 && len(rule.HostnamePatterns) == 0 && len(rule.Labels) == 0 {
		return false
	}
	if len(rule.CIDRs) > 0 {
		cidrOK := false
		for _, rawAddr := range host.Addresses {
			addr, err := netip.ParseAddr(strings.TrimSpace(rawAddr))
			if err != nil {
				continue
			}
			addr = addr.Unmap()
			for _, rawPrefix := range rule.CIDRs {
				prefix, err := netip.ParsePrefix(rawPrefix)
				if err == nil && prefix.Contains(addr) {
					cidrOK = true
					break
				}
			}
			if cidrOK {
				break
			}
		}
		if !cidrOK {
			return false
		}
	}
	if len(rule.HostnamePatterns) > 0 {
		hostOK := false
		for _, pat := range rule.HostnamePatterns {
			if MatchHostnamePattern(pat, host.Hostname) {
				hostOK = true
				break
			}
		}
		if !hostOK {
			return false
		}
	}
	if len(rule.Labels) > 0 {
		for k, want := range rule.Labels {
			got, ok := host.Labels[k]
			if !ok || !strings.EqualFold(strings.TrimSpace(got), want) {
				return false
			}
		}
	}
	return true
}

// MatchRegionRules returns the first enabled rule matching host in priority order.
func MatchRegionRules(rules []RegionRule, host HostMatchInput) (*RegionRule, bool) {
	ordered := append([]RegionRule(nil), rules...)
	sort.SliceStable(ordered, func(i, j int) bool {
		if ordered[i].Priority != ordered[j].Priority {
			return ordered[i].Priority < ordered[j].Priority
		}
		if !ordered[i].CreatedAt.Equal(ordered[j].CreatedAt) {
			return ordered[i].CreatedAt.Before(ordered[j].CreatedAt)
		}
		return ordered[i].ID < ordered[j].ID
	})
	for i := range ordered {
		if MatchRegionRule(ordered[i], host) {
			matched := ordered[i]
			return &matched, true
		}
	}
	return nil, false
}

// ExtractHostMatchInput extracts hostname, IP addresses (primary + interfaces), and labels from a host doc.
func ExtractHostMatchInput(host doc) HostMatchInput {
	in := HostMatchInput{
		Hostname: host.Str("host_name"),
		Labels:   map[string]string{},
	}
	seenAddr := map[string]bool{}
	addAddr := func(raw string) {
		raw = strings.TrimSpace(raw)
		if raw != "" && !seenAddr[raw] {
			seenAddr[raw] = true
			in.Addresses = append(in.Addresses, raw)
		}
	}
	addAddr(host.Str("host_innerip"))
	if ifaces, ok := host["interfaces"].([]any); ok {
		for _, item := range ifaces {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if addrs, ok := m["addresses"].([]any); ok {
				for _, a := range addrs {
					if s, ok := a.(string); ok {
						addAddr(s)
					}
				}
			}
		}
	}
	if rawLabels, ok := host["labels"].(map[string]any); ok {
		for k, v := range rawLabels {
			if s, ok := v.(string); ok && strings.TrimSpace(k) != "" {
				in.Labels[strings.TrimSpace(k)] = strings.TrimSpace(s)
			}
		}
	}
	// Also expose common flat host tags if not present in labels.
	for _, key := range []string{"env", "environment", "role", "idc", "cluster", "os_info", "uname"} {
		if _, exists := in.Labels[key]; !exists {
			if val := strings.TrimSpace(host.Str(key)); val != "" {
				in.Labels[key] = val
			}
		}
	}
	return in
}

func regionRulesTableExists(ctx context.Context, q reader) bool {
	var ok bool
	if err := q.QueryRowContext(ctx, `SELECT to_regclass('cmdb_region_rules') IS NOT NULL`).Scan(&ok); err != nil {
		return false
	}
	return ok
}

// ListRegionRulesQuery lists all region rules for project ordered by priority.
func ListRegionRulesQuery(ctx context.Context, q reader, project string, enabledOnly bool) ([]RegionRule, error) {
	if !regionRulesTableExists(ctx, q) {
		return nil, nil
	}
	query := `SELECT id,project_id,name,priority,enabled,cidrs,hostname_patterns,labels,
 target_region,target_security_zone,target_topology_node,description,created_by,created_at,updated_by,updated_at
 FROM cmdb_region_rules WHERE project_id=$1`
	if enabledOnly {
		query += ` AND enabled=true`
	}
	query += ` ORDER BY priority ASC, created_at ASC, id ASC`
	rows, err := q.QueryContext(ctx, query, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RegionRule{}
	for rows.Next() {
		var r RegionRule
		var enabled bool
		var cidrsRaw, patternsRaw, labelsRaw []byte
		if err = rows.Scan(&r.ID, &r.ProjectID, &r.Name, &r.Priority, &enabled, &cidrsRaw, &patternsRaw, &labelsRaw,
			&r.TargetRegion, &r.TargetSecurityZone, &r.TargetTopologyNode, &r.Description,
			&r.CreatedBy, &r.CreatedAt, &r.UpdatedBy, &r.UpdatedAt); err != nil {
			return nil, err
		}
		r.Enabled = &enabled
		_ = json.Unmarshal(cidrsRaw, &r.CIDRs)
		_ = json.Unmarshal(patternsRaw, &r.HostnamePatterns)
		_ = json.Unmarshal(labelsRaw, &r.Labels)
		if r.CIDRs == nil {
			r.CIDRs = []string{}
		}
		if r.HostnamePatterns == nil {
			r.HostnamePatterns = []string{}
		}
		if r.Labels == nil {
			r.Labels = map[string]string{}
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func ruleClassificationFields(rule *RegionRule, host doc) map[string]any {
	if rule == nil {
		return nil
	}
	fields := map[string]any{}
	if rule.TargetRegion != "" {
		fields["region_code"] = rule.TargetRegion
	}
	if rule.TargetSecurityZone != "" {
		fields["security_area"] = rule.TargetSecurityZone
		fields["security_area_code"] = rule.TargetSecurityZone
	}
	if rule.TargetTopologyNode != "" {
		fields["topology_node"] = rule.TargetTopologyNode
		if isEmptyHostValue(host["group_id"]) {
			fields["group_id"] = rule.TargetTopologyNode
		}
	}
	return fields
}

func ruleClassificationFieldsWithMaster(ctx context.Context, q reader, app string, rule *RegionRule, host doc) map[string]any {
	fields := ruleClassificationFields(rule, host)
	if rule == nil || q == nil || !MasterDataTableExists(ctx, q) {
		return fields
	}
	if rule.TargetRegion != "" {
		if reg, err := ResolveMasterDataNode(ctx, q, app, "m_region", rule.TargetRegion); err == nil && reg != nil {
			fields["region_id"] = reg.SourceID
			fields["region_code"] = reg.Code
			fields["region_name"] = reg.SourceName
			if reg.EnterpriseID != "" {
				fields["enterprise_id"] = reg.EnterpriseID
			}
		}
	}
	if rule.TargetSecurityZone != "" {
		if area, err := ResolveMasterDataNode(ctx, q, app, "m_security_area", rule.TargetSecurityZone); err == nil && area != nil {
			fields["security_area_id"] = area.SourceID
			fields["security_area"] = area.SourceID
			fields["security_area_code"] = area.Code
			fields["group_id"] = area.SourceID
			fields["group_name"] = area.SourceName
			if _, hasReg := fields["region_id"]; !hasReg && area.RegionID != "" {
				if reg, err := ResolveMasterDataNode(ctx, q, app, "m_region", area.RegionID); err == nil && reg != nil {
					fields["region_id"] = reg.SourceID
					fields["region_code"] = reg.Code
					fields["region_name"] = reg.SourceName
				}
			}
			if _, hasEnt := fields["enterprise_id"]; !hasEnt && area.EnterpriseID != "" {
				fields["enterprise_id"] = area.EnterpriseID
			}
		}
	}
	return fields
}

// ApplyRegionRulesToHostTx matches enabled region rules for project and applies non-manual target fields to host.
func ApplyRegionRulesToHostTx(ctx context.Context, tx *sql.Tx, project string, host doc, now time.Time) (*RegionRule, bool, []string, error) {
	if project == "" || host == nil {
		return nil, false, nil, nil
	}
	rules, err := ListRegionRulesQuery(ctx, tx, project, true)
	if err != nil || len(rules) == 0 {
		return nil, false, nil, err
	}
	matched, ok := MatchRegionRules(rules, ExtractHostMatchInput(host))
	if !ok {
		return nil, false, nil, nil
	}
	updates := ruleClassificationFieldsWithMaster(ctx, tx, host.Str("appid"), matched, host)
	changed, skipped := MergeCollectedHostFields(host, updates, now)
	if host["_matched_region_rule"] != matched.ID {
		host["_matched_region_rule"] = matched.ID
		changed = true
	}
	return matched, changed, skipped, nil
}

// EvaluateReclassify computes a dry-run diff for hosts against rules without mutating input docs.
func EvaluateReclassify(hosts []doc, rules []RegionRule, includeManual bool) ReclassifyReport {
	report := ReclassifyReport{
		Preview:    true,
		TotalHosts: len(hosts),
		Items:      make([]ReclassifyHostDiff, 0, len(hosts)),
	}
	now := time.Now().UTC()
	for _, original := range hosts {
		clone := cloneHostDoc(original)
		before := map[string]string{
			"region_code":   original.Str("region_code"),
			"security_area": original.Str("security_area"),
			"topology_node": original.Str("topology_node"),
		}
		matched, ok := MatchRegionRules(rules, ExtractHostMatchInput(original))
		diff := ReclassifyHostDiff{
			HostID:   original.Str("id"),
			HostName: original.Str("host_name"),
			Address:  original.Str("host_innerip"),
			Before:   before,
			After:    map[string]string{"region_code": before["region_code"], "security_area": before["security_area"], "topology_node": before["topology_node"]},
		}
		if ok {
			report.MatchedHosts++
			diff.MatchedRuleID = matched.ID
			diff.MatchedRuleName = matched.Name
			targets := ruleClassificationFields(matched, clone)
			for _, field := range []string{"region_code", "security_area", "topology_node"} {
				val, has := targets[field]
				if !has {
					continue
				}
				valStr := fmt.Sprint(val)
				if !includeManual && IsManualHostField(original, field) {
					if valStr != before[field] {
						diff.SkippedManualFields = append(diff.SkippedManualFields, field)
					}
					continue
				}
				diff.After[field] = valStr
				if valStr != before[field] {
					diff.ChangedFields = append(diff.ChangedFields, field)
				}
			}
			// Keep MergeCollectedHostFields semantics consistent.
			_ = now
			diff.WillChange = len(diff.ChangedFields) > 0
			if diff.WillChange {
				report.UpdatedHosts++
			}
		}
		report.Items = append(report.Items, diff)
	}
	return report
}

func cloneHostDoc(src doc) doc {
	raw, _ := json.Marshal(src)
	var out doc
	_ = json.Unmarshal(raw, &out)
	if out == nil {
		out = doc{}
	}
	return out
}

func (s *NativeService) registerRegionRuleRoutes(m *http.ServeMux) {
	const p = "/environments/{project}/region-rules"
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "GET", Pattern: p, Permission: perm.PermCMDBAssetRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "cmdb", Summary: "查询区域自动归类规则列表"}, s.handleListRegionRules)
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{
		Method:     "POST",
		Pattern:    p,
		Permission: perm.PermCMDBRegionWrite,
		Scope:      httpx.ScopeEnvironment,
		EnvParam:   "project",
		Tag:        "cmdb",
		Summary:    "新建区域自动归类规则",
		Request:    RegionRuleInput{},
		Response:   RegionRule{},
	}, s.handleCreateRegionRule)
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{
		Method:     "PUT",
		Pattern:    p + "/{ruleId}",
		Permission: perm.PermCMDBRegionWrite,
		Scope:      httpx.ScopeEnvironment,
		EnvParam:   "project",
		Tag:        "cmdb",
		Summary:    "更新区域自动归类规则",
		Request:    RegionRuleInput{},
		Response:   RegionRule{},
	}, s.handleUpdateRegionRule)
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "DELETE", Pattern: p + "/{ruleId}", Permission: perm.PermCMDBRegionWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "cmdb", Summary: "删除区域自动归类规则"}, s.handleDeleteRegionRule)
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "POST", Pattern: p + "/reclassify/preview", Permission: perm.PermCMDBRegionWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "cmdb", Summary: "预览区域规则批量重分类", Request: CMDBRegionReclassifyRequest{}}, s.handleReclassifyPreview)
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "POST", Pattern: p + "/reclassify/apply", Permission: perm.PermCMDBRegionWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "cmdb", Summary: "应用区域规则批量重分类", Request: CMDBRegionReclassifyRequest{}}, s.handleReclassifyApply)
}

var allowedRegionRuleFields = map[string]bool{
	"id":                 true,
	"name":               true,
	"priority":           true,
	"enabled":            true,
	"cidrs":              true,
	"hostnamePatterns":   true,
	"labels":             true,
	"targetRegion":       true,
	"targetSecurityZone": true,
	"targetTopologyNode": true,
	"description":        true,
}

func isRegionRuleJSONNull(raw json.RawMessage) bool {
	return len(raw) == 0 || bytes.Equal(raw, []byte("null"))
}

func decodeStrictRegionRuleJSONObject(w http.ResponseWriter, r *http.Request) (map[string]json.RawMessage, map[string]bool, bool) {
	if r.Body == nil {
		httpx.Fail(w, http.StatusBadRequest, "请求内容无效")
		return nil, nil, false
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxRegionRuleBodyBytes)
	dec := json.NewDecoder(r.Body)
	var raw json.RawMessage
	if err := dec.Decode(&raw); err != nil {
		httpx.Fail(w, http.StatusBadRequest, "请求内容无效")
		return nil, nil, false
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); err != io.EOF {
		httpx.Fail(w, http.StatusBadRequest, "请求包含额外内容")
		return nil, nil, false
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		httpx.FailField(w, "body", "请求体须为有效的 JSON 对象")
		return nil, nil, false
	}
	objDec := json.NewDecoder(bytes.NewReader(trimmed))
	tok, err := objDec.Token()
	if err != nil {
		httpx.Fail(w, http.StatusBadRequest, "请求内容无效")
		return nil, nil, false
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		httpx.FailField(w, "body", "请求体须为有效的 JSON 对象")
		return nil, nil, false
	}
	fields := make(map[string]json.RawMessage)
	dups := make(map[string]bool)
	for objDec.More() {
		keyTok, err := objDec.Token()
		if err != nil {
			httpx.Fail(w, http.StatusBadRequest, "请求内容无效")
			return nil, nil, false
		}
		key, ok := keyTok.(string)
		if !ok {
			httpx.Fail(w, http.StatusBadRequest, "请求内容无效")
			return nil, nil, false
		}
		var val json.RawMessage
		if err := objDec.Decode(&val); err != nil {
			httpx.Fail(w, http.StatusBadRequest, "请求内容无效")
			return nil, nil, false
		}
		if _, exists := fields[key]; exists {
			dups[key] = true
			continue
		}
		fields[key] = bytes.TrimSpace(val)
	}
	if _, err := objDec.Token(); err != nil {
		httpx.Fail(w, http.StatusBadRequest, "请求内容无效")
		return nil, nil, false
	}
	return fields, dups, true
}

func decodeRegionRuleStringField(raw map[string]json.RawMessage, dups map[string]bool, key, typeMsg string, dst *string, fe *httpx.FieldErrors, skip map[string]bool) bool {
	if dups[key] {
		fe.Add(key, "请求包含重复字段")
		skip[key] = true
		return false
	}
	val, exists := raw[key]
	if !exists || isRegionRuleJSONNull(val) {
		return false
	}
	var s string
	if err := json.Unmarshal(val, &s); err != nil {
		fe.Add(key, typeMsg)
		skip[key] = true
		return false
	}
	*dst = s
	return true
}

func decodeRegionRuleCIDRs(raw map[string]json.RawMessage, dups map[string]bool, fe *httpx.FieldErrors) ([]string, bool) {
	if dups["cidrs"] {
		fe.Add("cidrs", "请求包含重复字段")
		return nil, true
	}
	val, exists := raw["cidrs"]
	if !exists || isRegionRuleJSONNull(val) {
		return []string{}, false
	}
	var items []json.RawMessage
	if err := json.Unmarshal(val, &items); err != nil {
		fe.Add("cidrs", "网段 CIDR 列表须为字符串数组")
		return nil, true
	}
	cleaned := make([]string, 0, len(items))
	hadErr := false
	for i, elem := range items {
		elem = bytes.TrimSpace(elem)
		if isRegionRuleJSONNull(elem) {
			fe.Add(fmt.Sprintf("cidrs[%d]", i), "网段 CIDR 项须为字符串")
			hadErr = true
			continue
		}
		var s string
		if err := json.Unmarshal(elem, &s); err != nil {
			fe.Add(fmt.Sprintf("cidrs[%d]", i), "网段 CIDR 项须为字符串")
			hadErr = true
			continue
		}
		if strings.ContainsAny(s, "\x00\r\n") {
			fe.Add(fmt.Sprintf("cidrs[%d]", i), "网段 CIDR 格式无效")
			hadErr = true
			continue
		}
		trimmed := strings.TrimSpace(s)
		if trimmed == "" {
			continue
		}
		prefix, err := netip.ParsePrefix(trimmed)
		if err != nil {
			fe.Add(fmt.Sprintf("cidrs[%d]", i), "网段 CIDR 格式无效")
			hadErr = true
			continue
		}
		cleaned = append(cleaned, prefix.Masked().String())
	}
	if len(cleaned) > maxRegionRuleCIDRs {
		fe.Add("cidrs", "单条规则最多配置 64 个网段 CIDR")
		hadErr = true
	}
	return cleaned, hadErr
}

func decodeRegionRuleHostnamePatterns(raw map[string]json.RawMessage, dups map[string]bool, fe *httpx.FieldErrors) ([]string, bool) {
	if dups["hostnamePatterns"] {
		fe.Add("hostnamePatterns", "请求包含重复字段")
		return nil, true
	}
	val, exists := raw["hostnamePatterns"]
	if !exists || isRegionRuleJSONNull(val) {
		return []string{}, false
	}
	var items []json.RawMessage
	if err := json.Unmarshal(val, &items); err != nil {
		fe.Add("hostnamePatterns", "主机名通配符列表须为字符串数组")
		return nil, true
	}
	cleaned := make([]string, 0, len(items))
	hadErr := false
	for i, elem := range items {
		elem = bytes.TrimSpace(elem)
		if isRegionRuleJSONNull(elem) {
			fe.Add(fmt.Sprintf("hostnamePatterns[%d]", i), "主机名通配符须为字符串")
			hadErr = true
			continue
		}
		var s string
		if err := json.Unmarshal(elem, &s); err != nil {
			fe.Add(fmt.Sprintf("hostnamePatterns[%d]", i), "主机名通配符须为字符串")
			hadErr = true
			continue
		}
		if strings.ContainsAny(s, "\x00\r\n") {
			fe.Add(fmt.Sprintf("hostnamePatterns[%d]", i), "主机名通配符不能包含换行或空字符")
			hadErr = true
			continue
		}
		trimmed := strings.TrimSpace(s)
		if trimmed == "" {
			continue
		}
		if len(trimmed) > maxRegionRulePatternLen {
			fe.Add(fmt.Sprintf("hostnamePatterns[%d]", i), "主机名通配符 UTF-8 长度不能超过 255 字节")
			hadErr = true
			continue
		}
		cleaned = append(cleaned, trimmed)
	}
	if len(cleaned) > maxRegionRulePatterns {
		fe.Add("hostnamePatterns", "单条规则最多配置 64 个主机名通配符")
		hadErr = true
	}
	return cleaned, hadErr
}

func decodeRegionRuleLabels(raw map[string]json.RawMessage, dups map[string]bool, fe *httpx.FieldErrors) (map[string]string, bool) {
	if dups["labels"] {
		fe.Add("labels", "请求包含重复字段")
		return nil, true
	}
	val, exists := raw["labels"]
	if !exists || isRegionRuleJSONNull(val) {
		return map[string]string{}, false
	}
	trimmed := bytes.TrimSpace(val)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		fe.Add("labels", "标签条件须为键值对象")
		return nil, true
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	tok, err := dec.Token()
	if err != nil {
		fe.Add("labels", "标签条件须为键值对象")
		return nil, true
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		fe.Add("labels", "标签条件须为键值对象")
		return nil, true
	}
	cleaned := make(map[string]string)
	seenRaw := make(map[string]bool)
	seenTrim := make(map[string]bool)
	dedupErr := make(map[string]bool)
	addUnique := func(field, msg string) {
		k := field + "\x00" + msg
		if dedupErr[k] {
			return
		}
		dedupErr[k] = true
		fe.Add(field, msg)
	}
	hadErr := false
	for dec.More() {
		kTok, err := dec.Token()
		if err != nil {
			addUnique("labels", "标签条件格式无效")
			return nil, true
		}
		rawKey, ok := kTok.(string)
		if !ok {
			addUnique("labels", "标签条件格式无效")
			return nil, true
		}
		var rawVal json.RawMessage
		if err := dec.Decode(&rawVal); err != nil {
			addUnique("labels", "标签条件格式无效")
			return nil, true
		}
		rawVal = bytes.TrimSpace(rawVal)
		trimmedKey := strings.TrimSpace(rawKey)
		keyHasCtl := strings.ContainsAny(rawKey, "\x00\r\n")
		keyValid := !keyHasCtl && trimmedKey != "" && len(trimmedKey) <= maxRegionRuleLabelKey
		fieldPath := "labels"
		if keyValid && safeRegionRuleFieldName.MatchString(trimmedKey) {
			fieldPath = "labels." + trimmedKey
		}
		if seenRaw[rawKey] || (trimmedKey != "" && seenTrim[trimmedKey]) {
			addUnique(fieldPath, "标签条件包含重复键")
			hadErr = true
			continue
		}
		seenRaw[rawKey] = true
		if trimmedKey != "" {
			seenTrim[trimmedKey] = true
		}
		if keyHasCtl {
			addUnique("labels", "标签键不能包含换行或空字符")
			hadErr = true
			continue
		}
		if trimmedKey == "" {
			addUnique("labels", "标签键不能为空")
			hadErr = true
			continue
		}
		if len(trimmedKey) > maxRegionRuleLabelKey {
			addUnique("labels", "标签键 UTF-8 长度不能超过 64 字节")
			hadErr = true
			continue
		}
		if isRegionRuleJSONNull(rawVal) {
			addUnique(fieldPath, "标签值须为字符串")
			hadErr = true
			continue
		}
		var rawStr string
		if err := json.Unmarshal(rawVal, &rawStr); err != nil {
			addUnique(fieldPath, "标签值须为字符串")
			hadErr = true
			continue
		}
		if strings.ContainsAny(rawStr, "\x00\r\n") {
			addUnique(fieldPath, "标签值不能包含换行或空字符")
			hadErr = true
			continue
		}
		trimmedVal := strings.TrimSpace(rawStr)
		if trimmedVal == "" {
			addUnique(fieldPath, "标签值不能为空")
			hadErr = true
			continue
		}
		if len(trimmedVal) > maxRegionRuleLabelVal {
			addUnique(fieldPath, "标签值 UTF-8 长度不能超过 255 字节")
			hadErr = true
			continue
		}
		cleaned[trimmedKey] = trimmedVal
	}
	if _, err := dec.Token(); err != nil {
		addUnique("labels", "标签条件格式无效")
		return nil, true
	}
	if len(cleaned) > maxRegionRuleLabels {
		addUnique("labels", "单条规则最多配置 32 个标签条件")
		hadErr = true
	}
	return cleaned, hadErr
}

func rejectUnknownRegionRuleFields(raw map[string]json.RawMessage, fe *httpx.FieldErrors) {
	var unknown []string
	for k := range raw {
		if !allowedRegionRuleFields[k] {
			unknown = append(unknown, k)
		}
	}
	sort.Strings(unknown)
	unsafeAdded := false
	for _, k := range unknown {
		if safeRegionRuleFieldName.MatchString(k) {
			fe.Add(k, "不支持该字段")
			continue
		}
		if !unsafeAdded {
			fe.Add("body", "请求包含不支持的字段")
			unsafeAdded = true
		}
	}
}

func decodeAndValidateRegionRuleRequest(w http.ResponseWriter, r *http.Request) (RegionRule, bool) {
	raw, dups, ok := decodeStrictRegionRuleJSONObject(w, r)
	if !ok {
		return RegionRule{}, false
	}
	var fe httpx.FieldErrors
	skip := make(map[string]bool)

	var rawID, rawName, rawTargetRegion, rawTargetZone, rawTargetTopo, rawDesc string
	idPresent := decodeRegionRuleStringField(raw, dups, "id", "规则编号须为字符串", &rawID, &fe, skip)
	decodeRegionRuleStringField(raw, dups, "name", "规则名称须为字符串", &rawName, &fe, skip)
	decodeRegionRuleStringField(raw, dups, "targetRegion", "目标区域须为字符串", &rawTargetRegion, &fe, skip)
	decodeRegionRuleStringField(raw, dups, "targetSecurityZone", "目标安全域须为字符串", &rawTargetZone, &fe, skip)
	decodeRegionRuleStringField(raw, dups, "targetTopologyNode", "目标业务拓扑节点须为字符串", &rawTargetTopo, &fe, skip)
	decodeRegionRuleStringField(raw, dups, "description", "规则说明须为字符串", &rawDesc, &fe, skip)

	priority := 100
	if dups["priority"] {
		fe.Add("priority", "请求包含重复字段")
		skip["priority"] = true
	} else if val, exists := raw["priority"]; exists && !isRegionRuleJSONNull(val) {
		var n int64
		if err := json.Unmarshal(val, &n); err != nil {
			fe.Add("priority", "规则优先级须为整数")
			skip["priority"] = true
		} else if n < 0 || n > maxRegionRulePriority || n > maxRegionRuleInt32 || n < minRegionRuleInt32 {
			fe.Add("priority", "规则优先级须在 1 至 100000 之间（省略或为 0 时默认 100）")
			skip["priority"] = true
		} else if n == 0 {
			priority = 100
		} else {
			priority = int(n)
		}
	}

	enabledVal := true
	if dups["enabled"] {
		fe.Add("enabled", "请求包含重复字段")
		skip["enabled"] = true
	} else if val, exists := raw["enabled"]; exists && !isRegionRuleJSONNull(val) {
		var b bool
		if err := json.Unmarshal(val, &b); err != nil {
			fe.Add("enabled", "启用状态须为布尔值")
			skip["enabled"] = true
		} else {
			enabledVal = b
		}
	}

	cidrs, cidrErr := decodeRegionRuleCIDRs(raw, dups, &fe)
	patterns, patternErr := decodeRegionRuleHostnamePatterns(raw, dups, &fe)
	labels, labelErr := decodeRegionRuleLabels(raw, dups, &fe)
	rejectUnknownRegionRuleFields(raw, &fe)

	rule := RegionRule{
		Priority:         priority,
		Enabled:          &enabledVal,
		CIDRs:            cidrs,
		HostnamePatterns: patterns,
		Labels:           labels,
	}

	if idPresent && !skip["id"] {
		switch {
		case strings.ContainsAny(rawID, "\x00\r\n"):
			fe.Add("id", "规则编号不能包含换行或空字符")
		case len([]rune(rawID)) > maxRegionRuleIDRunes:
			fe.Add("id", "规则编号不能超过 128 个字符")
		case rawID != "" && strings.TrimSpace(rawID) == "":
			fe.Add("id", "规则编号不能仅为空白字符")
		default:
			rule.ID = strings.TrimSpace(rawID)
		}
	}

	if !skip["name"] {
		trimmedName := strings.TrimSpace(rawName)
		switch {
		case strings.ContainsRune(rawName, 0):
			fe.Add("name", "规则名称不能包含空字符")
		case trimmedName == "":
			fe.Add("name", "请输入规则名称")
		case len([]rune(rawName)) > maxRegionRuleNameRunes || len([]rune(trimmedName)) > maxRegionRuleNameRunes:
			fe.Add("name", "规则名称不能超过 128 个字符")
		default:
			rule.Name = trimmedName
		}
	}

	if !cidrErr && !patternErr && !labelErr && len(rule.CIDRs) == 0 && len(rule.HostnamePatterns) == 0 && len(rule.Labels) == 0 {
		fe.Add("cidrs", "区域规则至少需配置网段 CIDR、主机名通配符或标签中的一项条件")
	}

	targetHadErr := skip["targetRegion"] || skip["targetSecurityZone"] || skip["targetTopologyNode"]
	if !skip["targetRegion"] {
		if strings.ContainsAny(rawTargetRegion, "\x00\r\n") {
			fe.Add("targetRegion", "目标区域不能包含换行或空字符")
			targetHadErr = true
		} else {
			rule.TargetRegion = strings.TrimSpace(rawTargetRegion)
		}
	}
	if !skip["targetSecurityZone"] {
		if strings.ContainsAny(rawTargetZone, "\x00\r\n") {
			fe.Add("targetSecurityZone", "目标安全域不能包含换行或空字符")
			targetHadErr = true
		} else {
			rule.TargetSecurityZone = strings.TrimSpace(rawTargetZone)
		}
	}
	if !skip["targetTopologyNode"] {
		if strings.ContainsAny(rawTargetTopo, "\x00\r\n") {
			fe.Add("targetTopologyNode", "目标业务拓扑节点不能包含换行或空字符")
			targetHadErr = true
		} else {
			rule.TargetTopologyNode = strings.TrimSpace(rawTargetTopo)
		}
	}
	if !targetHadErr && rule.TargetRegion == "" && rule.TargetSecurityZone == "" && rule.TargetTopologyNode == "" {
		fe.Add("targetRegion", "区域规则至少需配置目标区域、安全域或业务拓扑节点中的一项")
	}

	if !skip["description"] {
		switch {
		case strings.ContainsRune(rawDesc, 0):
			fe.Add("description", "规则说明不能包含空字符")
		case len([]rune(rawDesc)) > maxRegionRuleDescRunes:
			fe.Add("description", "规则说明不能超过 500 个字符")
		default:
			rule.Description = rawDesc
		}
	}

	if fe.Any() {
		httpx.FailFields(w, fe.List())
		return RegionRule{}, false
	}
	return rule, true
}

func writeRegionRuleErr(w http.ResponseWriter, err error) {
	if fe, ok := httpx.AsFieldErrors(err); ok {
		httpx.FailFields(w, fe.List())
		return
	}
	var bad *RegionRuleValidationError
	if errors.As(err, &bad) {
		httpx.Fail(w, 422, bad.Message)
		return
	}
	var pqErr *pq.Error
	if errors.As(err, &pqErr) && pqErr.Code == "23505" {
		httpx.Fail(w, http.StatusConflict, "规则编号已存在")
		return
	}
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, 404, "区域规则不存在")
		return
	}
	httpx.InternalError(w, err)
}

func (s *NativeService) handleListRegionRules(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	rules, err := ListRegionRulesQuery(r.Context(), s.DB, r.PathValue("project"), false)
	if err != nil {
		writeRegionRuleErr(w, err)
		return
	}
	if rules == nil {
		rules = []RegionRule{}
	}
	httpx.WriteJSON(w, 200, map[string]any{"items": rules})
}

func (s *NativeService) resolveRegionRuleMasterRefs(ctx context.Context, project string, rule *RegionRule) error {
	hostDB, appID, err := s.resolveHostDB(ctx, project)
	if err != nil || hostDB == nil || !MasterDataTableExists(ctx, hostDB) {
		return nil
	}
	var fe httpx.FieldErrors
	if rule.TargetRegion != "" {
		hasRegions, err := HasMasterDataLevel(ctx, hostDB, appID, "m_region")
		if err != nil {
			return err
		}
		if hasRegions {
			node, err := ResolveMasterDataNode(ctx, hostDB, appID, "m_region", rule.TargetRegion)
			if err != nil {
				return err
			}
			if node == nil {
				fe.Add("targetRegion", "目标区域在基础数据中不存在或不唯一")
			} else {
				rule.TargetRegion = node.SourceID
			}
		}
	}
	if rule.TargetSecurityZone != "" {
		hasAreas, err := HasMasterDataLevel(ctx, hostDB, appID, "m_security_area")
		if err != nil {
			return err
		}
		if hasAreas {
			node, err := ResolveMasterDataNode(ctx, hostDB, appID, "m_security_area", rule.TargetSecurityZone)
			if err != nil {
				return err
			}
			if node == nil {
				fe.Add("targetSecurityZone", "目标安全域在基础数据中不存在或不唯一")
			} else {
				rule.TargetSecurityZone = node.SourceID
			}
		}
	}
	return fe.Err()
}

func (s *NativeService) handleCreateRegionRule(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	rule, ok := decodeAndValidateRegionRuleRequest(w, r)
	if !ok {
		return
	}
	project := r.PathValue("project")
	rule.ProjectID = project
	if err := s.resolveRegionRuleMasterRefs(r.Context(), project, &rule); err != nil {
		writeRegionRuleErr(w, err)
		return
	}
	if rule.ID == "" {
		rule.ID = "rr_" + store.UID()[:16]
	}
	cidrsRaw, _ := json.Marshal(rule.CIDRs)
	patternsRaw, _ := json.Marshal(rule.HostnamePatterns)
	labelsRaw, _ := json.Marshal(rule.Labels)

	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	err = tx.QueryRowContext(r.Context(), `INSERT INTO cmdb_region_rules(
 id,project_id,name,priority,enabled,cidrs,hostname_patterns,labels,
 target_region,target_security_zone,target_topology_node,description,created_by,updated_by)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$13)
 RETURNING created_at,updated_at`,
		rule.ID, project, rule.Name, rule.Priority, regionRuleEnabled(rule), cidrsRaw, patternsRaw, labelsRaw,
		rule.TargetRegion, rule.TargetSecurityZone, rule.TargetTopologyNode, rule.Description, actor.ID).Scan(&rule.CreatedAt, &rule.UpdatedAt)
	if err != nil {
		writeRegionRuleErr(w, err)
		return
	}
	rule.CreatedBy, rule.UpdatedBy = actor.ID, actor.ID
	if err = audit.Record(r.Context(), tx, project, actor.ID, "cmdb.region_rule.create", rule.ID); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err = tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, 201, rule)
}

func (s *NativeService) handleUpdateRegionRule(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	ruleID := r.PathValue("ruleId")
	if strings.TrimSpace(ruleID) == "" || strings.ContainsAny(ruleID, "\x00\r\n") {
		httpx.FailField(w, "ruleId", "规则编号无效")
		return
	}
	rule, ok := decodeAndValidateRegionRuleRequest(w, r)
	if !ok {
		return
	}
	project := r.PathValue("project")
	rule.ID = ruleID
	rule.ProjectID = project
	if err := s.resolveRegionRuleMasterRefs(r.Context(), project, &rule); err != nil {
		writeRegionRuleErr(w, err)
		return
	}
	cidrsRaw, _ := json.Marshal(rule.CIDRs)
	patternsRaw, _ := json.Marshal(rule.HostnamePatterns)
	labelsRaw, _ := json.Marshal(rule.Labels)

	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	err = tx.QueryRowContext(r.Context(), `UPDATE cmdb_region_rules SET
 name=$3,priority=$4,enabled=$5,cidrs=$6,hostname_patterns=$7,labels=$8,
 target_region=$9,target_security_zone=$10,target_topology_node=$11,description=$12,updated_by=$13,updated_at=now()
 WHERE project_id=$1 AND id=$2
 RETURNING created_by,created_at,updated_at`,
		project, rule.ID, rule.Name, rule.Priority, regionRuleEnabled(rule), cidrsRaw, patternsRaw, labelsRaw,
		rule.TargetRegion, rule.TargetSecurityZone, rule.TargetTopologyNode, rule.Description, actor.ID).Scan(&rule.CreatedBy, &rule.CreatedAt, &rule.UpdatedAt)
	if err != nil {
		writeRegionRuleErr(w, err)
		return
	}
	rule.UpdatedBy = actor.ID
	if err = audit.Record(r.Context(), tx, project, actor.ID, "cmdb.region_rule.update", rule.ID); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err = tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, 200, rule)
}

func (s *NativeService) handleDeleteRegionRule(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	project, ruleID := r.PathValue("project"), r.PathValue("ruleId")
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(r.Context(), `DELETE FROM cmdb_region_rules WHERE project_id=$1 AND id=$2`, project, ruleID)
	if err != nil {
		writeRegionRuleErr(w, err)
		return
	}
	n, err := res.RowsAffected()
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if n == 0 {
		writeRegionRuleErr(w, sql.ErrNoRows)
		return
	}
	if err = audit.Record(r.Context(), tx, project, actor.ID, "cmdb.region_rule.delete", ruleID); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err = tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, 200, map[string]any{"deleted": ruleID})
}

// CMDBRegionReclassifyRequest is the optional request payload for POST
// /environments/{project}/region-rules/reclassify/{preview,apply} (P5-24 G01).
type CMDBRegionReclassifyRequest struct {
	HostIDs       []string `json:"hostIds,omitempty" label:"指定主机编号列表" desc:"可选的待重分类主机资产编号列表，留空时覆盖当前环境全部主机"`
	IncludeManual bool     `json:"includeManual,omitempty" label:"覆盖人工维护字段" desc:"是否覆盖已有人工维护标记的区域、安全域和业务拓扑字段"`
}

type reclassifyRequest = CMDBRegionReclassifyRequest

func (s *NativeService) handleReclassifyPreview(w http.ResponseWriter, r *http.Request) {
	s.runReclassify(w, r, true)
}

func (s *NativeService) handleReclassifyApply(w http.ResponseWriter, r *http.Request) {
	s.runReclassify(w, r, false)
}

func (s *NativeService) runReclassify(w http.ResponseWriter, r *http.Request, preview bool) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	var req reclassifyRequest
	if r.Body != nil && r.ContentLength != 0 {
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10)).Decode(&req)
	}
	ctx := r.Context()
	project := r.PathValue("project")
	rules, err := ListRegionRulesQuery(ctx, s.DB, project, true)
	if err != nil {
		writeRegionRuleErr(w, err)
		return
	}
	hostDB, appID, err := s.resolveHostDB(ctx, project)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	tx, err := hostDB.BeginTx(ctx, &sql.TxOptions{ReadOnly: preview})
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()

	p := Where(hostKind)
	p.Match("appid", appID)
	hosts, err := Many(ctx, tx, p, "seq", searchLimit, 0)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if len(req.HostIDs) > 0 {
		wanted := make(map[string]bool, len(req.HostIDs))
		for _, id := range req.HostIDs {
			wanted[strings.TrimSpace(id)] = true
		}
		filtered := make([]doc, 0, len(hosts))
		for _, h := range hosts {
			if wanted[h.Str("id")] {
				filtered = append(filtered, h)
			}
		}
		hosts = filtered
	}

	report := EvaluateReclassify(hosts, rules, req.IncludeManual)
	report.Preview = preview

	if !preview {
		now := time.Now().UTC()
		byID := make(map[string]doc, len(hosts))
		for _, h := range hosts {
			byID[h.Str("id")] = h
		}
		ruleByID := make(map[string]*RegionRule, len(rules))
		for i := range rules {
			ruleByID[rules[i].ID] = &rules[i]
		}
		updatedCount := 0
		for _, item := range report.Items {
			if !item.WillChange || item.MatchedRuleID == "" {
				continue
			}
			host := byID[item.HostID]
			rule := ruleByID[item.MatchedRuleID]
			if host == nil || rule == nil {
				continue
			}
			targets := ruleClassificationFieldsWithMaster(ctx, tx, appID, rule, host)
			if req.IncludeManual {
				ts := now.Format(time.RFC3339)
				sources := ensureFieldSourcesMap(host)
				for k, v := range targets {
					host[k] = v
					sources[k] = map[string]any{"source": FieldSourceCollected, "updatedAt": ts}
				}
			} else {
				MergeCollectedHostFields(host, targets, now)
			}
			host["_matched_region_rule"] = rule.ID
			AssetChanges(host, actor.ID, false)
			if err = Persist(ctx, tx, hostKind, host, true); err != nil {
				httpx.InternalError(w, err)
				return
			}
			updatedCount++
		}
		report.UpdatedHosts = updatedCount
		if err = tx.Commit(); err != nil {
			httpx.InternalError(w, err)
			return
		}
		if aTx, err := s.DB.BeginTx(ctx, nil); err == nil {
			_ = audit.Record(ctx, aTx, project, actor.ID, "cmdb.region_rule.reclassify", fmt.Sprintf("updated=%d", updatedCount))
			_ = aTx.Commit()
		}
	}
	httpx.WriteJSON(w, 200, report)
}
