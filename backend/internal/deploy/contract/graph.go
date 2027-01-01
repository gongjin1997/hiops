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
	var deps []string
	if len(dependsOn) == 0 {
		deps = slices.Clone(g.ends)
	} else {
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

// Ends 复制所有分支的末步，交给下一组模板作为依赖。
func (g *StepGraph) Ends() []string { return append([]string(nil), g.ends...) }

// EndsAt 只有所有启用的分支都汇合到指定部署步骤时才成立。
func (g *StepGraph) EndsAt(key string) bool { return len(g.ends) == 1 && g.ends[0] == key }
