package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"strconv"
	"strings"

	"hiops/internal/execution"
	"hiops/internal/httpx"
)

// UnmarshalJSON keeps non-string values intact, including large numeric extension IDs.
// Shape errors are attached to the step so callers can report indexed 422 fields.
func (st *TemplateStep) UnmarshalJSON(raw []byte) error {
	*st = TemplateStep{}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var obj map[string]any
	if err := dec.Decode(&obj); err != nil || obj == nil {
		st.issue("type", "步骤须为对象")
		return nil
	}
	_, st.flat = obj["stepType"]
	typ, name := "type", "name"
	if st.flat {
		typ, name = "stepType", "stepName"
		for _, k := range []string{"type", "config", "name"} {
			if _, ok := obj[k]; ok {
				st.issue(k, "不能混用两种步骤格式")
			}
		}
	}
	take := func(k string, dst any) {
		v, exists := obj[k]
		if !exists {
			return
		}
		delete(obj, k)
		b, _ := json.Marshal(v)
		if v == nil || json.Unmarshal(b, dst) != nil {
			st.issue(k, "字段类型无效")
		}
	}
	take(typ, &st.Type)
	take(name, &st.Name)
	take("key", &st.Key)
	take("disable", &st.Disable)
	if obj["sourceComponent"] != nil {
		take("sourceComponent", &st.SourceComponent)
	}
	delete(obj, "sourceComponent")
	if _, ok := obj["disabled"]; ok {
		st.issue("disabled", "模板步骤的禁用字段为 disable")
	}
	if obj["dependsOn"] != nil {
		take("dependsOn", &st.DependsOn)
	}
	delete(obj, "dependsOn")
	if pol, ok := obj["policy"]; ok {
		delete(obj, "policy")
		if m, ok := pol.(map[string]any); ok {
			for key, value := range m {
				b, _ := json.Marshal(map[string]any{key: value})
				policyDecoder := json.NewDecoder(bytes.NewReader(b))
				policyDecoder.DisallowUnknownFields()
				if value == nil || policyDecoder.Decode(&st.Policy) != nil || key == "timeoutSeconds" && st.Policy.TimeoutSeconds <= 0 {
					st.issue("policy."+key, "策略字段类型无效")
				}
			}
		} else if pol != nil {
			st.issue("policy", "执行策略须为对象")
		}
	}
	if v, ok := obj["timeOut"]; ok {
		delete(obj, "timeOut")
		if v != "" {
			n, err := strconv.Atoi(fmt.Sprint(v))
			if err != nil || n < 1 || n > 604800 || (st.Policy.TimeoutSeconds != 0 && st.Policy.TimeoutSeconds != n) {
				st.issue("timeOut", "超时须为 1 至 604800 秒且不能与策略冲突")
			} else {
				st.Policy.TimeoutSeconds = n
			}
		}
	}
	if st.flat {
		st.Config = obj
	} else {
		if cfg, ok := obj["config"]; ok {
			if cfg != nil {
				if m, ok := cfg.(map[string]any); ok {
					st.Config = m
				} else {
					st.issue("config", "步骤属性须为对象")
				}
			}
			delete(obj, "config")
		}
		for key := range obj {
			if !stepMetadata(key) && !legacyHostPlaceholder(st.Type, key, obj[key]) {
				st.issue(key, "请将类型专用字段放入 config")
			}
		}
		st.extra = obj
	}
	st.Type = strings.TrimSpace(st.Type)
	st.normalizeKeys()
	st.checkAPIWire(raw)
	return nil
}

func (st *TemplateStep) issue(k, msg string) {
	st.inputErrors = append(st.inputErrors, httpx.FieldError{Field: k, Message: msg})
}

func (st *TemplateStep) normalizeKeys() {
	alias := func(old, key string) {
		v, ok := st.Config[old]
		if !ok {
			return
		}
		if _, dup := st.Config[key]; dup {
			st.issue(st.property(old), "请勿同时指定 "+key+" 和 "+old)
			return
		}
		if st.aliases == nil {
			st.aliases = map[string]string{}
		}
		st.aliases[key] = old
		st.Config[key] = v
		delete(st.Config, old)
	}
	switch st.Type {
	case "script":
		alias("script", "scriptContent")
		alias("executeUser", "execUser")
		alias("hostInfos", "hosts")
	case "sendFile":
		alias("sourcePath", "filePath")
		alias("path", "targetPath")
		alias("hostInfos", "hosts")
	case "sleepStep":
		alias("sleepSecond", "seconds")
	}
	for k := range st.Config {
		if reservedStepKey(k) {
			st.issue(st.property(k), "公共字段不能写在步骤属性中")
		}
	}
	// Preserve legacy step metadata separately from strict SQL inputs.
	if st.flat {
		for k, v := range st.Config {
			if stepMetadata(k) || legacyHostPlaceholder(st.Type, k, v) {
				if st.extra == nil {
					st.extra = map[string]any{}
				}
				st.extra[k] = v
				delete(st.Config, k)
			}
		}
	}
}

// PrepareSteps adds this marker even to non-host steps. Preserve the exact
// historical marker on round trips, never pass it as a step input parameter.
func legacyHostPlaceholder(typ, key string, v any) bool {
	switch typ {
	case "sqlTool", "startStep", "sleepStep":
		return key == "hostInfos" && v == `[{"hostName":"default","ip":"default"}]`
	}
	return false
}

func stepMetadata(k string) bool {
	switch k {
	case "stepId", "id", "description", "descInfo", "stepDesc", "position", "isError", "updatedAt", "createdAt":
		return true
	}
	return false
}

func reservedStepKey(k string) bool {
	switch k {
	case "stepType", "stepName", "type", "name", "key", "policy", "config", "dependsOn", "disable", "disabled", "timeOut", "sourceComponent":
		return true
	}
	return false
}

func (st TemplateStep) flatErrors() bool {
	// Save-as and admission use the editor's field path for stored selectors.
	// A flat JSON import still points at the submitted flat key.
	return st.flat && !(st.fromStore && (st.Type == "sqlTool" || repositorySource(st.Config)))
}

func (st TemplateStep) property(k string) string {
	if alias := st.aliases[k]; alias != "" {
		k = alias
	}
	if st.flatErrors() {
		return k
	}
	return "config." + k
}

// The HTTP editor still uses type/config. Only the persistence boundary emits
// stepType with direct attributes. Do not write a shadow copy of the config.
func (st TemplateStep) MarshalJSON() ([]byte, error) {
	// Never expose an old connection string or secret as a newly visible
	// flat attribute. Existing stored steps still use their original dispatch.
	if st.Type == "sqlTool" && st.fromStore {
		cfg := map[string]any{}
		for _, f := range stepFields(st.Type) {
			if v, exists := st.Config[f.Key]; exists {
				cfg[f.Key] = v
			}
		}
		st.Config = cfg
		extra := map[string]any{}
		for k, v := range st.extra {
			if stepMetadata(k) || legacyHostPlaceholder(st.Type, k, v) {
				extra[k] = v
			}
		}
		st.extra = extra
	}
	if st.Type == "sendFile" && st.Config["content"] != nil && st.Config["targetPath"] != nil {
		st.Config = maps.Clone(st.Config)
		st.Config["path"] = st.Config["targetPath"]
		delete(st.Config, "targetPath")
	}
	// Keep the old imported file pair distinguishable on GET -> PUT.
	if st.Type == "sendFile" && st.Config["filePath"] != nil && st.Config["kittingFile"] != nil && (st.flat || st.aliases["hosts"] == "hostInfos") {
		st.Config = maps.Clone(st.Config)
		st.Config["hostInfos"] = st.Config["hosts"]
		delete(st.Config, "hosts")
	}
	type wire TemplateStep
	if len(st.extra) == 0 {
		return json.Marshal(wire(st))
	}
	m := maps.Clone(st.extra)
	m["key"], m["type"], m["name"], m["disable"], m["policy"] = st.Key, st.Type, st.Name, st.Disable, st.Policy
	if st.SourceComponent != nil {
		m["sourceComponent"] = st.SourceComponent
	}
	if len(st.DependsOn) > 0 {
		m["dependsOn"] = st.DependsOn
	}
	if len(st.Config) > 0 {
		m["config"] = st.Config
	}
	return json.Marshal(m)
}

func storedSteps(steps []TemplateStep) []map[string]any {
	out := make([]map[string]any, 0, len(steps))
	for _, st := range steps {
		obj := map[string]any{}
		maps.Copy(obj, st.extra)
		maps.Copy(obj, st.Config)
		rename := func(k, old string) {
			if v, ok := obj[k]; ok {
				obj[old] = v
				delete(obj, k)
			}
		}
		if st.Type == "script" {
			rename("scriptContent", "script")
		}
		if st.Type == "script" || st.Type == "sendFile" {
			if v, ok := obj["hosts"].(string); ok && (strings.HasPrefix(v, "${") || st.aliases["hosts"] == "hostInfos") {
				rename("hosts", "hostInfos")
			}
		}
		obj["stepType"], obj["stepName"], obj["key"], obj["disable"] = st.Type, st.Name, st.Key, st.Disable
		if st.SourceComponent != nil {
			obj["sourceComponent"] = st.SourceComponent
		}
		if len(st.DependsOn) > 0 {
			obj["dependsOn"] = st.DependsOn
		}
		policy := st.Policy
		if policy.TimeoutSeconds > 0 {
			obj["timeOut"] = strconv.Itoa(policy.TimeoutSeconds)
			policy.TimeoutSeconds = 0
		}
		if policy != (execution.StepPolicy{}) {
			obj["policy"] = policy
		}
		out = append(out, obj)
	}
	return out
}
