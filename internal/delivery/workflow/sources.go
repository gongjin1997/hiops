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
func bindRemoval(it *PlanItem, live site.LiveInventoryEntry, pv version.ProductVersion) error {
	sv, ok := serviceSpec(pv, it.ServiceName)
	if !ok || pv.ID == "" || pv.ID != live.VersionID || pv.Version != live.Version || pv.Product != live.Product ||
		pv.Scope != version.ScopePlatform && pv.EnvID != live.EnvID || live.SourceStatus == site.LedgerSourceInferred ||
		sv.DeployMode == "container" || sv.DeployMode == "none" || sv.ContainerManifest != "" || sv.SQLFile != "" {
		return staleSource(*it, "无法核实现网主机版本")
	}
	it.Tier, it.DeployMode, it.TemplateRef = normalizeTier(sv.Tier), sv.DeployMode, sv.TemplateRef
	it.ArtifactRef = firstArtifact(sv)
	it.ArtifactDigest = computeVersionServiceDigests(pv)[it.ServiceName]
	if live.ArtifactDigest != "" && live.ArtifactDigest != it.ArtifactDigest {
		return staleSource(*it, "现网制品与版本不符")
	}
	it.ScriptName = ""
	it.Reason = "规划中已移除该主机：现网版本未提供卸载脚本，需人工处理后确认已下线"
	if sc := version.SelectScriptForAction(pv.Scripts, it.ServiceName, ActionRemove); sc != nil {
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
	err := s.DB.QueryRowContext(ctx, `SELECT version_id,version,previous_version_id,previous_version,artifact_digest,source_status,target_kind,last_execution_id
 FROM delivery_live_inventory WHERE env_id=$1 AND product=$2 AND service_name=$3 AND target_key=$4`, proj.EnvID, proj.Product, it.ServiceName, it.TargetKey).
		Scan(&live.VersionID, &live.Version, &live.PreviousVersionID, &live.PreviousVersion, &live.ArtifactDigest, &live.SourceStatus, &live.TargetKind, &live.LastExecutionID)
	if errors.Is(err, sql.ErrNoRows) || err == nil && (live.Version != it.FromVersion || live.VersionID == "") {
		return live, staleSource(it, "现网实例版本已改变")
	}
	return live, err
}

// Re-resolve the full immutable input on admission and on either retry path.
// Do the version/file reads before locking the project (B06).
func (s *Service) prepareSources(ctx context.Context, proj Project, items []PlanItem, cache map[string]version.ProductVersion) (map[string][]SQLRollbackStep, error) {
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
			if rollbackDigest(chain) != it.ArtifactDigest || chain[0].SQLFile != it.ScriptName || chain[0].ArtifactRef != it.ArtifactRef || cache[it.ToVersionID].Version != it.ToVersion {
				return nil, staleSource(it, "数据库回退链与计划不符")
			}
			chains[it.ID] = chain
			continue
		}
		expected := it
		if err := bindRemoval(&expected, live, cache[it.ToVersionID]); err != nil {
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
	var currentID, ver, kind, art, source string
	err := tx.QueryRowContext(ctx, `SELECT version_id,version,target_kind,artifact_digest,source_status FROM delivery_live_inventory
 WHERE env_id=$1 AND product=$2 AND service_name=$3 AND target_key=$4 FOR UPDATE`, proj.EnvID, proj.Product, it.ServiceName, it.TargetKey).Scan(&currentID, &ver, &kind, &art, &source)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if id == "" || currentID != id || ver != it.FromVersion || source == site.LedgerSourceInferred || art != "" && art != digest ||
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

// Acquire the registry lock before locking the project. A waiter must see
// both authorization changes and edits made while it was waiting.
func (s *Service) beginPlanChange(ctx context.Context, before Project, old []PlanItem, command, actorID, actorName, actorType string) (*sql.Tx, *version.PlanRegistration, error) {
	if s.VersionService == nil {
		return nil, nil, registrationGate(nil)
	}
	batch, err := s.VersionService.PreparePlanRegistration(ctx, before.EnvID, actorID, actorName, actorType)
	if err != nil {
		return nil, nil, registrationGate(err)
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
	if err := batch.LockTx(ctx, tx, command != "plan"); err != nil {
		return nil, nil, registrationGate(err)
	}
	locked, err := s.lockProjectRowTx(ctx, tx, before.EnvID, before.ID)
	if err != nil {
		return nil, nil, err
	}
	if err := ValidateProjectCommandState(command, locked.Status, locked.PlanFrozen); err != nil {
		return nil, nil, err
	}
	current, err := loadPlanItemsForUpdate(ctx, tx, locked.EnvID, locked.ID)
	if err != nil {
		return nil, nil, err
	}
	if !sameCheckedPlan(before, old, locked, current) {
		return nil, nil, planChanged()
	}
	ok = true
	return tx, batch, nil
}

// Do not infer a registration from the project target. Only unresolved,
// executable plan items select versions (including live removal sources).
func resolvePlanScripts(ctx context.Context, tx *sql.Tx, batch *version.PlanRegistration, p Project, items []PlanItem, verifyOnly bool, cache map[string]version.ProductVersion) error {
	var ids []string
	for _, it := range items {
		// D-11: a row the planner marked cannot run, so it registers no script.
		if !needsExecution(it) || it.PlanIssue != "" {
			continue
		}
		if it.EnvID != p.EnvID || it.ProjectID != p.ID || it.ToVersionID == "" {
			return planChanged()
		}
		if it.Action == ActionRemove && it.ScriptName == "" {
			// Manual removal is evidence only. Validate the live source even
			// though it has no executable script to register.
			if err := lockSourceTx(ctx, tx, p, it, it.ToVersionID, it.ArtifactDigest); err != nil {
				return err
			}
			if err := batch.CheckSource(ctx, p.Product, it.ToVersionID, it.ToVersion); err != nil {
				return registrationGate(err)
			}
			continue
		}
		ids = append(ids, it.ToVersionID)
	}
	if len(ids) == 0 {
		return nil
	}
	versions, err := batch.Resolve(ctx, p.Product, ids, verifyOnly)
	if err != nil {
		return registrationGate(err)
	}
	for _, it := range items {
		if !needsExecution(it) || it.PlanIssue != "" || it.Action == ActionRemove && it.ScriptName == "" {
			continue
		}
		pv := versions[it.ToVersionID]
		if pv.Version != it.ToVersion {
			return planChanged()
		}
		if it.TargetKind == "host" {
			sc := version.SelectScriptForAction(pv.Scripts, it.ServiceName, it.Action)
			if sc == nil || sc.Name != it.ScriptName {
				return planChanged()
			}
		}
		if it.Action == ActionRollback && !isDatabaseRollback(it) {
			if err := checkRollbackSource(ctx, tx, batch, p, it); err != nil {
				return err
			}
		}
		if it.Action == ActionRemove && cache == nil {
			if err := lockSourceTx(ctx, tx, p, it, pv.ID, it.ArtifactDigest); err != nil {
				return err
			}
		}
		if cache != nil {
			cache[it.ToVersionID] = pv
		}
	}
	return nil
}

// A reused run keeps its serialized input. Never let an old task account
// override an empty registration, or retry a different script or snapshot.
func checkOriginalScripts(ctx context.Context, tx *sql.Tx, p Project, items []PlanItem, versions map[string]version.ProductVersion) error {
	for _, it := range items {
		if it.TargetKind != "host" {
			continue
		}
		sc := version.SelectScriptForAction(versions[it.ToVersionID].Scripts, it.ServiceName, it.Action)
		if sc == nil {
			return retryUncertain(p.ExecutionRunID)
		}
		var valid bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM exec_steps s JOIN exec_targets t ON t.step_id=s.id AND t.run_id=s.run_id
 WHERE s.run_id=$1 AND s.id=$2 AND s.executor_type='script' AND t.target_key=$3
 AND s.input_json->>'scriptName'=$4 AND s.input_json->>'scriptDigest'=$5
 AND s.input_json->>'serviceName'=$6 AND s.input_json->>'paramSnapshotId'=$7
 AND coalesce(s.input_json->>'executeUser','')='')`, p.ExecutionRunID, it.ExecutionStepID, it.TargetKey, sc.Name, sc.SHA256, it.ServiceName, p.ParamSnapshotID).Scan(&valid); err != nil || !valid {
			return retryUncertain(p.ExecutionRunID)
		}
	}
	return nil
}

func checkRollbackSource(ctx context.Context, tx *sql.Tx, batch *version.PlanRegistration, p Project, it PlanItem) error {
	var id, ver, priorID, prior string
	err := tx.QueryRowContext(ctx, `SELECT version_id,version,previous_version_id,previous_version FROM delivery_live_inventory
 WHERE env_id=$1 AND product=$2 AND service_name=$3 AND target_key=$4 FOR SHARE`, p.EnvID, p.Product, it.ServiceName, it.TargetKey).Scan(&id, &ver, &priorID, &prior)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return planWriteError()
	}
	if err != nil || ver != it.FromVersion {
		return staleSource(it, "回滚来源已改变")
	}
	if err := batch.CheckSource(ctx, p.Product, id, ver); err != nil {
		return registrationGate(err)
	}
	if p.TargetVersionID != "" {
		if it.ToVersionID != p.TargetVersionID {
			return planChanged()
		}
		return nil
	}
	if priorID == "" && prior == "" || priorID != "" && priorID != it.ToVersionID || prior != "" && prior != it.ToVersion {
		return staleSource(it, "上一版本已改变")
	}
	if priorID == "" {
		if err := batch.CheckSource(ctx, p.Product, "", prior); err != nil {
			return registrationGate(err)
		}
	}
	return nil
}

// CheckRemovalDispatch guards the asynchronous gap after admission, including
// automatic kernel retries. It runs before either staging or sending a script.
func (s *Service) CheckRemovalDispatch(ctx context.Context, req execution.DispatchRequest) error {
	var in struct {
		ServiceName, Version, FromVersion, VersionID, Product, ArtifactID, ScriptName, ScriptDigest, ParamSnapshotID string
	}
	if err := json.Unmarshal(req.StepInput, &in); err != nil {
		return err
	}
	var product string
	var snapshotID string
	it := PlanItem{ServiceName: in.ServiceName, TargetKey: req.TargetKey, Action: ActionRemove}
	err := s.DB.QueryRowContext(ctx, `SELECT p.product,i.from_version,i.to_version,i.to_version_id,i.script_name,i.artifact_digest,i.execution_step_id,p.param_snapshot_id
 FROM delivery_v2_plan_items i JOIN delivery_v2_projects p ON p.id=i.project_id AND p.env_id=i.env_id
 WHERE i.env_id=$1 AND i.execution_id=$2 AND i.service_name=$3 AND i.target_key=$4 AND i.action='remove' AND p.execution_run_id=i.execution_id`,
		req.EnvID, req.RunID, in.ServiceName, req.TargetKey).Scan(&product, &it.FromVersion, &it.ToVersion, &it.ToVersionID, &it.ScriptName, &it.ArtifactDigest, &it.ExecutionStepID, &snapshotID)
	if err != nil {
		return fmt.Errorf("找不到已绑定的下线计划项：%w", err)
	}
	live, err := s.readLiveSource(ctx, Project{EnvID: req.EnvID, Product: product}, it)
	if err != nil {
		return err
	}
	if live.VersionID != it.ToVersionID || live.Version != in.Version || live.Version != it.ToVersion || live.TargetKind != "host" || it.ScriptName == "" {
		return staleSource(it, "下发时现网实例版本已变更")
	}
	pv, err := s.VersionService.GetVersionForEnv(ctx, req.EnvID, live.VersionID)
	if err != nil {
		return err
	}
	expected := it
	if err := bindRemoval(&expected, live, pv); err != nil {
		return err
	}
	if expected.ArtifactDigest != it.ArtifactDigest || expected.ScriptName != it.ScriptName {
		return staleSource(it, "下线制品或脚本已变更")
	}
	if req.StepID == it.ExecutionStepID {
		sc := version.SelectScriptForAction(pv.Scripts, in.ServiceName, ActionRemove)
		if sc == nil || in.ScriptName != sc.Name || !strings.EqualFold(in.ScriptDigest, sc.SHA256) || in.FromVersion != live.Version || in.ParamSnapshotID != snapshotID {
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

func (s *Service) loadPlanVersions(ctx context.Context, proj Project, items []PlanItem) (map[string]version.ProductVersion, error) {
	cache := map[string]version.ProductVersion{}
	if s.VersionService == nil {
		return cache, nil
	}
	ids := map[string]bool{proj.TargetVersionID: true}
	for _, it := range items {
		if it.Action != ActionSkip && it.Action != ActionCheck {
			ids[it.ToVersionID] = true
		}
	}
	for id := range ids {
		if id == "" {
			continue
		}
		pv, err := s.VersionService.GetVersionForEnv(ctx, proj.EnvID, id)
		if err != nil {
			return nil, err
		}
		cache[id] = pv
	}
	return cache, nil
}
