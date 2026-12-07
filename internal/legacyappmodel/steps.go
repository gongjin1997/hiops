package legacyappmodel

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"sort"
	"strings"
)

var (
	parameter      = regexp.MustCompile(`\$\{([\w-]+(?:\.[\w-]+)?)(\[[^{}]*\])*\}`)
	queryParameter = regexp.MustCompile(`\$\{([\w-]+)\}`)
	hostParameter  = regexp.MustCompile(`^(\$\{(\w+\.)?\w+(\[(\d,)*\d\])?\})+$`)
)

func uuid() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return hex.EncodeToString(b[:])
}

func queryParams(in document) []string {
	keys := make(map[string]bool)
	out := make([]string, 0)
	for name, value := range in {
		if name == "script" {
			continue
		}
		b, _ := json.Marshal(value)
		for _, match := range queryParameter.FindAllStringSubmatch(string(b), -1) {
			if !keys[match[1]] {
				keys[match[1]] = true
				out = append(out, match[1])
			}
		}
	}
	sort.Strings(out)
	return out
}

func prepareSteps(ctx context.Context, tx *sql.Tx, app, id string, model document, steps []document) error {
	if len(steps) == 0 {
		return modelError("执行步骤参数steps不能为空!")
	}
	if len(steps) > 1000 {
		return modelError("执行步骤数量超出限制")
	}
	startNames := make(map[string]bool)
	for i, step := range steps {
		if step == nil {
			return stepError(i+1, step, "数据格式必须为 JSON 对象")
		}
		if strings.TrimSpace(step.string("stepName")) == "" {
			return stepError(i+1, step, "步骤名称不能为空")
		}
		if err := stripModelInstallCredentials(step); err != nil {
			return stepError(i+1, step, err.Error())
		}
		if err := validateStep(step); err != nil {
			return stepError(i+1, step, err.Error())
		}
		for _, key := range []string{"params", "steps", "isError"} {
			delete(step, key)
		}
		if step.string("stepType") != "app" {
			delete(step, "amVersion")
		}
		if raw, ok := step["disable"]; ok && raw != nil {
			if b, ok := raw.(bool); ok {
				step["disable"] = b
			} else {
				return stepError(i+1, step, "禁用标记须为布尔值")
			}
		}
		if !hostParameter.MatchString(step.string("hostInfos")) {
			step["hostInfos"] = `[{"hostName":"default","ip":"default"}]`
		}
		if err := validateAttachmentReference(ctx, tx, app, step); err != nil {
			return err
		}
		switch step.string("stepType") {
		case "startStep":
			name := step.string("stepName")
			if startNames[name] {
				return modelError("存在多个开始步骤名相同！")
			}
			startNames[name] = true
		case "app", "sleepStep":
			if err := checkTemplateReference(ctx, tx, app, id, model, step); err != nil {
				return err
			}
		}
	}
	model["steps"] = steps
	model["stepParams"], model["assAmIds"] = deriveParameters(steps)
	return nil
}

func checkTemplateReference(ctx context.Context, tx *sql.Tx, app, id string, model, step document) error {
	if step.string("stepType") == "app" {
		childID := step.string("amId")
		childVer := strings.TrimSpace(step.string("amVersion"))
		parentType := strings.ToLower(model.string("amType"))
		stepAmType := strings.ToLower(step.string("amType"))
		allowedChildType := stepAmType == "app" || stepAmType == "component" || stepAmType == "infra"
		if childID == id || (parentType != "cluster" && parentType != "component" && parentType != "infra") || !allowedChildType {
			return modelError("组合模板只能引用可访问的基础模板")
		}
		child, err := findModelForDeployment(ctx, tx, app, childID, childVer)
		childType := ""
		if child != nil {
			childType = strings.ToLower(child.string("amType"))
		}
		if errors.Is(err, sql.ErrNoRows) || (err == nil && childType != "app" && childType != "component" && childType != "infra") {
			return modelError("所引用的基础模板不存在或不可访问")
		}
		if err != nil {
			return err
		}
		// Use the original selected values if present. The base template controls the parameter names.
		if _, exists := step["stepParams"]; !exists {
			step["stepParams"] = child["stepParams"]
		}
		return nil
	}
	startID := step.string("startAmId")
	if startID == id {
		return modelError("暂停模块中依赖模板不可引用自身")
	}
	dependency, err := findDocument(ctx, tx, modelFamily, startID, "amId", app, true)
	if errors.Is(err, sql.ErrNoRows) {
		return modelError("暂停模块中依赖模板不存在")
	}
	if err != nil {
		return err
	}
	name := step.string("startName")
	for _, start := range dependency.objects("steps") {
		if start.string("stepType") == "startStep" && start.string("stepName") == name {
			return nil
		}
	}
	return modelError("暂停模块中依赖的开始步骤不存在")
}

func validateStep(step document) error {
	if step.string("stepType") == "updateConfig" {
		if _, err := readModelUpdateConfigItems(step); err != nil {
			return err
		}
	}
	kind := step.string("stepType")
	if kind == "createHedsEC2" && step["nonEc2TempId"] == true {
		kind = "newCreateHedsEC2"
	}
	rule, known := stepRules[kind]
	if !known {
		return modelError("step类型[" + step.string("stepType") + "]不存在")
	}
	if kind == "installBasement" && step["disable"] != true {
		_, err := basementStepSpec(step)
		return err
	}
	if kind == componentStepType {
		_, err := readComponentStep(step)
		return err
	}
	if kind == ecsStepType {
		_, err := readECSStep(step)
		return err
	}
	if kind == eksStepType {
		return validateEKSOutput(step)
	}
	if kind == ecrStepType {
		_, err := readECRStep(step)
		return err
	}
	if kind == "xacDeploy" {
		_, err := readXACStep(step)
		return err
	}
	if kind == "installMinion" {
		_, err := deploymentInstallSpec(step)
		return err
	}
	if modelEC2Kind(kind) {
		return validateModelEC2Step(step)
	}
	if kind == elbCreateStepType {
		return validateELBCreateStep(step)
	}
	if kind == catalogStepType {
		return validateCatalogStep(step)
	}
	if kind == "reportMaster" {
		return validateMasterReportStep(step)
	}
	if kind == "deployByCsb" {
		_, err := deploymentStackSpec(step)
		return err
	}
	for _, key := range rule.blank {
		if strings.TrimSpace(step.string(key)) == "" {
			return modelError(key + "不能为空")
		}
	}
	for _, key := range rule.present {
		if step[key] == nil {
			return modelError(key + "不能为空")
		}
	}
	for _, key := range rule.nonempty {
		value, ok := step[key].([]any)
		if !ok || len(value) == 0 {
			return modelError(key + "须为非空数组")
		}
	}
	if step.string("stepType") == "app" {
		params, ok := step["stepParams"].([]any)
		if !ok {
			return modelError("stepParams须为数组")
		}
		for _, value := range params {
			param, ok := value.(map[string]any)
			if !ok || strings.TrimSpace(document(param).string("name")) == "" {
				return modelError("stepParams包含无效参数")
			}
		}
	}
	if step.string("stepType") == "sleepStep" && step.string("skip") != "" && !parameter.MatchString(step.string("skip")) {
		return modelError("skip字段必须是变量")
	}
	return nil
}

type stepRule struct {
	blank, present, nonempty []string
}

func deriveParameters(steps []document) ([]document, []string) {
	params := make([]document, 0)
	references := make([]string, 0)
	seen, produced := make(map[string]bool), make(map[string]bool)
	for _, step := range steps {
		step = modelEC2ParameterFields(step)
		step = eksTemplateParameterFields(step)
		if step.string("stepType") == ecsStepType && step["userData"] != nil {
			cloned := document{}
			for k, v := range step {
				cloned[k] = v
			}
			cloned["user_data"] = step["userData"]
			step = cloned
		}
		keys := make([]string, 0, len(step))
		for key := range step {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			// Body slots belong to the step's inputs[] mapping. Only the
			// input values themselves refer to job parameters.
			if step.string("stepType") == "xacDeploy" && (key == "templateBody" || key == "outPuts") {
				// Template-language references are consumed by the registered
				// stack, separate from the deployment model's input namespace.
				continue
			}
			if step.string("stepType") == "deployByCsb" && key == "deployBody" {
				continue
			}
			if key == "configs" && step.string("stepType") == "syncIacConfigs" {
				continue
			}
			if step.string("stepType") == "updateConfig" && key != "configs" && key != "hostInfos" {
				continue
			}
			if step.string("stepType") == componentStepType && key != "clusterId" && key != "imageName" && key != "hostInfos" {
				continue
			}
			if step.string("stepType") == ecsStepType && key != "hostInfos" && !slices.Contains(ecsInputNames, key) {
				continue
			}
			if step.string("stepType") == ecrStepType && key != "hostInfos" && !slices.Contains(ecrParameterFields[:], key) {
				continue
			}
			value := step[key]
			// UpdateConfigStepModel.stringParams derives UI inputs only from
			// the values. The execution-time normal-field pass covers every row.
			if key == "configs" && step.string("stepType") == "updateConfig" {
				values := []string{}
				items, _ := readModelUpdateConfigItems(step)
				for _, item := range items {
					values = append(values, item.Value)
				}
				value = values
			}
			var fromFile []byte
			if str, ok := value.(string); ok {
				fromFile = []byte(str)
			} else {
				fromFile, _ = json.Marshal(value)
			}
			for _, match := range parameter.FindAllSubmatch(fromFile, -1) {
				name := string(match[1])
				if prefix, _, found := strings.Cut(name, "."); found && !slices.Contains(references, prefix) {
					references = append(references, prefix)
				}
				if step["disable"] == true || key == "script" && step.string("stepType") != "reportMaster" || key == "outParam" || key == "outPuts" || key == "stepParams" || produced[name] || seen[name] {
					continue
				}
				paramType := "string"
				if key == "hostInfos" || key == "relatedEc2" && (step.string("stepType") == cloudELBStep || step.string("stepType") == elbCreateStepType) || len(match[2]) > 0 {
					paramType = "hosts"
				}
				params = append(params, document{"name": name, "type": paramType, "desc": "[" + step.string("stepName") + "]步骤使用参数."})
				seen[name] = true
			}
		}
		if step["disable"] == true {
			continue
		}
		if step.string("stepType") == "app" {
			for _, param := range step.objects("stepParams") {
				name := param.string("name")
				if name != "" && !produced[name] && !seen[name] {
					params = append(params, param)
					seen[name] = true
				}
			}
		}
		if step.string("stepType") == componentStepType {
			continue
		}
		if step.string("stepType") == eksStepType {
			produced[eksHeaderOutput] = true
		}
		for _, key := range []string{"outParam", "output", "outPut"} {
			if name := step.string(key); name != "" {
				produced[name] = true
			}
		}
		if modelEC2Kind(step.string("stepType")) && step.string("outParam") != "" {
			for _, suffix := range []string{"_hostName", "_ip", "_hostStr"} {
				produced[step.string("outParam")+suffix] = true
			}
		}
		for _, output := range step.objects("outPuts") {
			produced[output.string("key")] = true
		}
		if step.string("stepType") == "sleepStep" {
			for _, output := range step.objects("dependList") {
				produced[output.string("mappingKey")] = true
			}
		}
	}
	return params, references
}
