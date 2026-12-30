package api

import (
	"fmt"
	"strings"

	"hiops/internal/httpx"
)

// ValidateRunGroup checks a run group before it is saved. A member without a
// key gets one from its position: m1, m2 and so on.
//
// The key prefixes the steps of the member in an execution ("key:step"), so it
// is unique and has no colon. A member can only wait for members before it,
// which also rules out cycles.
func ValidateRunGroup(name string, members []RunGroupMember) []httpx.FieldError {
	var fields httpx.FieldErrors
	if strings.TrimSpace(name) == "" {
		fields.Add("name", "请填写组合模板名称")
	}
	checkGroupMembers(&fields, members)
	return fields.List()
}
func checkGroupMembers(fields *httpx.FieldErrors, members []RunGroupMember) {
	if len(members) == 0 {
		fields.Add("members", "组合模板至少需要一个模板成员")
	}
	count := map[string]int{}
	for i := range members {
		m := &members[i]
		if m.Key == "" {
			m.Key = fmt.Sprintf("m%d", i+1)
		}
		count[m.Key]++
		if strings.TrimSpace(m.TemplateID) == "" {
			fields.Add(fmt.Sprintf("members[%d].templateId", i), "请选择成员模板")
		}
		if problem := memberKeyProblem(m.Key); problem != "" {
			fields.Add(fmt.Sprintf("members[%d].key", i), "成员标识"+problem)
		} else if count[m.Key] > 1 {
			fields.Add(fmt.Sprintf("members[%d].key", i), "成员标识不能重复")
		}
	}
	before := map[string]bool{}
	for i, m := range members {
		seen := map[string]bool{}
		for j, dep := range m.DependsOn {
			problem := memberKeyProblem(dep)
			switch {
			case problem != "":
				problem = "前置成员的标识" + problem
			case seen[dep]:
				problem = "不能重复依赖同一成员"
			case dep == m.Key:
				problem = "成员不能依赖自身"
			case count[dep] == 0:
				problem = "找不到这个前置成员"
			case count[dep] > 1:
				problem = "有多个成员使用这个标识，请先改成不重复的标识"
			case !before[dep]:
				problem = "只能依赖排在前面的成员，请调整成员顺序"
			}
			if problem != "" {
				fields.Add(fmt.Sprintf("members[%d].dependsOn[%d]", i, j), problem)
			}
			seen[dep] = true
		}
		before[m.Key] = true
	}
}

func memberKeyProblem(key string) string {
	switch {
	case strings.TrimSpace(key) == "":
		return "不能为空"
	case key != strings.TrimSpace(key) || strings.ContainsAny(key, "\r\n\t\x00"):
		return "不能包含首尾空格或控制字符"
	case strings.Contains(key, ":"):
		return "不能包含冒号"
	}
	return ""
}
