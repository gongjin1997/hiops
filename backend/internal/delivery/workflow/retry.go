package workflow

import (
	"context"
	"encoding/json"
	"path"
	"reflect"
	"slices"
	"strings"
	"time"

	"hiops/internal/agentproto"
	"hiops/internal/delivery/version"
	"hiops/internal/environment/dbconn"
	"hiops/internal/execution"
	"hiops/internal/httpx"
)

type dispatchInputs struct {
	stageRoot, previousStageRoot string
	registrations                dbconn.Revisions
	previousRegistrations        json.RawMessage
	versions                     map[string]version.ProductVersion
	chains                       map[string][]SQLRollbackStep
	previous                     *execution.PreparedRetry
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
	targets, err := input.retryTargets(&run, p, items)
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
	input.previousRegistrations = run.DatabaseRevisions
	return input, nil
}

// Match the exact script, SQL or rollout target and the staging targets of
// the same host. A service can have multiple versions and many rolling
// targets. A service name alone cannot identify the work to restart.
func (in *dispatchInputs) retryTargets(run *execution.Run, p Project, items []PlanItem) (map[string]bool, error) {
	versions, chains := in.versions, in.chains
	receipts := indexPlanReceipts(run)
	targets := make(map[string]bool, len(items))
	checked := make(map[string]scriptBinding)
	byKey := make(map[string]*execution.Step, len(run.Steps))
	for i := range run.Steps {
		byKey[run.Steps[i].StepKey] = &run.Steps[i]
	}
	for i := range items {
		it := &items[i]
		if it.ExecutionID == "" {
			continue
		}
		r := receipts.steps[receiptKey{it.ExecutionStepID, it.TargetKind, it.TargetKey}]
		if it.ExecutionID != run.ID || it.ParamSnapshotID != p.ParamSnapshotID || r.target == nil || !r.matchesService(it) || r.target.ID == "" || targets[r.target.ID] {
			return nil, retryUncertain(p.ExecutionRunID)
		}
		targets[r.target.ID] = true
		binding, ok := checked[r.step.ID]
		if !ok && !matchTemplateRetry(p, it, r.step, versions[it.ToVersionID], byKey, targets) {
			return nil, retryUncertain(p.ExecutionRunID)
		}
		if it.TargetKind != "host" {
			if !matchesPlatformStep(p, *it, r.step, versions[it.ToVersionID], chains[it.ID]) {
				return nil, retryUncertain(p.ExecutionRunID)
			}
			continue
		}
		if !ok {
			if !binding.read(r.step, p, it, versions[it.ToVersionID]) {
				return nil, retryUncertain(p.ExecutionRunID)
			}
			// 同一次执行的主机脚本共用一个根目录。目录变更后需为失败项重新下发制品。
			root, found := strings.CutSuffix(binding.ArtifactDir, "/"+path.Join(p.Product, binding.Version, binding.ServiceName))
			if !found || !agentproto.ValidStageRoot(root) || (in.previousStageRoot != "" && root != in.previousStageRoot) {
				return nil, retryUncertain(p.ExecutionRunID)
			}
			in.previousStageRoot = root
			checked[r.step.ID] = binding
		}
		if !binding.matches(it) {
			return nil, retryUncertain(p.ExecutionRunID)
		}
		for _, key := range r.step.DependsOn {
			if !transferStep(key) && !(strings.HasPrefix(key, preparationPrefix) && byKey[key] != nil && byKey[key].ExecutorType == "script") {
				continue
			}
			art := receipts.prerequisites[receiptKey{key, it.TargetKind, it.TargetKey}]
			if art.target == nil || !art.matchesService(it) || art.target.ID == "" {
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
	if it.TargetKind == "database" && it.Action != ActionRollback {
		input, err := svc.Rollout()
		if err != nil {
			return false
		}
		svc.DeployTimeoutSeconds = (&rolloutBudget{}).plan(p.Scenario, &it, 1, input, ExecutionOverrides{}).timeout
	}
	executor, input, err := buildStepSpecForItem(p, it, pv, svc, chain)
	if err != nil || executor != step.ExecutorType {
		return false
	}
	raw, err := json.Marshal(input)
	return err == nil && sameStepInput(raw, step.Input)
}

// Decode and verify the shared script once, then check the exact original
// version for each requested host. A version label cannot replace the ID
// used for frozen parameters and script registration.
type scriptBinding struct {
	ScriptTargets
	ArtifactDir  string `json:"artifactDir"`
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
	sc := pv.ScriptForPlan(it.ServiceName, it.Action)
	return sc != nil && step.ExecutorType == "script" && json.Unmarshal(step.Input, b) == nil &&
		b.ScriptName == sc.Name && b.ScriptType == sc.Type && b.ScriptDigest == sc.SHA256 &&
		b.Product == p.Product && b.EnvID == p.EnvID && b.Snapshot == p.ParamSnapshotID && b.User == "" &&
		b.VersionID != "" && b.VersionID == pv.ID && b.Version == pv.Version
}

func (b scriptBinding) matches(it *PlanItem) bool {
	source, ok := b.Sources[it.TargetKey]
	return ok && source == it.hostSource() && b.ServiceName == it.ServiceName && b.Action == version.PlanScriptAction(it.Action) &&
		b.VersionID == it.ToVersionID && b.Version == it.ToVersion
}

func sameStepInput(a, b json.RawMessage) bool {
	var expected, stored map[string]any
	return json.Unmarshal(a, &expected) == nil && json.Unmarshal(b, &stored) == nil && reflect.DeepEqual(expected, stored)
}

// 再按版本展开一次模板。核对原步骤依赖、参数映射和准备脚本，不能靠服务名猜测哪些失败目标一起重试。
func matchTemplateRetry(p Project, it *PlanItem, final *execution.Step, pv version.ProductVersion, steps map[string]*execution.Step, targets map[string]bool) bool {
	if it.TemplateRef == "" || isDatabaseRollback(*it) || it.Action == ActionRemove || it.TargetKind == "container" {
		return !slices.ContainsFunc(final.DependsOn, func(k string) bool { return strings.HasPrefix(k, preparationPrefix) })
	}
	svc, ok := serviceSpec(pv, it.ServiceName)
	if !ok || svc.TemplateRef != it.TemplateRef || final.StepKey != it.executionStepKey() {
		return false
	}
	in, err := svc.Rollout()
	if err != nil || len(in.Steps) == 0 {
		return false
	}
	var input map[string]any
	if json.Unmarshal(final.Input, &input) != nil || input == nil {
		return false
	}
	delete(input, "templateParams")
	delete(input, "expectedUser")
	base := final.DependsOn
	roll := (&rolloutBudget{}).plan(p.Scenario, it, len(final.Targets), in, ExecutionOverrides{})
	for i, st := range roll.steps {
		if i == len(roll.steps)-1 {
			break
		}
		if st.Disable {
			continue
		}
		first := steps[preparationKey(final.StepKey, i)]
		if first == nil {
			return false
		}
		base = first.DependsOn
		break
	}
	specs, err := roll.compile(final.StepKey, "", final.ExecutorType, base, input, pv, &svc)
	if err != nil {
		return false
	}
	for _, spec := range specs {
		step := steps[spec.Key]
		if step == nil || step.RunID != final.RunID || step.ExecutorType != spec.ExecutorType ||
			!slices.Equal(step.DependsOn, spec.DependsOn) || !sameStepInput(spec.Input, step.Input) {
			return false
		}
		if spec.ExecutorType != "sleepStep" && spec.ExecutorType != "startStep" {
			continue
		}
		if len(step.Targets) != 1 || step.Targets[0].ID == "" || step.Targets[0].StepID != step.ID || step.Targets[0].RunID != step.RunID {
			return false
		}
		if t := step.Targets[0]; !execution.IsSuccessLikeStatus(t.Status) {
			targets[t.ID] = true
		}
	}
	return true
}
