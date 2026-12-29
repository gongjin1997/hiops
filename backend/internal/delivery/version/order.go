package version

import (
	"container/heap"
	"fmt"
	"strings"

	"hiops/internal/httpx"
)

// 清单校验、计划排序和实际步骤都使用同一份依赖名称。
func dependencyNames(names []string) []string {
	out := names[:0]
	seen := make(map[string]bool, len(names))
	for _, raw := range names {
		name := strings.TrimSpace(raw)
		if name != "" && !seen[name] {
			out = append(out, name)
			seen[name] = true
		}
	}
	return out
}

// OrderServices 对本次计划涉及的服务排序。回滚或调测时，同一批现场服务可能来自多个版本，
// 计划之外的依赖不产生步骤，但合并后出现环或逆层依赖不能继续执行。
func OrderServices(services []ServiceSpec, reverse bool) ([]ServiceSpec, error) {
	order, err := serviceOrder(services, reverse, false)
	if err != nil {
		return nil, err
	}
	out := make([]ServiceSpec, len(order))
	for i, j := range order {
		out[i] = services[j]
	}
	return out, nil
}

// 层级优先于依赖，回滚同时反转层级和层内的依赖边。可执行的同层服务按名称取最小项。
func serviceOrder(services []ServiceSpec, reverse, complete bool) ([]int, error) {
	index := make(map[string]int, len(services))
	for i := range services {
		s := &services[i]
		if s.Name == "" {
			return nil, httpx.Rejection("服务名不能为空")
		}
		if _, dup := index[s.Name]; dup {
			return nil, httpx.Rejection("服务名重复: " + s.Name)
		}
		if s.Tier != "M1" && s.Tier != "M2" && s.Tier != "M3" {
			return nil, httpx.Rejection(fmt.Sprintf("服务 %s 的层级 %q 无效（仅支持 M1/M2/M3）", s.Name, s.Tier))
		}
		index[s.Name] = i
	}
	next := make([][]int, len(services))
	pending := make([]int, len(services))
	for i := range services {
		s := &services[i]
		for _, name := range s.DependsOn {
			dep, ok := index[name]
			if !ok {
				if complete {
					return nil, httpx.Rejection(fmt.Sprintf("服务 %s 依赖不存在的服务 %s", s.Name, name))
				}
				continue
			}
			if dep == i {
				return nil, httpx.Rejection(fmt.Sprintf("服务 %s 不能依赖自身", s.Name))
			}
			tier := services[dep].Tier
			if tier > s.Tier {
				return nil, httpx.Rejection(fmt.Sprintf("服务 %s（%s）不能依赖更晚层级的服务 %s（%s）", s.Name, s.Tier, name, tier))
			}
			if tier != s.Tier {
				continue
			}
			a, b := dep, i
			if reverse {
				a, b = b, a
			}
			next[a] = append(next[a], b)
			pending[b]++
		}
	}
	ready := &serviceQueue{services: services, reverse: reverse}
	for i, n := range pending {
		if n == 0 {
			ready.ids = append(ready.ids, i)
		}
	}
	heap.Init(ready)
	order := make([]int, 0, len(services))
	for ready.Len() > 0 {
		i := heap.Pop(ready).(int)
		order = append(order, i)
		for _, j := range next[i] {
			pending[j]--
			if pending[j] == 0 {
				heap.Push(ready, j)
			}
		}
	}
	if len(order) != len(services) {
		var names []string
		for i, n := range pending {
			if n != 0 {
				names = append(names, services[i].Name)
			}
		}
		return nil, httpx.Rejection("清单中服务依赖关系（dependsOn）存在循环依赖：" + strings.Join(names, "、"))
	}
	return order, nil
}

type serviceQueue struct {
	ids      []int
	services []ServiceSpec
	reverse  bool
}

func (q serviceQueue) Len() int { return len(q.ids) }
func (q serviceQueue) Less(i, j int) bool {
	a, b := &q.services[q.ids[i]], &q.services[q.ids[j]]
	if a.Tier != b.Tier {
		return (a.Tier < b.Tier) != q.reverse
	}
	return a.Name < b.Name
}
func (q serviceQueue) Swap(i, j int) { q.ids[i], q.ids[j] = q.ids[j], q.ids[i] }
func (q *serviceQueue) Push(v any)   { q.ids = append(q.ids, v.(int)) }
func (q *serviceQueue) Pop() any {
	n := len(q.ids) - 1
	id := q.ids[n]
	q.ids = q.ids[:n]
	return id
}
