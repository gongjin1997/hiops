package contract

import "slices"

// StepGraph 在模板内部按原始 key 引用，向执行内核只输出已启用步骤的真实 key。
// 各入口先用 CheckStep 校验顺序。base 是必须先完成的其他成员或制品分发步骤。
type StepGraph struct {
	resolved map[string][]string
	ends     []string
}

func NewStepGraph(base []string) *StepGraph {
	return &StepGraph{resolved: make(map[string][]string), ends: slices.Clone(base)}
}

// Add 返回本步的执行依赖。停用步骤只传递依赖，未指定依赖的步骤等待所有分支。
func (g *StepGraph) Add(key, runKey string, dependsOn []string, disabled bool) []string {
	deps := g.Ends()
	if len(dependsOn) != 0 {
		deps = nil
		seen := map[string]bool{}
		for _, ref := range dependsOn {
			for _, k := range g.resolved[ref] {
				if !seen[k] {
					deps = append(deps, k)
					seen[k] = true
				}
			}
		}
	}
	if disabled {
		g.resolved[key] = deps
		return nil
	}
	g.resolved[key] = []string{runKey}
	g.ends = slices.DeleteFunc(g.ends, func(k string) bool { return slices.Contains(deps, k) })
	g.ends = append(g.ends, runKey)
	return deps
}

func (g *StepGraph) Ends() []string { return slices.Clone(g.ends) }
