package legacydelivery

import (
	"regexp"
	"strconv"
	"strings"
	"unicode/utf16"
)

var cjkIdentifier = regexp.MustCompile("^[一-龥a-zA-Z0-9._-]*$")
var asciiIdentifier = regexp.MustCompile("^[a-zA-Z0-9._-]*$")

type fieldRule struct {
	key, label, missing, patternMessage string
	max                                 int
	pattern                             *regexp.Regexp
}

func checkFields(in object, rules ...fieldRule) string {
	for _, f := range rules {
		v := str(in[f.key])
		if f.missing != "" && strings.TrimSpace(v) == "" {
			return f.missing
		}
		if f.max > 0 && len(utf16.Encode([]rune(v))) > f.max {
			return f.label + "长度不能超过" + strconv.Itoa(f.max) + "个字符"
		}
		if f.pattern != nil && !f.pattern.MatchString(v) {
			return f.patternMessage
		}
	}
	return ""
}
func validateProject(in object, update bool) string {
	id := fieldRule{key: "id", label: "id", max: 64}
	if update {
		id.missing = "id不能为空"
	}
	return checkFields(in, id, fieldRule{"name", "名字", "名字不能为空", "名字只能由只能由中文、英文、数字和._-组成", 255, cjkIdentifier}, fieldRule{"version", "版本", "", "版本只能由只能由英文、数字和._-组成", 64, asciiIdentifier}, fieldRule{key: "envConfigPath", label: "环境配置路径", max: 800}, fieldRule{"type", "类型", "类型不能为空", "类型只能由只能由英文、数字和._-组成", 64, asciiIdentifier}, fieldRule{key: "description", label: "描述", max: 255})
}
func validateStage(in object, progress bool) string {
	idMessage, stageValidator, statusLabel, statusMessage := "id不能为空", asciiIdentifier, "状态", ""
	if progress {
		idMessage, stageValidator, statusLabel, statusMessage = "主键不能为空", cjkIdentifier, "阶段状态", "阶段状态不能为空"
	}
	return checkFields(in, fieldRule{key: "id", label: "id", missing: idMessage, max: 64}, fieldRule{"stage", "阶段", "阶段不能为空", "阶段只能由只能由中文、英文、数字和._-组成", 64, stageValidator}, fieldRule{"stageStatus", statusLabel, statusMessage, statusLabel + "只能由只能由英文、数字和._-组成", 64, asciiIdentifier})
}
func validateHistory(in object) string {
	return checkFields(in, fieldRule{key: "id", label: "id", missing: "id不能为空", max: 64}, fieldRule{"stage", "阶段", "阶段不能为空", "阶段只能由只能由中文、英文、数字和._-组成", 64, cjkIdentifier}, fieldRule{"operateType", "操作类型", "操作类型不能为空", "操作类型只能由只能由中文、英文、数字和._-组成", 64, cjkIdentifier}, fieldRule{key: "operateResult", missing: "操作结果不能为空"})
}
