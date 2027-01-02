package version

import (
	"fmt"
	"path"
	"slices"
	"strings"
)

// 主机按文件名接收内容。产品库中的上层目录和包的版本标签不会发到节点。
// 镜像还会按服务、名称和版本参与目标地址重写。
func (a ArtifactEntry) definition() string {
	fields := []string{path.Base(a.Path), strings.ToLower(strings.TrimSpace(a.ChecksumSHA256))}
	if a.Type == "image" {
		fields = append(fields, a.ServiceName, a.Name, a.Version, a.ImageDigest)
	}
	return strings.Join(fields, "\x00")
}

func (a ArtifactEntry) detail() string {
	if a.Type == "image" {
		return strings.TrimSpace(a.Name+" "+a.Version) + "@" + a.ImageDigest
	}
	return path.Base(a.Path)
}

// 执行方式与参数声明也是脚本的一部分。参数按集合传给节点，顺序和重复项不影响执行。
func scriptDefinition(sc ScriptEntry) string {
	params := slices.Clone(sc.Params)
	slices.Sort(params)
	return strings.Join([]string{sc.Name, manifestScriptAction(sc.Action), scriptKind(sc.Type), strings.ToLower(strings.TrimSpace(sc.SHA256)), strings.Join(slices.Compact(params), ",")}, "\x00")
}

// 同一份双模式产品交付时只用其中一种方式。镜像、参数与实际规格由渲染后的清单核对。
func (d ServiceComponentDigests) forTarget(kind string) ServiceComponentDigests {
	if d.DeployMode == "dual" {
		switch kind {
		case "host":
			d.DeployMode, d.ChecksDigest, d.ContainerManifestDigest = kind, d.hostChecks, ""
		case "container":
			d.DeployMode, d.ChecksDigest = kind, d.containerChecks
		}
	}
	if d.DeployMode == "container" {
		d.ArtifactsDigest, d.ScriptsDigest, d.TemplateDigest = "", "", ""
	}
	return d
}

// UpgradeChanges 用本次选定的交付方式解释版本差异。
func (to ServiceComponentDigests) UpgradeChanges(old ServiceComponentDigests, kind string) []ServiceFieldDiff {
	return to.forTarget(kind).ChangesFrom(old.forTarget(kind))
}

// ChangesFrom 是版本对比和升级规划共用的服务变更规则。只在对比页补充文件名等说明。
func (to ServiceComponentDigests) ChangesFrom(old ServiceComponentDigests) []ServiceFieldDiff {
	var changes []ServiceFieldDiff
	add := func(category, from, to, detail string) {
		if from != to || detail != "" {
			changes = append(changes, ServiceFieldDiff{Category: category, FromDigest: from, ToDigest: to, Detail: detail})
		}
	}
	if old.DeployMode != to.DeployMode {
		add("部署方式", old.DeployMode, to.DeployMode, old.DeployMode+" → "+to.DeployMode)
	}
	add("模板", old.TemplateDigest, to.TemplateDigest, "")
	var detail string
	if old.SQLVersion != to.SQLVersion {
		detail = fmt.Sprintf("版本 %s → %s", old.SQLVersion, to.SQLVersion)
	}
	add("SQL 内容", old.SQLDigest, to.SQLDigest, detail)
	add("SQL 回退脚本", old.SQLRollbackDigest, to.SQLRollbackDigest, "")
	add("容器清单", old.ContainerManifestDigest, to.ContainerManifestDigest, "")
	add("制品", old.ArtifactsDigest, to.ArtifactsDigest, "")
	add("脚本", old.ScriptsDigest, to.ScriptsDigest, "")
	add("检查项", old.ChecksDigest, to.ChecksDigest, "")
	add("默认规格", old.DefaultSpecDigest, to.DefaultSpecDigest, "")
	return changes
}

// 按新版本顺序输出，再按旧版本顺序追加移除项。只投影允许显示的字段，参数值只用于比较。
func compareEntries[T any, K comparable](from, to []T, key func(T) K, display func(T) NamedDiffItem, same func(T, T) bool) []NamedDiffItem {
	left := make(map[K]T, len(from))
	for _, v := range from {
		left[key(v)] = v
	}
	var items []NamedDiffItem
	for _, v := range to {
		item := display(v)
		if old, ok := left[key(v)]; ok {
			previous := display(old)
			item.FromDigest = previous.ToDigest
			item.Action = "unchanged"
			if !same(old, v) {
				item.Action = "changed"
				if previous.Detail != "" && item.Detail != "" && previous.Detail != item.Detail {
					item.Detail = previous.Detail + " → " + item.Detail
				}
			}
			delete(left, key(v))
		} else {
			item.Action = "added"
		}
		items = append(items, item)
	}
	for _, old := range from {
		if _, ok := left[key(old)]; ok {
			item := display(old)
			item.Action = "removed"
			item.FromDigest, item.ToDigest = item.ToDigest, ""
			items = append(items, item)
		}
	}
	return items
}

func CompareVersions(from, to ProductVersion) VersionDiff {
	diff := VersionDiff{FromVersionID: from.ID, FromVersion: from.Version, ToVersionID: to.ID, ToVersion: to.Version}
	diff.Artifacts = compareEntries(from.Artifacts, to.Artifacts,
		func(a ArtifactEntry) string { return a.ID },
		func(a ArtifactEntry) NamedDiffItem {
			return NamedDiffItem{Key: a.ID, Service: a.ServiceName, ToDigest: a.ChecksumSHA256, Detail: a.detail()}
		},
		func(a, b ArtifactEntry) bool { return a.definition() == b.definition() })
	diff.Scripts = compareEntries(from.Scripts, to.Scripts,
		func(s ScriptEntry) string { return s.Name },
		func(s ScriptEntry) NamedDiffItem {
			return NamedDiffItem{Key: s.Name, Service: s.Service, ToDigest: s.SHA256}
		},
		func(a, b ScriptEntry) bool {
			return a.Service == b.Service && scriptDefinition(a) == scriptDefinition(b)
		})
	diff.Parameters = compareEntries(from.Parameters, to.Parameters,
		func(p ParamDefinition) [3]string { return [3]string{p.Scope, p.Service, p.Key} },
		func(p ParamDefinition) NamedDiffItem {
			return NamedDiffItem{Key: p.Key, Service: p.Service, Detail: p.Type}
		},
		func(a, b ParamDefinition) bool {
			return a.TargetKind == b.TargetKind && a.Type == b.Type && a.Required == b.Required && a.DefaultValue == b.DefaultValue && a.IsSensitive() == b.IsSensitive()
		})

	artifacts := map[string]bool{}
	for _, a := range diff.Artifacts {
		artifacts[a.Key] = a.Action != "unchanged"
	}
	owners := map[string]string{}
	scripts := map[string][]string{}
	for _, sc := range from.Scripts {
		owners[sc.Name] = sc.Service
	}
	for _, sc := range diff.Scripts {
		if sc.Action == "unchanged" {
			continue
		}
		if prev, exists := owners[sc.Key]; exists && (sc.Action == "removed" || prev != sc.Service) {
			scripts[prev] = append(scripts[prev], "-"+sc.Key)
		}
		if sc.Action != "removed" {
			scripts[sc.Service] = append(scripts[sc.Service], sc.Key)
		}
	}

	old := map[string]ServiceSpec{}
	for _, sv := range from.Services {
		old[sv.Name] = sv
	}
	before, after := ComputeServiceComponentDigests(from), ComputeServiceComponentDigests(to)
	for _, sv := range to.Services {
		item := ServiceDiffItem{ServiceName: sv.Name, ToTemplateRef: sv.TemplateRef, Action: "unchanged"}
		prev, ok := old[sv.Name]
		if !ok {
			item.Action = "added"
			item.Categories = []string{"新增服务"}
			item.Reasons = item.Categories
		} else {
			delete(old, sv.Name)
			item.FromTemplateRef = prev.TemplateRef
			item.Changes = after[sv.Name].ChangesFrom(before[sv.Name])
			for i := range item.Changes {
				change := &item.Changes[i]
				item.Action = "changed"
				var names []string
				switch change.Category {
				case "脚本":
					names = scripts[sv.Name]
				case "制品":
					previous := make(map[string]bool, len(prev.ArtifactRefs))
					for _, id := range prev.ArtifactRefs {
						previous[id] = true
					}
					for _, id := range sv.ArtifactRefs {
						if artifacts[id] || !previous[id] {
							names = append(names, id)
						}
						delete(previous, id)
					}
					for id := range previous {
						names = append(names, "-"+id)
					}
				}
				if len(names) > 0 {
					slices.Sort(names)
					change.Detail = strings.Join(names, ", ")
				}
				item.Categories = append(item.Categories, change.Category)
				detail := change.Detail
				if detail == "" {
					detail = shortDigest(change.FromDigest) + " → " + shortDigest(change.ToDigest)
				}
				item.Reasons = append(item.Reasons, change.Category+"（"+detail+"）")
			}
		}
		diff.Services = append(diff.Services, item)
	}
	for _, prev := range old {
		diff.Services = append(diff.Services, ServiceDiffItem{ServiceName: prev.Name, Action: "removed", Categories: []string{"移除服务"}, Reasons: []string{"移除服务"}, FromTemplateRef: prev.TemplateRef})
	}
	slices.SortFunc(diff.Services, func(a, b ServiceDiffItem) int { return strings.Compare(a.ServiceName, b.ServiceName) })
	return diff
}
