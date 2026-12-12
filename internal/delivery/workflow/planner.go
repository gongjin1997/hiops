package workflow

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/httpx"
	"hiops/internal/store"
)

// ComputePlanDigest computes the canonical immutable SHA-256 digest of a delivery plan
// used to bind Change approval (方案 6.14 / 问题 38 / P5-03).
func ComputePlanDigest(product, scenario, targetVersionID string, items []PlanItem) string {
	type canonicalItem struct {
		ServiceName    string            `json:"serviceName"`
		TargetKey      string            `json:"targetKey"`
		TargetKind     string            `json:"targetKind"`
		Action         string            `json:"action"`
		FromVersion    string            `json:"fromVersion"`
		ToVersion      string            `json:"toVersion"`
		ToVersionID    string            `json:"toVersionId"`
		DeployMode     string            `json:"deployMode"`
		TemplateRef    string            `json:"templateRef"`
		ArtifactDigest string            `json:"artifactDigest"`
		Replicas       int               `json:"replicas"`
		Spec           map[string]string `json:"spec"`
	}
	canon := make([]canonicalItem, 0, len(items))
	for _, it := range items {
		canon = append(canon, canonicalItem{
			ServiceName:    it.ServiceName,
			TargetKey:      it.TargetKey,
			TargetKind:     it.TargetKind,
			Action:         it.Action,
			FromVersion:    it.FromVersion,
			ToVersion:      it.ToVersion,
			ToVersionID:    it.ToVersionID,
			DeployMode:     it.DeployMode,
			TemplateRef:    it.TemplateRef,
			ArtifactDigest: it.ArtifactDigest,
			Replicas:       it.Replicas,
			Spec:           it.Spec,
		})
	}
	slices.SortFunc(canon, func(a, b canonicalItem) int {
		if c := strings.Compare(a.ServiceName, b.ServiceName); c != 0 {
			return c
		}
		return strings.Compare(a.TargetKey, b.TargetKey)
	})
	payload, _ := json.Marshal(struct {
		Product         string          `json:"product"`
		Scenario        string          `json:"scenario"`
		TargetVersionID string          `json:"targetVersionId"`
		Items           []canonicalItem `json:"items"`
	}{
		Product:         product,
		Scenario:        scenario,
		TargetVersionID: targetVersionID,
		Items:           canon,
	})
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:])
}

func (s *Service) buildPlanItems(ctx context.Context, proj Project) ([]PlanItem, version.ProductVersion, error) {
	if s.VersionService == nil || s.SiteService == nil {
		return nil, version.ProductVersion{}, errors.New("未挂载产品版本或现场服务")
	}

	// Load target version when specified (optional for rollback/dialingTest).
	var targetPV version.ProductVersion
	var err error
	if proj.TargetVersionID != "" {
		targetPV, err = s.VersionService.GetVersion(ctx, proj.TargetVersionID)
		if err != nil {
			return nil, version.ProductVersion{}, fmt.Errorf("目标产品版本不存在: %w", err)
		}
	}

	// Load live inventory for this env & product.
	liveEntries, err := s.SiteService.ListLiveInventory(ctx, proj.EnvID, proj.Product, "")
	if err != nil {
		return nil, version.ProductVersion{}, err
	}
	liveByKey := make(map[string]site.LiveInventoryEntry, len(liveEntries))
	liveBySvc := make(map[string][]site.LiveInventoryEntry)
	for _, e := range liveEntries {
		liveByKey[e.ServiceName+"|"+e.TargetKey] = e
		liveBySvc[e.ServiceName] = append(liveBySvc[e.ServiceName], e)
	}

	// If dialingTest or rollback without explicit targetVersionID, infer from live inventory.
	if targetPV.ID == "" {
		for _, e := range liveEntries {
			if e.VersionID != "" {
				if pv, gerr := s.VersionService.GetVersion(ctx, e.VersionID); gerr == nil {
					targetPV = pv
					break
				}
			}
		}
	}

	sitePlan, err := s.SiteService.GetSitePlan(ctx, proj.EnvID, proj.Product, targetPV.ID)
	if err != nil {
		return nil, version.ProductVersion{}, err
	}
	bindingBySvc := make(map[string]site.ServiceBinding, len(sitePlan.Bindings))
	for _, b := range sitePlan.Bindings {
		bindingBySvc[b.ServiceName] = b
	}

	selectedSet := toStringSet(proj.SelectedServices)
	forceSet := toStringSet(proj.ForceReinstall)

	// Index artifacts & scripts of target version by service for digest calculation.
	serviceArtifactDigest := computeVersionServiceDigests(targetPV)
	orderedServices := orderServicesByDAGOrTier(targetPV.Services)

	// Precompute version diff sets for upgrade scenario (from liveVersionID -> changed services).
	changedBySourceVer := map[string]map[string]bool{}
	if proj.Scenario == ScenarioUpgrade && targetPV.ID != "" {
		sourceIDs := map[string]bool{}
		for _, e := range liveEntries {
			if e.VersionID != "" && e.VersionID != targetPV.ID {
				sourceIDs[e.VersionID] = true
			}
		}
		for srcID := range sourceIDs {
			if diff, derr := s.VersionService.DiffVersions(ctx, srcID, targetPV.ID); derr == nil {
				ch := map[string]bool{}
				for _, sc := range diff.Services {
					if sc.Action != "unchanged" {
						ch[sc.ServiceName] = true
					}
				}
				changedBySourceVer[srcID] = ch
			}
		}
	}

	// Cache previous versions for rollback scenario.
	prevVersionCache := map[string]version.ProductVersion{}
	loadPrevVersion := func(verID, verStr string) (version.ProductVersion, bool) {
		if verID != "" {
			if pv, ok := prevVersionCache[verID]; ok {
				return pv, true
			}
			if pv, gerr := s.VersionService.GetVersion(ctx, verID); gerr == nil {
				prevVersionCache[verID] = pv
				return pv, true
			}
		}
		if verStr != "" {
			list, lerr := s.VersionService.ListVersions(ctx, proj.EnvID, proj.Product, 200)
			if lerr == nil {
				for _, v := range list {
					if v.Version == verStr {
						if pv, gerr := s.VersionService.GetVersion(ctx, v.ID); gerr == nil {
							prevVersionCache[pv.ID] = pv
							return pv, true
						}
					}
				}
			}
		}
		return version.ProductVersion{}, false
	}

	var items []PlanItem
	seq := 0
	for _, svc := range orderedServices {
		if len(selectedSet) > 0 && !selectedSet[svc.Name] {
			continue
		}
		binding := bindingBySvc[svc.Name]
		targets := resolvePlannedTargets(svc, binding, liveBySvc[svc.Name], proj.Scenario)
		svcDigest := serviceArtifactDigest[svc.Name]
		firstArt := ""
		if len(svc.ArtifactRefs) > 0 {
			firstArt = svc.ArtifactRefs[0]
		}
		replicas := binding.Replicas
		if replicas <= 0 {
			replicas = svc.DefaultReplicas
			if replicas <= 0 {
				replicas = 1
			}
		}
		spec := maps.Clone(svc.DefaultSpec)
		if len(binding.Spec) > 0 {
			spec = maps.Clone(binding.Spec)
		}

		for _, tgt := range targets {
			seq++
			live, hasLive := liveByKey[svc.Name+"|"+tgt.key]
			item := PlanItem{
				ID:              store.UID(),
				ProjectID:       proj.ID,
				EnvID:           proj.EnvID,
				Seq:             seq,
				ServiceName:     svc.Name,
				TargetKey:       tgt.key,
				TargetKind:      tgt.kind,
				Tier:            normalizeTier(svc.Tier),
				DependsOn:       append([]string(nil), svc.DependsOn...),
				DeployMode:      svc.DeployMode,
				TemplateRef:     svc.TemplateRef,
				ArtifactRef:     firstArt,
				ArtifactDigest:  svcDigest,
				Replicas:        replicas,
				Spec:            spec,
				ExecutionStatus: "pending",
				CheckStatus:     "pending",
			}
			if hasLive {
				item.FromVersion = live.Version
			}

			if svc.DeployMode == "none" {
				item.Action = ActionSkip
				item.ExecutionStatus = "skipped"
				item.CheckStatus = "passed"
				item.ToVersion = targetPV.Version
				item.ToVersionID = targetPV.ID
				item.Reason = "版本声明无需部署"
				items = append(items, item)
				continue
			}

			switch proj.Scenario {
			case ScenarioDeploy:
				item.Action = ActionInstall
				item.ToVersion = targetPV.Version
				item.ToVersionID = targetPV.ID
				item.Reason = "全量部署安装服务实例"
			case ScenarioUpgrade:
				item.ToVersion = targetPV.Version
				item.ToVersionID = targetPV.ID
				changed := false
				switch {
				case forceSet[svc.Name]:
					changed = true
					item.Reason = "已勾选强制重装"
				case !hasLive:
					changed = true
					item.Action = ActionInstall
					item.Reason = "现网台账中尚无该实例，按新增安装"
				case live.VersionID == targetPV.ID && live.ArtifactDigest == svcDigest:
					changed = false
				case live.VersionID != "":
					if chMap, ok := changedBySourceVer[live.VersionID]; ok {
						changed = chMap[svc.Name]
					} else {
						changed = live.Version != targetPV.Version || live.ArtifactDigest != svcDigest
					}
				default:
					changed = live.Version != targetPV.Version || live.ArtifactDigest != svcDigest
				}
				if item.Action == "" {
					if changed {
						item.Action = ActionUpgrade
						if item.Reason == "" {
							item.Reason = fmt.Sprintf("服务由 %s 升级至 %s（制品/模板/脚本存在差异）", live.Version, targetPV.Version)
						}
					} else {
						item.Action = ActionSkip
						item.ExecutionStatus = "skipped"
						item.CheckStatus = "passed"
						item.Reason = "版本制品、模板及脚本无变化，跳过升级"
					}
				}
			case ScenarioScaleOut:
				item.ToVersion = targetPV.Version
				item.ToVersionID = targetPV.ID
				if tgt.kind == "container" {
					if hasLive && live.RunningReplicas == replicas && specMatchesPlanned(live.RunningSpec, spec) && !forceSet[svc.Name] {
						item.Action = ActionSkip
						item.ExecutionStatus = "skipped"
						item.CheckStatus = "passed"
						item.Reason = "容器服务副本与规格与现网一致，跳过"
					} else {
						item.Action = ActionScaleOut
						item.Reason = fmt.Sprintf("容器服务副本/规格扩容至 %d 副本", replicas)
					}
				} else {
					if hasLive && !forceSet[svc.Name] {
						item.Action = ActionSkip
						item.ExecutionStatus = "skipped"
						item.CheckStatus = "passed"
						item.Reason = "主机已在现网台账中运行，扩容跳过存量主机"
					} else {
						item.Action = ActionScaleOut
						item.Reason = "扩容新增主机实例"
					}
				}
			case ScenarioDialingTest:
				item.Action = ActionCheck
				item.ExecutionStatus = "skipped"
				item.CheckStatus = "pending"
				if hasLive {
					item.ToVersion = live.Version
					item.ToVersionID = live.VersionID
				} else {
					item.ToVersion = targetPV.Version
					item.ToVersionID = targetPV.ID
				}
				item.Reason = "服务调测（仅执行健康检查）"
			case ScenarioRollback:
				if !hasLive || (live.PreviousVersionID == "" && live.PreviousVersion == "") {
					item.Action = ActionSkip
					item.ExecutionStatus = "skipped"
					item.CheckStatus = "passed"
					item.ToVersion = live.Version
					item.ToVersionID = live.VersionID
					item.Reason = "现网台账无上一版本记录，无需回滚"
				} else {
					prevPV, ok := loadPrevVersion(live.PreviousVersionID, live.PreviousVersion)
					if !ok {
						return nil, version.ProductVersion{}, fmt.Errorf("服务 %s 的上一版本 %s（%s）在版本库中不存在，无法生成回滚计划", svc.Name, live.PreviousVersion, live.PreviousVersionID)
					}
					prevDigests := computeVersionServiceDigests(prevPV)
					item.Action = ActionRollback
					item.ToVersion = prevPV.Version
					item.ToVersionID = prevPV.ID
					item.ArtifactDigest = prevDigests[svc.Name]
					for _, ps := range prevPV.Services {
						if ps.Name == svc.Name {
							item.TemplateRef = ps.TemplateRef
							if len(ps.ArtifactRefs) > 0 {
								item.ArtifactRef = ps.ArtifactRefs[0]
							}
							break
						}
					}
					item.Reason = fmt.Sprintf("由当前版本 %s 回滚至现网台账上一版本 %s", live.Version, prevPV.Version)
				}
			}
			items = append(items, item)
		}
	}

	if len(items) == 0 {
		return nil, targetPV, errors.New("未生成任何计划项，请检查目标版本服务与现场部署规划")
	}

	// B02 第 1 步: Validate every executable plan item has a real deploy mechanism (no silent startStep!).
	var violations []httpx.GateViolation
	seenBadSvc := map[string]bool{}
	for _, it := range items {
		if it.Action == ActionSkip || it.Action == ActionCheck {
			continue
		}
		itemPV := targetPV
		if it.ToVersionID != "" && it.ToVersionID != targetPV.ID {
			if loaded, ok := prevVersionCache[it.ToVersionID]; ok {
				itemPV = loaded
			} else if loaded, gerr := s.VersionService.GetVersion(ctx, it.ToVersionID); gerr == nil {
				itemPV = loaded
			}
		}
		var svcSpec version.ServiceSpec
		for _, sv := range itemPV.Services {
			if sv.Name == it.ServiceName {
				svcSpec = sv
				break
			}
		}
		if derr := version.ValidateServiceDeployability(svcSpec, itemPV.Scripts); derr != nil {
			if !seenBadSvc[it.ServiceName] {
				seenBadSvc[it.ServiceName] = true
				violations = append(violations, httpx.GateViolation{
					Gate:    "deploy_mode",
					Code:    "DEPLOY_MODE_UNSUPPORTED",
					Message: derr.Error(),
					Target:  it.ServiceName,
				})
			}
		}
	}
	if len(violations) > 0 {
		msgs := make([]string, 0, len(violations))
		for _, v := range violations {
			msgs = append(msgs, v.Message)
		}
		return nil, targetPV, &GateError{
			Status:     422,
			Message:    "计划包含缺少可执行部署方式的服务：" + strings.Join(msgs, "；"),
			Violations: violations,
		}
	}
	return items, targetPV, nil
}

type plannedTarget struct {
	kind string
	key  string
}

func resolvePlannedTargets(svc version.ServiceSpec, binding site.ServiceBinding, live []site.LiveInventoryEntry, scenario string) []plannedTarget {
	if svc.DeployMode == "none" {
		return []plannedTarget{{kind: "external", key: "none:" + svc.Name}}
	}
	if svc.DeployMode == "container" || svc.ContainerManifest != "" {
		return []plannedTarget{{kind: "container", key: "container:" + svc.Name}}
	}
	if svc.SQLFile != "" {
		return []plannedTarget{{kind: "database", key: "database:" + svc.Name}}
	}
	seen := map[string]bool{}
	var out []plannedTarget
	if scenario == ScenarioRollback || scenario == ScenarioDialingTest {
		for _, e := range live {
			if e.TargetKey != "" && !seen[e.TargetKey] {
				seen[e.TargetKey] = true
				kind := e.TargetKind
				if kind == "" {
					kind = "host"
				}
				out = append(out, plannedTarget{kind: kind, key: e.TargetKey})
			}
		}
	}
	for _, h := range binding.Hosts {
		h = strings.TrimSpace(h)
		if h != "" && !seen[h] {
			seen[h] = true
			out = append(out, plannedTarget{kind: "host", key: h})
		}
	}
	// If no hosts in binding for dialingTest/rollback, live already populated above.
	return out
}

func computeVersionServiceDigests(pv version.ProductVersion) map[string]string {
	artByID := make(map[string]version.ArtifactEntry, len(pv.Artifacts))
	for _, a := range pv.Artifacts {
		artByID[a.ID] = a
	}
	scriptsBySvc := map[string][]string{}
	for _, sc := range pv.Scripts {
		scriptsBySvc[sc.Service] = append(scriptsBySvc[sc.Service], sc.Name+":"+sc.SHA256)
	}
	out := make(map[string]string, len(pv.Services))
	for _, svc := range pv.Services {
		h := sha256.New()
		_, _ = h.Write([]byte(svc.Name + "|" + svc.TemplateRef + "|" + svc.SQLFile + "|" + svc.ContainerManifest + "\n"))
		for _, ref := range svc.ArtifactRefs {
			if a, ok := artByID[ref]; ok {
				_, _ = h.Write([]byte("art:" + a.ID + ":" + a.ChecksumSHA256 + "\n"))
			}
		}
		scs := scriptsBySvc[svc.Name]
		slices.Sort(scs)
		for _, sc := range scs {
			_, _ = h.Write([]byte("script:" + sc + "\n"))
		}
		out[svc.Name] = hex.EncodeToString(h.Sum(nil))
	}
	return out
}

// orderServicesByDAGOrTier implements User Decision D4:
// if any service declares explicit DependsOn, topologically sort respecting DependsOn (tie-breaking by tier/name);
// otherwise derive implicit M1 -> M2 -> M3 sequential/parallel order.
func orderServicesByDAGOrTier(services []version.ServiceSpec) []version.ServiceSpec {
	if len(services) <= 1 {
		return append([]version.ServiceSpec(nil), services...)
	}
	hasExplicit := false
	byName := make(map[string]version.ServiceSpec, len(services))
	for _, s := range services {
		byName[s.Name] = s
		if len(s.DependsOn) > 0 {
			hasExplicit = true
		}
	}
	tierRank := func(t string) int {
		switch normalizeTier(t) {
		case "M1":
			return 1
		case "M2":
			return 2
		default:
			return 3
		}
	}
	if !hasExplicit {
		out := append([]version.ServiceSpec(nil), services...)
		slices.SortFunc(out, func(a, b version.ServiceSpec) int {
			if ra, rb := tierRank(a.Tier), tierRank(b.Tier); ra != rb {
				return ra - rb
			}
			return strings.Compare(a.Name, b.Name)
		})
		return out
	}
	inDeg := make(map[string]int, len(services))
	dependents := make(map[string][]string, len(services))
	for _, s := range services {
		inDeg[s.Name] = 0
	}
	for _, s := range services {
		for _, dep := range s.DependsOn {
			if _, ok := byName[dep]; ok {
				inDeg[s.Name]++
				dependents[dep] = append(dependents[dep], s.Name)
			}
		}
	}
	var ready []string
	for name, deg := range inDeg {
		if deg == 0 {
			ready = append(ready, name)
		}
	}
	sortReady := func() {
		slices.SortFunc(ready, func(a, b string) int {
			if ra, rb := tierRank(byName[a].Tier), tierRank(byName[b].Tier); ra != rb {
				return ra - rb
			}
			return strings.Compare(a, b)
		})
	}
	var out []version.ServiceSpec
	for len(ready) > 0 {
		sortReady()
		cur := ready[0]
		ready = ready[1:]
		out = append(out, byName[cur])
		for _, next := range dependents[cur] {
			inDeg[next]--
			if inDeg[next] == 0 {
				ready = append(ready, next)
			}
		}
	}
	// Fallback append if malformed cycle ever slipped past validation.
	if len(out) < len(services) {
		placed := map[string]bool{}
		for _, s := range out {
			placed[s.Name] = true
		}
		for _, s := range services {
			if !placed[s.Name] {
				out = append(out, s)
			}
		}
	}
	return out
}

func normalizeTier(t string) string {
	switch strings.ToUpper(strings.TrimSpace(t)) {
	case "1", "M1":
		return "M1"
	case "2", "M2":
		return "M2"
	default:
		return "M3"
	}
}

func toStringSet(in []string) map[string]bool {
	out := make(map[string]bool, len(in))
	for _, v := range in {
		if t := strings.TrimSpace(v); t != "" {
			out[t] = true
		}
	}
	return out
}

func specMatchesPlanned(liveSpec, planned map[string]string) bool {
	for k, want := range planned {
		if strings.TrimSpace(want) == "" {
			continue
		}
		if strings.TrimSpace(liveSpec[k]) != strings.TrimSpace(want) {
			return false
		}
	}
	return true
}
