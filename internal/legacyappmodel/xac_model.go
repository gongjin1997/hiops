package legacyappmodel

import (
	"context"
	"database/sql"
	"encoding/json"
	"strconv"
	"strings"
	"unicode/utf16"
)

const xacStepType = "xacDeploy"
const xacPlugin = "local-model-xac"
const xacOnlyBindingPrefix = "xac-stack:"

// Stack templates and output expressions are interpreted by the selected
// provider. The model resolves only the fields consumed by its original job.
type xacModelSpec struct {
	Stack, App, Environment, Template string
	Inputs, Outputs                   []xacTemplateParam
	Timeout                           int
}

func readXACStep(step document) (xacModelSpec, error) {
	spec := xacModelSpec{Stack: step.string("stackName"), App: step.string("appid"), Environment: step.string("env"), Template: step.string("templateBody")}
	if strings.TrimSpace(spec.Template) == "" || len(spec.Template) > maxXACRenderedTemplate || strings.TrimSpace(spec.Environment) == "" || strings.TrimSpace(spec.App) == "" {
		return spec, modelError("XAC 模型缺少模板、业务环境或目标应用")
	}
	if step["timeOut"] != nil {
		seconds, e := strconv.Atoi(step.string("timeOut"))
		if e != nil || seconds < 0 || seconds > 604800 {
			return spec, modelError("XAC 超时秒数无效")
		}
		if seconds == 0 {
			seconds = originalControlTimeout
		}
		spec.Timeout = seconds
	}
	var err error
	for _, list := range []struct {
		key  string
		dest *[]xacTemplateParam
	}{{"inputs", &spec.Inputs}, {"outPuts", &spec.Outputs}} {
		if step[list.key] == nil {
			continue
		}
		var raw []byte
		raw, err = json.Marshal(step[list.key])
		if err != nil || json.Unmarshal(raw, list.dest) != nil {
			return spec, modelError("XAC 参数映射须为键值数组")
		}
		for _, item := range *list.dest {
			if strings.TrimSpace(item.Key) == "" || strings.TrimSpace(item.Value) == "" {
				return spec, modelError("XAC 参数映射的名称和值不能为空")
			}
		}
	}
	return spec, nil
}

func (s service) resolveXACStep(ctx context.Context, tx *sql.Tx, app string, job, run document, inputs map[string]document, spec xacModelSpec) (xacModelSpec, error) {
	spec.Inputs = append([]xacTemplateParam(nil), spec.Inputs...)
	fields := []*string{&spec.Stack, &spec.App, &spec.Environment}
	for i := range spec.Inputs {
		fields = append(fields, &spec.Inputs[i].Value)
	}
	if err := s.resolveDeploymentFields(ctx, tx, app, job, run, inputs, fields, maxXACRenderedTemplate); err != nil {
		return spec, err
	}
	// The local session determines which registered application may receive
	// the deployment, including after input references have been substituted.
	if app == "" || spec.App != app {
		return spec, modelError("XAC 目标应用与本次部署的应用不符")
	}
	for _, v := range []string{spec.Stack, spec.Environment, spec.App} {
		if n := len(utf16.Encode([]rune(v))); n < 2 || n > 32 {
			return spec, modelError("XAC 栈名称、环境及应用的长度须在 2 到 32 之间")
		}
	}
	return spec, nil
}
