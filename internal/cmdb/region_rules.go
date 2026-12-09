package cmdb

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"sort"
	"strings"
	"time"

	"hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/store"
)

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

// RegionRule describes an ordered host classification rule (conditions -> region, security zone, topology node).
type RegionRule struct {
	ID                 string            `json:"id"`
	ProjectID          string            `json:"projectId"`
	Name               string            `json:"name"`
	Priority           int               `json:"priority"`
	Enabled            *bool             `json:"enabled,omitempty"`
	CIDRs              []string          `json:"cidrs,omitempty"`
	HostnamePatterns   []string          `json:"hostnamePatterns,omitempty"`
	Labels             map[string]string `json:"labels,omitempty"`
	TargetRegion       string            `json:"targetRegion,omitempty"`
	TargetSecurityZone string            `json:"targetSecurityZone,omitempty"`
	TargetTopologyNode string            `json:"targetTopologyNode,omitempty"`
	Description        string            `json:"description,omitempty"`
	CreatedBy          string            `json:"createdBy,omitempty"`
	CreatedAt          time.Time         `json:"createdAt"`
	UpdatedBy          string            `json:"updatedBy,omitempty"`
	UpdatedAt          time.Time         `json:"updatedAt"`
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
		Hostname: host.str("host_name"),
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
	addAddr(host.str("host_innerip"))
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
			if val := strings.TrimSpace(host.str(key)); val != "" {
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
	if rule == nil || q == nil || !masterDataTableExists(ctx, q) {
		return fields
	}
	if rule.TargetRegion != "" {
		if reg, err := resolveMasterDataNode(ctx, q, app, "m_region", rule.TargetRegion); err == nil && reg != nil {
			fields["region_id"] = reg.SourceID
			fields["region_code"] = reg.Code
			fields["region_name"] = reg.SourceName
			if reg.EnterpriseID != "" {
				fields["enterprise_id"] = reg.EnterpriseID
			}
		}
	}
	if rule.TargetSecurityZone != "" {
		if area, err := resolveMasterDataNode(ctx, q, app, "m_security_area", rule.TargetSecurityZone); err == nil && area != nil {
			fields["security_area_id"] = area.SourceID
			fields["security_area"] = area.SourceID
			fields["security_area_code"] = area.Code
			fields["group_id"] = area.SourceID
			fields["group_name"] = area.SourceName
			if _, hasReg := fields["region_id"]; !hasReg && area.RegionID != "" {
				if reg, err := resolveMasterDataNode(ctx, q, app, "m_region", area.RegionID); err == nil && reg != nil {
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
	updates := ruleClassificationFieldsWithMaster(ctx, tx, host.str("appid"), matched, host)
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
			"region_code":   original.str("region_code"),
			"security_area": original.str("security_area"),
			"topology_node": original.str("topology_node"),
		}
		matched, ok := MatchRegionRules(rules, ExtractHostMatchInput(original))
		diff := ReclassifyHostDiff{
			HostID:   original.str("id"),
			HostName: original.str("host_name"),
			Address:  original.str("host_innerip"),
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
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "GET", Pattern: p, Permission: iam.PermCMDBAssetRead, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, s.handleListRegionRules)
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "POST", Pattern: p, Permission: iam.PermCMDBRegionWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, s.handleCreateRegionRule)
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "PUT", Pattern: p + "/{ruleId}", Permission: iam.PermCMDBRegionWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, s.handleUpdateRegionRule)
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "DELETE", Pattern: p + "/{ruleId}", Permission: iam.PermCMDBRegionWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, s.handleDeleteRegionRule)
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "POST", Pattern: p + "/reclassify/preview", Permission: iam.PermCMDBRegionWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, s.handleReclassifyPreview)
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "POST", Pattern: p + "/reclassify/apply", Permission: iam.PermCMDBRegionWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, s.handleReclassifyApply)
}

func writeRegionRuleErr(w http.ResponseWriter, err error) {
	var bad *RegionRuleValidationError
	if errors.As(err, &bad) {
		httpx.Fail(w, 422, bad.Message)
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
	if err != nil || hostDB == nil || !masterDataTableExists(ctx, hostDB) {
		return nil
	}
	if rule.TargetRegion != "" {
		hasRegions, err := hasMasterDataLevel(ctx, hostDB, appID, "m_region")
		if err != nil {
			return err
		}
		if hasRegions {
			node, err := resolveMasterDataNode(ctx, hostDB, appID, "m_region", rule.TargetRegion)
			if err != nil {
				return err
			}
			if node == nil {
				return &RegionRuleValidationError{Message: fmt.Sprintf("目标区域在基础数据中不存在：%s", rule.TargetRegion)}
			}
			rule.TargetRegion = node.SourceID
		}
	}
	if rule.TargetSecurityZone != "" {
		hasAreas, err := hasMasterDataLevel(ctx, hostDB, appID, "m_security_area")
		if err != nil {
			return err
		}
		if hasAreas {
			node, err := resolveMasterDataNode(ctx, hostDB, appID, "m_security_area", rule.TargetSecurityZone)
			if err != nil {
				return err
			}
			if node == nil {
				return &RegionRuleValidationError{Message: fmt.Sprintf("目标安全域在基础数据中不存在：%s", rule.TargetSecurityZone)}
			}
			rule.TargetSecurityZone = node.SourceID
		}
	}
	return nil
}

func (s *NativeService) handleCreateRegionRule(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	var rule RegionRule
	if !httpx.Decode(w, r, &rule) {
		return
	}
	project := r.PathValue("project")
	rule.ProjectID = project
	if err := NormalizeAndValidateRegionRule(&rule); err != nil {
		writeRegionRuleErr(w, err)
		return
	}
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
	var rule RegionRule
	if !httpx.Decode(w, r, &rule) {
		return
	}
	project := r.PathValue("project")
	rule.ID = r.PathValue("ruleId")
	rule.ProjectID = project
	if err := NormalizeAndValidateRegionRule(&rule); err != nil {
		writeRegionRuleErr(w, err)
		return
	}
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

type reclassifyRequest struct {
	HostIDs       []string `json:"hostIds"`
	IncludeManual bool     `json:"includeManual"`
}

func (s *NativeService) resolveHostDB(ctx context.Context, project string) (*sql.DB, string, error) {
	if s.OpenScopedAppDB != nil {
		return s.OpenScopedAppDB(ctx, project)
	}
	app := project
	if s.LegacyAppID != nil {
		app = s.LegacyAppID()
	}
	return s.DB, app, nil
}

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

	p := where(hostKind)
	p.match("appid", appID)
	hosts, err := many(ctx, tx, p, "seq", searchLimit, 0)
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
			if wanted[h.str("id")] {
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
			byID[h.str("id")] = h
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
			assetChanges(host, actor.ID, false)
			if err = persist(ctx, tx, hostKind, host, true); err != nil {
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
