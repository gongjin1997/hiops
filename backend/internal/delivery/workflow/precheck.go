package workflow

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"

	"github.com/lib/pq"

	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/store"
)

func needsExecution(it PlanItem) bool {
	return it.Action != ActionSkip && it.Action != ActionCheck && !it.Waived && !execution.IsSuccessLikeStatus(it.ExecutionStatus)
}

// Group once by version, using the same services as the site precheck
// (D-05). Each rollback version can cover a different set of instances.
func precheckServices(items []PlanItem) map[string]map[string]struct{} {
	scopes := make(map[string]map[string]struct{})
	for _, it := range items {
		if it.Action == ActionSkip || it.Action == ActionCheck {
			continue
		}
		if scopes[it.ToVersionID] == nil {
			scopes[it.ToVersionID] = make(map[string]struct{})
		}
		scopes[it.ToVersionID][it.ServiceName] = struct{}{}
	}
	return scopes
}

// 依赖按服务判断。重试时仍以完整计划确定范围，不能把未重试的前置项误认为计划外服务。
// 仅执行时锁定实际采用的台账记录。工程详情只读同一快照，后续调测和验收不重新解释过去的选择。
func (p Project) reviewDependencies(ctx context.Context, tx *sql.Tx, items []PlanItem, lock bool) ([]OutsideDependency, error) {
	if !p.plansTargets() || (!p.supports("start") && !p.supports("retry")) {
		return nil, nil
	}
	planned := make(map[string]bool, len(items))
	for i := range items {
		it := &items[i]
		if it.Action != ActionRemove && !(it.TargetKind == "external" && it.TargetKey == "service:"+it.ServiceName) {
			planned[it.ServiceName] = true
		}
	}
	clients := make(map[string]map[string]bool)
	for _, it := range items {
		if !needsExecution(it) || it.Action == ActionRemove {
			continue
		}
		for _, name := range it.DependsOn {
			if planned[name] {
				continue
			}
			if clients[name] == nil {
				clients[name] = map[string]bool{}
			}
			clients[name][it.ServiceName] = true
		}
	}
	if len(clients) == 0 {
		return nil, nil
	}
	names := slices.Sorted(maps.Keys(clients))
	sqlText := `SELECT service_name FROM delivery_live_inventory
 WHERE environment_id=$1 AND product=$2 AND service_name=ANY($3::text[])
 AND version_id<>'' AND version<>'' AND running_replicas>0 ORDER BY service_name,target_key`
	if lock {
		sqlText += " FOR SHARE NOWAIT"
	}
	found := make(map[string]bool, len(names))
	err := store.EachRow(ctx, tx, func(rows *sql.Rows) error {
		var name string
		if err := rows.Scan(&name); err != nil {
			return err
		}
		found[name] = true
		return nil
	}, sqlText, p.EnvID, p.Product, pq.Array(names))
	if err != nil {
		return nil, executionLockError(err)
	}
	checks := make([]OutsideDependency, 0, len(names))
	for _, name := range names {
		checks = append(checks, OutsideDependency{ServiceName: name, RequiredBy: slices.Sorted(maps.Keys(clients[name])), InInventory: found[name]})
	}
	return checks, nil
}

func (p Project) dependenciesReady() bool {
	return !slices.ContainsFunc(p.OutsideDependencies, func(d OutsideDependency) bool { return !d.InInventory })
}

func missingDependencies(checked []OutsideDependency) []httpx.GateViolation {
	var issues []httpx.GateViolation
	for _, d := range checked {
		if !d.InInventory {
			issues = append(issues, httpx.GateViolation{Gate: "plan", Code: "dependency_missing", Target: d.ServiceName, Message: fmt.Sprintf("%s 依赖 %s。本环境的产品台账没有该服务的在用版本，请补齐前置服务", strings.Join(d.RequiredBy, "、"), d.ServiceName)})
		}
	}
	return issues
}

func precheckReadError() []httpx.GateViolation {
	return []httpx.GateViolation{{Gate: "precheck", Code: "PRECHECK_ERROR", Message: "读取部署前预检结果失败，请检查预检记录"}}
}

type projectGate struct {
	passed      map[string]bool
	digest      string
	issues      []httpx.GateViolation
	paramsValid bool
}

// Use exactly the same gate for the project view and the start command. The
// version on a removal is its source, never a deployment precheck target.
func (s *Service) projectPrechecks(ctx context.Context, tx *sql.Tx, p Project, items []PlanItem, reviewParams bool) projectGate {
	if p.Scenario == ScenarioDialingTest || p.Scenario == ScenarioRollback && p.Status == StatusAccepted {
		return projectGate{paramsValid: true}
	}
	lock := tx != nil && !reviewParams
	if tx == nil {
		var err error
		tx, err = s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
		if err != nil {
			return projectGate{issues: precheckReadError()}
		}
		defer tx.Rollback()
	}
	scopes := precheckServices(items)
	if p.Scenario == ScenarioScaleOut {
		id := p.TargetVersionID
		services := slices.Collect(maps.Keys(scopes[id]))
		if len(services) > 0 {
			var same bool
			err := tx.QueryRowContext(ctx, `SELECT count(DISTINCT service_name)=cardinality($3::text[]) AND bool_and(version_id=$4 AND version=$5)
 FROM delivery_live_inventory WHERE environment_id=$1 AND product=$2 AND service_name=ANY($3)`, p.EnvID, p.Product, pq.Array(services), id, p.TargetVersion).Scan(&same)
			if err != nil {
				return projectGate{issues: precheckReadError()}
			}
			if !same {
				return projectGate{issues: []httpx.GateViolation{{Gate: "precheck", Code: "precheck_stale", Message: "扩容服务的现网版本已变化，请核对台账后新建工程"}}}
			}
		}
	}
	result := projectGate{paramsValid: p.Scenario == ScenarioRollback}
	check := func(id, label string) {
		var issues []httpx.GateViolation
		if s.SiteService == nil {
			issues = []httpx.GateViolation{{Gate: "precheck", Code: "PRECHECK_ERROR", Message: "现场预检服务不可用"}}
		} else {
			services := slices.Sorted(maps.Keys(scopes[id]))
			// 在第一次生成计划前，也只检查工程明确选择的服务。
			if len(services) == 0 && p.plansTargets() {
				services = p.SelectedServices
			}
			var digest string
			var details []httpx.GateViolation
			if p.plansTargets() && (reviewParams || p.planningDigest != "") {
				targets := site.ProjectTargets{Selected: p.SelectedServices}
				if !p.PlanFrozen || p.Status == StatusFailed || p.Status == StatusStopped {
					targets.Revision = p.planningDigest
				}
				result.paramsValid, digest, details = s.SiteService.ReviewProjectInputs(ctx, tx, p.EnvID, p.Product, id, services, targets)
			} else {
				scope := site.PrecheckScope{Services: services}
				if p.Scenario == ScenarioRollback {
					scope.RollbackProject = p.ID
				}
				digest, details = s.SiteService.ApprovedPrecheckParams(ctx, tx, p.EnvID, id, scope)
			}
			if digest != "" && len(details) == 0 {
				if result.digest == "" || result.digest == digest {
					result.digest = digest
					return
				}
				// All versions of a rollback use the same product parameters.
				details = []httpx.GateViolation{changedParamsViolation()}
			}
			issues = details
			if len(issues) == 0 {
				issues = []httpx.GateViolation{{Gate: "precheck", Code: "PRECHECK_FAILED", Message: "部署前预检未通过"}}
			}
		}
		for _, v := range issues {
			if p.Scenario == ScenarioRollback {
				if v.Target != "" {
					v.Message = v.Target + "：" + v.Message
				}
				v.Target = id
				v.Message = fmt.Sprintf("回滚版本 %s（%s）：%s", label, id, v.Message)
			}
			result.issues = append(result.issues, v)
		}
	}
	if p.Scenario != ScenarioRollback {
		if strings.TrimSpace(p.TargetVersionID) == "" {
			return projectGate{issues: []httpx.GateViolation{{Gate: "precheck", Code: "PRECHECK_REQUIRED", Message: "缺少工程目标版本，请重新规划"}}}
		}
		check(p.TargetVersionID, p.TargetVersion)
		// 前面读取参数或预检失败会使当前事务失效，不能用接下来的查询错误覆盖原始原因。
		readFailure := func() projectGate {
			if len(result.issues) == 0 {
				result.issues = precheckReadError()
			}
			return result
		}
		reviewPlan := !p.PlanFrozen || p.Status == StatusFailed || p.Status == StatusStopped
		if !lock && reviewPlan {
			if it, err := p.changedSource(ctx, tx, items, false); err != nil {
				return readFailure()
			} else if it != nil {
				result.issues = append(result.issues, httpx.GateViolation{Gate: "plan", Code: "plan_stale", Target: it.ServiceName, Message: fmt.Sprintf("%s [%s] 的现网实例已变化，请重新生成计划", it.ServiceName, it.TargetKey)})
			}
		}
		if p.Scenario == ScenarioUpgrade && !p.PlanFrozen {
			if changed, err := s.changedSkippedContainers(ctx, tx, p, items, lock); err != nil {
				return readFailure()
			} else if changed {
				result.issues = append(result.issues, httpx.GateViolation{Gate: "plan", Code: "plan_stale", Message: "原计划跳过的容器清单或参数已变化，请重新生成计划"})
			}
		}
		if reviewParams && reviewPlan {
			if changed, err := changedManifest(ctx, tx, p); err != nil {
				return readFailure()
			} else if changed {
				result.issues = append(result.issues, httpx.GateViolation{Gate: "plan", Code: "plan_stale", Message: "生效容器清单已变化，请重新生成计划"})
			}
		}
		return result
	}
	refs := version.Labels{}
	for _, it := range items {
		if needsExecution(it) {
			refs.Add(it.ToVersionID, it.ToVersion)
		}
	}
	ready, err := refs.Match(ctx, tx, p.Product, false)
	if err != nil {
		return projectGate{issues: precheckReadError()}
	}
	// One failed PostgreSQL statement aborts the transaction until a
	// rollback. Keep precheck reads isolated from earlier workflow writes
	// and never report a spurious failure for the next version.
	isolate := len(ready) > 1
	if isolate {
		if _, err := tx.ExecContext(ctx, "SAVEPOINT rollback_prechecks"); err != nil {
			return projectGate{issues: precheckReadError()}
		}
	}
	// The query orders items by sequence. Check the first occurrence of each
	// pending rollback ID, even if two distinct IDs have the same display name.
	result.passed = make(map[string]bool, len(refs))
	for _, it := range items {
		if !needsExecution(it) {
			continue
		}
		id := it.ToVersionID
		if it.Action != ActionRollback || it.EnvID != p.EnvID || it.ProjectID != p.ID ||
			strings.TrimSpace(id) == "" || p.TargetVersionID != "" && p.TargetVersionID != id {
			result.issues = append(result.issues, httpx.GateViolation{Gate: "precheck", Code: "ROLLBACK_TARGET_INVALID",
				Target: it.TargetKey, Message: it.ServiceName + " 缺少有效的回滚目标版本编号，请重新规划"})
			continue
		}
		if _, checked := result.passed[id]; checked {
			continue
		}
		prior := len(result.issues)
		if !ready[id] {
			result.issues = append(result.issues, httpx.GateViolation{Gate: "precheck", Code: "PRECHECK_DIGEST_ERROR",
				Target: id, Message: fmt.Sprintf("无法核实当前环境的回滚版本 %s（%s），请重新规划", it.ToVersion, id)})
		} else {
			check(id, it.ToVersion)
		}
		result.passed[id] = len(result.issues) == prior
		if isolate && !result.passed[id] {
			if _, err := tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT rollback_prechecks"); err != nil {
				return projectGate{issues: result.issues}
			}
		}
	}
	if isolate {
		if _, err := tx.ExecContext(ctx, "RELEASE SAVEPOINT rollback_prechecks"); err != nil {
			return projectGate{issues: precheckReadError()}
		}
	}
	return result
}

// A command can wait for registry, project or run locks. Repeat the gate
// on that same connection and bind any new snapshot to the checked inputs.
// A retry with the original frozen parameters retains its original values.
func (s *Service) admissionPrechecksTx(ctx context.Context, tx *sql.Tx, p Project, items []PlanItem, newDigest string) []httpx.GateViolation {
	gate := s.projectPrechecks(ctx, tx, p, items, false)
	if len(gate.issues) == 0 && newDigest != "" && gate.digest != "" && newDigest != gate.digest {
		return []httpx.GateViolation{changedParamsViolation()}
	}
	return gate.issues
}

func changedParamsViolation() httpx.GateViolation {
	return httpx.GateViolation{Gate: "precheck", Code: "precheck_stale", Message: "预检后部署参数有变化，请重新预检"}
}

// A replan can replace item IDs without changing the canonical digest.
// Waivers and execution outcomes also change which versions need prechecks.
func sameCheckedPlan(before Project, old []PlanItem, locked Project, current []PlanItem) bool {
	// Compare the whole stored projection, including execution bindings,
	// selection, script names and outcomes absent from the canonical digest.
	return reflect.DeepEqual(before, locked) && reflect.DeepEqual(old, current)
}

func checkUnconfirmedItems(items []PlanItem) error {
	var labels []string
	var violations []httpx.GateViolation
	for _, it := range items {
		if it.Action == ActionSkip || it.Action == ActionCheck || it.Waived {
			continue
		}
		if it.ExecutionStatus == execution.StatusUnconfirmed || it.ExecutionStatus == execution.StatusManualIntervention {
			lbl := fmt.Sprintf("%s [%s]", it.ServiceName, it.TargetKey)
			labels = append(labels, lbl)
			violations = append(violations, httpx.GateViolation{
				Code:    "unconfirmed_item",
				Message: lbl + " 处于待核对状态",
			})
		}
	}
	if len(labels) == 0 {
		return nil
	}
	return &GateError{
		Status:     http.StatusConflict,
		Message:    fmt.Sprintf("存在待核对项（%s），先对待核对项做核对、确认成功或放弃", strings.Join(labels, "、")),
		Violations: violations,
	}
}
