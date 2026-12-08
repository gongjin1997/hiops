package deploy

const retiredStepTypeLabel = "已停用的步骤类型"

// SendAPISignFlagKey holds the legacy gateway-signing boolean field key until P3-09 replaces it.
const SendAPISignFlagKey = "apigSign"

// Required fields from the retained deployment template step types.
var stepRules = map[string]stepRule{
	"addGroup":          {blank: []string{"groupName"}},
	"addUser":           {blank: []string{"userName", "password"}},
	"app":               {blank: []string{"amId", "amType"}, present: []string{"stepParams"}},
	"common":            {blank: []string{"yamlString"}},
	"copyFile":          {present: []string{"fileParams"}},
	"createStack":       {blank: []string{"groupId", "groupName", "processRule", "runUser"}, present: []string{"port", "command"}},
	"delGroup":          {blank: []string{"groupName"}},
	"delUser":           {blank: []string{"userName"}},
	"deleteFile":        {present: []string{"fileParams"}},
	"installMinion":     {},
	"script":            {blank: []string{"script", "execUser"}},
	"sedProfile":        {present: []string{"fileParams"}},
	"sendAPI":           {blank: []string{"execMachine", "apiUrl", "apiType", "outParam"}, present: []string{"successCode", SendAPISignFlagKey}},
	"sendFile":          {blank: []string{"filePath"}},
	"sleepStep":         {blank: []string{"startAmId", "startName", "amName"}},
	"sqlTool":           {blank: []string{"username", "password", "connectionUrl"}},
	"startStep":         {},
	"uncompress":        {present: []string{"fileParams"}},
	"updateConfig":      {present: []string{"configs"}},
	"updatePermissions": {present: []string{"fileParams"}},
	"updateUser":        {blank: []string{"userName"}},
}

func isActiveStepType(stepType string) bool {
	_, ok := stepRules[stepType]
	return ok
}

func annotateRetiredSteps(steps []document) {
	for _, step := range steps {
		if step == nil {
			continue
		}
		stepType := step.string("stepType")
		if stepType != "" && !isActiveStepType(stepType) {
			step["retired"] = true
			step["stepStatus"] = "retired"
			step["stepTypeLabel"] = retiredStepTypeLabel
		}
		if nested := step.objects("steps"); len(nested) > 0 {
			annotateRetiredSteps(nested)
		}
	}
}
