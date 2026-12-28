package api

import (
	"bytes"
	"database/sql"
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
	switch st.Type {
	case "script":
		alias("script", "scriptContent")
		alias("executeUser", "execUser")
		alias("hostInfos", "hosts")
	case "sendFile":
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

const passwordRefField = "passwordRef"

// Only the storage decoder can supply a password reference. A submitted
// marker is resolved separately against the revision-checked source.
func (st *TemplateStep) readHostAction() {
	if hoststep.Fields(st.Type) == nil {
		return
	}
	if v, ok := st.Config[passwordRefField]; ok {
		st.passwordRef, _ = v.(string)
		if st.passwordRef == "" || (st.Type != "addUser" && st.Type != "updateUser") {
			st.issue(st.property("password"), "口令记录无效")
		}
		delete(st.Config, passwordRefField)
	}
	invalid := len(st.inputErrors) > 0
	if _, ok := st.Config["password"]; ok {
		delete(st.Config, "password")
		st.issue(st.property("password"), "口令记录无效，请重新填写")
	}
	if invalid || hostaction.Public(st.Type, st.Config, false) == nil {
		st.issue("type", "主机操作的字段或格式无效，请重新配置")
		st.Config, st.SourceComponent, st.passwordRef = nil, nil, ""
	}
}

// The HTTP editor still uses type/config. Only the persistence boundary emits
// stepType with direct attributes. Do not write a shadow copy of the config.
func (st TemplateStep) MarshalJSON() ([]byte, error) {
	if hoststep.Fields(st.Type) != nil || st.Type == "fileOps" || st.Type == "userOps" {
		st.Config = hostaction.Public(st.Type, st.Config, st.passwordRef != "")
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
			if st.passwordRef != "" {
				obj[passwordRefField] = st.passwordRef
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

// stepDigest binds a stored password to one step, account and host selection.
// The template revision covers the reference, so a new password is a new
// revision, and a new version of the same template can keep the old one.
func stepDigest(st TemplateStep) string {
	hosts, _, _ := contract.FormatHostParamValue(st.Config["hosts"])
	b, _ := json.Marshal([]any{st.Key, st.Type, st.Config["execUser"], st.Config["userName"], hosts})
	return store.TokenDigest(string(b))
}

// PasswordOwner binds a host account password to its environment, template and step.
func PasswordOwner(env, templateID, stepDigest string) string {
	return "deploy-host-password/" + env + "/" + templateID + "/" + stepDigest
}

func preserveHostCredentials(steps, source []TemplateStep) {
	byBinding := map[string]string{}
	for _, st := range source {
		if st.passwordRef != "" && len(st.inputErrors) == 0 {
			byBinding[stepDigest(st)] = st.passwordRef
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
		if ref := byBinding[stepDigest(*st)]; ref != "" {
			st.passwordRef = ref
			delete(st.Config, "passwordSet")
		}
	}
}

func (s templateWriter) storeHostPasswords(w http.ResponseWriter, r *http.Request, tx *sql.Tx, base templateSnapshot, req TemplateRecord) bool {
	for i := range req.Steps {
		st := &req.Steps[i]
		if hoststep.Fields(st.Type) == nil {
			continue
		}
		if st.passwordRef != "" && (base.ID != req.ID || base.storedApp != s.app) {
			httpx.FailField(w, fmt.Sprintf("steps[%d].config.password", i), "复制模板时请重新设置口令")
			return false
		}
		if pass, ok := st.Config["password"].(string); ok {
			digest := stepDigest(*st)
			sealed, err := keyring.SealCredential(s.key, PasswordOwner(s.env, req.ID, digest), pass)
			if err != nil {
				httpx.FailField(w, fmt.Sprintf("steps[%d].config.password", i), hoststep.MissingKey)
				return false
			}
			st.passwordRef = store.UID()
			if _, err := tx.ExecContext(r.Context(), `INSERT INTO deploy_template_passwords(id,template_id,step_digest,sealed) VALUES($1,$2,$3,$4)`,
				st.passwordRef, req.ID, digest, sealed); err != nil {
				versionFailure(w, err)
				return false
			}
			delete(st.Config, "password")
		}
	}
	return true
}
