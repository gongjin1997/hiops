package platform

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"
)

// nativeTemplateGrammar checks the declaration envelope understood by the
// local deployment model. Provider resource types and expressions remain opaque.
func nativeTemplateGrammar(document portalInput, checkValues bool) portalInput {
	result := portalInput{
		"success": true, "source": "native", "scope": "declarations", "providerGrammarChecked": false,
	}
	invalid := func(code string) portalInput {
		result["success"] = false
		result["code"] = code
		return result
	}
	meta := mapField(document, "metadata")
	name, _ := meta["name"].(string)
	if strings.TrimSpace(name) == "" || len([]rune(name)) > 255 {
		return invalid("INVALID_METADATA_NAME")
	}
	spec := mapField(document, "spec")
	if document["spec"] != nil && spec == nil {
		return invalid("INVALID_SPEC")
	}
	if document["inputs"] == nil && spec == nil {
		return invalid("MISSING_DECLARATIONS")
	}
	if !nativeTemplateInputs(document, "inputs", checkValues) {
		return invalid("INVALID_INPUTS")
	}
	if !nativeTemplateInputs(spec, "data", checkValues) {
		return invalid("INVALID_SPEC_DATA")
	}
	return result
}

func nativeTemplateInputs(parent portalInput, field string, checkValues bool) bool {
	if parent[field] == nil {
		return true
	}
	values := mapField(parent, field)
	if values == nil {
		return false
	}
	for name := range values {
		entry := mapField(values, name)
		if strings.TrimSpace(name) == "" || entry == nil {
			return false
		}
		kind, ok := entry["type"].(string)
		if entry["type"] != nil && !ok {
			return false
		}
		if value := entry["value"]; checkValues && value != nil && !nativeTemplateValueType(kind, value) {
			return false
		}
	}
	return true
}

func nativeTemplateValueType(kind string, value any) bool {
	// Values supplied by mappings can be text even when the declaration is
	// numeric or boolean. Blanks and unresolved expressions go to parameter validation.
	text, isText := value.(string)
	if isText && (strings.TrimSpace(text) == "" || engineeringExpression.MatchString(text)) {
		return true
	}
	kind = strings.ToLower(strings.TrimSpace(kind))
	switch kind {
	case "string":
		return isText
	case "boolean", "bool":
		_, isBool := value.(bool)
		return isBool || isText && (strings.EqualFold(text, "true") || strings.EqualFold(text, "false"))
	case "integer", "int", "number", "float":
		switch value.(type) {
		case json.Number, int, int64, uint64, float64, string:
			number := engineeringTemplateValue(value)
			if kind == "integer" || kind == "int" {
				_, err := strconv.ParseInt(number, 10, 64)
				return err == nil
			}
			n, err := strconv.ParseFloat(number, 64)
			return err == nil && !math.IsInf(n, 0) && !math.IsNaN(n)
		default:
			return false
		}
	case "array", "list", "object", "map":
		if isText {
			if json.Unmarshal([]byte(text), &value) != nil {
				return false
			}
		}
		if kind == "array" || kind == "list" {
			array, ok := value.([]any)
			return ok && array != nil
		}
		object, ok := value.(map[string]any)
		return ok && object != nil
	default:
		// Unknown types belong to the provider dialect.
		return true
	}
}

func templateGrammarFailure(grammar portalInput) portalInput {
	return portalInput{
		"status": "fail", "message": "校验失败，请查看校验结果明细信息",
		"result": portalInput{"grammarCheckResult": grammar},
	}
}

func engineeringProviderGrammarSuccess(value any) bool {
	switch result := value.(type) {
	case bool:
		return result
	case string:
		return strings.EqualFold(result, "true") || result == "1"
	case json.Number:
		return result == "1"
	case float64:
		return result == 1
	default:
		return false
	}
}
