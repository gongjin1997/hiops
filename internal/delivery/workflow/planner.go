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
	"slices"
	"strings"

	"hiops/internal/delivery/k8s"
	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/environment"
	"hiops/internal/httpx"
	"hiops/internal/store"
)

// ComputePlanDigest computes the canonical immutable SHA-256 digest of a delivery plan,
// including execution order (Seq & Tier per Decision D4).
func ComputePlanDigest(product, scenario, targetVersionID string, items []PlanItem) string {
	type canonicalItem struct {
		Seq                int               `json:"seq"`
		Tier               string            `json:"tier"`
		ServiceName        string            `json:"serviceName"`
		TargetKey          string            `json:"targetKey"`
		TargetKind         string            `json:"targetKind"`
		Action             string            `json:"action"`
		FromVersion        string            `json:"fromVersion"`
		ToVersion          string            `json:"toVersion"`
		ToVersionID        string            `json:"toVersionId"`
		DeployMode         string            `json:"deployMode"`
		TemplateRef        string            `json:"templateRef"`
		ManifestRevisionID string            `json:"manifestRevisionId"`
		RenderDigest       string            `json:"renderDigest"`
		ArtifactDigest     string            `json:"artifactDigest"`
		Replicas           int               `json:"replicas"`
		Spec               map[string]string `json:"spec"`
	}
	canon := make([]canonicalItem, 0, len(items))
	for i, it := range items {
		seq := it.Seq
		if seq <= 0 {
			seq = i + 1
		}
		canon = append(canon, canonicalItem{
			Seq:                seq,
			Tier:               normalizeTier(it.Tier),
			ServiceName:        it.ServiceName,
			TargetKey:          it.TargetKey,
			TargetKind:         it.TargetKind,
			Action:             it.Action,
			FromVersion:        it.FromVersion,
			ToVersion:          it.ToVersion,
			ToVersionID:        it.ToVersionID,
			DeployMode:         it.DeployMode,
			TemplateRef:        it.TemplateRef,
			ManifestRevisionID: it.ManifestRevisionID,
			RenderDigest:       it.RenderDigest,
			ArtifactDigest:     it.ArtifactDigest,
			Replicas:           it.Replicas,
			Spec:               it.Spec,
		})
	}
	slices.SortFunc(canon, func(a, b canonicalItem) int {
		if a.Seq != b.Seq {
			return a.Seq - b.Seq
		}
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
	explicitTarget := strings.TrimSpace(proj.TargetVersionID) != ""
	var targetPV version.ProductVersion
	var err error
	if explicitTarget {
		targetPV, err = s.VersionService.GetVersionForEnv(ctx, proj.EnvID, proj.TargetVersionID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, version.ProductVersion{}, httpx.Rejection("目标产品版本不存在")
		}
		if err != nil {
			return nil, version.ProductVersion{}, fmt.Errorf("读取目标产品版本失败: %w", err)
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

	// Cache all distinct versions referenced by live inventory entries so rollback & dialingTest
	// resolve every instance against its OWN live/previous version instead of picking liveEntries[0] (B12).
	verCache := map[string]version.ProductVersion{}
	if targetPV.ID != "" {
		verCache[targetPV.ID] = targetPV
	}
	loadVersionCached := func(verID string) (version.ProductVersion, bool) {
		if verID == "" {
			return version.ProductVersion{}, false
		}
		if pv, ok := verCache[verID]; ok {
			return pv, true
		}
		pv, gerr := s.VersionService.GetVersionForEnv(ctx, proj.EnvID, verID)
		if gerr != nil {
			return version.ProductVersion{}, false
		}
		verCache[verID] = pv
		return pv, true
	}
	for _, e := range liveEntries {
		_, _ = loadVersionCached(e.VersionID)
		_, _ = loadVersionCached(e.PreviousVersionID)
	}

	sitePlan, err := s.SiteService.GetSitePlan(ctx, proj.EnvID, proj.Product, targetPV.ID)
	if err != nil {
		return nil, version.ProductVersion{}, err
	}
	bindingBySvc := make(map[string]site.ServiceBinding, len(sitePlan.Bindings))
	for _, b := range sitePlan.Bindings {
		bindingBySvc[b.ServiceName] = b
	}

	hasExplicitSelection := len(proj.SelectedServices) > 0
	selectedSet := toStringSet(proj.SelectedServices)
	if hasExplicitSelection && len(selectedSet) == 0 {
		var fe httpx.FieldErrors
		fe.Add("selectedServices", "已选服务列表不包含有效服务名称，无法生成计划")
		return nil, targetPV, fe.Err()
	}
	forceSet := toStringSet(proj.ForceReinstall)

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
			if pv, ok := loadVersionCached(e.VersionID); ok {
				for _, sv := range pv.Services {
					if sv.Name == e.ServiceName {
						found = sv
						break
					}
				}
			}
			if found.Name == "" {
				found = version.ServiceSpec{
					Name:       e.ServiceName,
					App:        proj.Product,
					Tier:       "M3",
					DeployMode: "release",
				}
				if e.TargetKind == "container" {
					found.DeployMode = "container"
				}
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

	// Index artifacts & scripts of target version by service for digest calculation.
	serviceArtifactDigest := computeVersionServiceDigests(targetPV)
	orderedServices := OrderServicesByTierAndDAG(candidateServices, proj.Scenario == ScenarioRollback)

	// Precompute version diff sets & diff categories for upgrade scenario (from liveVersionID -> changed services, B14).
	changedBySourceVer := map[string]map[string]bool{}
	diffCatsBySourceVer := map[string]map[string][]string{}
	if proj.Scenario == ScenarioUpgrade && targetPV.ID != "" {
		sourceIDs := map[string]bool{}
		for _, e := range liveEntries {
			if e.VersionID != "" && e.VersionID != targetPV.ID {
				sourceIDs[e.VersionID] = true
			}
		}
		for srcID := range sourceIDs {
			if source, ok := verCache[srcID]; ok && source.Product == proj.Product {
				diff := version.CompareVersions(source, targetPV)
				ch := map[string]bool{}
				cats := map[string][]string{}
				for _, sc := range diff.Services {
					if sc.Action != "unchanged" {
						ch[sc.ServiceName] = true
						if len(sc.Categories) > 0 {
							cats[sc.ServiceName] = append([]string(nil), sc.Categories...)
						}
					}
				}
				changedBySourceVer[srcID] = ch
				diffCatsBySourceVer[srcID] = cats
			}
		}
	}

	isDatabaseSvc := func(svc version.ServiceSpec, kind string, curVerID, tgtVerID string) bool {
		if kind == "database" || strings.TrimSpace(svc.SQLFile) != "" {
			return true
		}
		for _, vid := range []string{curVerID, tgtVerID} {
			if pv, ok := loadVersionCached(vid); ok {
				for _, sv := range pv.Services {
					if sv.Name == svc.Name && strings.TrimSpace(sv.SQLFile) != "" {
						return true
					}
				}
			}
		}
		return false
	}

	// A deployment installs every service in scope. An upgrade or a scale-out works
	// on what already runs here, so it asks for a host only for a service the user
	// picked or, in an upgrade, one that no running version contains.
	inRunningVersion := map[string]bool{}
	for _, e := range liveEntries {
		if pv, ok := loadVersionCached(e.VersionID); ok {
			for _, sv := range pv.Services {
				inRunningVersion[sv.Name] = true
			}
		}
	}
	mustHaveHost := func(svc version.ServiceSpec) bool {
		if !runsOnHost(svc) || len(liveBySvc[svc.Name]) > 0 {
			return false
		}
		switch proj.Scenario {
		case ScenarioDeploy:
			return true
		case ScenarioUpgrade:
			return hasExplicitSelection || !inRunningVersion[svc.Name]
		case ScenarioScaleOut:
			return hasExplicitSelection
		}
		return false
	}

	var items []PlanItem
	var violations []httpx.GateViolation
	seq := 0
	matchedSelectedServices := 0
	for _, svc := range orderedServices {
		if hasExplicitSelection && !selectedSet[svc.Name] {
			continue
		}
		if hasExplicitSelection {
			matchedSelectedServices++
		}
		binding := bindingBySvc[svc.Name]
		targets := resolvePlannedTargets(svc, binding, liveBySvc[svc.Name], proj.Scenario)
		if len(targets) == 0 && mustHaveHost(svc) {
			// Without a row the service would be left out and nobody would notice.
			targets = []plannedTarget{{kind: "host"}}
			violations = append(violations, httpx.GateViolation{
				Gate: "site_plan", Code: "TARGET_HOST_MISSING", Target: svc.Name,
				Message: fmt.Sprintf("服务 %s 还没选目标主机，请在部署规划里选好，或在场景确认里取消勾选，再重新生成计划", svc.Name),
			})
		}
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
				if hasLive {
					item.Reinstall = true
					if live.VersionID == targetPV.ID || (live.Version != "" && live.Version == targetPV.Version) {
						item.Reason = "重装已在运行的同版本实例"
					} else {
						item.Reason = fmt.Sprintf("覆盖安装（当前 %s → 目标 %s）", live.Version, targetPV.Version)
					}
				} else {
					item.Reason = "全量部署安装服务实例"
				}
			case ScenarioUpgrade:
				item.ToVersion = targetPV.Version
				item.ToVersionID = targetPV.ID
				changed := false
				var cats []string
				if live.VersionID != "" {
					if cm, ok := diffCatsBySourceVer[live.VersionID]; ok {
						cats = append([]string(nil), cm[svc.Name]...)
					}
				}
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
						item.DiffCategories = cats
						if item.Reason == "" {
							if len(cats) > 0 {
								item.Reason = fmt.Sprintf("服务由 %s 升级至 %s（差异：%s）", live.Version, targetPV.Version, strings.Join(cats, "、"))
							} else {
								item.Reason = fmt.Sprintf("服务由 %s 升级至 %s（内容摘要存在差异）", live.Version, targetPV.Version)
							}
						}
					} else {
						item.Action = ActionSkip
						item.ExecutionStatus = "skipped"
						item.CheckStatus = "passed"
						item.Reason = "版本制品、脚本、SQL 及清单内容均无变化，跳过升级"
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
				var rbTargetPV version.ProductVersion
				var rbWarnPrefix string
				if explicitTarget {
					if !hasLive {
						item.Action = ActionSkip
						item.ExecutionStatus = "skipped"
						item.CheckStatus = "passed"
						item.ToVersion = targetPV.Version
						item.ToVersionID = targetPV.ID
						item.Reason = "现网台账无该实例，无需回滚"
						break
					}
					if live.VersionID == targetPV.ID || (live.Version != "" && live.Version == targetPV.Version) {
						item.Action = ActionSkip
						item.ExecutionStatus = "skipped"
						item.CheckStatus = "passed"
						item.ToVersion = live.Version
						item.ToVersionID = live.VersionID
						item.Reason = "当前已是目标版本，无需回滚"
						break
					}
					rbTargetPV = targetPV
					everDeployed := (live.PreviousVersionID != "" && live.PreviousVersionID == targetPV.ID) ||
						(live.PreviousVersion != "" && live.PreviousVersion == targetPV.Version) ||
						s.wasInstanceDeployedAtVersion(ctx, proj.EnvID, proj.Product, svc.Name, tgt.key, targetPV.ID, targetPV.Version)
					if !everDeployed {
						rbWarnPrefix = fmt.Sprintf("警告：该实例历史上从未部署过版本 %s；", targetPV.Version)
					}
				} else {
					if !hasLive || (live.PreviousVersionID == "" && live.PreviousVersion == "") {
						item.Action = ActionSkip
						item.ExecutionStatus = "skipped"
						item.CheckStatus = "passed"
						item.ToVersion = live.Version
						item.ToVersionID = live.VersionID
						item.Reason = "无可回滚的版本"
						break
					}
					prevID, perr := s.instanceVersionID(ctx, proj.EnvID, proj.Product, live.PreviousVersionID, live.PreviousVersion)
					prevPV, ok := loadVersionCached(prevID)
					if perr != nil || !ok {
						if isDatabaseSvc(svc, tgt.kind, live.VersionID, prevID) {
							item.TargetKind = "database"
							item.Action, item.ExecutionStatus, item.CheckStatus = ActionSkip, "skipped", "passed"
							item.Reason = databaseSkipPrefix + "上一版本不存在或无法唯一确定"
							break
						}
						return nil, version.ProductVersion{}, httpx.Rejectf("服务 %s 的上一版本 %s 不存在或无法唯一确定，无法生成回滚计划", svc.Name, cmp.Or(live.PreviousVersion, live.PreviousVersionID))
					}
					rbTargetPV = prevPV
				}

				if isDatabaseSvc(svc, tgt.kind, live.VersionID, rbTargetPV.ID) {
					item.ToVersion, item.ToVersionID = rbTargetPV.Version, rbTargetPV.ID
					s.planDatabaseRollback(ctx, &item, live)
					item.Reason = rbWarnPrefix + item.Reason
					break
				}

				prevDigests := computeVersionServiceDigests(rbTargetPV)
				item.Action = ActionRollback
				item.ToVersion = rbTargetPV.Version
				item.ToVersionID = rbTargetPV.ID
				item.ArtifactDigest = prevDigests[svc.Name]
				for _, ps := range rbTargetPV.Services {
					if ps.Name == svc.Name {
						item.TemplateRef = ps.TemplateRef
						if len(ps.ArtifactRefs) > 0 {
							item.ArtifactRef = ps.ArtifactRefs[0]
						}
						break
					}
				}
				if explicitTarget {
					item.Reason = rbWarnPrefix + fmt.Sprintf("由当前版本 %s 回滚至指定目标版本 %s", live.Version, rbTargetPV.Version)
				} else {
					item.Reason = fmt.Sprintf("由当前版本 %s 回滚至现网台账上一版本 %s", live.Version, rbTargetPV.Version)
				}
			}
			items = append(items, item)
		}

		// B13: Scale-in diff (live inventory - planned targets) for host services.
		if runsOnHost(svc) && (proj.Scenario == ScenarioDeploy || proj.Scenario == ScenarioUpgrade || proj.Scenario == ScenarioScaleOut) {
			plannedKeys := make(map[string]bool, len(targets))
			for _, t := range targets {
				plannedKeys[t.key] = true
			}
			for _, le := range liveBySvc[svc.Name] {
				if le.TargetKind != "host" || le.TargetKey == "" || plannedKeys[le.TargetKey] {
					continue
				}
				seq++
				if proj.Scenario == ScenarioScaleOut {
					items = append(items, PlanItem{
						ID:              store.UID(),
						ProjectID:       proj.ID,
						EnvID:           proj.EnvID,
						Seq:             seq,
						ServiceName:     svc.Name,
						TargetKey:       le.TargetKey,
						TargetKind:      "host",
						Action:          ActionSkip,
						FromVersion:     le.Version,
						ToVersion:       targetPV.Version,
						ToVersionID:     targetPV.ID,
						Tier:            normalizeTier(svc.Tier),
						DeployMode:      svc.DeployMode,
						Replicas:        replicas,
						Spec:            spec,
						ExecutionStatus: "skipped",
						CheckStatus:     "passed",
						Reason:          fmt.Sprintf("警告：规划中已移除的实例（%s@%s），请用全量部署或单独下线", svc.Name, le.TargetKey),
					})
					continue
				}
				pv, _ := loadVersionCached(le.VersionID)
				remItem := PlanItem{
					ID: store.UID(), ProjectID: proj.ID, EnvID: proj.EnvID, Seq: seq, ServiceName: svc.Name,
					TargetKey: le.TargetKey, TargetKind: "host", Action: ActionRemove, FromVersion: le.Version,
					ToVersion: le.Version, ToVersionID: le.VersionID, Replicas: le.RunningReplicas, Spec: le.RunningSpec,
					ExecutionStatus: "pending", CheckStatus: "pending",
				}
				if err := bindRemoval(&remItem, le, pv); err != nil {
					return nil, targetPV, err
				}
				items = append(items, remItem)
			}
		}
	}

	if hasExplicitSelection && matchedSelectedServices == 0 {
		var fe httpx.FieldErrors
		fe.Add("selectedServices", "所选服务均不在当前版本或现网服务范围内，无法生成计划")
		return nil, targetPV, fe.Err()
	}

	// The selector only lists target services. Missing services cannot be
	// selected, so always persist their informational skips in inventory order.
	if proj.Scenario == ScenarioDeploy || proj.Scenario == ScenarioUpgrade || proj.Scenario == ScenarioScaleOut {
		known := map[string]bool{}
		for _, sv := range targetPV.Services {
			known[sv.Name] = true
		}
		for _, le := range liveEntries {
			if known[le.ServiceName] {
				continue
			}
			known[le.ServiceName] = true
			seq++
			items = append(items, PlanItem{
				ID: store.UID(), ProjectID: proj.ID, EnvID: proj.EnvID, Seq: seq, ServiceName: le.ServiceName,
				TargetKey: "service:" + le.ServiceName, TargetKind: "external", Action: ActionSkip,
				ToVersion: targetPV.Version, ToVersionID: targetPV.ID, Tier: "M3",
				ExecutionStatus: "skipped", CheckStatus: "passed", Reason: missingServiceWarning(le.ServiceName),
			})
		}
	}

	if len(items) == 0 {
		return nil, targetPV, httpx.Rejection("没有可以部署的服务，请在部署规划里给服务选目标主机")
	}

	// B02 第 1 步 + B03: Validate every executable plan item has a real deploy mechanism
	// and resolve the exact action-specific script name onto PlanItem for preview visibility.
	seenBadSvc := map[string]bool{}
	for i := range items {
		it := &items[i]
		if it.Action == ActionSkip || it.Action == ActionCheck || it.Action == ActionRemove {
			continue
		}
		itemPV := targetPV
		if it.ToVersionID != "" && it.ToVersionID != targetPV.ID {
			if loaded, ok := verCache[it.ToVersionID]; ok {
				itemPV = loaded
			} else if loaded, gerr := s.VersionService.GetVersionForEnv(ctx, proj.EnvID, it.ToVersionID); gerr == nil {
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
			continue
		}
		if it.TargetKind == "container" || svcSpec.DeployMode == "container" || strings.TrimSpace(svcSpec.ContainerManifest) != "" {
			// P5-20 #4 / B24: Container services MUST reference an adopted environment manifest revision,
			// have zero unhandled pending proposals, and compute a deterministic renderDigest bound to the plan.
			// D-12: a pending proposal no longer blocks the plan. The plan stays on
			// the adopted revision and the row says a newer proposal is waiting.
			pendingCnt, _ := k8s.CountPendingProposals(ctx, s.DB, proj.EnvID, it.ServiceName)
			pendingNote := ""
			if pendingCnt > 0 {
				pendingNote = fmt.Sprintf("另有 %d 条待确认的容器清单修订提议，本计划按已采用的修订执行", pendingCnt)
			}
			activeRev, hasActive, aerr := k8s.GetActiveRevision(ctx, s.DB, proj.EnvID, it.ServiceName)
			if aerr != nil || !hasActive {
				missing := fmt.Sprintf("容器服务 %s 尚未在当前环境建立已采用的容器清单修订", it.ServiceName)
				if pendingCnt > 0 {
					missing += fmt.Sprintf("，请先采用 %d 条待确认提议中的一条", pendingCnt)
				}
				violations = append(violations, httpx.GateViolation{
					Gate:    "k8s_manifest",
					Code:    "K8S_MANIFEST_REVISION_MISSING",
					Message: missing,
					Target:  it.ServiceName,
				})
				continue
			}
			cluster, hasCluster, cerr := environment.ResolveK8sCluster(ctx, s.DB, s.CredentialKey, proj.EnvID)
			if cerr != nil || !hasCluster {
				violations = append(violations, httpx.GateViolation{
					Gate:    "k8s_cluster",
					Code:    "K8S_CLUSTER_UNCONFIGURED",
					Message: fmt.Sprintf("容器服务 %s 所在环境尚未配置已启用的 Kubernetes 集群集成（k8s_cluster）", it.ServiceName),
					Target:  it.ServiceName,
				})
				continue
			}
			var flatParams map[string]string
			if s.SiteService != nil {
				if plainMap, _, perr := s.SiteService.LoadPlainParamValues(ctx, proj.EnvID, proj.Product, site.OneVersion(itemPV.ID)); perr == nil {
					flatParams = FlattenSnapshotParams(plainMap, it.ServiceName)
				}
			}
			bundle, rerr := k8s.RenderManifests([]byte(activeRev.Content), k8s.RenderOptions{
				EnvID:            proj.EnvID,
				ServiceName:      it.ServiceName,
				RevisionID:       activeRev.ID,
				Namespace:        cluster.Namespace,
				Replicas:         it.Replicas,
				Spec:             it.Spec,
				RegistryHost:     cluster.ImageRegistryHost,
				Params:           flatParams,
				VersionArtifacts: itemPV.Artifacts,
			})
			if rerr != nil {
				violations = append(violations, httpx.GateViolation{
					Gate:    "k8s_manifest",
					Code:    "K8S_MANIFEST_RENDER_FAILED",
					Message: fmt.Sprintf("容器服务 %s 渲染容器清单失败：%v", it.ServiceName, rerr),
					Target:  it.ServiceName,
				})
				continue
			}
			it.ManifestRevisionID = activeRev.ID
			it.RenderDigest = bundle.RenderDigest
			it.ArtifactDigest = bundle.RenderDigest
			if pendingNote != "" {
				if strings.TrimSpace(it.Reason) == "" {
					it.Reason = pendingNote
				} else {
					it.Reason += "；" + pendingNote
				}
			}
			continue
		}
		if it.TargetKind != "container" && it.TargetKind != "database" && strings.TrimSpace(svcSpec.SQLFile) == "" && strings.TrimSpace(svcSpec.ContainerManifest) == "" {
			if sc := version.SelectScriptForAction(itemPV.Scripts, it.ServiceName, it.Action); sc != nil {
				it.ScriptName = sc.Name
			}
		}
	}
	// D-11: a problem on one service marks only that service's rows; the rest of
	// the plan is generated, and start waits until the marked rows are fixed or skipped.
	issues := map[string]string{}
	for _, v := range violations {
		if issues[v.Target] == "" {
			issues[v.Target] = v.Message
		} else {
			issues[v.Target] += "；" + v.Message
		}
	}
	for i := range items {
		if msg, ok := issues[items[i].ServiceName]; ok && items[i].Action != ActionSkip && items[i].Action != ActionCheck && items[i].Action != ActionRemove {
			items[i].PlanIssue = msg
		}
	}
	snapshotPlanTemplates(proj, items, verCache)
	return items, targetPV, nil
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
		if pv.Product != proj.Product || (pv.Scope != version.ScopePlatform && pv.EnvID != proj.EnvID) {
			continue
		}
		for _, sv := range pv.Services {
			indices := rows[key{pv.ID, pv.Version, sv.Name, sv.TemplateRef}]
			if len(indices) == 0 || sv.DeployMode != "template" {
				continue
			}
			value := planTemplateVersion(sv.TemplateDoc)
			for _, i := range indices {
				items[i].TemplateVersion = value
			}
		}
	}
}

// Imported templates use amVersion or version. A missing or ambiguous
// document must never inherit a product version or a live template revision.
func planTemplateVersion(raw json.RawMessage) string {
	var doc map[string]json.RawMessage
	if json.Unmarshal(raw, &doc) != nil {
		return ""
	}
	var result string
	for _, field := range []string{"amVersion", "version"} {
		v, ok := doc[field]
		if !ok {
			continue
		}
		var value string
		if json.Unmarshal(v, &value) != nil {
			return ""
		}
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if result != "" && result != value {
			return ""
		}
		result = value
	}
	return result
}

type plannedTarget struct {
	kind string
	key  string
}

// runsOnHost reports whether the service is installed on hosts the user picks.
// Container and database services have one fixed target.
func runsOnHost(svc version.ServiceSpec) bool {
	return svc.DeployMode != "none" && svc.DeployMode != "container" && svc.ContainerManifest == "" && svc.SQLFile == ""
}

// noHost marks the row of a service that has no target host yet.
func noHost(it PlanItem) bool { return it.TargetKind == "host" && it.TargetKey == "" }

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
	comp := version.ComputeServiceComponentDigests(pv)
	out := make(map[string]string, len(comp))
	for name, d := range comp {
		out[name] = d.Combined
	}
	return out
}

// OrderServicesByTierAndDAG implements Decision D4 (P5-20):
// - Tier is always the outer barrier: M1 -> M2 -> M3 (or M3 -> M2 -> M1 when reverse=true for rollback).
// - Service dependsOn orders ONLY within the same tier (reversed during rollback so dependents roll back first).
func OrderServicesByTierAndDAG(services []version.ServiceSpec, reverse bool) []version.ServiceSpec {
	if len(services) <= 1 {
		return append([]version.ServiceSpec(nil), services...)
	}
	buckets := map[string][]version.ServiceSpec{
		"M1": {},
		"M2": {},
		"M3": {},
	}
	for _, s := range services {
		t := normalizeTier(s.Tier)
		buckets[t] = append(buckets[t], s)
	}
	tierOrder := []string{"M1", "M2", "M3"}
	if reverse {
		tierOrder = []string{"M3", "M2", "M1"}
	}
	out := make([]version.ServiceSpec, 0, len(services))
	for _, t := range tierOrder {
		out = append(out, topoSortWithinTier(buckets[t], reverse)...)
	}
	return out
}

func topoSortWithinTier(services []version.ServiceSpec, reverse bool) []version.ServiceSpec {
	if len(services) <= 1 {
		return append([]version.ServiceSpec(nil), services...)
	}
	byName := make(map[string]version.ServiceSpec, len(services))
	inDeg := make(map[string]int, len(services))
	adj := make(map[string][]string, len(services))
	for _, s := range services {
		byName[s.Name] = s
		inDeg[s.Name] = 0
	}
	for _, s := range services {
		seen := map[string]bool{}
		for _, dep := range s.DependsOn {
			dep = strings.TrimSpace(dep)
			if dep == "" || dep == s.Name || seen[dep] {
				continue
			}
			if _, inSameTier := byName[dep]; !inSameTier {
				continue
			}
			seen[dep] = true
			if !reverse {
				// Forward: dep must run before s.
				adj[dep] = append(adj[dep], s.Name)
				inDeg[s.Name]++
			} else {
				// Rollback: dependent s rolls back before dep.
				adj[s.Name] = append(adj[s.Name], dep)
				inDeg[dep]++
			}
		}
	}
	var ready []string
	for name, deg := range inDeg {
		if deg == 0 {
			ready = append(ready, name)
		}
	}
	var out []version.ServiceSpec
	for len(ready) > 0 {
		slices.Sort(ready)
		cur := ready[0]
		ready = ready[1:]
		out = append(out, byName[cur])
		for _, nxt := range adj[cur] {
			inDeg[nxt]--
			if inDeg[nxt] == 0 {
				ready = append(ready, nxt)
			}
		}
	}
	if len(out) < len(services) {
		placed := map[string]bool{}
		for _, s := range out {
			placed[s.Name] = true
		}
		var rem []version.ServiceSpec
		for _, s := range services {
			if !placed[s.Name] {
				rem = append(rem, s)
			}
		}
		slices.SortFunc(rem, func(a, b version.ServiceSpec) int { return strings.Compare(a.Name, b.Name) })
		out = append(out, rem...)
	}
	return out
}

// BuildStepDAGDeps computes per-step DependsOn keys and CancelOthersOnFailure flags
// under Decision D4 (P5-20):
//   - Outer barrier: M1 -> M2 -> M3 (forward) or M3 -> M2 -> M1 (rollback). Every step in a later
//     tier depends on ALL steps in strictly earlier tiers.
//   - Within M1 and M2: sequential execution in planned topological order, fail-fast (cancelOthers=true).
//   - Within M3: parallel execution respecting intra-tier dependsOn only (reversed on rollback),
//     failure skips ONLY dependent M3 services (cancelOthers=false).
func BuildStepDAGDeps(items []PlanItem, reverse bool) (map[string][]string, map[string]bool) {
	stepDeps := make(map[string][]string, len(items))
	cancelOthers := make(map[string]bool, len(items))

	tierOrder := []string{"M1", "M2", "M3"}
	if reverse {
		tierOrder = []string{"M3", "M2", "M1"}
	}

	itemsByTier := map[string][]PlanItem{"M1": {}, "M2": {}, "M3": {}}
	for _, it := range items {
		t := normalizeTier(it.Tier)
		itemsByTier[t] = append(itemsByTier[t], it)
	}

	var prevTierStepKeys []string
	for _, t := range tierOrder {
		tierItems := itemsByTier[t]
		if len(tierItems) == 0 {
			continue
		}
		tierKeysBySvc := make(map[string][]string)
		for _, it := range tierItems {
			tierKeysBySvc[it.ServiceName] = append(tierKeysBySvc[it.ServiceName], "item:"+it.ID)
		}
		// Reverse intra-tier lookup for rollback: service -> services in the same tier that depend on it.
		revIntraDeps := make(map[string][]string)
		if reverse {
			for _, it := range tierItems {
				for _, dep := range it.DependsOn {
					if _, inTier := tierKeysBySvc[dep]; inTier && dep != it.ServiceName {
						revIntraDeps[dep] = append(revIntraDeps[dep], it.ServiceName)
					}
				}
			}
		}

		var prevSeqInTier string
		var thisTierKeys []string
		for _, it := range tierItems {
			stepKey := "item:" + it.ID
			thisTierKeys = append(thisTierKeys, stepKey)
			var deps []string
			seen := map[string]bool{}
			addDep := func(k string) {
				if k != "" && k != stepKey && !seen[k] {
					seen[k] = true
					deps = append(deps, k)
				}
			}
			// 1. Strict outer tier barrier: wait for ALL steps in all previous tiers.
			for _, pk := range prevTierStepKeys {
				addDep(pk)
			}
			// 2. Intra-tier ordering.
			if t == "M1" || t == "M2" {
				// Sequential within M1 / M2; failure stops remaining steps in tier and later tiers.
				addDep(prevSeqInTier)
				prevSeqInTier = stepKey
				cancelOthers[stepKey] = true
			} else {
				// M3 parallel: only depend on intra-tier dependsOn (or dependents on rollback).
				if !reverse {
					for _, depSvc := range it.DependsOn {
						for _, dk := range tierKeysBySvc[depSvc] {
							addDep(dk)
						}
					}
				} else {
					for _, dependentSvc := range revIntraDeps[it.ServiceName] {
						for _, dk := range tierKeysBySvc[dependentSvc] {
							addDep(dk)
						}
					}
				}
				cancelOthers[stepKey] = false
			}
			stepDeps[stepKey] = deps
		}
		prevTierStepKeys = append(prevTierStepKeys, thisTierKeys...)
	}
	return stepDeps, cancelOthers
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

func (s *Service) wasInstanceDeployedAtVersion(ctx context.Context, envID, product, serviceName, targetKey, versionID, versionStr string) bool {
	if s.DB == nil {
		return false
	}
	var exists bool
	if err := s.DB.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM delivery_v2_plan_items i JOIN delivery_v2_projects p ON p.id=i.project_id AND p.env_id=i.env_id
 WHERE i.env_id=$1 AND i.service_name=$2 AND i.target_key=$3 AND p.product=$6
   AND i.action IN ('install','upgrade','rollback','scale_out') AND NOT i.waived AND i.execution_status IN ('succeeded','succeeded_with_warnings')
   AND ((to_version_id<>'' AND to_version_id=$4) OR (to_version_id='' AND to_version=$5))
)`, envID, serviceName, targetKey, versionID, versionStr, product).Scan(&exists); err != nil {
		return false
	}
	return exists
}

// SummarizePlanNotices extracts UI-visible plan warnings, reinstall targets, and databases skipped during rollback (B12/B13).
func SummarizePlanNotices(scenario string, items []PlanItem) (skippedDBs []string, warnings []string, reinstallItems []string) {
	seenDB := map[string]bool{}
	seenWarn := map[string]bool{}
	seenReinst := map[string]bool{}
	for _, it := range items {
		if scenario == ScenarioRollback && it.TargetKind == "database" && it.Action == ActionSkip &&
			strings.Contains(it.Reason, databaseSkipPrefix) && !seenDB[it.ServiceName] {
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
		var warning string
		switch {
		case it.Action == ActionSkip && it.Reason == missingServiceWarning(it.ServiceName):
			warning = it.Reason
		case strings.HasPrefix(it.Reason, "警告："):
			warning = fmt.Sprintf("%s [%s]：%s", it.ServiceName, it.TargetKey, strings.TrimPrefix(it.Reason, "警告："))
		}
		if warning != "" && !seenWarn[warning] {
			seenWarn[warning] = true
			warnings = append(warnings, warning)
		}
	}
	return skippedDBs, warnings, reinstallItems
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

// ComputeOverallTimeoutSeconds calculates the plan-driven overall timeout in seconds (B10):
// for each tier (M1/M2/M3), take the longest service wait budget (deployTimeoutSeconds * batchCount),
// sum across all active tiers, multiply by 1.5, and clamp to [3600, 86400].
func ComputeOverallTimeoutSeconds(scenario string, items []PlanItem, svcSpecs map[string]version.ServiceSpec, batchSizeOverride int) int {
	type tierSvcKey struct {
		tier string
		svc  string
	}
	instCount := map[tierSvcKey]int{}
	for _, it := range items {
		if it.Action == ActionSkip || it.Action == ActionCheck {
			continue
		}
		k := tierSvcKey{tier: normalizeTier(it.Tier), svc: it.ServiceName}
		instCount[k]++
	}
	tierMax := map[string]int{}
	for k, count := range instCount {
		spec := svcSpecs[k.svc]
		svcTimeout := spec.DeployTimeoutSeconds
		if svcTimeout <= 0 {
			svcTimeout = 300
		}
		batchSize := EffectiveBatchSize(scenario, count, spec.FailurePolicy.BatchSize, batchSizeOverride)
		batches := 1
		if batchSize > 0 && batchSize < count {
			batches = (count + batchSize - 1) / batchSize
		}
		budget := svcTimeout * batches
		if budget > tierMax[k.tier] {
			tierMax[k.tier] = budget
		}
	}
	sum := 0
	for _, v := range tierMax {
		sum += v
	}
	total := (sum*3 + 1) / 2 // ceil(sum * 1.5)
	if total < MinOverallTimeoutSeconds {
		return MinOverallTimeoutSeconds
	}
	if total > MaxOverallTimeoutSeconds {
		return MaxOverallTimeoutSeconds
	}
	return total
}

// ServiceStepGroup represents one merged execution kernel step grouping all plan items
// sharing the same (serviceName, action, toVersionID) (B11).
type ServiceStepGroup struct {
	StepKey     string
	ServiceName string
	Tier        string
	Action      string
	ToVersionID string
	DependsOn   []string
	Items       []PlanItem
}

// GroupPlanItemsForExecution merges executable plan items sharing (serviceName, action, toVersionID)
// into a single kernel step per service group, preserving deterministic first-appearance order (B11).
func GroupPlanItemsForExecution(items []PlanItem) []ServiceStepGroup {
	order := make([]string, 0, len(items))
	byKey := make(map[string]*ServiceStepGroup, len(items))
	for _, it := range items {
		stepKey := fmt.Sprintf("svc:%s:%s:%s", it.ServiceName, it.Action, it.ToVersionID)
		g, ok := byKey[stepKey]
		if !ok {
			g = &ServiceStepGroup{
				StepKey:     stepKey,
				ServiceName: it.ServiceName,
				Tier:        normalizeTier(it.Tier),
				Action:      it.Action,
				ToVersionID: it.ToVersionID,
				DependsOn:   append([]string(nil), it.DependsOn...),
			}
			byKey[stepKey] = g
			order = append(order, stepKey)
		}
		g.Items = append(g.Items, it)
	}
	out := make([]ServiceStepGroup, 0, len(order))
	for _, k := range order {
		out = append(out, *byKey[k])
	}
	return out
}

// BuildMergedStepDAGDeps enforces Decision D4 (strict outer tier barriers M1->M2->M3 forward
// and M3->M2->M1 rollback, sequential M1/M2, parallel M3 with intra-tier dependency edges only)
// across B11 merged service steps.
func BuildMergedStepDAGDeps(groups []ServiceStepGroup, reverse bool) map[string][]string {
	tierOrder := []string{"M1", "M2", "M3"}
	if reverse {
		tierOrder = []string{"M3", "M2", "M1"}
	}
	byTier := map[string][]ServiceStepGroup{}
	for _, g := range groups {
		t := normalizeTier(g.Tier)
		byTier[t] = append(byTier[t], g)
	}
	stepDeps := make(map[string][]string, len(groups))
	var prevTierKeys []string

	for _, tier := range tierOrder {
		tierGroups := byTier[tier]
		if len(tierGroups) == 0 {
			continue
		}
		keysBySvc := map[string][]string{}
		for _, g := range tierGroups {
			keysBySvc[g.ServiceName] = append(keysBySvc[g.ServiceName], g.StepKey)
		}
		revIntraDeps := map[string][]string{}
		if reverse && tier == "M3" {
			for _, g := range tierGroups {
				for _, dep := range g.DependsOn {
					if _, inTier := keysBySvc[dep]; inTier && dep != g.ServiceName {
						revIntraDeps[dep] = append(revIntraDeps[dep], g.ServiceName)
					}
				}
			}
		}

		thisTierKeys := make([]string, 0, len(tierGroups))
		for idx, g := range tierGroups {
			thisTierKeys = append(thisTierKeys, g.StepKey)
			var deps []string
			seen := map[string]bool{}
			addDep := func(k string) {
				if k == "" || k == g.StepKey || seen[k] {
					return
				}
				seen[k] = true
				deps = append(deps, k)
			}
			for _, pk := range prevTierKeys {
				addDep(pk)
			}
			if tier == "M1" || tier == "M2" {
				if idx > 0 {
					addDep(tierGroups[idx-1].StepKey)
				}
			} else {
				if !reverse {
					for _, depSvc := range g.DependsOn {
						for _, dk := range keysBySvc[depSvc] {
							addDep(dk)
						}
					}
				} else {
					for _, dependentSvc := range revIntraDeps[g.ServiceName] {
						for _, dk := range keysBySvc[dependentSvc] {
							addDep(dk)
						}
					}
				}
			}
			stepDeps[g.StepKey] = deps
		}
		prevTierKeys = append(prevTierKeys, thisTierKeys...)
	}
	return stepDeps
}

// ComputeRolloutPolicies builds per-service human-readable rollout summaries for plan preview (B11).
func ComputeRolloutPolicies(scenario string, items []PlanItem, svcSpecs map[string]version.ServiceSpec, ov ExecutionOverrides) []ServiceRolloutSummary {
	type svcAgg struct {
		tier  string
		count int
	}
	order := []string{}
	bySvc := map[string]*svcAgg{}
	for _, it := range items {
		if it.Action == ActionSkip || it.Action == ActionCheck || noHost(it) {
			continue
		}
		a, ok := bySvc[it.ServiceName]
		if !ok {
			a = &svcAgg{tier: normalizeTier(it.Tier)}
			bySvc[it.ServiceName] = a
			order = append(order, it.ServiceName)
		}
		a.count++
	}
	ovBatch := 0
	if ov.BatchSize != nil && *ov.BatchSize > 0 {
		ovBatch = *ov.BatchSize
	}
	out := make([]ServiceRolloutSummary, 0, len(order))
	for _, svcName := range order {
		a := bySvc[svcName]
		spec := svcSpecs[svcName]
		batchSize := EffectiveBatchSize(scenario, a.count, spec.FailurePolicy.BatchSize, ovBatch)
		displayBatch := batchSize
		if displayBatch <= 0 || displayBatch > a.count {
			displayBatch = a.count
		}
		maxConc := spec.FailurePolicy.MaxConcurrency
		if ov.MaxConcurrency != nil && *ov.MaxConcurrency > 0 {
			maxConc = *ov.MaxConcurrency
		}
		tol := spec.FailurePolicy.FailureTolerancePercent
		if ov.FailureTolerancePercent != nil && *ov.FailureTolerancePercent >= 0 {
			tol = *ov.FailureTolerancePercent
		}
		out = append(out, ServiceRolloutSummary{
			ServiceName:             svcName,
			Tier:                    a.tier,
			InstanceCount:           a.count,
			BatchSize:               displayBatch,
			MaxConcurrency:          maxConc,
			FailureTolerancePercent: tol,
			Summary:                 fmt.Sprintf("共 %d 台，每批 %d 台，失败超过 %d%% 停止", a.count, displayBatch, tol),
		})
	}
	return out
}
