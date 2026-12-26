package region

import (
	"context"
	"database/sql"
	"maps"
	"slices"
	"time"

	"hiops/internal/cmdb/catalog"
)

// placement 是规则给主机定的一处归属。values 里的字段一起改，或者一起不改：
// 只改了区域编码、没改区域名称的主机，列表和筛选会对不上。
type placement struct {
	field  string // 对外显示和比较用的字段
	values map[string]any
}

// placements 算出一条规则会把主机放到哪里。环境启用了基础数据、规则指向的节点却找不到时，
// 那一处不动，不把主机放进不存在的区域。
func (r *RegionRule) placements(master catalog.MasterData) []placement {
	var region, zone map[string]any
	if r.TargetRegion != "" {
		if node := master.Find(catalog.LevelRegion, r.TargetRegion); node != nil {
			region = master.RegionFields(node)
		} else if !master.Has(catalog.LevelRegion) {
			region = map[string]any{"region_code": r.TargetRegion}
		}
	}
	if r.TargetSecurityZone != "" {
		if node := master.Find(catalog.LevelZone, r.TargetSecurityZone); node != nil {
			zone = master.ZoneFields(node)
			if parent := master.Find(catalog.LevelRegion, node.RegionID); parent != nil && r.TargetRegion == "" {
				region = master.RegionFields(parent)
			}
		} else if !master.Has(catalog.LevelZone) {
			zone = map[string]any{"security_area": r.TargetSecurityZone, "security_area_code": r.TargetSecurityZone}
		}
	}
	out := []placement{}
	if region != nil {
		out = append(out, placement{"region_code", region})
	}
	if zone != nil {
		out = append(out, placement{"security_area", zone})
	}
	if r.TargetTopologyNode != "" {
		out = append(out, placement{"topology_node", map[string]any{"topology_node": r.TargetTopologyNode}})
	}
	return out
}

// place 把主机放到规则指定的地方。人工填过的归属不动，除非 overwrite。
// 返回改了哪几处、因为人工填过而跳过了哪几处。
func (r *RegionRule) place(host catalog.Doc, master catalog.MasterData, overwrite bool, now time.Time) (changed, skipped []string, dirty bool) {
	for _, to := range r.placements(master) {
		keys := slices.Collect(maps.Keys(to.values))
		differs := host.Str(to.field) != to.values[to.field]
		if slices.ContainsFunc(keys, func(key string) bool { return catalog.IsManualHostField(host, key) }) {
			if !overwrite {
				if differs {
					skipped = append(skipped, to.field)
				}
				continue
			}
			catalog.ForgetHostFieldSources(host, keys)
		}
		if merged, _ := catalog.MergeCollectedHostFields(host, to.values, now); merged {
			dirty = true
		}
		if differs {
			changed = append(changed, to.field)
		}
	}
	if host["_matched_region_rule"] != r.ID {
		host["_matched_region_rule"], dirty = r.ID, true
	}
	return changed, skipped, dirty
}

// ApplyTo 在登记、接入和采集时给主机归类。没有命中规则时什么都不改，返回主机有没有变。
func ApplyTo(ctx context.Context, tx *sql.Tx, env string, host catalog.Doc, now time.Time) (bool, error) {
	rules, err := Rules(ctx, tx, env, true)
	if err != nil || len(rules) == 0 {
		return false, err
	}
	rule := Match(rules, ExtractHostMatchInput(host))
	if rule == nil {
		return false, nil
	}
	master, err := catalog.LoadMasterData(ctx, tx, host.Str("appid"))
	if err != nil {
		return false, err
	}
	return rule.Apply(host, master, now), nil
}

// Apply 根据已匹配的规则补全归属，保留人工填写的字段。表格导入时共用一份基础数据。
func (r *RegionRule) Apply(host catalog.Doc, master catalog.MasterData, now time.Time) bool {
	_, _, dirty := r.place(host, master, false, now)
	return dirty
}

// ReclassifyHostDiff describes the dry-run or applied change for one host during reclassification.
type ReclassifyHostDiff struct {
	HostID              string            `json:"hostId" label:"主机编号"`
	HostName            string            `json:"hostName" label:"主机名"`
	Address             string            `json:"address" label:"IP 地址"`
	MatchedRuleID       string            `json:"matchedRuleId,omitempty" label:"命中规则编号"`
	MatchedRuleName     string            `json:"matchedRuleName,omitempty" label:"命中规则"`
	Before              map[string]string `json:"before" label:"原来的归属"`
	After               map[string]string `json:"after" label:"归类后的归属"`
	ChangedFields       []string          `json:"changedFields,omitempty" label:"会变的归属"`
	SkippedManualFields []string          `json:"skippedManualFields,omitempty" label:"人工填过、保持不变的归属"`
	WillChange          bool              `json:"willChange" label:"是否会变"`
}

// ReclassifyReport summarizes a region-rule reclassification preview or apply run.
type ReclassifyReport struct {
	Preview      bool                 `json:"preview" label:"是否预览"`
	TotalHosts   int                  `json:"totalHosts" label:"检查的主机数"`
	MatchedHosts int                  `json:"matchedHosts" label:"命中规则的主机数"`
	UpdatedHosts int                  `json:"updatedHosts" label:"归属会变的主机数"`
	Items        []ReclassifyHostDiff `json:"items" label:"逐台结果"`
	Names        map[string]string    `json:"names" label:"名称对照" desc:"before 和 after 里的区域、安全域、业务节点标识对应的名称"`
}

func belongs(host catalog.Doc) map[string]string {
	return map[string]string{
		"region_code": host.Str("region_code"), "security_area": host.Str("security_area"), "topology_node": host.Str("topology_node"),
	}
}

// Reclassify 按规则重新归类一批主机。预览和应用走的是同一段计算，传进来的主机不会被改，
// 归属变了的主机以新的副本返回。
func Reclassify(hosts []catalog.Doc, rules []RegionRule, master catalog.MasterData, includeManual bool, now time.Time) (ReclassifyReport, []catalog.Doc) {
	report := ReclassifyReport{Preview: true, TotalHosts: len(hosts), Items: make([]ReclassifyHostDiff, 0, len(hosts)), Names: map[string]string{}}
	var moved []catalog.Doc
	for _, original := range hosts {
		host := maps.Clone(original)
		if sources, ok := host[catalog.FieldSourcesKey].(map[string]any); ok {
			host[catalog.FieldSourcesKey] = maps.Clone(sources)
		}
		diff := ReclassifyHostDiff{HostID: host.Str("id"), HostName: host.Str("host_name"), Address: host.Str("host_innerip"), Before: belongs(host)}
		if rule := Match(rules, ExtractHostMatchInput(host)); rule != nil {
			report.MatchedHosts++
			diff.MatchedRuleID, diff.MatchedRuleName = rule.ID, rule.Name
			diff.ChangedFields, diff.SkippedManualFields, _ = rule.place(host, master, includeManual, now)
		}
		diff.After = belongs(host)
		if diff.WillChange = len(diff.ChangedFields) > 0; diff.WillChange {
			report.UpdatedHosts++
			moved = append(moved, host)
		}
		report.Items = append(report.Items, diff)
	}
	return report, moved
}
