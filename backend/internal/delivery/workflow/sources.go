package workflow

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/store"

	"github.com/lib/pq"
)

func missingServiceWarning(name string) string {
	return "新版本已不包含：" + name + "，需人工下线"
}

func staleSource(it PlanItem, reason string) error {
	return &GateError{Status: http.StatusConflict, Message: fmt.Sprintf("%s [%s] %s，请重新规划", it.ServiceName, it.TargetKey, reason)}
}

// For removal the item's version denotes the version being uninstalled.
// The project retains its upgrade target. This also keeps B11 groups, script
// registration, artifact staging and retries partitioned by live version ID.
func bindRemoval(it *PlanItem, live site.LiveInventoryEntry, pv version.ProductVersion, digests versionDigests) error {
	sv, ok := serviceSpec(pv, it.ServiceName)
	if !ok || pv.ID == "" || pv.ID != live.VersionID || pv.Version != live.Version || pv.Product != live.Product ||
		!sv.Supports("host") {
		return staleSource(*it, "无法核实现网主机版本")
	}
	it.Tier, it.TemplateRef = normalizeTier(sv.Tier), sv.TemplateRef
	it.ArtifactRef = firstArtifact(sv)
	it.ArtifactDigest = digests.of(pv)[it.ServiceName].Combined
	if live.ArtifactDigest != "" && live.ArtifactDigest != it.ArtifactDigest {
		return staleSource(*it, "现网制品与版本不符")
	}
	it.ScriptName = ""
	it.Reason = "规划中已移除该主机：现网版本未提供卸载脚本，需人工处理后确认已下线"
	if sc := pv.ScriptForPlan(it.ServiceName, ActionRemove); sc != nil {
		digest := sha256.Sum256([]byte(sc.Content))
		if strings.TrimSpace(sc.Content) == "" || !strings.EqualFold(hex.EncodeToString(digest[:]), sc.SHA256) {
			return staleSource(*it, "现网卸载脚本为空或摘要不符")
		}
		for _, ref := range sv.ArtifactRefs {
			if !slices.ContainsFunc(pv.Artifacts, func(a version.ArtifactEntry) bool { return a.ID == ref && a.ChecksumSHA256 != "" }) {
				return staleSource(*it, "现网卸载制品缺失")
			}
		}
		it.ScriptName = sc.Name
		it.Reason = "规划中已移除该主机，执行现网版本的卸载脚本下线"
	}
	return nil
}

func isDatabaseRollback(it PlanItem) bool {
	return it.Action == ActionRollback && it.TargetKind == "database"
}

func (s *Service) readLiveSource(ctx context.Context, proj Project, it PlanItem) (site.LiveInventoryEntry, error) {
	live := site.LiveInventoryEntry{EnvID: proj.EnvID, Product: proj.Product, ServiceName: it.ServiceName, TargetKey: it.TargetKey}
	err := s.DB.QueryRowContext(ctx, `SELECT version_id,version,previous_version_id,previous_version,artifact_digest,target_kind,last_execution_id
 FROM delivery_live_inventory WHERE environment_id=$1 AND product=$2 AND service_name=$3 AND target_key=$4`, proj.EnvID, proj.Product, it.ServiceName, it.TargetKey).
		Scan(&live.VersionID, &live.Version, &live.PreviousVersionID, &live.PreviousVersion, &live.ArtifactDigest, &live.TargetKind, &live.LastExecutionID)
	if errors.Is(err, sql.ErrNoRows) || err == nil && (live.Version != it.FromVersion || live.VersionID == "") {
		return live, staleSource(it, "现网实例版本已改变")
	}
	return live, err
}

// Re-resolve the full immutable input on admission and on either retry path.
// Do the version/file reads before locking the project (B06).
func (s *Service) prepareSources(ctx context.Context, proj Project, items []PlanItem, cache map[string]version.ProductVersion) (map[string][]SQLRollbackStep, error) {
	digests := versionDigests{}
	chains := map[string][]SQLRollbackStep{}
	for _, it := range items {
		if (it.Action != ActionRemove && !isDatabaseRollback(it)) || it.Waived || execution.IsSuccessLikeStatus(it.ExecutionStatus) {
			continue
		}
		live, err := s.readLiveSource(ctx, proj, it)
		if err != nil {
			return nil, err
		}
		if isDatabaseRollback(it) {
			chain, err := s.rollbackChain(ctx, live, it.ToVersionID)
			if err != nil {
				return nil, staleSource(it, "无法校验数据库回退链："+err.Error())
			}
			if rollbackDigest(chain) != it.ArtifactDigest || rollbackTimeout(chain) != it.rollbackTimeoutSeconds ||
				chain[0].SQLFile != it.ScriptName || chain[0].ArtifactRef != it.ArtifactRef || cache[it.ToVersionID].Version != it.ToVersion {
				return nil, staleSource(it, "数据库回退链与计划不符")
			}
			chains[it.ID] = chain
			continue
		}
		expected := it
		if err := bindRemoval(&expected, live, cache[it.ToVersionID], digests); err != nil {
			return nil, err
		}
		if live.TargetKind != "host" || it.ToVersion != live.Version || it.ToVersionID != live.VersionID ||
			expected.ScriptName != it.ScriptName || expected.ArtifactRef != it.ArtifactRef || expected.ArtifactDigest != it.ArtifactDigest {
			return nil, staleSource(it, "现网版本、卸载脚本或制品与计划不符")
		}
	}
	return chains, nil
}

// Hold the row through run creation or inventory archival. ID and version
// must both match: labels can be shared by platform and environment versions.
func lockSourceTx(ctx context.Context, tx *sql.Tx, proj Project, it PlanItem, id, digest string) error {
	var currentID, ver, kind, art string
	err := tx.QueryRowContext(ctx, `SELECT version_id,version,target_kind,artifact_digest FROM delivery_live_inventory
 WHERE environment_id=$1 AND product=$2 AND service_name=$3 AND target_key=$4 FOR UPDATE`, proj.EnvID, proj.Product, it.ServiceName, it.TargetKey).Scan(&currentID, &ver, &kind, &art)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if id == "" || currentID != id || ver != it.FromVersion || art != "" && art != digest ||
		it.Action == ActionRemove && (kind != "host" || ver != it.ToVersion) {
		return staleSource(it, "现网实例已变更")
	}
	return nil
}

func lockPlanSourcesTx(ctx context.Context, tx *sql.Tx, proj Project, items []PlanItem, chains map[string][]SQLRollbackStep) error {
	for _, it := range items {
		switch {
		case it.Action == ActionRemove:
			if err := lockSourceTx(ctx, tx, proj, it, it.ToVersionID, it.ArtifactDigest); err != nil {
				return err
			}
		case isDatabaseRollback(it):
			chain := chains[it.ID]
			if len(chain) == 0 || rollbackDigest(chain) != it.ArtifactDigest {
				return staleSource(it, "数据库回退链与计划不符")
			}
			if err := lockSourceTx(ctx, tx, proj, it, chain[0].VersionID, chain[0].ArtifactDigest); err != nil {
				return err
			}
		}
	}
	return nil
}

func registrationGate(err error) error {
	status := http.StatusInternalServerError
	if e, ok := errors.AsType[*httpx.ReleaseError](err); ok {
		status = e.Status
	}
	msg := "当前环境的版本脚本登记失败，操作未提交"
	switch status {
	case http.StatusForbidden:
		msg = "当前身份无权在此环境登记脚本"
	case http.StatusConflict:
		msg = "版本脚本的登记、账号或参数规则冲突，请核对后重新规划"
	case http.StatusNotFound:
		msg = "当前环境没有可用的目标版本"
	}
	return &GateError{Status: status, Message: msg, Violations: []httpx.GateViolation{{Gate: "version_scripts", Code: "scripts_register_error", Message: msg}}}
}

func planChanged() error {
	return &GateError{Status: http.StatusConflict, Message: "工程或计划项已改变，请刷新后重试"}
}

func (it *PlanItem) manualRemoval() bool { return it.Action == ActionRemove && it.ScriptName == "" }

// Acquire the registry lock before locking the project. A waiter must see
// both authorization changes and edits made while it was waiting.
func (s *Service) beginPlanChange(ctx context.Context, before Project, old, work []PlanItem, command string, actor httpx.Actor) (*sql.Tx, *version.PlanRegistration, error) {
	if s.VersionService == nil {
		return nil, nil, registrationGate(nil)
	}
	hosts := map[version.ServiceKey]bool{}
	for _, it := range work {
		if it.TargetKind == "host" && needsExecution(it) && it.PlanIssue == "" && !it.manualRemoval() {
			hosts[version.ServiceKey{VersionID: it.ToVersionID, Name: it.ServiceName}] = true
		}
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, registrationGate(err)
	}
	ok := false
	defer func() {
		if !ok {
			tx.Rollback()
		}
	}()
	batch, err := version.LockPlanVersions(ctx, tx, before.EnvID, actor, command != "plan", hosts)
	if err != nil {
		return nil, nil, registrationGate(err)
	}
	locked, err := s.lockProjectRowTx(ctx, tx, before.EnvID, before.ID)
	if err != nil {
		return nil, nil, err
	}
	if err := locked.ValidateCommand(command); err != nil {
		return nil, nil, err
	}
	current, err := loadPlanItemsForUpdate(ctx, tx, locked.EnvID, locked.ID)
	if err != nil {
		return nil, nil, err
	}
	if !sameCheckedPlan(before, old, locked, current) {
		return nil, nil, planChanged()
	}
	if locked.plansTargets() {
		if err := site.LockPlanning(ctx, tx, locked.EnvID, locked.Product); err != nil {
			return nil, nil, err
		}
		if command == "start" || command == "retry" {
			deps, err := locked.reviewDependencies(ctx, tx, current, true)
			if err != nil {
				return nil, nil, err
			}
			if issues := missingDependencies(deps); len(issues) > 0 {
				return nil, nil, &GateError{Status: http.StatusUnprocessableEntity, Message: "缺少本次交付需要的前置服务", Violations: issues}
			}
		}
	}
	ok = true
	return tx, batch, nil
}

// Do not infer a registration from the project target. Only unresolved,
// executable plan items select versions (including live removal sources).
func resolvePlanScripts(ctx context.Context, tx *sql.Tx, batch *version.PlanRegistration, p Project, items []PlanItem, verifyOnly bool, cache map[string]version.ProductVersion) error {
	var ids []string
	var rollback []*PlanItem
	manual := version.Labels{}
	for i := range items {
		it := &items[i]
		// D-11: a row the planner marked cannot run, so it registers no script.
		if !needsExecution(*it) || it.PlanIssue != "" {
			continue
		}
		if it.EnvID != p.EnvID || it.ProjectID != p.ID || it.ToVersionID == "" {
			return planChanged()
		}
		if it.manualRemoval() {
			// Manual removal is evidence only. Validate the live source even
			// though it has no executable script to register.
			if err := lockSourceTx(ctx, tx, p, *it, it.ToVersionID, it.ArtifactDigest); err != nil {
				return err
			}
			manual.Add(it.ToVersionID, it.ToVersion)
			continue
		}
		ids = append(ids, it.ToVersionID)
		if it.Action == ActionRollback && !isDatabaseRollback(*it) {
			rollback = append(rollback, it)
		}
	}
	if err := batch.CheckSources(ctx, p.Product, manual); err != nil {
		return registrationGate(err)
	}
	if len(ids) == 0 {
		return nil
	}
	versions, err := batch.Resolve(ctx, p.Product, ids, verifyOnly)
	if err != nil {
		return registrationGate(err)
	}
	type serviceSource struct{ template, check string }
	sources := make(map[version.ServiceKey]serviceSource)
	for _, pv := range versions {
		for _, svc := range pv.Services {
			state := "pending"
			if svc.Checks == nil {
				return planChanged()
			}
			if len(svc.Checks) == 0 {
				state = "unconfigured"
			}
			sources[version.ServiceKey{VersionID: pv.ID, Name: svc.Name}] = serviceSource{svc.TemplateDigest(), state}
		}
	}
	for i, it := range items {
		if !needsExecution(it) || it.PlanIssue != "" || it.manualRemoval() {
			continue
		}
		pv := versions[it.ToVersionID]
		src, ok := sources[version.ServiceKey{VersionID: pv.ID, Name: it.ServiceName}]
		if !ok || it.TargetKind != "container" && src.template != it.TemplateDigest {
			return planChanged()
		}
		if pv.Version != it.ToVersion {
			return planChanged()
		}
		if it.TargetKind == "host" {
			sc := pv.ScriptForPlan(it.ServiceName, it.Action)
			if sc == nil || sc.Name != it.ScriptName {
				return planChanged()
			}
		}
		if it.Action == ActionRemove && cache == nil {
			if err := lockSourceTx(ctx, tx, p, it, pv.ID, it.ArtifactDigest); err != nil {
				return err
			}
		}
		if cache != nil {
			cache[it.ToVersionID] = pv
			items[i].CheckStatus = src.check
			if it.Action == ActionRemove {
				items[i].CheckStatus = "skipped"
			}
		}
	}
	return checkRollbackSources(ctx, tx, batch, p, rollback)
}

// Lock only the live rows that made it into this rollback, in stable
// order. Versions may be shared by many instances. Their ledger entries,
// including the previous versions, must still be checked one by one.
func checkRollbackSources(ctx context.Context, tx *sql.Tx, batch *version.PlanRegistration, p Project, items []*PlanItem) error {
	if len(items) == 0 {
		return nil
	}
	services, targets := make(pq.StringArray, len(items)), make(pq.StringArray, len(items))
	for i, it := range items {
		services[i], targets[i] = it.ServiceName, it.TargetKey
	}
	type source struct {
		kind              string
		current, previous planVersionRef
		replicas          int
		spec              map[string]string
	}
	locked := make(map[instanceKey]source, len(items))
	err := store.EachRow(ctx, tx, func(rows *sql.Rows) error {
		var k instanceKey
		var v source
		var raw []byte
		if err := rows.Scan(&k.service, &k.target, &v.kind, &v.current.id, &v.current.label, &v.previous.id, &v.previous.label, &v.replicas, &raw); err != nil {
			return err
		}
		if err := json.Unmarshal(raw, &v.spec); err != nil {
			return err
		}
		delete(v.spec, "image")
		locked[k] = v
		return nil
	}, `SELECT service_name,target_key,target_kind,version_id,version,previous_version_id,previous_version,running_replicas,running_spec
 FROM delivery_live_inventory WHERE environment_id=$1 AND product=$2
 AND (service_name,target_key) IN (SELECT * FROM unnest($3::text[], $4::text[]))
 ORDER BY service_name,target_key FOR SHARE`, p.EnvID, p.Product, services, targets)
	if err != nil {
		return planWriteError()
	}
	sources := version.Labels{}
	for _, it := range items {
		v, ok := locked[instanceKey{it.ServiceName, it.TargetKey}]
		if !ok || v.current.label != it.FromVersion || v.kind != it.TargetKind {
			return staleSource(*it, "回滚来源已改变")
		}
		if max(1, v.replicas) != it.Replicas || len(v.spec) != len(it.Spec) || !version.ResourceSpecMatches(v.spec, it.Spec) {
			return staleSource(*it, "回滚前现网副本数或资源规格已变化")
		}
		sources.Add(v.current.id, v.current.label)
		if p.TargetVersionID != "" {
			if it.ToVersionID != p.TargetVersionID {
				return planChanged()
			}
			continue
		}
		if v.previous != (planVersionRef{it.ToVersionID, it.ToVersion}) {
			return staleSource(*it, "上一版本已改变")
		}
	}
	if err := batch.CheckSources(ctx, p.Product, sources); err != nil {
		return registrationGate(err)
	}
	return nil
}

// CheckRemovalDispatch guards the asynchronous gap after admission, including
// automatic kernel retries. It runs before either staging or sending a script.
func (s *Service) CheckRemovalDispatch(ctx context.Context, req execution.DispatchRequest) error {
	var in struct {
		ScriptSourceVersions
		ServiceName, Version, VersionID, Product, ArtifactID, ScriptName, ScriptDigest, ParamSnapshotID string
	}
	if err := json.Unmarshal(req.StepInput, &in); err != nil {
		return err
	}
	var product string
	var snapshotID string
	it := PlanItem{PlanInput: PlanInput{ServiceName: in.ServiceName, TargetKey: req.TargetKey, Action: ActionRemove}}
	err := s.DB.QueryRowContext(ctx, `SELECT p.product,i.from_version,i.to_version,i.to_version_id,i.script_name,i.artifact_digest,i.execution_step_id,p.param_snapshot_id
 FROM delivery_v2_plan_items i JOIN delivery_v2_projects p ON p.id=i.project_id AND p.environment_id=i.environment_id
 WHERE i.environment_id=$1 AND i.execution_id=$2 AND i.service_name=$3 AND i.target_key=$4 AND i.action='remove' AND p.execution_run_id=i.execution_id`,
		req.EnvID, req.RunID, in.ServiceName, req.TargetKey).Scan(&product, &it.FromVersion, &it.ToVersion, &it.ToVersionID, &it.ScriptName, &it.ArtifactDigest, &it.ExecutionStepID, &snapshotID)
	if err != nil {
		return fmt.Errorf("找不到已绑定的下线计划项：%w", err)
	}
	live, err := s.readLiveSource(ctx, Project{DeliveryProjectItem: DeliveryProjectItem{EnvID: req.EnvID, Product: product}}, it)
	if err != nil {
		return err
	}
	if live.VersionID != it.ToVersionID || live.Version != in.Version || live.Version != it.ToVersion || live.TargetKind != "host" || it.ScriptName == "" {
		return staleSource(it, "下发时现网实例版本已变更")
	}
	pv, err := s.VersionService.GetReadyVersion(ctx, live.VersionID)
	if err != nil {
		return err
	}
	expected := it
	if err := bindRemoval(&expected, live, pv, versionDigests{}); err != nil {
		return err
	}
	if expected.ArtifactDigest != it.ArtifactDigest || expected.ScriptName != it.ScriptName {
		return staleSource(it, "下线制品或脚本已变更")
	}
	if req.StepID == it.ExecutionStepID {
		sc := pv.ScriptForPlan(in.ServiceName, ActionRemove)
		source, ok := in.VersionForHost(req.TargetKey)
		if !ok || sc == nil || in.VersionID != live.VersionID || in.ScriptName != sc.Name || !strings.EqualFold(in.ScriptDigest, sc.SHA256) || source != live.Version || in.ParamSnapshotID != snapshotID {
			return staleSource(it, "卸载脚本与现网版本不符")
		}
	} else {
		sv, _ := serviceSpec(pv, it.ServiceName)
		if in.Product != product || in.VersionID != pv.ID || !slices.Contains(sv.ArtifactRefs, in.ArtifactID) {
			return staleSource(it, "卸载制品与现网版本不符")
		}
	}
	return nil
}

func versionReadError() error {
	return &GateError{Status: http.StatusInternalServerError, Message: "无法读取交付产品版本，请核对版本内容后重试"}
}

func (s *Service) loadPlanVersions(ctx context.Context, proj Project, items []PlanItem) (map[string]version.ProductVersion, error) {
	if s.VersionService == nil {
		return map[string]version.ProductVersion{}, nil
	}
	var ids []string
	if proj.TargetVersionID != "" {
		ids = append(ids, proj.TargetVersionID)
	}
	for _, it := range items {
		if it.Action != ActionSkip && it.Action != ActionCheck && it.ToVersionID != "" {
			ids = append(ids, it.ToVersionID)
		}
	}
	versions, err := s.VersionService.RequireReadyVersions(ctx, ids...)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, versionReadError()
	}
	return versions, err
}

// ScriptSourceVersions is part of the frozen script input. Uniform groups
// carry a single value, including an explicit empty value for fresh installs.
// A mixed rolling group must select the old version by its exact target key.
type ScriptSourceVersions struct {
	FromVersion *string           `json:"fromVersion"`
	ByHost      map[string]string `json:"fromVersionByHost"`
}

func (s ScriptSourceVersions) VersionForHost(host string) (string, bool) {
	if s.ByHost != nil {
		version, ok := s.ByHost[host]
		return version, ok && s.FromVersion == nil
	}
	if s.FromVersion == nil {
		return "", false
	}
	return *s.FromVersion, true
}

func bindScriptSources(input map[string]any, items []*PlanItem) {
	for i := 1; i < len(items); i++ {
		if items[i].FromVersion == items[0].FromVersion {
			continue
		}
		sources := make(map[string]string, len(items))
		for j := range items {
			sources[items[j].TargetKey] = items[j].FromVersion
		}
		delete(input, "fromVersion")
		input["fromVersionByHost"] = sources
		return
	}
}
