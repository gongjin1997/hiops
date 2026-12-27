package workflow

import (
	"context"
	"fmt"

	"hiops/internal/delivery/version"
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
				inputs[k] = version.RolloutInput{DeployTimeoutSeconds: spec.DeployTimeoutSeconds, FailurePolicy: spec.FailurePolicy}
			}
		}
	}
	return inputs
}

func rolloutItem(it *PlanItem) bool {
	return it.Action != ActionSkip && it.Action != ActionCheck && !(it.Action == ActionRemove && it.ScriptName == "")
}

func effectivePolicy(scenario string, count int, fp version.FailurePolicySpec, ov ExecutionOverrides) version.FailurePolicySpec {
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
	return fp
}

// B10 budgets each tier by the longest kernel step in that tier.
type rolloutBudget map[string]int

func (b rolloutBudget) add(tier string, timeout, count, batchSize int) {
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
	b[tier] = max(b[tier], limit)
}

func (b rolloutBudget) seconds() int {
	sum := 0
	for _, v := range b {
		sum += v
	}
	return min(MaxOverallTimeoutSeconds, max(MinOverallTimeoutSeconds, (sum*3+1)/2))
}

const missingRollout = "无法读取计划中部分版本的分批策略，暂不提供整体超时建议"

// ComputeRollout mirrors the kernel groups without copying the full plan.
// A missing version must not silently borrow a sibling version's settings.
func ComputeRollout(scenario string, items []PlanItem, inputs map[version.ServiceKey]version.RolloutInput, ov ExecutionOverrides) (int, []ServiceRolloutSummary) {
	type groupKey struct {
		version.ServiceKey
		action string
	}
	indexes := make(map[groupKey]int)
	var summaries []ServiceRolloutSummary
	for i := range items {
		it := &items[i]
		if !rolloutItem(it) {
			continue
		}
		key := groupKey{version.ServiceKey{VersionID: it.ToVersionID, Name: it.ServiceName}, it.Action}
		idx, ok := indexes[key]
		if !ok {
			idx = len(summaries)
			indexes[key] = idx
			summaries = append(summaries, ServiceRolloutSummary{
				ServiceName: it.ServiceName, ToVersionID: it.ToVersionID, Action: it.Action, Tier: normalizeTier(it.Tier),
			})
		}
		summaries[idx].InstanceCount++
	}
	budget := rolloutBudget{}
	for i := range summaries {
		summary := &summaries[i]
		input, ok := inputs[version.ServiceKey{VersionID: summary.ToVersionID, Name: summary.ServiceName}]
		if !ok {
			return 0, nil
		}
		fp := effectivePolicy(scenario, summary.InstanceCount, input.FailurePolicy, ov)
		budget.add(summary.Tier, input.DeployTimeoutSeconds, summary.InstanceCount, fp.BatchSize)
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
