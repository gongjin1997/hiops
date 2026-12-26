package workflow

import (
	"encoding/json"
	"strings"

	"hiops/internal/execution"
)

// One receipt belongs to one run, step and concrete target. The execution
// kernel's service name may be the product, not the plan item's service.
func ownsTarget(run *execution.Run, st *execution.Step, target *execution.Target) bool {
	return run.ID != "" && run.EnvID != "" && st.ID != "" && st.RunID == run.ID &&
		target.RunID == run.ID && target.StepID == st.ID && target.TargetKey != ""
}

// Only SQL uses an executor-specific target name. Resolve the service from
// the frozen input instead of inferring a match from the number of targets.
func planTarget(st *execution.Step, target *execution.Target) (kind, key string) {
	if st.ExecutorType != "sqlTool" {
		return target.TargetKind, target.TargetKey
	}
	var input struct {
		ServiceName string `json:"serviceName"`
	}
	if target.TargetKind != execution.TargetExternal || len(st.Targets) != 1 || json.Unmarshal(st.Input, &input) != nil || input.ServiceName == "" {
		return "", ""
	}
	db := "database:" + input.ServiceName
	if target.TargetKey != "sqlTool:"+st.StepKey && target.TargetKey != db {
		return "", ""
	}
	return "database", db
}

type receiptKey struct{ owner, kind, key string }

type planReceipt struct {
	step   *execution.Step
	target *execution.Target
}

type planReceipts struct {
	steps                           map[receiptKey]planReceipt
	itemArtifacts, serviceArtifacts map[receiptKey]planReceipt
}

// Index each step and each staging target once. A missing target must not
// inherit another host's result or the aggregate status of a merged step.
func indexPlanReceipts(run *execution.Run) planReceipts {
	x := planReceipts{
		steps:            make(map[receiptKey]planReceipt),
		itemArtifacts:    make(map[receiptKey]planReceipt),
		serviceArtifacts: make(map[receiptKey]planReceipt),
	}
	for i := range run.Steps {
		st := &run.Steps[i]
		owner, index := st.ID, x.steps
		artifact := false
		if strings.HasPrefix(st.StepKey, "artsvc:") {
			owner, index, artifact = parseMergedArtServiceName(st.StepKey), x.serviceArtifacts, true
		} else if strings.HasPrefix(st.StepKey, "art:") {
			item, _, ok := strings.Cut(strings.TrimPrefix(st.StepKey, "art:"), ":")
			if !ok {
				continue
			}
			owner, index, artifact = item, x.itemArtifacts, true
		}
		if owner == "" {
			continue
		}
		for j := range st.Targets {
			t := &st.Targets[j]
			if !ownsTarget(run, st, t) {
				continue
			}
			kind, key := planTarget(st, t)
			if kind == "" || key == "" {
				continue
			}
			k := receiptKey{owner, kind, key}
			if artifact {
				// The first failure takes priority over any active transfers.
				if t.Status != execution.StatusRunning && t.Status != execution.StatusFailed && t.Status != execution.StatusUnconfirmed {
					continue
				}
				if prev := index[k].target; prev != nil && prev.Status != execution.StatusRunning {
					continue
				}
			}
			index[k] = planReceipt{st, t}
		}
	}
	return x
}

func (x planReceipts) lookup(it *PlanItem) (planReceipt, string, string) {
	r := x.steps[receiptKey{it.ExecutionStepID, it.TargetKind, it.TargetKey}]
	if r.target == nil {
		return r, "", ""
	}
	status, msg := r.target.Status, r.target.ErrorMessage
	for _, art := range [...]planReceipt{
		x.itemArtifacts[receiptKey{it.ID, it.TargetKind, it.TargetKey}],
		x.serviceArtifacts[receiptKey{it.ServiceName, it.TargetKind, it.TargetKey}],
	} {
		if art.target == nil {
			continue
		}
		if art.target.Status == execution.StatusRunning {
			if status == execution.StatusPending {
				status = execution.StatusRunning
			}
			continue
		}
		status = art.target.Status
		if art.target.ErrorMessage != "" {
			msg = art.target.ErrorMessage
		} else if art.step.ErrorMessage != "" {
			msg = art.step.ErrorMessage
		}
		break
	}
	if it.ExecutionStatus == execution.StatusRunning && status == execution.StatusPending {
		status = execution.StatusRunning
	}
	return r, status, msg
}
