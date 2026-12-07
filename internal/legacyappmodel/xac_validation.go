package legacyappmodel

import (
	"context"
	"errors"
	"strings"
)

// Model authoring can precede a site's registration. When a target exists,
// validate the supplied template using that target's read-only operation
// before beginning the database transaction. Every execution validates again.
func (s service) checkModelXACTemplates(ctx context.Context, app, actor string, model document) error {
	binding := s.provider.XACBinding(app)
	if binding == "" {
		return nil
	}
	var visit func([]document, int) error
	visit = func(steps []document, depth int) error {
		if depth >= 30 {
			return modelError("组合步骤超过嵌套限制")
		}
		for _, step := range steps {
			if step["disable"] == true {
				continue
			}
			switch step.string("stepType") {
			case "common":
				if !strings.Contains(step.string("yamlString"), xacStepType) {
					continue
				}
				children, err := readCommonSteps(step)
				if err != nil {
					return err
				}
				if err = visit(children, depth+1); err != nil {
					return err
				}
			case xacStepType:
				spec, err := readXACStep(step)
				if err != nil {
					return err
				}
				legal, err := s.provider.checkXACTemplate(ctx, app, binding, actor, spec)
				if err != nil {
					if errors.Is(err, errXACTarget) {
						return modelError("XAC 模板与本环境登记不符")
					}
					return modelError("未能从本环境的 XAC 服务获得模板校验结果")
				}
				if !legal {
					return modelError("本环境的 XAC 服务拒绝了该模板")
				}
			}
		}
		return nil
	}
	if err := visit(model.objects("steps"), 0); err != nil {
		return err
	}
	for _, member := range model.objects("appMemberArray") {
		if err := visit(member.objects("steps"), 0); err != nil {
			return err
		}
	}
	return nil
}
