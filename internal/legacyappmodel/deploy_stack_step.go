package legacyappmodel

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"strings"
)

const csbStackPlugin = "local-csb-stack"
const csbOnlyBindingPrefix = "csb-stack:"

type admittedStackStep struct {
	ECSHosts               []ECSHost           `json:"ecsHosts,omitempty"`
	ECSNodes               []resourceAgentNode `json:"ecsNodes,omitempty"`
	ECSDelivered           bool                `json:"ecsDelivered,omitempty"`
	EKSClusterID           string              `json:"eksClusterId,omitempty"`
	EKSOwner               string              `json:"eksOwner,omitempty"`
	EKSReceipt             *eksSiteReceipt     `json:"eksReceipt,omitempty"`
	EKSObservation         string              `json:"eksObservation,omitempty"`
	ComponentServices      map[string]string   `json:"componentServices,omitempty"`
	ComponentServiceWrites map[string]bool     `json:"componentServiceWrites,omitempty"`
	RepoID                 string              `json:"repoId,omitempty"`
	Progress               string              `json:"xacProgress,omitempty"`
	Detail                 string              `json:"xacDetail,omitempty"`
	Disabled               bool                `json:"disabled,omitempty"`
	Timeout                int                 `json:"timeout,omitempty"`
	Deadline               string              `json:"deadline,omitempty"`
	DeferredOutputs        map[string]any      `json:"deferredOutputs,omitempty"`
	Input                  CSBStackInput       `json:"input"`
	ELBResolved            *CSBStackInput      `json:"elbResolved,omitempty"`
	Result                 string              `json:"result,omitempty"`
}

func (s service) canDeployStack(ctx context.Context, tx *sql.Tx, actor, action string, stable bool) (bool, error) {
	if actor == "" || action == "" || s.authorizeCSBStack == nil {
		return false, nil
	}
	return s.authorizeCSBStack(ctx, tx, actor, action, stable)
}

func deploymentStackSpec(step document) (CSBStackInput, error) {
	if kind := step.string("stepType"); resourceStep(kind) {
		return CSBStackInput{Resource: resourceStepSpec(step)}, nil
	}
	var in CSBStackInput
	var ok bool
	if in.BodyFormat, ok = step["bodyFormat"].(string); !ok || strings.TrimSpace(in.BodyFormat) == "" {
		return in, modelError("部署模板格式不能为空")
	}
	if in.DeployBody, ok = step["deployBody"].(string); !ok || strings.TrimSpace(in.DeployBody) == "" {
		return in, modelError("部署模板不能为空")
	}
	for _, field := range []struct {
		name string
		list *[]CSBStackParameter
	}{{"inputs", &in.Inputs}, {"outPuts", &in.Outputs}} {
		if step[field.name] == nil {
			continue
		}
		raw, err := json.Marshal(step[field.name])
		if err != nil || json.Unmarshal(raw, field.list) != nil {
			return in, modelError("部署步骤的 " + field.name + " 须为参数数组")
		}
		for _, pair := range *field.list {
			if strings.TrimSpace(pair.Key) == "" || strings.TrimSpace(pair.Value) == "" {
				return in, modelError("部署步骤的 " + field.name + " 缺少参数键或值")
			}
		}
	}
	return in, nil
}

func (s service) validateStackTarget(app, binding, actor string, point document) error {
	in, err := deploymentStackSpec(point)
	if err != nil {
		return err
	}
	if in.Resource != nil {
		if err = s.provider.validateResourceAdmission(app, binding, actor, in.Resource); err != nil {
			return err
		}
	} else if _, err = s.provider.ValidateCSBStackTemplateForActor(app, binding, actor, in); err != nil {
		return err
	}
	targetApp, err := s.provider.csbStack.taskField(actor, point.string("appid"))
	if err != nil || targetApp != "" && targetApp != app {
		return modelError("资源栈部署的目标应用与当前作业不符")
	}
	if in.Resource == nil && !slices.ContainsFunc(in.Inputs, func(param CSBStackParameter) bool { return controlVariable.MatchString(param.Value) }) {
		if _, err = s.provider.PrepareCSBStackForActor(app, binding, actor, in); err != nil {
			return err
		}
	}
	return nil
}

func (s service) resolveStackInput(ctx context.Context, tx *sql.Tx, app string, job, run document, work runtimeWork, in CSBStackInput) (CSBStackInput, string, error) {
	if in.XAC != nil {
		spec, err := s.resolveXACStep(ctx, tx, app, job, run, work.inputs, *in.XAC)
		if err != nil {
			return in, "", err
		}
		stack, err := s.provider.prepareXAC(app, work.xacBinding, spec)
		if err != nil {
			return in, "", modelError("XAC 部署参数与环境登记不符")
		}
		in.XAC = &spec
		return in, stack, nil
	}
	if in.Resource != nil {
		point, err := s.resolveResourceFields(ctx, tx, app, job, run, work.inputs, in.Resource)
		if err != nil {
			return in, "", err
		}
		in.Resource = point
		if point.string("stepType") == cloudELBStep {
			if err = s.resolveCloudELBFunctions(ctx, tx, work, &in); err != nil {
				return in, "", err
			}
		}
		in.Directory, err = s.bindResourceNodes(ctx, tx, app, point)
		if err != nil {
			return in, "", err
		}
		stack, err := s.provider.PrepareCSBStackForActor(app, work.stackBinding, work.actor, in)
		return in, stack, err
	}
	in.Inputs = slices.Clone(in.Inputs)
	var fields []*string
	for i := range in.Inputs {
		if controlVariable.MatchString(in.Inputs[i].Value) {
			fields = append(fields, &in.Inputs[i].Value)
		}
	}
	if len(fields) > 0 {
		if err := s.resolveDeploymentFields(ctx, tx, app, job, run, work.inputs, fields, maxCSBStackBody); err != nil {
			return in, "", err
		}
	}
	stack, err := s.provider.PrepareCSBStackForActor(app, work.stackBinding, work.actor, in)
	return in, stack, err
}

// v82 saved a body slot as a required job input even when inputs[] supplied its
// value. Correct only the exact generated declarations on read. Preserve authored
// defaults and independently declared parameters in imported templates.
func normalizeStackDeclarations(model document) {
	steps := model.objects("steps")
	normalizeModelEC2Declarations(model, steps)
	var obsolete map[string]map[string]bool
	for _, step := range steps {
		if step["disable"] == true {
			continue
		}
		var previousField string
		switch step.string("stepType") {
		case "deployByCsb":
			previousField = step.string("deployBody")
		case "xacDeploy":
			previousField = step.string("templateBody")
		case cloudELBStep, elbCreateStepType:
			previousField = step.string("relatedEc2")
		default:
			continue
		}
		for _, match := range parameter.FindAllStringSubmatch(previousField, -1) {
			if obsolete == nil {
				obsolete = make(map[string]map[string]bool)
			}
			if obsolete[match[1]] == nil {
				obsolete[match[1]] = make(map[string]bool)
			}
			obsolete[match[1]]["["+step.string("stepName")+"]步骤使用参数."] = true
		}
	}
	if len(obsolete) == 0 {
		return
	}
	params := model.objects("stepParams")
	var actual map[string]document
	result := make([]any, 0, len(params))
	for _, param := range params {
		name := param.string("name")
		if len(param) != 3 || !obsolete[name][param.string("desc")] || param.string("type") != "string" && param.string("type") != "hosts" {
			result = append(result, map[string]any(param))
			continue
		}
		if actual == nil {
			actual = make(map[string]document)
			updated, _ := deriveParameters(steps)
			for _, item := range updated {
				actual[item.string("name")] = item
			}
		}
		if required := actual[name]; required != nil {
			result = append(result, map[string]any(required))
		}
	}
	if actual != nil {
		model["stepParams"] = result
	}
}
