package workflow

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"hiops/internal/execution"
	"hiops/internal/httpx"
)

func needsExecution(it PlanItem) bool {
	return it.Action != ActionSkip && it.Action != ActionCheck && !it.Waived && !execution.IsSuccessLikeStatus(it.ExecutionStatus)
}

// precheckServices lists the services this plan deploys from versionID, the
// same set used by the site precheck (D-05).
func precheckServices(items []PlanItem, versionID string) []string {
	var out []string
	seen := map[string]bool{}
	for _, it := range items {
		if it.ToVersionID != versionID || it.Action == ActionSkip || it.Action == ActionCheck || seen[it.ServiceName] {
			continue
		}
		seen[it.ServiceName] = true
		out = append(out, it.ServiceName)
	}
	slices.Sort(out)
	return out
}

// Use exactly the same gate for the project view and the start command. The
// version on a removal is its source, never a deployment precheck target.
func (s *Service) projectPrechecks(ctx context.Context, p Project, items []PlanItem) (string, []httpx.GateViolation) {
	if p.Scenario == ScenarioDialingTest || p.Scenario == ScenarioRollback && p.Status == StatusAccepted {
		return "", nil
	}
	var approved string
	var violations []httpx.GateViolation
	check := func(id, label string) {
		var issues []httpx.GateViolation
		if s.SiteService == nil {
			issues = []httpx.GateViolation{{Gate: "precheck", Code: "PRECHECK_ERROR", Message: "现场预检服务不可用"}}
		} else {
			digest, details := s.SiteService.ApprovedPrecheckParams(ctx, p.EnvID, id, precheckServices(items, id))
			if digest != "" && len(details) == 0 {
				if approved == "" || approved == digest {
					approved = digest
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
			violations = append(violations, v)
		}
	}
	if p.Scenario != ScenarioRollback {
		if strings.TrimSpace(p.TargetVersionID) == "" {
			return "", []httpx.GateViolation{{Gate: "precheck", Code: "PRECHECK_REQUIRED", Message: "缺少工程目标版本，请重新规划"}}
		}
		check(p.TargetVersionID, p.TargetVersion)
		return approved, violations
	}
	// The query orders items by sequence. Check the first occurrence of each
	// pending rollback ID, even if two distinct IDs have the same display name.
	seen := make(map[string]bool)
	for _, it := range items {
		if !needsExecution(it) {
			continue
		}
		id := it.ToVersionID
		if it.Action != ActionRollback || it.EnvID != p.EnvID || it.ProjectID != p.ID ||
			strings.TrimSpace(id) == "" || p.TargetVersionID != "" && p.TargetVersionID != id {
			violations = append(violations, httpx.GateViolation{Gate: "precheck", Code: "ROLLBACK_TARGET_INVALID",
				Target: it.TargetKey, Message: it.ServiceName + " 缺少有效的回滚目标版本编号，请重新规划"})
			continue
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		if _, err := s.instanceVersionID(ctx, p.EnvID, p.Product, id, ""); err != nil {
			violations = append(violations, httpx.GateViolation{Gate: "precheck", Code: "PRECHECK_DIGEST_ERROR",
				Target: id, Message: fmt.Sprintf("无法核实当前环境的回滚版本 %s（%s），请重新规划", it.ToVersion, id)})
			continue
		}
		check(id, it.ToVersion)
	}
	return approved, violations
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
