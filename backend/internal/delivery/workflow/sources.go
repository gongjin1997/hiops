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

	"github.com/lib/pq"

	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/store"
)

func missingServiceWarning(name string) string {
	return "新版本已不包含：" + name + "，需人工下线"
}

func staleSource(it PlanItem, reason string) error {
	return &GateError{Status: http.StatusConflict, Message: fmt.Sprintf("%s [%s] %s，请重新规划", it.ServiceName, it.TargetKey, reason)}
}

// 只比较交付结果。健康检查和外部变更确认也会写台账，不应让工程失效。
func deploymentRevision(e site.LiveInventoryEntry) string {
	data, _ := json.Marshal([]any{e.TargetKind, e.VersionID, e.Version, e.ArtifactDigest, e.ParamSnapshotDigest, e.Port, e.RunningReplicas, e.RunningSpec, e.LastExecutionID})
	return store.SHA256Hex(data)
}

// 新增、重装、升级和扩容的判断都依赖当时的台账。按本次目标批量查，空摘要表示实例应当不存在。
// 预览不加锁。受理时内核已取得执行目标锁，再核对一次以覆盖等待期间完成的其他工程。
func (p Project) changedSource(ctx context.Context, tx *sql.Tx, items []PlanItem, lock bool) (*PlanItem, error) {
	if !p.plansTargets() {
		return nil, nil
	}
	var selected []*PlanItem
	for i := range items {
		it := &items[i]
		if it.TargetKind == "external" || it.Action == ActionRemove || it.Waived {
			continue
		}
		if !needsExecution(*it) && !(it.Action == ActionSkip && !it.Warning && !p.PlanFrozen) {
			continue
		}
		selected = append(selected, it)
	}
	live, err := p.planSources(ctx, tx, selected, lock)
	if err != nil {
		return nil, err
	}
	for _, it := range selected {
		var revision string
		if v := live[instanceKey{it.ServiceName, it.TargetKey}]; v != nil {
			revision = deploymentRevision(*v)
		}
		if revision != it.FromRevision {
			return it, nil
		}
	}
	return nil, nil
}

// 安装、升级、扩容和回滚都按实例核对，同一顺序取得行锁。
func (p Project) planSources(ctx context.Context, tx *sql.Tx, items []*PlanItem, lock bool) (map[instanceKey]*site.LiveInventoryEntry, error) {
	if len(items) == 0 {
		return nil, nil
	}
	services, targets := make(pq.StringArray, len(items)), make(pq.StringArray, len(items))
	for i, it := range items {
		services[i], targets[i] = it.ServiceName, it.TargetKey
	}
	query := `SELECT service_name,target_key,target_kind,version_id,version,previous_version_id,previous_version,artifact_digest,param_snapshot_digest,port,running_replicas,running_spec,last_execution_id
 FROM delivery_live_inventory WHERE environment_id=$1 AND product=$2
 AND (service_name,target_key) IN (SELECT * FROM unnest($3::text[],$4::text[]))
 ORDER BY service_name,target_key`
	if lock {
		query += " FOR SHARE"
	}
	live := make(map[instanceKey]*site.LiveInventoryEntry, len(items))
	err := store.EachRow(ctx, tx, func(row *sql.Rows) error {
		var e site.LiveInventoryEntry
		var spec []byte
		if err := row.Scan(&e.ServiceName, &e.TargetKey, &e.TargetKind, &e.VersionID, &e.Version, &e.PreviousVersionID, &e.PreviousVersion, &e.ArtifactDigest, &e.ParamSnapshotDigest, &e.Port, &e.RunningReplicas, &spec, &e.LastExecutionID); err != nil {
			return err
		}
		if err := json.Unmarshal(spec, &e.RunningSpec); err != nil {
			return err
		}
		live[instanceKey{e.ServiceName, e.TargetKey}] = &e
		return nil
	}, query, p.EnvID, p.Product, services, targets)
	if err != nil {
		return nil, err
	}
	return live, nil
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
	err := s.DB.QueryRowContext(ctx, `SELECT version_id,version,previous_version_id,previous_version,artifact_digest,target_kind,last_execution_id,port
 FROM delivery_live_inventory WHERE environment_id=$1 AND product=$2 AND service_name=$3 AND target_key=$4`, proj.EnvID, proj.Product, it.ServiceName, it.TargetKey).
		Scan(&live.VersionID, &live.Version, &live.PreviousVersionID, &live.PreviousVersion, &live.ArtifactDigest, &live.TargetKind, &live.LastExecutionID, &live.Port)
	if errors.Is(err, sql.ErrNoRows) || err == nil && (live.Version != it.FromVersion || live.VersionID == "" || live.Port != it.Port) {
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
	var port int
	err := tx.QueryRowContext(ctx, `SELECT version_id,version,target_kind,artifact_digest,port FROM delivery_live_inventory
 WHERE environment_id=$1 AND product=$2 AND service_name=$3 AND target_key=$4 FOR UPDATE`, proj.EnvID, proj.Product, it.ServiceName, it.TargetKey).Scan(&currentID, &ver, &kind, &art, &port)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if id == "" || currentID != id || ver != it.FromVersion || port != it.Port || art != "" && art != digest ||
		it.Action == ActionRemove && (kind != "host" || ver != it.ToVersion) {
		return staleSource(it, "现网实例已变更")
	}
	return nil
}

func lockPlanSourcesTx(ctx context.Context, tx *sql.Tx, proj Project, items []PlanItem, chains map[string][]SQLRollbackStep) error {
	for _, it := range items {
		switch {
		case it.Action == ActionRemove && !it.manualRemoval():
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
	type serviceSource struct {
		template string
		checks   []version.CheckSpec
	}
	sources := make(map[version.ServiceKey]serviceSource)
	for _, pv := range versions {
		for _, svc := range pv.Services {
			if svc.Checks == nil {
				return planChanged()
			}
			sources[version.ServiceKey{VersionID: pv.ID, Name: svc.Name}] = serviceSource{svc.TemplateDigest(), svc.Checks}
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
			switch {
			case it.Action == ActionRemove:
				items[i].CheckStatus = "skipped"
			case slices.ContainsFunc(src.checks, func(c version.CheckSpec) bool { return c.AppliesTo(it.TargetKind) }):
				items[i].CheckStatus = "pending"
			default:
				items[i].CheckStatus = "unconfigured"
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
	locked, err := p.planSources(ctx, tx, items, true)
	if err != nil {
		return planWriteError()
	}
	sources := version.Labels{}
	for _, it := range items {
		v, ok := locked[instanceKey{it.ServiceName, it.TargetKey}]
		if !ok || v.Version != it.FromVersion || v.TargetKind != it.TargetKind {
			return staleSource(*it, "回滚来源已改变")
		}
		delete(v.RunningSpec, "image")
		if v.Port != it.Port || max(1, v.RunningReplicas) != it.Replicas || len(v.RunningSpec) != len(it.Spec) || !version.ResourceSpecMatches(v.RunningSpec, it.Spec) {
			return staleSource(*it, "回滚前现网副本数或资源规格已变化")
		}
		sources.Add(v.VersionID, v.Version)
		if p.TargetVersionID != "" {
			if it.ToVersionID != p.TargetVersionID {
				return planChanged()
			}
			continue
		}
		if v.PreviousVersionID != it.ToVersionID || v.PreviousVersion != it.ToVersion {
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
		ScriptTargets
		ServiceName, Version, VersionID, ArtifactID, ScriptName, ScriptDigest, ParamSnapshotID string
	}
	if err := json.Unmarshal(req.StepInput, &in); err != nil {
		return err
	}
	var product string
	var snapshotID string
	it := PlanItem{PlanInput: PlanInput{ServiceName: in.ServiceName, TargetKey: req.TargetKey, Action: ActionRemove}}
	err := s.DB.QueryRowContext(ctx, `SELECT p.product,i.port,i.from_version,i.to_version,i.to_version_id,i.script_name,i.artifact_digest,i.execution_step_id,p.param_snapshot_id
 FROM delivery_v2_plan_items i JOIN delivery_v2_projects p ON p.id=i.project_id AND p.environment_id=i.environment_id
 WHERE i.environment_id=$1 AND i.execution_id=$2 AND i.service_name=$3 AND i.target_key=$4 AND i.action='remove' AND p.execution_run_id=i.execution_id AND i.param_snapshot_id=p.param_snapshot_id`,
		req.EnvID, req.RunID, in.ServiceName, req.TargetKey).Scan(&product, &it.Port, &it.FromVersion, &it.ToVersion, &it.ToVersionID, &it.ScriptName, &it.ArtifactDigest, &it.ExecutionStepID, &snapshotID)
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
		source, ok := in.Sources[req.TargetKey]
		if !ok || sc == nil || in.VersionID != live.VersionID || in.ScriptName != sc.Name || !strings.EqualFold(in.ScriptDigest, sc.SHA256) || source != it.hostSource() || in.Product != product || in.ParamSnapshotID != snapshotID {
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

// HostSource 将一个滚动批次中每台主机的来源和端口绑定在一起。
type HostSource struct {
	FromVersion string `json:"fromVersion"`
	Port        int    `json:"port"`
}

type ScriptTargets struct {
	Product string                `json:"product"`
	Sources map[string]HostSource `json:"sources"`
}

func (it PlanItem) hostSource() HostSource {
	return HostSource{FromVersion: it.FromVersion, Port: it.Port}
}
