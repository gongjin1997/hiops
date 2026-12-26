package execution

import (
	"fmt"
	"strings"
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
