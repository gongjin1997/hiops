package workflow

import (
	"cmp"
	"context"
	"fmt"
	"time"

	"hiops/internal/delivery/version"
	"hiops/internal/execution"
)

// Read only the settings used in a preview. Reuse versions already read
// by the command and fetch the remaining service/version pairs together.
func (s *Service) rolloutInputs(ctx context.Context, p Project, items []PlanItem, cache map[string]version.ProductVersion) map[version.ServiceKey]version.RolloutInput {
	seen := make(map[version.ServiceKey]bool)
	var missing []version.ServiceKey
	for i := range items {
		it := &items[i]
		if !rolloutItem(it) {
			continue
		}
		key := version.ServiceKey{VersionID: it.ToVersionID, Name: it.ServiceName}
		if seen[key] {
			continue
		}
		seen[key] = true
		if _, ok := cache[key.VersionID]; !ok {
			missing = append(missing, key)
		}
	}
	inputs := make(map[version.ServiceKey]version.RolloutInput, len(seen))
	if len(missing) > 0 && s.VersionService != nil {
		loaded, err := s.VersionService.RolloutInputs(ctx, p.Product, missing)
		if err != nil {
			return nil
		}
		inputs = loaded
	}
	for id, pv := range cache {
		if pv.Product != p.Product {
			continue
		}
		for i := range pv.Services {
			spec := &pv.Services[i]
			k := version.ServiceKey{VersionID: id, Name: spec.Name}
			if seen[k] {
				if settings, err := spec.Rollout(); err == nil {
					inputs[k] = settings
				}
			}
		}
	}
	return inputs
}

func rolloutItem(it *PlanItem) bool {
	return it.Action != ActionSkip && it.Action != ActionCheck && !it.manualRemoval()
}

func effectivePolicy(scenario string, count int, fp version.FailurePolicySpec, ov ExecutionOverrides, databaseRollback bool) execution.StepPolicy {
	override := 0
	if ov.BatchSize != nil {
		override = *ov.BatchSize
	}
	fp.BatchSize = EffectiveBatchSize(scenario, count, fp.BatchSize, override)
	if ov.MaxConcurrency != nil && *ov.MaxConcurrency > 0 {
		fp.MaxConcurrency = *ov.MaxConcurrency
	}
	if ov.FailureTolerancePercent != nil && *ov.FailureTolerancePercent >= 0 {
		fp.FailureTolerancePercent = *ov.FailureTolerancePercent
	}
	if databaseRollback {
		fp.OnFailure = execution.OnFailureFail
		fp.FailureTolerancePercent = 0
	}
	return fp.StepPolicy()
}

// B10 budgets each tier by the longest kernel step in that tier.
type rolloutBudget struct {
	tiers    map[string]int
	transfer bool
}

func stepBudget(timeout, count, batchSize int) int {
	batches := 1
	if batchSize > 0 && batchSize < count {
		batches = 1 + (count-1)/batchSize
	}
	if timeout <= 0 {
		timeout = 300
	}
	limit := MaxOverallTimeoutSeconds
	if timeout <= limit/batches {
		limit = timeout * batches
	}
	return limit
}

type serviceRollout struct {
	steps   []version.ProductStep
	policy  execution.StepPolicy
	timeout int
}

// 预览、正式执行和重试共用同一份步骤与时间预算。安装使用服务默认策略，模板可明确指定单步策略，
// 操作人在发布时指定的分批设置最后生效。回退和卸载只运行该动作，不重新做安装准备。
func (b *rolloutBudget) plan(scenario string, it *PlanItem, count int, in version.RolloutInput, ov ExecutionOverrides) serviceRollout {
	r := serviceRollout{timeout: in.DeployTimeoutSeconds}
	fp := in.FailurePolicy
	start, extra := 0, 0
	if it.Action == ActionRollback && it.TargetKind == "host" {
		r.steps = in.RollbackSteps(it.ScriptName)
	} else if len(in.Steps) > 0 && it.TargetKind != "container" && it.Action != ActionRollback && it.Action != ActionRemove {
		r.steps = in.Steps
		end := len(in.Steps) - 1
		for i, st := range in.Steps {
			if st.Disable {
				continue
			}
			p := st.Policy
			if i == end {
				r.timeout = cmp.Or(p.TimeoutSeconds, r.timeout)
				start = p.StartAfterSeconds
				fp.RetryCount = cmp.Or(p.RetryCount, fp.RetryCount)
				fp.RetryIntervalSeconds = cmp.Or(p.RetryIntervalSeconds, fp.RetryIntervalSeconds)
				fp.BatchSize = cmp.Or(p.BatchSize, fp.BatchSize)
				fp.MaxConcurrency = cmp.Or(p.MaxConcurrency, fp.MaxConcurrency)
				fp.OnFailure = cmp.Or(p.OnFailure, fp.OnFailure)
				fp.FailureTolerancePercent = cmp.Or(p.FailureTolerancePercent, fp.FailureTolerancePercent)
				fp.CancelOthersOnFailure = cmp.Or(p.CancelOthersOnFailure, fp.CancelOthersOnFailure)
				break
			}
			extra += p.StartAfterSeconds
			if st.Type == "script" {
				extra += stepBudget(cmp.Or(p.TimeoutSeconds, in.DeployTimeoutSeconds), count, p.BatchSize)
			} else {
				delay, _ := execution.ControlDuration(st.Type, st.ControlInput())
				extra += int((delay + time.Second - 1) / time.Second)
			}
		}
	}
	r.policy = effectivePolicy(scenario, count, fp, ov, isDatabaseRollback(*it))
	r.policy.TimeoutSeconds = r.timeout
	r.policy.StartAfterSeconds = start
	tier := normalizeTier(it.Tier)
	if b.tiers == nil {
		b.tiers = make(map[string]int)
	}
	if it.TargetKind == "host" && in.HasArtifacts {
		b.transfer = true
	}
	b.tiers[tier] = max(b.tiers[tier], min(MaxOverallTimeoutSeconds, stepBudget(r.timeout, count, r.policy.BatchSize)+start+extra))
	return r
}

func (b rolloutBudget) seconds() int {
	// Script timeouts say nothing about how long a file will take to
	// transfer. Only a user-selected overall timeout caps such a plan.
	if b.transfer {
		return 0
	}
	sum := 0
	for _, v := range b.tiers {
		sum += v
	}
	return min(MaxOverallTimeoutSeconds, max(MinOverallTimeoutSeconds, (sum*3+1)/2))
}

const missingRollout = "无法读取计划中部分版本的分批策略，暂不提供整体超时建议"

// ComputeRollout mirrors the kernel groups without copying the full plan.
// A missing version must not silently borrow a sibling version's settings.
func ComputeRollout(scenario string, items []PlanItem, inputs map[version.ServiceKey]version.RolloutInput, ov ExecutionOverrides) (int, []ServiceRolloutSummary) {
	indexes := make(map[serviceAction]int)
	type group struct {
		first *PlanItem
		count int
	}
	var groups []group
	for i := range items {
		it := &items[i]
		if !rolloutItem(it) {
			continue
		}
		key := it.groupKey()
		idx, ok := indexes[key]
		if !ok {
			idx = len(groups)
			indexes[key] = idx
			groups = append(groups, group{first: it})
		}
		groups[idx].count++
	}
	var summaries []ServiceRolloutSummary
	if len(groups) > 0 {
		summaries = make([]ServiceRolloutSummary, len(groups))
	}
	budget := rolloutBudget{}
	for i, g := range groups {
		it := g.first
		input, ok := inputs[version.ServiceKey{VersionID: it.ToVersionID, Name: it.ServiceName}]
		if !ok {
			return 0, nil
		}
		dbRollback := isDatabaseRollback(*it)
		if dbRollback {
			if it.rollbackTimeoutSeconds <= 0 {
				return 0, nil
			}
			input.DeployTimeoutSeconds = it.rollbackTimeoutSeconds
		}
		rollout := budget.plan(scenario, it, g.count, input, ov)
		fp := rollout.policy
		summary := &summaries[i]
		*summary = ServiceRolloutSummary{
			ServiceName: it.ServiceName, ToVersionID: it.ToVersionID, Action: it.Action,
			Tier: normalizeTier(it.Tier), InstanceCount: g.count,
		}
		summary.Steps = version.StepTitles(rollout.steps)
		summary.BatchSize = fp.BatchSize
		if summary.BatchSize <= 0 || summary.BatchSize > summary.InstanceCount {
			summary.BatchSize = summary.InstanceCount
		}
		summary.MaxConcurrency = fp.MaxConcurrency
		summary.FailureTolerancePercent = fp.FailureTolerancePercent
		summary.Summary = fmt.Sprintf("共 %d 台，每批 %d 台，失败超过 %d%% 停止", summary.InstanceCount, summary.BatchSize, summary.FailureTolerancePercent)
	}
	return budget.seconds(), summaries
}
