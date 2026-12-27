package workflow

import (
	"context"
	"encoding/json"
	"reflect"
	"time"

	"hiops/internal/delivery/version"
	"hiops/internal/execution"
)

func (s *Service) preparePreviousRetry(ctx context.Context, p Project, items []PlanItem, versions map[string]version.ProductVersion, chains map[string][]SQLRollbackStep, actorID, actorName, actorType string) (*execution.PreparedRetry, error) {
	hasBindings := false
	for _, it := range items {
		if it.ExecutionID == "" {
			continue
		}
		if it.ExecutionID != p.ExecutionRunID || s.ExecutionService == nil {
			return nil, retryUncertain(it.ExecutionID)
		}
		hasBindings = true
	}
	if !hasBindings {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	run, err := s.ExecutionService.GetRunProgress(ctx, p.EnvID, p.ExecutionRunID)
	if err != nil || run.Kind != execution.KindDeliveryPlan || run.SourceRef != p.ID || !execution.IsTerminalStatus(run.Status) {
		return nil, retryUncertain(p.ExecutionRunID)
	}
	targets, err := retryTargets(&run, p, items, versions, chains)
	if err != nil {
		return nil, err
	}
	retry, err := s.ExecutionService.PrepareRetry(ctx, run, execution.ResolutionInput{
		ActorID: actorID, ActorName: actorName, ActorType: actorType,
	}, targets)
	if err != nil {
		return nil, retryUncertain(p.ExecutionRunID)
	}
	return retry, nil
}

// Match the exact script, SQL or rollout target and the staging targets of
// the same host. A service can have multiple versions and many rolling
// targets. A service name alone cannot identify the work to restart.
func retryTargets(run *execution.Run, p Project, items []PlanItem, versions map[string]version.ProductVersion, chains map[string][]SQLRollbackStep) (map[string]bool, error) {
	receipts := indexPlanReceipts(run)
	targets := make(map[string]bool, len(items))
	artifacts := make(map[receiptKey]bool)
	checked := make(map[string]scriptBinding)
	for i := range items {
		it := &items[i]
		if it.ExecutionID == "" {
			continue
		}
		r := receipts.steps[receiptKey{it.ExecutionStepID, it.TargetKind, it.TargetKey}]
		if it.ExecutionID != run.ID || r.target == nil || r.target.ID == "" || targets[r.target.ID] {
			return nil, retryUncertain(p.ExecutionRunID)
		}
		targets[r.target.ID] = true
		if it.TargetKind != "host" {
			if !matchesPlatformStep(p, *it, r.step, versions[it.ToVersionID], chains[it.ID]) {
				return nil, retryUncertain(p.ExecutionRunID)
			}
			continue
		}
		want := scriptBinding{it.ServiceName, it.ToVersionID, it.Action}
		if prior, ok := checked[r.step.ID]; ok {
			if prior != want {
				return nil, retryUncertain(p.ExecutionRunID)
			}
		} else {
			if !want.matches(r.step, p.ParamSnapshotID, versions[it.ToVersionID]) {
				return nil, retryUncertain(p.ExecutionRunID)
			}
			checked[r.step.ID] = want
		}
		for _, key := range r.step.DependsOn {
			if transferStep(key) {
				artifacts[receiptKey{key, it.TargetKind, it.TargetKey}] = true
			}
		}
	}
	for i := range run.Steps {
		step := &run.Steps[i]
		if !transferStep(step.StepKey) || step.ExecutorType != "sendArtifact" {
			continue
		}
		for j := range step.Targets {
			t := &step.Targets[j]
			k := receiptKey{step.StepKey, t.TargetKind, t.TargetKey}
			if !artifacts[k] || !ownsTarget(run, step, t) {
				continue
			}
			delete(artifacts, k)
			if !execution.IsSuccessLikeStatus(t.Status) {
				targets[t.ID] = true
			}
		}
	}
	if len(artifacts) != 0 {
		return nil, retryUncertain(p.ExecutionRunID)
	}
	return targets, nil
}

// A matching service name alone cannot identify a container revision,
// SQL migration or ordered rollback chain. Rebuild the original command
// using its own frozen snapshot, including for a retry that will replace it.
// PostgreSQL jsonb may reorder fields and normalize whitespace.
func matchesPlatformStep(p Project, it PlanItem, step *execution.Step, pv version.ProductVersion, chain []SQLRollbackStep) bool {
	if it.TargetKind != "container" && it.TargetKind != "database" {
		return false
	}
	svc, ok := serviceSpec(pv, it.ServiceName)
	if !ok {
		return false
	}
	executor, input, err := buildStepSpecForItem(p, it, pv, svc, chain, p.ParamSnapshotID)
	if err != nil || executor != step.ExecutorType {
		return false
	}
	raw, err := json.Marshal(input)
	var expected, stored map[string]any
	return err == nil && json.Unmarshal(raw, &expected) == nil && json.Unmarshal(step.Input, &stored) == nil &&
		reflect.DeepEqual(expected, stored)
}

type scriptBinding struct{ service, version, action string }

// Decode each frozen step only once, even for thousands of hosts. The
// execution kernel rechecks the serialized input and targets under lock.
func (b scriptBinding) matches(step *execution.Step, snapshot string, pv version.ProductVersion) bool {
	sc := version.SelectScriptForAction(pv.Scripts, b.service, b.action)
	if sc == nil || step.ExecutorType != "script" {
		return false
	}
	var input struct {
		ScriptName   string  `json:"scriptName"`
		ScriptDigest string  `json:"scriptDigest"`
		ServiceName  string  `json:"serviceName"`
		VersionID    *string `json:"versionId"`
		Version      string  `json:"version"`
		Snapshot     string  `json:"paramSnapshotId"`
		User         string  `json:"executeUser"`
	}
	// Older steps only had the display version. If a version ID is
	// present it must select the same frozen parameters as the plan item.
	return json.Unmarshal(step.Input, &input) == nil && input.ScriptName == sc.Name && input.ScriptDigest == sc.SHA256 &&
		(input.VersionID == nil || *input.VersionID == b.version) && (input.Version == "" || input.Version == pv.Version) &&
		input.ServiceName == b.service && input.Snapshot == snapshot && input.User == ""
}
