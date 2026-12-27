package execution

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// A nil executor means a failed prerequisite has already blocked the
// step. A dependency that is merely pending leaves the step out of this
// round entirely.
type readyStep struct {
	step     *Step
	executor StepExecutor
	blocker  *Step
}

// Creation validates the graph, but a stored run can outlive an upgrade.
// The normal step order itself proves acyclicity if each dependency has
// already appeared. For any other order, use the admission validator,
// which also accepts a valid DAG stored in reverse order.
func indexRunSteps(steps []Step) (map[string]*Step, error) {
	byKey := make(map[string]*Step, len(steps))
	ordered := len(steps) > 0
	for i := range steps {
		st := &steps[i]
		key := strings.TrimSpace(st.StepKey)
		if key == "" || byKey[key] != nil {
			ordered = false
		}
		for _, dep := range st.DependsOn {
			if byKey[dep] == nil {
				ordered = false
			}
		}
		byKey[key] = st
	}
	if !ordered {
		specs := make([]StepSpec, len(steps))
		for i, st := range steps {
			specs[i] = StepSpec{Key: st.StepKey, DependsOn: st.DependsOn}
		}
		if err := validateDAG(specs); err != nil {
			return nil, err
		}
	}
	return byKey, nil
}

// Resolve all runnable executors before writing even one reservation. A
// missing executor discovered partway through the round used to commit
// earlier attempts as running, without ever handing them to Dispatch.
func (s *Service) planAdvance(run *Run, expired bool) ([]readyStep, error) {
	var byKey map[string]*Step
	if !expired {
		var err error
		byKey, err = indexRunSteps(run.Steps)
		if err != nil {
			return nil, err
		}
	}
	var plan []readyStep
	for i := range run.Steps {
		st := &run.Steps[i]
		if IsTerminalStatus(st.Status) || st.Status == StatusManualIntervention {
			continue
		}
		// After expiry no new step can start. Dependencies no longer
		// govern closing queued work or observing an in-flight result.
		if expired {
			if !st.hasInFlightTarget() {
				continue
			}
		} else {
			ready, blocker := st.prerequisites(byKey)
			if blocker != nil {
				if st.Status != StatusPending {
					return nil, fmt.Errorf("已启动步骤 %q 的前置步骤 %q 未成功", st.StepKey, blocker.StepKey)
				}
				plan = append(plan, readyStep{step: st, blocker: blocker})
				continue
			}
			if !ready {
				continue
			}
		}
		exec, ok := s.Registry.Get(st.ExecutorType)
		if !ok {
			return nil, fmt.Errorf("未注册的执行器类型 %q", st.ExecutorType)
		}
		plan = append(plan, readyStep{step: st, executor: exec})
	}
	return plan, nil
}

func (st *Step) prerequisites(byKey map[string]*Step) (bool, *Step) {
	ready := true
	for _, key := range st.DependsOn {
		dep := byKey[key]
		if dep == nil {
			ready = false
			continue
		}
		if dep.Status == StatusFailed || dep.Status == StatusCancelled {
			return false, dep
		}
		if !IsSuccessLikeStatus(dep.Status) {
			ready = false
		}
	}
	return ready, nil
}

// A pending step is not itself runnable while its parents are waiting.
// Walk the reverse edges on failure so even a reverse-ordered chain or
// diamond closes in one transaction and each target is reported once.
func (s *Service) pendingWorkTx(ctx context.Context, tx *sql.Tx, run *Run, now time.Time) (bool, int, error) {
	byKey := make(map[string]*Step, len(run.Steps))
	var failed []*Step
	for i := range run.Steps {
		st := &run.Steps[i]
		byKey[st.StepKey] = st
		if st.Status == StatusFailed || st.Status == StatusCancelled {
			failed = append(failed, st)
		}
	}

	var children map[string][]*Step
	if len(failed) > 0 {
		children = make(map[string][]*Step)
	}
	ready := false
	for i := range run.Steps {
		st := &run.Steps[i]
		if st.Status != StatusPending {
			continue
		}
		if ok, _ := st.prerequisites(byKey); ok {
			if children == nil {
				return true, 0, nil
			}
			ready = true
		} else if children != nil {
			for _, key := range st.DependsOn {
				children[key] = append(children[key], st)
			}
		}
	}
	if children == nil {
		return ready, 0, nil
	}

	var blocked dependencyStops
	for i := 0; i < len(failed); i++ {
		dep := failed[i]
		for _, st := range children[dep.StepKey] {
			if st.Status != StatusPending {
				continue
			}
			blocked.add(st, dep, now)
			failed = append(failed, st)
		}
	}
	if err := blocked.writeTx(ctx, tx, run.ID, run.EnvID, now); err != nil {
		return false, 0, err
	}
	if err := s.notifyTargetsTerminalTx(ctx, tx, run.ID, blocked.targets); err != nil {
		return false, 0, err
	}
	return ready, len(blocked.steps), nil
}
