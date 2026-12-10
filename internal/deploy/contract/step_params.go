package contract

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"
	"unicode/utf16"

	"gopkg.in/yaml.v3"
)

// Validate every row of the saved template. Preserve its order, repeated IDs,
// and literal value bytes for the configuration service to interpret.
func ReadModelUpdateConfigItems(step Document) ([]ModelUpdateConfigItem, error) {
	var rows []Document
	switch values := step["configs"].(type) {
	case []any:
		if values != nil {
			rows = make([]Document, len(values))
			for i, value := range values {
				switch row := value.(type) {
				case map[string]any:
					rows[i] = row
				case Document:
					rows[i] = row
				}
			}
		}
	case []Document:
		rows = values
	}
	if rows == nil {
		return nil, ModelError("更新配置的 configs 须为数组")
	}
	items := make([]ModelUpdateConfigItem, 0, len(rows))
	for i, row := range rows {
		if row == nil {
			return nil, ModelError(fmt.Sprintf("更新配置第 %d 项须为对象", i+1))
		}
		var item ModelUpdateConfigItem
		for _, field := range []struct {
			key  string
			dest *string
		}{{"key", &item.Key}, {"value", &item.Value}, {"type", &item.Type}, {"name", &item.Name}, {"pid", &item.PID}} {
			key := field.key
			value, ok := row[key].(string)
			if !ok && row[key] != nil {
				var encoded bytes.Buffer
				encoder := json.NewEncoder(&encoded)
				encoder.SetEscapeHTML(false)
				if err := encoder.Encode(row[key]); err == nil {
					value = strings.TrimSuffix(encoded.String(), "\n")
				}
			}
			*field.dest = value
			if strings.TrimSpace(value) == "" {
				return nil, ModelError(fmt.Sprintf("更新配置第 %d 项的 %s 须为非空字符串", i+1, key))
			}
		}
		items = append(items, item)
	}
	return items, nil
}

func DeriveParameters(steps []Document) ([]Document, []string) {
	params := make([]Document, 0)
	references := make([]string, 0)
	seen, produced := make(map[string]bool), make(map[string]bool)
	for _, step := range steps {
		keys := make([]string, 0, len(step))
		for key := range step {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			if step.String("stepType") == "updateConfig" && key != "configs" && key != "hostInfos" {
				continue
			}
			value := step[key]
			// UpdateConfigStepModel.stringParams derives UI inputs only from
			// the values. The execution-time normal-field pass covers every row.
			if key == "configs" && step.String("stepType") == "updateConfig" {
				values := []string{}
				items, _ := ReadModelUpdateConfigItems(step)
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
			for _, match := range ParameterRegex.FindAllSubmatch(fromFile, -1) {
				name := string(match[1])
				if prefix, _, found := strings.Cut(name, "."); found && !slices.Contains(references, prefix) {
					references = append(references, prefix)
				}
				if step["disable"] == true || key == "script" || key == "outParam" || key == "outPuts" || key == "stepParams" || produced[name] || seen[name] {
					continue
				}
				paramType := "string"
				if key == "hostInfos" || len(match[2]) > 0 {
					paramType = "hosts"
				}
				params = append(params, Document{"name": name, "type": paramType, "desc": "[" + step.String("stepName") + "]步骤使用参数."})
				seen[name] = true
			}
		}
		if step["disable"] == true {
			continue
		}
		if step.String("stepType") == "app" {
			for _, param := range step.Objects("stepParams") {
				name := param.String("name")
				if name != "" && !produced[name] && !seen[name] {
					params = append(params, param)
					seen[name] = true
				}
			}
		}
		for _, key := range []string{"outParam", "output", "outPut"} {
			if name := step.String(key); name != "" {
				produced[name] = true
			}
		}
		for _, output := range step.Objects("outPuts") {
			produced[output.String("key")] = true
		}
		if step.String("stepType") == "sleepStep" {
			for _, output := range step.Objects("dependList") {
				produced[output.String("mappingKey")] = true
			}
		}
	}
	return params, references
}

// StripModelInstallCredentials removes only the old remote-login fields.
// Preserves unrelated steps and the exact text of common YAML unless it
// actually contains credentials to omit.
func StripModelInstallCredentials(step Document) error {
	_, err := CleanInstallFields(step, 0, nil)
	return err
}

func CleanInstallFields(step Document, depth int, removed map[string]bool) (bool, error) {
	switch step.String("stepType") {
	case "installMinion":
		return RemoveInstallLoginFields(step, removed, "pwd", "user", "portal"), nil
	case "common":
	default:
		return false, nil
	}
	raw := step.String("yamlString")
	if raw == "" {
		return false, nil
	}
	if depth >= 30 || len(utf16.Encode([]rune(raw))) > 20000 {
		return false, ModelError("组合步骤超过嵌套或长度限制")
	}
	dec := yaml.NewDecoder(strings.NewReader(raw))
	var body map[string]any
	if dec.Decode(&body) != nil || dec.Decode(new(any)) != io.EOF {
		if strings.Contains(raw, "installMinion") {
			return false, ModelError("包含节点安装的组合步骤须为单个有效 YAML 对象")
		}
		return false, nil
	}
	children, _ := body["steps"].([]any)
	changed := false
	for _, item := range children {
		child, _ := item.(map[string]any)
		ok, err := CleanInstallFields(Document(child), depth+1, removed)
		if err != nil {
			return false, err
		}
		changed = changed || ok
	}
	if changed {
		// JSON is valid single-document YAML. Encoding the decoded object also
		// drops comments around removed login fields without copying their text.
		raw, err := json.Marshal(body)
		if err != nil {
			return false, ModelError("节点安装组合步骤无法保存")
		}
		step["yamlString"] = string(raw)
	}
	return changed, nil
}

// NormalizeInstallDeclarations ensures previously generated declarations for
// pwd/user/portal do not require a secret on a subsequent run while keeping
// independently declared or still-used inputs.
func NormalizeInstallDeclarations(model Document, steps []Document) error {
	removed := map[string]map[string]bool{}
	for _, step := range steps {
		keys := map[string]bool{}
		if _, err := CleanInstallFields(step, 0, keys); err != nil {
			return err
		}
		for key := range keys {
			if removed[key] == nil {
				removed[key] = map[string]bool{}
			}
			removed[key]["["+step.String("stepName")+"]步骤使用参数."] = true
		}
	}
	if len(removed) == 0 {
		return nil
	}
	current, _ := DeriveParameters(steps)
	for _, p := range current {
		delete(removed, p.String("name"))
	}
	if len(removed) == 0 {
		return nil
	}
	old := model.Objects("stepParams")
	next := make([]any, 0, len(old))
	for _, param := range old {
		if len(param) == 3 && removed[param.String("name")][param.String("desc")] {
			continue
		}
		next = append(next, map[string]any(param))
	}
	model["stepParams"] = next
	return nil
}
