package wire

import (
	"regexp"
	"strconv"
	"strings"
	"unicode/utf16"
)

var CJKIdentifier = regexp.MustCompile("^[一-龥a-zA-Z0-9._-]*$")
var ASCIIIdentifier = regexp.MustCompile("^[a-zA-Z0-9._-]*$")

type FieldRule struct {
	Key, Label, Missing, PatternMessage string
	Max                                 int
	Pattern                             *regexp.Regexp
}

func CheckFields(in Object, rules ...FieldRule) string {
	for _, f := range rules {
		v := Str(in[f.Key])
		if f.Missing != "" && strings.TrimSpace(v) == "" {
			return f.Missing
		}
		if f.Max > 0 && len(utf16.Encode([]rune(v))) > f.Max {
			return f.Label + "长度不能超过" + strconv.Itoa(f.Max) + "个字符"
		}
		if f.Pattern != nil && !f.Pattern.MatchString(v) {
			return f.PatternMessage
		}
	}
	return ""
}

func ValidateProject(in Object, update bool) string {
	id := FieldRule{Key: "id", Label: "id", Max: 64}
	if update {
		id.Missing = "id不能为空"
	}
	return CheckFields(in, id, FieldRule{"name", "名字", "名字不能为空", "名字只能由只能由中文、英文、数字和._-组成", 255, CJKIdentifier}, FieldRule{"version", "版本", "", "版本只能由只能由英文、数字和._-组成", 64, ASCIIIdentifier}, FieldRule{Key: "envConfigPath", Label: "环境配置路径", Max: 800}, FieldRule{"type", "类型", "类型不能为空", "类型只能由只能由英文、数字和._-组成", 64, ASCIIIdentifier}, FieldRule{Key: "description", Label: "描述", Max: 255})
}

func ValidateStage(in Object, progress bool) string {
	idMessage, stageValidator, statusLabel, statusMessage := "id不能为空", ASCIIIdentifier, "状态", ""
	if progress {
		idMessage, stageValidator, statusLabel, statusMessage = "主键不能为空", CJKIdentifier, "阶段状态", "阶段状态不能为空"
	}
	return CheckFields(in, FieldRule{Key: "id", Label: "id", Missing: idMessage, Max: 64}, FieldRule{"stage", "阶段", "阶段不能为空", "阶段只能由只能由中文、英文、数字和._-组成", 64, stageValidator}, FieldRule{"stageStatus", statusLabel, statusMessage, statusLabel + "只能由只能由英文、数字和._-组成", 64, ASCIIIdentifier})
}

func ValidateHistory(in Object) string {
	return CheckFields(in, FieldRule{Key: "id", Label: "id", Missing: "id不能为空", Max: 64}, FieldRule{"stage", "阶段", "阶段不能为空", "阶段只能由只能由中文、英文、数字和._-组成", 64, CJKIdentifier}, FieldRule{"operateType", "操作类型", "操作类型不能为空", "操作类型只能由只能由中文、英文、数字和._-组成", 64, CJKIdentifier}, FieldRule{Key: "operateResult", Missing: "操作结果不能为空"})
}

func StageFinished(stage string) bool {
	return strings.EqualFold(stage, "success") || strings.EqualFold(stage, "sucess") || strings.EqualFold(stage, "fail")
}
