package region

import (
	"context"
	"database/sql"
	"maps"
	"time"

	"hiops/internal/cmdb/catalog"
)

// place 先确定相容的区域、安全域，再写入编号。预览、手工归类、自动采集共用。
func (r *RegionRule) place(host catalog.Doc, master catalog.MasterData, overwrite bool, now time.Time) (changed, skipped []string) {
	regionID, zoneID := host.Str("region_id"), host.Str("security_zone_id")
	oldZone := master[catalog.LevelZone][zoneID]
	zone := master[catalog.LevelZone][r.TargetSecurityZone]
	if target := master[catalog.LevelRegion][r.TargetRegion]; target != nil {
		regionID = target.ID
	} else if zone != nil && zone.ParentID != "" {
		regionID = zone.ParentID
	}

	// 手工区域不能带入另一区的安全域。手工安全域也不能被单独留在原区域。
	manual := func(key string) bool { return !overwrite && catalog.IsManualHostField(host, key) }
	if regionID != host.Str("region_id") && manual("region_id") {
		skipped = append(skipped, "region_id")
		regionID = host.Str("region_id")
	}
	if zone != nil && (zone.ParentID == "" || zone.ParentID == regionID) {
		zoneID = zone.ID
	} else if oldZone != nil && oldZone.ParentID != "" && oldZone.ParentID != regionID {
		zoneID = ""
	}
	if zoneID != host.Str("security_zone_id") && manual("security_zone_id") {
		skipped = append(skipped, "security_zone_id")
		zoneID = host.Str("security_zone_id")
		if oldZone != nil && oldZone.ParentID != "" {
			regionID = oldZone.ParentID
		}
	}

	set := func(field, value string) {
		if host.Str(field) == value {
			return
		}
		if value == "" {
			delete(host, field)
		} else {
			host[field] = value
		}
		catalog.RecordHostFieldSources(host, []string{field}, catalog.FieldSourceCollected, now)
		changed = append(changed, field)
	}
	set("region_id", regionID)
	set("security_zone_id", zoneID)
	if node := r.TargetTopologyNode; node != "" && node != host.Str("topology_node") {
		if manual("topology_node") {
			skipped = append(skipped, "topology_node")
		} else {
			set("topology_node", node)
		}
	}
	return changed, skipped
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
	changed, _ := r.place(host, master, false, now)
	return len(changed) > 0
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
		"region_id": host.Str("region_id"), "security_zone_id": host.Str("security_zone_id"), "topology_node": host.Str("topology_node"),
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
			diff.ChangedFields, diff.SkippedManualFields = rule.place(host, master, includeManual, now)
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
