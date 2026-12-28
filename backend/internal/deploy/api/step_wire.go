package api

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"hiops/internal/deploy/apicall"
	"hiops/internal/deploy/configupdate"
	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/hostaction"
	"hiops/internal/execution"
	"hiops/internal/execution/hoststep"
	"hiops/internal/httpx"
	"hiops/internal/keyring"
	"hiops/internal/store"
)

// 模板、组件和产品包共用 type/config。错误留在步骤上，由调用方补全下标。
func (st *TemplateStep) UnmarshalJSON(raw []byte) error {
	*st = TemplateStep{}
	obj, dup, ok := httpx.JSONMembers(raw)
	if !ok {
		st.issue("type", "步骤须为对象")
		return nil
	}
	for key, value := range obj {
		if dup[key] || httpx.JSONNull(value) {
			st.issue(key, "字段重复或为空")
			continue
		}
		var dst any
		switch key {
		case "type":
			dst = &st.Type
		case "name":
			dst = &st.Name
		case "key":
			dst = &st.Key
		case "dependsOn":
			dst = &st.DependsOn
		case "disable":
			dst = &st.Disable
		case "sourceComponent":
			dst = &st.SourceComponent
		case "config":
			dst = &st.Config
		case "policy":
			fields, repeated, ok := httpx.JSONMembers(value)
			if !ok {
				st.issue(key, "执行策略须为对象")
				continue
			}
			for k, v := range fields {
				one, _ := json.Marshal(map[string]json.RawMessage{k: v})
				if repeated[k] || httpx.JSONNull(v) || httpx.StrictJSON(bytes.NewReader(one), &st.Policy) != nil || k == "timeoutSeconds" && st.Policy.TimeoutSeconds <= 0 {
					st.issue("policy."+k, "策略字段类型无效")
				}
			}
			continue
		default:
			st.issue(key, "步骤不支持此字段，类型专用字段请放入 config")
			continue
		}
		dec := json.NewDecoder(bytes.NewReader(value))
		dec.UseNumber()
		dec.DisallowUnknownFields()
		if dec.Decode(dst) != nil {
			st.issue(key, "字段类型无效")
		}
	}
	st.Type = strings.TrimSpace(st.Type)
	st.checkAPIWire(raw)
	return nil
}

func (st *TemplateStep) issue(k, msg string) {
	st.inputErrors = append(st.inputErrors, httpx.FieldError{Field: k, Message: msg})
}

// 库内的接口和配置步骤必须先校验，再提供给编辑、导出或执行。
func readStoredSteps(steps []TemplateStep) {
	for i := range steps {
		st := &steps[i]
		st.fromStore = true
		switch st.Type {
		case execution.APICallType:
			raw, err := json.Marshal(st.Config)
			if err != nil || len(st.inputErrors) != 0 || !apicall.SafeStoredInput(raw) {
				st.Config = nil
			}
		case configupdate.Type:
			var fs httpx.FieldErrors
			configupdate.Parse(st.Config, "configs", &fs, configResolver(nil, true, nil))
			if fs.Any() || len(st.inputErrors) != 0 {
				st.Config = nil
			}
		default:
			st.readHostAction()
		}
	}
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
			st.issue("config.password", "口令记录无效")
		}
		delete(st.Config, passwordRefField)
	}
	invalid := len(st.inputErrors) > 0
	if _, ok := st.Config["password"]; ok {
		delete(st.Config, "password")
		st.issue("config.password", "口令记录无效，请重新填写")
	}
	if invalid || hostaction.Public(st.Type, st.Config, false) == nil {
		st.issue("type", "主机操作的字段或格式无效，请重新配置")
		st.Config, st.SourceComponent, st.passwordRef = nil, nil, ""
	}
}

// 输出只返回声明过的配置。主机口令和库内引用都不在公开结构中。
func (st TemplateStep) MarshalJSON() ([]byte, error) {
	if hoststep.Fields(st.Type) != nil {
		st.Config = hostaction.Public(st.Type, st.Config, st.passwordRef != "")
	} else if st.fromStore {
		switch st.Type {
		case execution.APICallType, configupdate.Type:
			// 读取时已经用对应的解析器检查。
		default:
			cfg := map[string]any{}
			for _, f := range stepFields(st.Type) {
				if v, ok := st.Config[f.Key]; ok {
					cfg[f.Key] = v
				}
			}
			st.Config = cfg
		}
	}
	return json.Marshal(storedStep(st))
}

type storedStep TemplateStep

func storedSteps(steps []TemplateStep) []storedStep {
	out := make([]storedStep, len(steps))
	for i, st := range steps {
		out[i] = storedStep(st)
		if hoststep.Fields(st.Type) != nil {
			cfg := hostaction.Public(st.Type, st.Config, false)
			if st.passwordRef != "" && cfg != nil {
				cfg[passwordRefField] = st.passwordRef
			}
			out[i].Config = cfg
		}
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
