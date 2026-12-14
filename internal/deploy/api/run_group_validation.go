package api

import (
	"fmt"
	"strings"

	"hiops/internal/httpx"
)

// RunGroupMemberKey returns the effective execution key for member at index
// without mutating member. Empty keys keep the historical execution alias mN
// (1-based) used by handleExecuteRunGroup.
func RunGroupMemberKey(member RunGroupMember, index int) string {
	if member.Key == "" {
		return fmt.Sprintf("m%d", index+1)
	}
	return member.Key
}

// ValidateRunGroupCreate validates a run-group creation payload (name and
// members) into G05 field errors without mutating rg.
func ValidateRunGroupCreate(fields *httpx.FieldErrors, rg RunGroupRecord) {
	if fields == nil {
		return
	}
	if strings.TrimSpace(rg.Name) == "" {
		fields.Add("name", "请填写运行组名称")
	}
	ValidateRunGroupMembers(fields, rg.Members)
}

// ValidateRunGroupMembers validates run-group member keys, template references,
// and member dependency DAG constraints into G05 field errors.
//
// Rules match handleExecuteRunGroup's single-pass memberLastStep DAG projection:
//   - Empty member.Key stays compatible via its 1-based execution alias mN
//     without rewriting input records.
//   - Member keys must not be blank whitespace, have surrounding spaces or
//     control characters, contain ":" (which collides with the "mk:step"
//     composite step-key prefix), or duplicate another member's effective key
//     (including explicit "mN" colliding with an empty-key alias).
//   - Dependencies must be non-blank, clean, colon-free, non-duplicate, not
//     self-referencing, point to a unique existing member, form no cycle, and
//     reference an earlier member (index < current) so execution never silently
//     drops backward or missing references.
func ValidateRunGroupMembers(fields *httpx.FieldErrors, members []RunGroupMember) {
	if fields == nil {
		return
	}
	if len(members) == 0 {
		fields.Add("members", "运行组至少需要一个模板成员")
		return
	}

	n := len(members)
	effKeys := make([]string, n)
	validKey := make([]bool, n)
	firstIdx := make(map[string]int, n)
	keyCount := make(map[string]int, n)
	hadEmptyAlias := make(map[string]bool, n)

	// Pass 1: validate templateId and member key syntax/uniqueness (including mN alias).
	for i, mem := range members {
		if strings.TrimSpace(mem.TemplateID) == "" {
			fields.Add(fmt.Sprintf("members[%d].templateId", i), "请选择成员模板")
		}
		keyField := fmt.Sprintf("members[%d].key", i)
		rawKey := mem.Key
		if rawKey != "" {
			if strings.TrimSpace(rawKey) == "" {
				fields.Add(keyField, "成员标识不能仅包含空白字符")
				continue
			}
			if rawKey != strings.TrimSpace(rawKey) || strings.ContainsAny(rawKey, "\r\n\t\x00") {
				fields.Add(keyField, "成员标识不能包含首尾空格或控制字符")
				continue
			}
			if strings.Contains(rawKey, ":") {
				fields.Add(keyField, "成员标识不能包含冒号（:），避免与组合步骤键前缀冲突")
				continue
			}
		}
		eff := RunGroupMemberKey(mem, i)
		effKeys[i] = eff
		validKey[i] = true
		if prevCount := keyCount[eff]; prevCount == 0 {
			firstIdx[eff] = i
			hadEmptyAlias[eff] = rawKey == ""
		} else if rawKey == "" || hadEmptyAlias[eff] {
			fields.Add(keyField, "成员标识与空键默认执行标识冲突")
		} else {
			fields.Add(keyField, "成员标识不能重复")
		}
		keyCount[eff]++
	}

	// Build directed dependency adjacency list over uniquely identified targets
	// so cycle detection distinguishes true cycles from non-cyclic post-order refs.
	adj := make([][]int, n)
	for i, mem := range members {
		seen := make(map[string]bool, len(mem.DependsOn))
		for _, dep := range mem.DependsOn {
			if dep == "" || strings.TrimSpace(dep) == "" || dep != strings.TrimSpace(dep) ||
				strings.ContainsAny(dep, "\r\n\t\x00") || strings.Contains(dep, ":") {
				continue
			}
			if seen[dep] {
				continue
			}
			seen[dep] = true
			if validKey[i] && dep == effKeys[i] {
				continue
			}
			targetIdx, exists := firstIdx[dep]
			if !exists || keyCount[dep] != 1 {
				continue
			}
			adj[i] = append(adj[i], targetIdx)
		}
	}

	// Pass 2: emit precise G05 field errors for each invalid dependsOn entry.
	for i, mem := range members {
		seen := make(map[string]bool, len(mem.DependsOn))
		for j, dep := range mem.DependsOn {
			depField := fmt.Sprintf("members[%d].dependsOn[%d]", i, j)
			if dep == "" || strings.TrimSpace(dep) == "" {
				fields.Add(depField, "成员依赖标识不能为空")
				continue
			}
			if dep != strings.TrimSpace(dep) || strings.ContainsAny(dep, "\r\n\t\x00") {
				fields.Add(depField, "成员依赖标识不能包含首尾空格或控制字符")
				continue
			}
			if strings.Contains(dep, ":") {
				fields.Add(depField, "成员依赖标识不能包含冒号（:）")
				continue
			}
			if seen[dep] {
				fields.Add(depField, "不能重复依赖同一成员")
				continue
			}
			seen[dep] = true

			if validKey[i] && dep == effKeys[i] {
				fields.Add(depField, "成员不能依赖自身")
				continue
			}
			targetIdx, exists := firstIdx[dep]
			if !exists {
				fields.Add(depField, "引用的成员标识不存在")
				continue
			}
			if keyCount[dep] > 1 {
				fields.Add(depField, "引用的成员标识存在重复，无法唯一确定前置依赖")
				continue
			}
			if canReachRunGroupMember(adj, targetIdx, i) {
				fields.Add(depField, "成员依赖存在循环引用")
				continue
			}
			if targetIdx > i {
				fields.Add(depField, "成员依赖不能引用后置成员，请将前置成员排在当前成员之前")
				continue
			}
		}
	}
}

// ValidateRunGroupCompositeStepKeys verifies that enabled steps across
// different run-group members never collide on composite "mk:step" execution
// step keys. Single-member duplicate step keys remain handled by checkStepKeys.
// It is a no-op when len(memberTemplates) != len(members) and never mutates
// its inputs.
func ValidateRunGroupCompositeStepKeys(fields *httpx.FieldErrors, members []RunGroupMember, memberTemplates []TemplateRecord) {
	if fields == nil || len(memberTemplates) != len(members) {
		return
	}
	compositeOwner := make(map[string]int)
	for mi, mem := range members {
		mk := RunGroupMemberKey(mem, mi)
		tpl := memberTemplates[mi]
		for si, st := range tpl.Steps {
			if st.Disable {
				continue
			}
			composite := mk + ":" + stepKey(st, si)
			if owner, exists := compositeOwner[composite]; !exists {
				compositeOwner[composite] = mi
			} else if owner != mi {
				fields.Add(fmt.Sprintf("members[%d].steps[%d].key", mi, si), "组合步骤键与其他成员冲突，请调整成员标识或步骤标识")
			}
		}
	}
}

// ValidateRunGroupExecution runs both ValidateRunGroupMembers and
// ValidateRunGroupCompositeStepKeys without mutating members or templates.
func ValidateRunGroupExecution(fields *httpx.FieldErrors, members []RunGroupMember, memberTemplates []TemplateRecord) {
	if fields == nil {
		return
	}
	ValidateRunGroupMembers(fields, members)
	ValidateRunGroupCompositeStepKeys(fields, members, memberTemplates)
}

func canReachRunGroupMember(adj [][]int, from, target int) bool {
	if from == target {
		return true
	}
	visited := make([]bool, len(adj))
	visited[from] = true
	queue := []int{from}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, next := range adj[cur] {
			if next == target {
				return true
			}
			if !visited[next] {
				visited[next] = true
				queue = append(queue, next)
			}
		}
	}
	return false
}
