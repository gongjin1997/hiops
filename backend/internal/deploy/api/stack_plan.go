package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"hiops/internal/deploy/contract"
	"hiops/internal/store"
)

// GroupDeployment 描述本次打开的版本实际会执行的步骤。编辑修订和部署修订分开，
// 前者保护组合定义，后者同时核对每个成员版本的内容。
type GroupDeployment struct {
	Revision         string                   `json:"revision" label:"组合与成员部署修订"`
	Members          []StackMember            `json:"members" required:"true" label:"成员与版本"`
	Steps            []TemplateStep           `json:"steps" required:"true" label:"部署步骤"`
	Parameters       []contract.TemplateParam `json:"parameters" required:"true" label:"合并后的参数"`
	ParameterMembers map[string][]string      `json:"parameterMembers" label:"使用参数的成员"`
	Issues           []string                 `json:"issues,omitempty" label:"需要修正的配置"`
}

func readGroupPlan(ctx context.Context, tx *sql.Tx, id, version string) (stackPlan, error) {
	var plan stackPlan
	g, err := readRunGroup(ctx, tx, id, version)
	if err != nil {
		return plan, err
	}
	return groupPlan(ctx, tx, g)
}

func groupPlan(ctx context.Context, q reader, g RunGroupRecord) (stackPlan, error) {
	templates, err := readMemberTemplates(ctx, q, g.Members, true)
	plan := stackPlan{group: &g, members: g.Members, templates: templates}
	if err != nil {
		return plan, err
	}
	checkMembers(&plan.fields, plan.templates)
	plan.params = mergeRunGroupMemberParams(&plan.fields, plan.templates)
	st := &plan.stack
	st.Name, st.RunGroupID, st.RunGroupVersion, st.RunGroupName = g.Name, g.ID, g.Version, g.Name
	for i, t := range plan.templates {
		st.Members = append(st.Members, StackMember{Key: g.Members[i].Key, TemplateID: t.ID, TemplateName: t.Name, TemplateVersion: t.Version, TemplateRevision: t.Revision, SourceVersionID: t.SourceVersionID})
	}
	content, _ := json.Marshal([]any{g.ID, g.Version, g.Revision, st.Members})
	plan.revision = store.TokenDigest(string(content))
	return plan, nil
}

func readStackPlan(ctx context.Context, tx *sql.Tx, id, version string, group bool) (stackPlan, error) {
	if group {
		plan, err := readGroupPlan(ctx, tx, id, version)
		if errors.Is(err, sql.ErrNoRows) && version != "" {
			if _, e := runGroupHeader(ctx, tx, id, ""); e == nil {
				plan.fields.Add("templateVersion", "组合模板版本不存在，请重新选择")
				return plan, nil
			} else if !errors.Is(e, sql.ErrNoRows) {
				return plan, e
			}
		}
		return plan, err
	}
	t, err := readTemplate(ctx, tx, id, version, "")
	if err != nil {
		return stackPlan{}, err
	}
	plan := stackPlan{templates: []TemplateRecord{t}, params: t.Parameters, revision: t.Revision,
		members: []RunGroupMember{{TemplateID: t.ID, TemplateVersion: version}},
		stack:   StackRecord{StackInfo: StackInfo{Name: t.Name, TemplateID: t.ID, TemplateName: t.Name, TemplateVersion: t.Version, TemplateRevision: t.Revision}, SourceVersionID: t.SourceVersionID},
	}
	if len(t.Steps) == 0 {
		plan.fields.Add("steps", "模板未包含任何步骤，不能创建部署堆栈")
	}
	return plan, nil
}

// 每个成员在同一张图里使用自己的步骤前缀，后置成员要等待全部分支汇合。
// 单个模板也走这里，保留自身的步骤名和字段路径。
func (p *stackPlan) walk(visit func(TemplateRecord, int, string, *contract.StepGraph) (int, error)) error {
	ends := map[string][]string{}
	for i, m := range p.members {
		var before []string
		for j, dep := range m.DependsOn {
			steps, ok := ends[dep]
			if !ok {
				p.fields.Add(fmt.Sprintf("members[%d].dependsOn[%d]", i, j), "前置成员没有可执行步骤，请调整依赖")
				continue
			}
			before = append(before, steps...)
		}
		index, prefix := 0, ""
		if p.group != nil {
			index, prefix = i+1, m.Key+":"
		}
		graph := contract.NewStepGraph(before)
		n, err := visit(p.templates[i], index, prefix, graph)
		if err != nil {
			return err
		}
		if n > 0 {
			ends[m.Key] = graph.Ends()
		} else if p.group != nil {
			p.fields.Add(fmt.Sprintf("members[%d].steps", i), "该成员没有启用的步骤")
		}
	}
	return nil
}

// 预览只返回步骤身份、依赖和数据库连接选择器需要的参数引用。无需把所有模板正文传到浏览器。
func (p *stackPlan) describe() *GroupDeployment {
	out := &GroupDeployment{Revision: p.revision, Members: p.stack.Members, Parameters: p.params, ParameterMembers: map[string][]string{}, Steps: []TemplateStep{}}
	_ = p.walk(func(t TemplateRecord, member int, prefix string, g *contract.StepGraph) (int, error) {
		for _, param := range t.Parameters {
			out.ParameterMembers[param.Key] = append(out.ParameterMembers[param.Key], p.members[member-1].Key)
		}
		before := len(out.Steps)
		seen := make(map[string]bool, len(t.Steps))
		for i, st := range t.Steps {
			contract.CheckStep(seen, st.Key, st.DependsOn, st.Policy, atStep(&p.fields, &st, member, i).add)
			key := prefix + st.Key
			deps := g.Add(st.Key, key, st.DependsOn, st.Disable)
			if st.Disable {
				continue
			}
			step := TemplateStep{Key: key, Type: st.Type, Name: st.Name, DependsOn: deps}
			if st.passwordRef != "" {
				step.Config = map[string]any{"passwordSet": true}
			}
			if ref, ok := st.Config["connectionRef"].(string); ok && st.Type == "sqlTool" && strings.HasPrefix(strings.TrimSpace(ref), "${") && strings.HasSuffix(strings.TrimSpace(ref), "}") {
				step.Config = map[string]any{"connectionRef": ref}
			}
			out.Steps = append(out.Steps, step)
		}
		return len(out.Steps) - before, nil
	})
	for _, issue := range p.fields.List() {
		out.Issues = append(out.Issues, issue.Message)
	}
	return out
}
