package workflow

import (
	"context"
	"encoding/json"
	"reflect"
	"time"

	"hiops/internal/delivery/version"
	"hiops/internal/execution"
	"hiops/internal/httpx"
)

type dispatchInputs struct {
	versions map[string]version.ProductVersion
	chains   map[string][]SQLRollbackStep
	previous *execution.PreparedRetry
}

// Resolve the same host, version and prior-attempt bindings for start and retry.
// External checks finish before beginPlanChange takes project and registry locks.
func (s *Service) prepareDispatch(ctx context.Context, p Project, items []PlanItem, actor httpx.Actor) (dispatchInputs, error) {
	var input dispatchInputs
	if err := s.validateExecutionHosts(ctx, p, items); err != nil {
		return input, err
	}
	var err error
	input.versions, err = s.loadPlanVersions(ctx, p, items)
	if err != nil {
		return input, err
	}
	input.chains, err = s.prepareSources(ctx, p, items, input.versions)
	if err != nil {
		return input, err
	}
	hasBindings := false
	for _, it := range items {
		if it.ExecutionID == "" {
			continue
		}
		if it.ExecutionID != p.ExecutionRunID || s.ExecutionService == nil {
			return input, retryUncertain(it.ExecutionID)
		}
		hasBindings = true
	}
	if !hasBindings {
		return input, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	run, err := s.ExecutionService.GetRunProgress(ctx, p.EnvID, p.ExecutionRunID)
	if err != nil || run.Kind != execution.KindDeliveryPlan || run.SourceRef != p.ID || !execution.IsTerminalStatus(run.Status) {
		return input, retryUncertain(p.ExecutionRunID)
	}
	targets, err := retryTargets(&run, p, items, input.versions, input.chains)
	if err != nil {
		return input, err
	}
	retry, err := s.ExecutionService.PrepareRetry(ctx, run, execution.ResolutionInput{
		ActorID: actor.ID, ActorName: actor.Username, ActorType: actor.SubjectType,
	}, targets)
	if err != nil {
		return input, retryUncertain(p.ExecutionRunID)
	}
	input.previous = retry
	return input, nil
}

// Match the exact script, SQL or rollout target and the staging targets of
// the same host. A service can have multiple versions and many rolling
// targets. A service name alone cannot identify the work to restart.
func retryTargets(run *execution.Run, p Project, items []PlanItem, versions map[string]version.ProductVersion, chains map[string][]SQLRollbackStep) (map[string]bool, error) {
	receipts := indexPlanReceipts(run)
	targets := make(map[string]bool, len(items))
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
		binding, ok := checked[r.step.ID]
		if !ok {
			if !binding.read(r.step, p, it, versions[it.ToVersionID]) {
				return nil, retryUncertain(p.ExecutionRunID)
			}
			checked[r.step.ID] = binding
		}
		if !binding.matches(it) {
			return nil, retryUncertain(p.ExecutionRunID)
		}
		for _, key := range r.step.DependsOn {
			if !transferStep(key) {
				continue
			}
			art := receipts.artifacts[receiptKey{key, it.TargetKind, it.TargetKey}]
			if art.target == nil || art.target.ID == "" {
				return nil, retryUncertain(p.ExecutionRunID)
			}
			if !execution.IsSuccessLikeStatus(art.target.Status) {
				targets[art.target.ID] = true
			}
		}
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

// Decode and verify the shared script once, then check the exact original
// version for each requested host. A version label cannot replace the ID
// used for frozen parameters and script registration.
type scriptBinding struct {
	ScriptSourceVersions
	EnvID        string `json:"envId"`
	ScriptName   string `json:"scriptName"`
	ScriptType   string `json:"scriptType"`
	ScriptDigest string `json:"scriptDigest"`
	ServiceName  string `json:"serviceName"`
	VersionID    string `json:"versionId"`
	Version      string `json:"version"`
	Snapshot     string `json:"paramSnapshotId"`
	User         string `json:"executeUser"`
	Action       string `json:"action"`
}

func (b *scriptBinding) read(step *execution.Step, p Project, it *PlanItem, pv version.ProductVersion) bool {
	sc := version.SelectScriptForAction(pv.Scripts, it.ServiceName, it.Action)
	return sc != nil && step.ExecutorType == "script" && json.Unmarshal(step.Input, b) == nil &&
		b.ScriptName == sc.Name && b.ScriptType == sc.Type && b.ScriptDigest == sc.SHA256 &&
		b.EnvID == p.EnvID && b.Snapshot == p.ParamSnapshotID && b.User == "" &&
		b.VersionID != "" && b.VersionID == pv.ID && b.Version == pv.Version
}

func (b scriptBinding) matches(it *PlanItem) bool {
	from, ok := b.VersionForHost(it.TargetKey)
	return ok && from == it.FromVersion && b.ServiceName == it.ServiceName && b.Action == scriptAction(it.Action) &&
		b.VersionID == it.ToVersionID && b.Version == it.ToVersion
}
