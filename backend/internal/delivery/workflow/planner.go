package workflow

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/lib/pq"

	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/deploy/step"
	"hiops/internal/environment/dbconn"
	"hiops/internal/httpx"
	"hiops/internal/store"
)

// ComputePlanDigest 只比较计划的执行输入。执行顺序由序号确定，依赖在同一项内按集合比较。
func ComputePlanDigest(product, scenario, targetVersionID string, items []PlanItem) string {
	in := make([]PlanInput, len(items))
	for i := range items {
		v := items[i].PlanInput
		if v.Seq <= 0 {
			v.Seq = i + 1
		}
		v.Tier = normalizeTier(v.Tier)
		if len(v.DependsOn) > 1 {
			v.DependsOn = slices.Clone(v.DependsOn)
			slices.Sort(v.DependsOn)
			v.DependsOn = slices.Compact(v.DependsOn)
		}
		in[i] = v
	}
	slices.SortFunc(in, func(a, b PlanInput) int {
		return cmp.Or(cmp.Compare(a.Seq, b.Seq), strings.Compare(a.ServiceName, b.ServiceName), strings.Compare(a.TargetKey, b.TargetKey))
	})
	payload, _ := json.Marshal(struct {
		Product, Scenario, TargetVersionID string
		Items                              []PlanInput
	}{product, scenario, targetVersionID, in})
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:])
}

func (it *PlanItem) skip(reason string) {
	it.Action, it.ExecutionStatus, it.CheckStatus, it.Reason = ActionSkip, "skipped", "skipped", reason
}

// A scale-out is bound to the current version of the services gaining a
// host or changing resources. Unchanged services can be on other versions.
func scaleOutVersion(live []site.LiveInventoryEntry, bindings []site.ServiceBinding, selected []string) (string, error) {
	limit := toStringSet(selected)
	byService := make(map[string][]site.LiveInventoryEntry)
	versions := make(map[string]bool)
	existing := make(map[instanceKey]bool)
	for _, entry := range live {
		if len(limit) > 0 && !limit[entry.ServiceName] {
			continue
		}
		byService[entry.ServiceName] = append(byService[entry.ServiceName], entry)
		versions[entry.VersionID] = true
		existing[instanceKey{entry.ServiceName, entry.TargetKey}] = true
	}
	changed := make(map[string]bool)
	for _, b := range bindings {
		entries := byService[b.ServiceName]
		if len(entries) == 0 {
			continue
		}
		expand := slices.ContainsFunc(b.TargetHosts(), func(host string) bool { return !existing[instanceKey{b.ServiceName, host}] })
		for _, e := range entries {
			if e.TargetKind == "container" && ((b.Replicas > 0 && b.Replicas != e.RunningReplicas) || len(b.Spec) > 0 && !version.ResourceSpecMatches(e.RunningSpec, b.Spec)) {
				expand = true
			}
		}
		if expand {
			for _, e := range entries {
				changed[e.VersionID] = true
			}
		}
	}
	if len(changed) > 0 {
		versions = changed
	}
	var fe httpx.FieldErrors
	if len(versions) == 0 || versions[""] {
		fe.Add("product", "现网缺少可核对的服务版本，请先完成部署")
	} else if len(versions) > 1 {
		fe.Add("product", "扩容范围涉及多个现网版本，请按相同版本分别规划扩容")
	}
	if fe.Any() {
		return "", fe.Err()
	}
	return slices.Collect(maps.Keys(versions))[0], nil
}

func (p Project) plansTargets() bool {
	return p.Scenario == ScenarioDeploy || p.Scenario == ScenarioUpgrade || p.Scenario == ScenarioScaleOut
}

func (s *Service) buildPlanItems(ctx context.Context, proj Project, liveEntries []site.LiveInventoryEntry, bindings site.PlanBindings) ([]PlanItem, map[string]version.ProductVersion, error) {
	hasExplicitSelection := len(proj.SelectedServices) > 0
	selectedSet := toStringSet(proj.SelectedServices)
	if hasExplicitSelection && len(selectedSet) == 0 {
		var fe httpx.FieldErrors
		fe.Add("selectedServices", "已选服务列表不包含有效服务名称，无法生成计划")
		return nil, nil, fe.Err()
	}
	forceSet := toStringSet(proj.ForceReinstall)

	liveByKey := make(map[instanceKey]site.LiveInventoryEntry, len(liveEntries))
	liveBySvc := make(map[string][]site.LiveInventoryEntry)

	explicitTarget := strings.TrimSpace(proj.TargetVersionID) != ""
	ids := []string{proj.TargetVersionID}
	for _, e := range liveEntries {
		liveByKey[instanceKey{e.ServiceName, e.TargetKey}] = e
		liveBySvc[e.ServiceName] = append(liveBySvc[e.ServiceName], e)
		if hasExplicitSelection && !selectedSet[e.ServiceName] {
			continue
		}
		switch proj.Scenario {
		case ScenarioUpgrade, ScenarioDialingTest, ScenarioRollback:
			ids = append(ids, e.VersionID)
			if proj.Scenario == ScenarioRollback && !explicitTarget {
				ids = append(ids, e.PreviousVersionID)
			}
		}
	}
	versions, err := s.VersionService.AvailableVersions(ctx, ids)
	if err != nil {
		return nil, nil, versionReadError()
	}
	targetPV := versions[proj.TargetVersionID]
	if explicitTarget {
		if targetPV.ID == "" {
			return nil, nil, fmt.Errorf("目标产品版本不存在: %w", sql.ErrNoRows)
		}
		if targetPV.Product != proj.Product || targetPV.Version != proj.TargetVersion {
			return nil, nil, &GateError{
				Status:  http.StatusConflict,
				Message: "工程产品或版本与目标版本不一致，请重新核对工程",
			}
		}
	}

	specs := map[version.ServiceKey]*version.ServiceSpec{}
	for id, pv := range versions {
		if pv.Product != proj.Product {
			continue
		}
		for i := range pv.Services {
			sv := &pv.Services[i]
			specs[version.ServiceKey{VersionID: id, Name: sv.Name}] = sv
		}
	}
	specFor := func(id, name string) *version.ServiceSpec {
		return specs[version.ServiceKey{VersionID: id, Name: name}]
	}

	resolve := bindings.Resolver()

	var deployed map[instanceKey]bool
	if explicitTarget && proj.Scenario == ScenarioRollback {
		deployed, err = s.deployedRollbackTargets(ctx, proj, liveEntries, selectedSet)
		if err != nil {
			return nil, nil, err
		}
	}

	// Determine the candidate service specs according to scenario (B12):
	// - rollback without explicit target / dialingTest: build from each live instance's OWN version;
	// - rollback with explicit target: union of targetPV services and live inventory services;
	// - deploy / upgrade / scaleOut: targetPV services.
	var candidateServices []version.ServiceSpec
	if proj.Scenario == ScenarioRollback || proj.Scenario == ScenarioDialingTest {
		seenSvc := map[string]bool{}
		if explicitTarget && proj.Scenario == ScenarioRollback {
			for _, sv := range targetPV.Services {
				if !seenSvc[sv.Name] {
					seenSvc[sv.Name] = true
					candidateServices = append(candidateServices, sv)
				}
			}
		}
		for _, e := range liveEntries {
			if seenSvc[e.ServiceName] {
				continue
			}
			var found version.ServiceSpec
			if sv := specFor(e.VersionID, e.ServiceName); sv != nil {
				found = *sv
			} else {
				found = version.ServiceSpec{Name: e.ServiceName, App: proj.Product, Tier: "M3", DeployMode: cmp.Or(e.TargetKind, "host")}
			}
			seenSvc[e.ServiceName] = true
			candidateServices = append(candidateServices, found)
		}
		if len(candidateServices) == 0 && explicitTarget {
			candidateServices = append(candidateServices, targetPV.Services...)
		}
	} else {
		candidateServices = targetPV.Services
	}

	orderedServices, err := version.OrderServices(candidateServices, proj.Scenario == ScenarioRollback)
	if err != nil {
		return nil, nil, err
	}
	digests := versionDigests{}
	target := digests.of(targetPV)
	// 仅比较现网命中的版本、服务与实际交付方式。同一服务的多台主机复用一次比较。
	changes := map[version.ServiceKey][]string{}
	upgradeChanges := func(id, name, kind string) ([]string, bool) {
		source, ok := versions[id]
		if !ok || id == targetPV.ID || source.Product != proj.Product {
			return nil, false
		}
		key := version.ServiceKey{VersionID: id, Name: name}
		if cats, ok := changes[key]; ok {
			return cats, true
		}
		var cats []string
		if prev, ok := digests.of(source)[name]; ok {
			for _, field := range target[name].UpgradeChanges(prev, kind) {
				cats = append(cats, field.Category)
			}
		} else {
			cats = []string{"新增服务"}
		}
		changes[key] = cats
		return cats, true
	}

	isDatabaseSvc := func(svc version.ServiceSpec, kind string, curVerID, tgtVerID string) bool {
		if kind == "database" || strings.TrimSpace(svc.SQLFile) != "" {
			return true
		}
		for _, vid := range []string{curVerID, tgtVerID} {
			if sv := specFor(vid, svc.Name); sv != nil && strings.TrimSpace(sv.SQLFile) != "" {
				return true
			}
		}
		return false
	}

	var items []PlanItem
	var removals []int
	nextItem := func(input PlanInput) PlanItem {
		input.Seq = len(items) + 1
		return PlanItem{PlanInput: input, ID: store.UID(), ProjectID: proj.ID, EnvID: proj.EnvID, ExecutionStatus: "pending", CheckStatus: "pending"}
	}
	planned := proj.plansTargets()
	var missingTargets []httpx.GateViolation
	matchedSelectedServices := 0
	for _, svc := range orderedServices {
		if hasExplicitSelection && !selectedSet[svc.Name] {
			continue
		}
		if hasExplicitSelection {
			matchedSelectedServices++
		}
		deployment := resolve(svc)
		if planned && deployment.Problem != "" {
			missingTargets = append(missingTargets, httpx.GateViolation{Gate: "plan", Code: "target_missing", Target: svc.Name, Message: deployment.Problem})
			continue
		}
		liveInstances := liveBySvc[svc.Name]
		targets := resolvePlannedTargets(proj.Product, svc, deployment, liveInstances, proj.Scenario)
		svcDigest := target[svc.Name].Combined
		replicas, spec := deployment.Replicas, maps.Clone(deployment.Spec)

		base := PlanInput{ServiceName: svc.Name, Tier: normalizeTier(svc.Tier),
			Replicas: replicas, Port: deployment.Port, Spec: spec, ToVersion: targetPV.Version, ToVersionID: targetPV.ID}
		for _, tgt := range targets {
			live, hasLive := liveByKey[instanceKey{svc.Name, tgt.key}]
			item := nextItem(base)
			item.TargetKey, item.TargetKind = tgt.key, tgt.kind
			item.DependsOn = slices.Clone(svc.DependsOn)
			if tgt.kind != "container" {
				item.TemplateRef = svc.TemplateRef
			}
			item.ArtifactRef, item.ArtifactDigest = firstArtifact(svc), svcDigest
			if hasLive {
				item.FromVersion = live.Version
				if planned {
					item.FromRevision = deploymentRevision(live)
				} else {
					item.useRunningSettings(live)
				}
			}

			if svc.DeployMode == "none" {
				item.skip("版本声明无需部署")
				items = append(items, item)
				continue
			}

			switch proj.Scenario {
			case ScenarioDeploy:
				item.Action = ActionInstall
				if hasLive {
					item.Reinstall = true
					if proj.matchesTargetVersion(live.VersionID, live.Version) {
						item.Reason = "重装已在运行的同版本实例"
					} else {
						item.Reason = fmt.Sprintf("覆盖安装（当前 %s → 目标 %s）", live.Version, targetPV.Version)
					}
				} else {
					item.Reason = "安装新服务实例"
				}
			case ScenarioUpgrade:
				cats, known := upgradeChanges(live.VersionID, svc.Name, tgt.kind)
				switch {
				case !hasLive:
					item.Action, item.Reason = ActionInstall, "现网台账中尚无该实例，按新增安装"
				case forceSet[svc.Name]:
					item.Action, item.Reinstall, item.Reason = ActionUpgrade, true, "已勾选强制重装"
				case tgt.kind == "host" && live.Port != item.Port:
					item.Action, item.Reason = ActionUpgrade, "主机服务端口变更，按新端口重新部署"
				case tgt.kind == "container" && (live.VersionID == targetPV.ID || known && len(cats) == 0):
					// 台账记的是渲染结果，不能与产品包摘要比较。绑定当前修订后再决定是否需要实际下发。
					item.Action = ActionUpgrade
					item.priorRenderDigest = live.ArtifactDigest
					item.Reason = "按当前采用的容器清单和现场参数核对渲染结果"
				case known && len(cats) == 0, live.VersionID == targetPV.ID && live.ArtifactDigest == svcDigest:
					item.skip("当前部署方式使用的内容无变化，跳过升级")
				case len(cats) > 0:
					item.Action = ActionUpgrade
					item.Reason = fmt.Sprintf("服务由 %s 升级至 %s（差异：%s）", live.Version, targetPV.Version, strings.Join(cats, "、"))
				default:
					item.Action = ActionUpgrade
					item.Reason = fmt.Sprintf("服务由 %s 升级至 %s（内容摘要存在差异）", live.Version, targetPV.Version)
				}
				if item.Action == ActionUpgrade {
					item.DiffCategories = cats
				}
			case ScenarioScaleOut:
				if tgt.kind == "container" && (!hasLive || live.RunningReplicas != replicas || !version.ResourceSpecMatches(live.RunningSpec, spec)) {
					item.Action = ActionScaleOut
					item.Reason = fmt.Sprintf("容器服务副本和规格调整至 %d 副本", replicas)
				} else if tgt.kind == "host" && !hasLive {
					item.Action = ActionScaleOut
					item.Reason = "扩容新增主机实例"
				} else {
					item.ToVersion, item.ToVersionID = live.Version, live.VersionID
					item.Port = live.Port
					item.skip("扩容跳过已有主机和规格未变的实例")
				}
				if item.Action == ActionScaleOut {
					entries := liveBySvc[svc.Name]
					if len(entries) == 0 || slices.ContainsFunc(entries, func(e site.LiveInventoryEntry) bool {
						return e.VersionID != targetPV.ID || e.Version != targetPV.Version
					}) {
						return nil, nil, &GateError{Status: http.StatusConflict, Message: "扩容服务的现网版本缺失或已变化，请核对台账后新建工程"}
					}
				}
			case ScenarioDialingTest:
				pv, ok := versions[live.VersionID]
				if !hasLive || !ok || pv.Product != proj.Product || pv.Version != live.Version {
					return nil, nil, &GateError{Status: http.StatusUnprocessableEntity, Message: "服务调测需要有效的现网版本，请核对实例台账"}
				}
				item.Action, item.ExecutionStatus = ActionCheck, "skipped"
				item.ToVersion, item.ToVersionID = live.Version, live.VersionID
				if live.TargetKind == "container" {
					item.RenderDigest = live.ArtifactDigest
				}
				item.Reason = "服务调测（仅执行健康检查）"
			case ScenarioRollback:
				var rbTargetPV version.ProductVersion
				var rbWarnPrefix string
				if explicitTarget {
					if !hasLive {
						item.skip("现网台账无该实例，无需回滚")
						break
					}
					if proj.matchesTargetVersion(live.VersionID, live.Version) {
						item.ToVersion, item.ToVersionID = live.Version, live.VersionID
						item.skip("当前已是目标版本，无需回滚")
						break
					}
					rbTargetPV = targetPV
					if !deployed[instanceKey{svc.Name, tgt.key}] {
						item.Warning = true
						rbWarnPrefix = fmt.Sprintf("警告：未找到该实例成功部署版本 %s 的记录；", targetPV.Version)
					}
				} else {
					if !hasLive || (live.PreviousVersionID == "" && live.PreviousVersion == "") {
						item.ToVersion, item.ToVersionID = live.Version, live.VersionID
						item.skip("无可回滚的版本")
						break
					}
					prevPV, ok := versions[live.PreviousVersionID]
					if !ok || prevPV.Product != proj.Product || prevPV.Version != live.PreviousVersion {
						if isDatabaseSvc(svc, tgt.kind, live.VersionID, prevPV.ID) {
							item.TargetKind = "database"
							item.ToVersion, item.ToVersionID = "", ""
							item.skipDatabaseRollback("上一版本不存在或无法唯一确定")
							break
						}
						return nil, nil, fmt.Errorf("服务 %s 的上一版本 %s（%s）不存在或无法唯一确定，无法生成回滚计划", svc.Name, live.PreviousVersion, live.PreviousVersionID)
					}
					rbTargetPV = prevPV
				}

				item.ToVersion, item.ToVersionID = rbTargetPV.Version, rbTargetPV.ID
				if isDatabaseSvc(svc, tgt.kind, live.VersionID, rbTargetPV.ID) {
					s.planDatabaseRollback(ctx, &item, live)
					item.Reason = rbWarnPrefix + item.Reason
					break
				}

				item.Action = ActionRollback
				item.ArtifactDigest = digests.of(rbTargetPV)[svc.Name].Combined
				if ps := specFor(rbTargetPV.ID, svc.Name); ps != nil {
					if tgt.kind != "container" {
						item.TemplateRef = ps.TemplateRef
					}
					item.ArtifactRef = firstArtifact(*ps)
				}
				if explicitTarget && live.Version == rbTargetPV.Version {
					item.Reason = rbWarnPrefix + fmt.Sprintf("当前版本与目标版本同名但编号不同，回滚至指定版本 %s", rbTargetPV.Version)
				} else if explicitTarget {
					item.Reason = rbWarnPrefix + fmt.Sprintf("由当前版本 %s 回滚至指定目标版本 %s", live.Version, rbTargetPV.Version)
				} else {
					item.Reason = fmt.Sprintf("由当前版本 %s 回滚至现网台账上一版本 %s", live.Version, rbTargetPV.Version)
				}
			}
			items = append(items, item)
		}

		if !planned || svc.DeployMode == "none" {
			continue
		}
		// 切换部署方式不会迁移或撤销原实例。保留提示与实际下线动作要明确区分。
		kind := deployment.Kind
		for _, le := range liveInstances {
			databaseMoved := kind == "database" && le.TargetKind == kind && len(targets) == 1 && targets[0].key != le.TargetKey
			if le.TargetKind == kind && !databaseMoved || le.TargetKey == "" {
				continue
			}
			item := nextItem(base)
			item.TargetKey, item.TargetKind = le.TargetKey, le.TargetKind
			item.FromVersion, item.ToVersion, item.ToVersionID = le.Version, le.Version, le.VersionID
			item.useRunningSettings(le)
			item.Warning = true
			if databaseMoved {
				item.skip("数据库连接已变更，本次保留原库，不会迁移或删除原库数据")
			} else {
				item.skip("部署方式已变更，本次保留该现网实例。如需下线，请单独处理")
			}
			items = append(items, item)
		}
		if kind == "host" {
			plannedKeys := make(map[string]bool, len(targets))
			for _, t := range targets {
				plannedKeys[t.key] = true
			}
			for _, le := range liveInstances {
				if le.TargetKind != "host" || le.TargetKey == "" || plannedKeys[le.TargetKey] {
					continue
				}
				item := nextItem(base)
				item.TargetKey, item.TargetKind, item.FromVersion = le.TargetKey, "host", le.Version
				item.useRunningSettings(le)
				if proj.Scenario == ScenarioScaleOut {
					item.Warning = true
					item.skip(fmt.Sprintf("警告：规划中已移除的实例（%s@%s），请用版本部署或单独下线", svc.Name, le.TargetKey))
				} else {
					removals = append(removals, len(items))
					item.Action = ActionRemove
					item.ToVersion, item.ToVersionID = le.Version, le.VersionID
				}
				items = append(items, item)
			}
		}
	}

	if hasExplicitSelection && matchedSelectedServices != len(selectedSet) {
		var fe httpx.FieldErrors
		fe.Add("selectedServices", "所选服务不在当前版本或现网服务范围内，请核对服务范围后重新生成计划")
		return nil, nil, fe.Err()
	}

	if len(missingTargets) != 0 {
		return nil, nil, &GateError{Status: http.StatusUnprocessableEntity, Message: "请在部署规划补齐目标主机或调整服务范围", Violations: missingTargets}
	}

	// The selector only lists target services. Missing services cannot be
	// selected, so always persist their informational skips in inventory order.
	if planned {
		known := map[string]bool{}
		for _, sv := range targetPV.Services {
			known[sv.Name] = true
		}
		for _, le := range liveEntries {
			if known[le.ServiceName] {
				continue
			}
			known[le.ServiceName] = true
			item := nextItem(PlanInput{
				ServiceName: le.ServiceName, TargetKey: "service:" + le.ServiceName, TargetKind: "external",
				ToVersion: targetPV.Version, ToVersionID: targetPV.ID, Tier: "M3",
			})
			item.Warning = true
			item.skip(missingServiceWarning(le.ServiceName))
			items = append(items, item)
		}
	}

	if len(items) == 0 {
		return nil, nil, errors.New("未生成任何计划项，请检查目标版本服务与现场部署规划")
	}

	// 版本部署只在主机移出规划时读取其现网卸载脚本。
	if proj.Scenario == ScenarioDeploy && len(removals) > 0 {
		var oldIDs []string
		for _, n := range removals {
			if id := items[n].ToVersionID; id != targetPV.ID {
				oldIDs = append(oldIDs, id)
			}
		}
		old, err := s.VersionService.AvailableVersions(ctx, oldIDs)
		if err != nil {
			return nil, nil, versionReadError()
		}
		maps.Copy(versions, old)
	}
	for _, n := range removals {
		it := &items[n]
		live := liveByKey[instanceKey{it.ServiceName, it.TargetKey}]
		if err := bindRemoval(it, live, versions[it.ToVersionID], digests); err != nil {
			return nil, nil, err
		}
	}

	// 在预览前核对可执行项的部署方式和脚本。
	issues := map[string]string{}
	for i := range items {
		it := &items[i]
		if it.Action == ActionSkip || it.Action == ActionCheck || it.Action == ActionRemove {
			continue
		}
		itemPV := versions[it.ToVersionID]
		if itemPV.ID == "" || itemPV.Product != proj.Product {
			issues[it.ServiceName] = fmt.Sprintf("服务 %s 的目标版本不可用，请重新核对工程", it.ServiceName)
			continue
		}
		svcSpec := specFor(itemPV.ID, it.ServiceName)
		if svcSpec == nil {
			issues[it.ServiceName] = fmt.Sprintf("服务 %s 不在所选目标版本中", it.ServiceName)
			continue
		}
		if derr := svcSpec.CheckDeployment(itemPV.ScriptForPlan(it.ServiceName, "install") != nil); derr != nil {
			issues[it.ServiceName] = derr.Error()
			continue
		}
		if !svcSpec.Supports(it.TargetKind) {
			issues[it.ServiceName] = fmt.Sprintf("服务 %s 的版本不支持计划中的目标类型", it.ServiceName)
			continue
		}
		if it.TargetKind == "host" {
			if sc := itemPV.ScriptForPlan(it.ServiceName, it.Action); sc != nil {
				it.ScriptName = sc.Name
			}
		}
	}
	for i := range items {
		if msg, ok := issues[items[i].ServiceName]; ok && items[i].Action != ActionSkip && items[i].Action != ActionCheck && items[i].Action != ActionRemove {
			items[i].PlanIssue = msg
		}
	}
	snapshotPlanTemplates(proj, items, versions)
	return items, versions, nil
}

// Bind only after rollback and removal have selected their per-instance
// versions. Use the environment-scoped documents already loaded by the planner.
func snapshotPlanTemplates(proj Project, items []PlanItem, versions map[string]version.ProductVersion) {
	type key struct{ id, version, service, ref string }
	rows := make(map[key][]int)
	for i, it := range items {
		if it.ToVersionID == "" || strings.TrimSpace(it.TemplateRef) == "" || it.TargetKind == "container" {
			continue
		}
		k := key{it.ToVersionID, it.ToVersion, it.ServiceName, it.TemplateRef}
		rows[k] = append(rows[k], i)
	}
	for _, pv := range versions {
		if pv.Product != proj.Product {
			continue
		}
		for _, sv := range pv.Services {
			indices := rows[key{pv.ID, pv.Version, sv.Name, sv.TemplateRef}]
			if len(indices) == 0 {
				continue
			}
			value := planTemplateVersion(sv.TemplateDoc)
			digest := sv.TemplateDigest()
			for _, i := range indices {
				items[i].TemplateVersion = value
				items[i].TemplateDigest = digest
			}
		}
	}
}

// 版本号用于展示，完整定义由 TemplateDigest 参与计划校验。
func planTemplateVersion(raw json.RawMessage) string {
	var doc struct {
		Version string `json:"version"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return ""
	}
	return doc.Version
}

// 回滚与调测按实例保留端口和运行容量。台账还包含当前镜像，不能用来覆盖目标版本。
func (it *PlanItem) useRunningSettings(live site.LiveInventoryEntry) {
	it.Port = live.Port
	it.Replicas = max(1, live.RunningReplicas)
	it.Spec = maps.Clone(live.RunningSpec)
	delete(it.Spec, "image")
}

type plannedTarget struct {
	kind string
	key  string
}

func resolvePlannedTargets(product string, svc version.ServiceSpec, deployment site.DeploymentTarget, live []site.LiveInventoryEntry, scenario string) []plannedTarget {
	if (scenario == ScenarioRollback || scenario == ScenarioDialingTest) && len(live) != 0 {
		// 只操作现网，规划中的新主机还没有可回滚或调测的实例。
		out := make([]plannedTarget, 0, len(live))
		for _, instance := range live {
			out = append(out, plannedTarget{kind: instance.TargetKind, key: instance.TargetKey})
		}
		return out
	}
	switch deployment.Kind {
	case "external":
		return []plannedTarget{{kind: "external", key: "none:" + svc.Name}}
	case "container":
		return []plannedTarget{{kind: "container", key: step.ContainerTargetKey(product, svc.Name)}}
	case "database":
		return []plannedTarget{{kind: "database", key: dbconn.TargetKey(product, deployment.Databases[0])}}
	}
	var out []plannedTarget
	for _, host := range deployment.Hosts {
		out = append(out, plannedTarget{kind: "host", key: host})
	}
	return out
}

type versionDigests map[string]map[string]version.ServiceComponentDigests

func (d versionDigests) of(pv version.ProductVersion) map[string]version.ServiceComponentDigests {
	if d[pv.ID] == nil {
		d[pv.ID] = version.ComputeServiceComponentDigests(pv)
	}
	return d[pv.ID]
}

func normalizeTier(t string) string { return cmp.Or(t, "M3") }

func toStringSet(in []string) map[string]bool {
	out := make(map[string]bool, len(in))
	for _, v := range in {
		if t := strings.TrimSpace(v); t != "" {
			out[t] = true
		}
	}
	return out
}

func (p Project) matchesTargetVersion(id, label string) bool {
	return id != "" && id == p.TargetVersionID && label == p.TargetVersion
}

// Collect prior deployments for all selected instances in one read.
// Only an exact previous version or a successful execution on the same
// instance counts. A waiver must refer to the check, not the action.
func (s *Service) deployedRollbackTargets(ctx context.Context, p Project, live []site.LiveInventoryEntry, selected map[string]bool) (map[instanceKey]bool, error) {
	known := make(map[instanceKey]bool)
	var services, targets pq.StringArray
	for _, e := range live {
		if len(selected) > 0 && !selected[e.ServiceName] || p.matchesTargetVersion(e.VersionID, e.Version) {
			continue
		}
		if p.matchesTargetVersion(e.PreviousVersionID, e.PreviousVersion) {
			known[instanceKey{e.ServiceName, e.TargetKey}] = true
			continue
		}
		services, targets = append(services, e.ServiceName), append(targets, e.TargetKey)
	}
	if len(services) == 0 {
		return known, nil
	}
	err := store.EachRow(ctx, s.DB, func(rows *sql.Rows) error {
		var key instanceKey
		if err := rows.Scan(&key.service, &key.target); err != nil {
			return err
		}
		known[key] = true
		return nil
	}, `SELECT DISTINCT i.service_name, i.target_key
 FROM delivery_v2_plan_items i JOIN delivery_v2_projects p ON p.id=i.project_id AND p.environment_id=i.environment_id
 WHERE i.environment_id=$1 AND p.product=$2
   AND (i.service_name,i.target_key) IN (SELECT * FROM unnest($3::text[], $4::text[]))
   AND i.action IN ('install','upgrade','rollback','scale_out')
   AND (NOT i.waived OR i.check_status='waived')
   AND i.execution_status IN ('succeeded','succeeded_with_warnings')
   AND i.to_version_id=$5 AND i.to_version=$6`,
		p.EnvID, p.Product, services, targets, p.TargetVersionID, p.TargetVersion)
	return known, err
}

// SummarizePlanNotices extracts UI-visible plan warnings, reinstall targets, and databases skipped during rollback (B12/B13).
func SummarizePlanNotices(scenario string, items []PlanItem) (skippedDBs []string, warnings []string, reinstallItems []string) {
	seenDB := map[string]bool{}
	seenWarn := map[string]bool{}
	seenReinst := map[string]bool{}
	for _, it := range items {
		if scenario == ScenarioRollback && it.TargetKind == "database" && it.Action == ActionSkip &&
			it.ManualRollback && !seenDB[it.ServiceName] {
			seenDB[it.ServiceName] = true
			skippedDBs = append(skippedDBs, it.ServiceName)
		}
		if it.Reinstall {
			label := fmt.Sprintf("%s@%s", it.ServiceName, it.TargetKey)
			if !seenReinst[label] {
				seenReinst[label] = true
				reinstallItems = append(reinstallItems, label)
			}
		}
		if !it.Warning {
			continue
		}
		warning := it.Reason
		if it.TargetKind != "external" || it.TargetKey != "service:"+it.ServiceName {
			warning = fmt.Sprintf("%s [%s]：%s", it.ServiceName, it.TargetKey, strings.TrimPrefix(it.Reason, "警告："))
		}
		if warning != "" && !seenWarn[warning] {
			seenWarn[warning] = true
			warnings = append(warnings, warning)
		}
	}
	return skippedDBs, warnings, reinstallItems
}

const (
	MinOverallTimeoutSeconds = 3600
	MaxOverallTimeoutSeconds = 86400
)

// EffectiveBatchSize resolves the rolling batch size for a service step (B10/B11):
// override > manifest failurePolicy.batchSize > rolling default (1 for upgrade/rollback with >=2 instances) > 0 (parallel).
func EffectiveBatchSize(scenario string, instanceCount, manifestBatchSize, overrideBatchSize int) int {
	if overrideBatchSize > 0 {
		return overrideBatchSize
	}
	if manifestBatchSize > 0 {
		return manifestBatchSize
	}
	if (scenario == ScenarioUpgrade || scenario == ScenarioRollback) && instanceCount >= 2 {
		return 1
	}
	return 0
}

type serviceAction struct {
	version.ServiceKey
	action   string
	database string
}

func (it *PlanItem) groupKey() serviceAction {
	key := serviceAction{ServiceKey: version.ServiceKey{VersionID: it.ToVersionID, Name: it.ServiceName}, action: it.Action}
	// SQL 回退链属于单个现网连接，每个数据库单独执行事务。
	if it.TargetKind == "database" {
		key.database = it.TargetKey
	}
	return key
}

func (it *PlanItem) executionStepKey() string {
	if it.TargetKind == "database" {
		return "db:" + it.ID
	}
	return "svc:" + it.ServiceName + ":" + it.Action + ":" + it.ToVersionID
}

type ServiceStepGroup struct {
	StepKey, ServiceName, Tier string
	Items                      []*PlanItem
	DependsOn                  []string
}

// GroupPlanItemsForExecution 按服务、动作和版本合并，保留首次出现的顺序。
// 只引用原计划的条目，不为每台主机复制整份计划输入和历史。
func GroupPlanItemsForExecution(items []PlanItem, reverse bool) []ServiceStepGroup {
	indices := make(map[serviceAction]int)
	var groups []ServiceStepGroup
	for i := range items {
		it := &items[i]
		key := it.groupKey()
		j, ok := indices[key]
		if !ok {
			j = len(groups)
			indices[key] = j
			groups = append(groups, ServiceStepGroup{StepKey: it.executionStepKey(), ServiceName: it.ServiceName, Tier: normalizeTier(it.Tier)})
		}
		groups[j].Items = append(groups[j].Items, it)
	}
	// M1、M2 层内串行，M3 层内只等待明确的前置服务。回滚时逐条反转同一组依赖边。
	tiers := []string{"M1", "M2", "M3"}
	if reverse {
		slices.Reverse(tiers)
	}
	m3 := make(map[string][]*ServiceStepGroup)
	previous := make([]string, 0, len(groups))
	for _, tier := range tiers {
		start := len(previous)
		for i := range groups {
			g := &groups[i]
			if g.Tier != tier {
				continue
			}
			g.DependsOn = slices.Clone(previous[:start])
			if tier == "M3" {
				m3[g.ServiceName] = append(m3[g.ServiceName], g)
			} else if len(previous) > start {
				g.DependsOn = append(g.DependsOn, previous[len(previous)-1])
			}
			previous = append(previous, g.StepKey)
		}
	}
	for i := range groups {
		g := &groups[i]
		if g.Tier != "M3" {
			continue
		}
		seen := map[string]bool{}
		for _, name := range g.Items[0].DependsOn {
			if name == g.ServiceName || seen[name] {
				continue
			}
			seen[name] = true
			for _, parent := range m3[name] {
				to, from := g, parent
				if reverse {
					to, from = parent, g
				}
				to.DependsOn = append(to.DependsOn, from.StepKey)
			}
		}
	}
	return groups
}
