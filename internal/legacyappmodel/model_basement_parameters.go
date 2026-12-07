package legacyappmodel

import (
	"strings"

	"gopkg.in/yaml.v3"
)

// The original model declares agentHosts references as strings containing
// JSON. Existing clients can also supply the same host list as a typed array.
func modelParameterMatches(model, decl, value document) bool {
	if value["value"] == nil {
		return false
	}
	want, got := decl.string("type"), value.string("type")
	if want == got {
		return true
	}
	return want == "string" && got == "hosts" && hasBasementHostParameter(model, decl.string("name"), 0)
}

func hasBasementHostParameter(model document, name string, depth int) bool {
	if name == "" || depth >= 30 {
		return false
	}
	for _, step := range model.objects("steps") {
		if step["disable"] == true {
			continue
		}
		switch step.string("stepType") {
		case "installBasement":
			if step.string("type") == "agent" && strings.TrimSpace(step.string("agentHosts")) == "${"+name+"}" {
				return true
			}
		case "common":
			raw := step.string("yamlString")
			if strings.Contains(raw, "installBasement") && strings.Contains(raw, name) {
				var child map[string]any
				if yaml.Unmarshal([]byte(raw), &child) == nil && hasBasementHostParameter(document(child), name, depth+1) {
					return true
				}
			}
		}
	}
	return false
}

func (values deploymentFieldValues) basementHostText(text string, limit int) (string, error) {
	for _, ref := range controlVariable.FindAllStringSubmatch(text, -1) {
		key := ref[1] + ref[2]
		if basementSecretField(ref[4]) || values.own[key].string("type") == "pwd" {
			return "", modelError("基础组件主机信息不能引用登录凭据")
		}
		prefix, local, ok := strings.Cut(key, ".")
		if ok {
			for _, peer := range values.peers[prefix] {
				if peer.inputs[local].string("type") == "pwd" {
					return "", modelError("基础组件主机信息不能引用登录凭据")
				}
			}
		}
	}
	return values.text(text, limit)
}

// Expand JSON string values after parsing, so input values containing quotes
// cannot change the shape of the host list.
func resolveBasementMetadata(value any, fields deploymentFieldValues) (any, error) {
	switch v := value.(type) {
	case string:
		return fields.basementHostText(v, basementHostInputLimit)
	case document:
		return resolveBasementMetadata(map[string]any(v), fields)
	case map[string]any:
		for key, x := range v {
			if basementSecretField(key) {
				delete(v, key)
				continue
			}
			out, err := resolveBasementMetadata(x, fields)
			if err != nil {
				return nil, err
			}
			v[key] = out
		}
	case []any:
		for i, x := range v {
			out, err := resolveBasementMetadata(x, fields)
			if err != nil {
				return nil, err
			}
			v[i] = out
		}
	}
	return value, nil
}
