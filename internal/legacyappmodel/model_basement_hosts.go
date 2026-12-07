package legacyappmodel

import (
	"encoding/json"
	"io"
	"strings"
)

func removeInstallLoginFields(data document, removed map[string]bool, keys ...string) bool {
	changed := false
	for _, key := range keys {
		value, exists := data[key]
		if !exists {
			continue
		}
		if expression, ok := value.(string); ok && removed != nil {
			for _, match := range parameter.FindAllStringSubmatch(expression, -1) {
				removed[match[1]] = true
			}
		}
		delete(data, key)
		changed = true
	}
	return changed
}

// Basement templates from the original API store agentHosts as JSON text.
// Inline YAML can supply an already-decoded sequence. Preserve the wire shape,
// the host order and the original non-credential metadata in either form.
func cleanBasementAgentHosts(step document, removed map[string]bool) (bool, error) {
	value := step["agentHosts"]
	if value == nil {
		return false, nil
	}
	text, encoded := value.(string)
	var raw []byte
	if encoded {
		field := strings.TrimSpace(text)
		if field == "" || controlVariable.FindString(field) == field {
			return false, nil
		}
		raw = []byte(field)
	} else {
		var err error
		raw, err = json.Marshal(value)
		if err != nil {
			return false, modelError("基础组件的 agentHosts 须为主机数组或参数引用")
		}
	}
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.UseNumber()
	var hosts []document
	if decoder.Decode(&hosts) != nil || hosts == nil || decoder.Decode(new(any)) != io.EOF {
		return false, modelError("基础组件的 agentHosts 须为主机数组或参数引用")
	}
	changed := false
	for _, host := range hosts {
		if host == nil {
			return false, modelError("基础组件的主机项须为对象")
		}
		if removeBasementHostSecrets(map[string]any(host), removed) {
			changed = true
		}
	}
	if changed {
		if encoded {
			contents, err := json.Marshal(hosts)
			if err != nil {
				return false, err
			}
			step["agentHosts"] = string(contents)
		} else {
			step["agentHosts"] = hosts
		}
	}
	return changed, nil
}

func removeBasementHostSecrets(value any, removed map[string]bool) bool {
	changed := false
	switch v := value.(type) {
	case map[string]any:
		for key, item := range v {
			if basementSecretField(key) {
				removeInstallLoginFields(document(v), removed, key)
				changed = true
			} else if removeBasementHostSecrets(item, removed) {
				changed = true
			}
		}
	case []any:
		for _, item := range v {
			if removeBasementHostSecrets(item, removed) {
				changed = true
			}
		}
	}
	return changed
}
