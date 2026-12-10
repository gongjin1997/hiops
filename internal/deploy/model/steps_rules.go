package model

import (
	"hiops/internal/deploy/contract"
)

// Required fields from the retained deployment template step types.
var StepRules = map[string]StepRule{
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
	"sendAPI":           {blank: []string{"execMachine", "apiUrl", "apiType", "outParam"}, present: []string{"successCode"}},
	"sendFile":          {blank: []string{"filePath"}},
	"sleepStep":         {blank: []string{"startAmId", "startName", "amName"}},
	"sqlTool":           {blank: []string{"username", "password", "connectionUrl"}},
	"startStep":         {},
	"uncompress":        {present: []string{"fileParams"}},
	"updateConfig":      {present: []string{"configs"}},
	"updatePermissions": {present: []string{"fileParams"}},
	"updateUser":        {blank: []string{"userName"}},
}

func IsActiveStepType(stepType string) bool {
	_, ok := StepRules[stepType]
	return ok
}

func AnnotateRetiredSteps(steps []contract.Document) {
	for _, step := range steps {
		if step == nil {
			continue
		}
		stepType := step.String("stepType")
		if stepType != "" && !IsActiveStepType(stepType) {
			step["retired"] = true
			step["stepStatus"] = "retired"
			step["stepTypeLabel"] = contract.RetiredStepTypeLabel
		}
		if nested := step.Objects("steps"); len(nested) > 0 {
			AnnotateRetiredSteps(nested)
		}
	}
}
