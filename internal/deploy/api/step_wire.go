package api

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"strconv"
	"strings"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/hostaction"
	"hiops/internal/execution"
	"hiops/internal/execution/hoststep"
	"hiops/internal/httpx"
	"hiops/internal/keyring"
	"hiops/internal/store"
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
	if hoststep.Fields(st.Type) != nil {
		alias("executeUser", "execUser")
		alias("hostInfos", "hosts")
		if st.flat {
			hostaction.Normalize(st.Type, st.Config, func(k, msg string) { st.issue(st.property(k), msg) })
		}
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
	return st.flat && !(st.fromStore && (hoststep.Fields(st.Type) != nil || st.Type == "sqlTool" || repositorySource(st.Config)))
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

const (
	credentialField        = "v1HostCredential"
	legacyPlainPasswordMsg = "旧口令需要重新设置"
)

// Only the storage decoder can supply an encrypted credential. A submitted
// marker is resolved separately against the revision-checked source.
func (st *TemplateStep) readHostCredential() {
	if hoststep.Fields(st.Type) == nil {
		return
	}
	if _, ok := st.Config["password"]; ok {
		delete(st.Config, "password")
		st.issue(st.property("password"), legacyPlainPasswordMsg)
	}
	if v, ok := st.Config[credentialField]; ok {
		st.sealedPassword, _ = v.(string)
		if st.sealedPassword == "" || (st.Type != "addUser" && st.Type != "updateUser") {
			st.issue(st.property("password"), "口令记录无效")
		}
		delete(st.Config, credentialField)
	}
}

const legacyCustomReason = "此旧主机操作包含自定义执行内容，请明确删除或重新创建替换步骤"

func hasLegacyValue(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case string:
		return strings.TrimSpace(x) != ""
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	default:
		return true
	}
}

// Inspect the original stored attributes, never a client-supplied marker.
// A model command may replace the default built-in entirely, and ambiguous
// aliases or unmodeled legacy attributes must stay read-only instead of being
// silently dropped on GET -> PUT.
func (st TemplateStep) legacyCustom() bool {
	if !st.fromStore {
		return false
	}
	fields := hoststep.Fields(st.Type)
	if fields == nil {
		return false
	}
	for _, obj := range []map[string]any{st.Config, st.extra} {
		for k, v := range obj {
			switch strings.ToLower(k) {
			case "script", "scriptcontent", "scriptid", "scriptdigest", "scriptparams", "params", "exportparams", "outparam", "outputs", "command", "homedir":
				if hasLegacyValue(v) {
					return true
				}
			}
		}
	}
	for _, fe := range st.inputErrors {
		if fe.Message != legacyPlainPasswordMsg {
			return true
		}
	}
	for k, v := range st.extra {
		if !stepMetadata(k) && hasLegacyValue(v) {
			return true
		}
	}
	declared := make(map[string]hoststep.Field, len(fields))
	for _, f := range fields {
		declared[f.Key] = f
	}
	for k, v := range st.Config {
		if k == credentialField {
			continue
		}
		f, ok := declared[k]
		if !ok {
			if hasLegacyValue(v) {
				return true
			}
			continue
		}
		switch f.Type {
		case "hosts":
			if v != nil {
				if _, _, valid := contract.FormatHostParamValue(v); !valid {
					return true
				}
			}
		case "array":
			if v == nil {
				continue
			}
			rows, ok := v.([]any)
			if !ok {
				return true
			}
			rowDeclared := make(map[string]bool, len(f.Fields))
			for _, rf := range f.Fields {
				rowDeclared[rf.Key] = true
			}
			for _, item := range rows {
				m, ok := item.(map[string]any)
				if !ok || m == nil {
					return true
				}
				for rk, rv := range m {
					if !rowDeclared[rk] {
						if hasLegacyValue(rv) {
							return true
						}
						continue
					}
					if rv != nil {
						if _, isStr := rv.(string); !isStr {
							return true
						}
					}
				}
			}
		case "string":
			if v != nil {
				if _, isStr := v.(string); !isStr {
					return true
				}
			}
		}
	}
	return false
}

// The HTTP editor still uses type/config. Only the persistence boundary emits
// stepType with direct attributes. Do not write a shadow copy of the config.
func (st TemplateStep) MarshalJSON() ([]byte, error) {
	if st.legacyCustom() {
		type display TemplateStep
		st.Config, st.extra, st.SourceComponent = nil, nil, nil
		return json.Marshal(struct {
			display
			LegacyCustom bool `json:"legacyCustom"`
		}{display(st), true})
	}
	if hoststep.Fields(st.Type) != nil || st.Type == "fileOps" || st.Type == "userOps" {
		st.Config = hostaction.Public(st.Type, st.Config, st.sealedPassword != "")
		st.extra = nil
	}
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
		if hoststep.Fields(st.Type) != nil {
			delete(obj, "password")
			delete(obj, "passwordSet")
			// Keep only the selected host identities. An old hostInfos row can
			// contain unrelated private inventory attributes.
			if text, present, ok := contract.FormatHostParamValue(st.Config["hosts"]); present && ok {
				if strings.Contains(text, "${") {
					obj["hosts"] = text
				} else {
					obj["hosts"] = strings.Split(text, ",")
				}
			}
			if st.sealedPassword != "" {
				obj[credentialField] = st.sealedPassword
			}
		}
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

// Bind a retained password to a specific account and host selection. The
// model revision covers the sealed bytes. A new version of the same template
// can retain them without decrypting them during an edit.
func credentialBinding(st TemplateStep) string {
	hosts, _, _ := contract.FormatHostParamValue(st.Config["hosts"])
	b, _ := json.Marshal([]any{st.Key, st.Type, st.Config["execUser"], st.Config["userName"], hosts})
	return store.TokenDigest(string(b))
}

func hostOwner(env, app, id string, st TemplateStep) string {
	b, _ := json.Marshal([]string{env, app, id, credentialBinding(st)})
	return "deploy-host-v1/" + store.TokenDigest(string(b))
}

func preserveHostCredentials(steps, source []TemplateStep) {
	byBinding := map[string]string{}
	for _, st := range source {
		if st.sealedPassword != "" && len(st.inputErrors) == 0 {
			byBinding[credentialBinding(st)] = st.sealedPassword
		}
	}
	for i := range steps {
		st := &steps[i]
		if st.Config["passwordSet"] != true || st.Key == "" {
			continue
		}
		if _, exists := st.Config["password"]; exists {
			continue
		}
		if sealed := byBinding[credentialBinding(*st)]; sealed != "" {
			st.sealedPassword = sealed
			delete(st.Config, "passwordSet")
		}
	}
}

func (s templateWriter) sealHostCredentials(w http.ResponseWriter, base templateSnapshot, req TemplateRecord) bool {
	for i := range req.Steps {
		st := &req.Steps[i]
		if hoststep.Fields(st.Type) == nil {
			continue
		}
		if st.sealedPassword != "" && (base.ID != req.ID || base.storedApp != s.app) {
			httpx.FailField(w, fmt.Sprintf("steps[%d].config.password", i), "复制模板时请重新设置口令")
			return false
		}
		if pass, ok := st.Config["password"].(string); ok {
			raw, err := keyring.SealCredential(s.key, hostOwner(s.env, s.app, req.ID, *st), pass)
			if err != nil {
				httpx.FailField(w, fmt.Sprintf("steps[%d].config.password", i), hoststep.MissingKey)
				return false
			}
			st.sealedPassword = base64.StdEncoding.EncodeToString(raw)
			delete(st.Config, "password")
		}
	}
	return true
}
