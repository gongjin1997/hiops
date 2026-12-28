package api

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"hiops/internal/deploy/apicall"
	"hiops/internal/deploy/contract"
	"hiops/internal/execution"
	"hiops/internal/execution/hoststep"
	"hiops/internal/httpx"
	"hiops/internal/keyring"
	"hiops/internal/store"
)

// UnmarshalJSON reads one submitted step. Numbers stay exact. Wrong shapes are
// kept on the step, so that callers can answer 422 with the position of a field.
func (st *TemplateStep) UnmarshalJSON(raw []byte) error {
	*st = TemplateStep{}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var obj map[string]any
	if err := dec.Decode(&obj); err != nil || obj == nil {
		st.issue("type", "步骤须为对象")
		return nil
	}
	take := func(k string, dst any, nullable bool) {
		v, exists := obj[k]
		delete(obj, k)
		if !exists || v == nil && nullable {
			return
		}
		b, _ := json.Marshal(v)
		if v == nil || json.Unmarshal(b, dst) != nil {
			st.issue(k, "字段类型无效")
		}
	}
	take("type", &st.Type, false)
	take("name", &st.Name, false)
	take("key", &st.Key, false)
	take("disable", &st.Disable, false)
	take("sourceComponent", &st.SourceComponent, true)
	take("dependsOn", &st.DependsOn, true)
	st.readPolicy(obj["policy"])
	delete(obj, "policy")
	switch cfg := obj["config"].(type) {
	case nil:
	case map[string]any:
		st.Config = cfg
	default:
		st.issue("config", "步骤属性须为对象")
	}
	delete(obj, "config")
	for _, k := range sortedConfigKeys(obj) {
		st.issue(k, "请将类型专用字段放入 config")
	}
	st.Type = strings.TrimSpace(st.Type)
	if st.Type == execution.APICallType && !apicall.UnambiguousJSON(raw) {
		st.inputErrors = []httpx.FieldError{{Field: "config", Message: "接口步骤存在重复或混合的属性"}}
	}
	return nil
}

// readPolicy decodes one field at a time, so that each wrong one is reported.
func (st *TemplateStep) readPolicy(raw any) {
	if raw == nil {
		return
	}
	fields, ok := raw.(map[string]any)
	if !ok {
		st.issue("policy", "执行策略须为对象")
		return
	}
	for _, k := range sortedConfigKeys(fields) {
		b, _ := json.Marshal(map[string]any{k: fields[k]})
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.DisallowUnknownFields()
		if fields[k] == nil || dec.Decode(&st.Policy) != nil || k == "timeoutSeconds" && st.Policy.TimeoutSeconds <= 0 {
			st.issue("policy."+k, "策略字段类型无效")
		}
	}
}

func (st *TemplateStep) issue(k, msg string) {
	st.inputErrors = append(st.inputErrors, httpx.FieldError{Field: k, Message: msg})
}

// MarshalJSON writes a step for readers. A saved password is only a marker.
func (st TemplateStep) MarshalJSON() ([]byte, error) {
	if hoststep.Fields(st.Type) != nil {
		st.Config = maps.Clone(st.Config)
		delete(st.Config, "password")
		if st.passwordRef != "" {
			st.Config["passwordSet"] = true
		}
	}
	type wire TemplateStep
	return json.Marshal(wire(st))
}

// savedStep is the same step as it is written to the database, with the number
// of its sealed password.
type savedStep struct {
	plainStep
	PasswordRef string `json:"passwordRef,omitempty"`
}

type plainStep TemplateStep

func encodeSteps(steps []TemplateStep) ([]byte, error) {
	out := make([]savedStep, len(steps))
	for i, st := range steps {
		if hoststep.Fields(st.Type) != nil && (st.Config["password"] != nil || st.Config["passwordSet"] != nil) {
			return nil, errors.New("步骤口令没有单独加密保存")
		}
		out[i] = savedStep{plainStep(st), st.passwordRef}
	}
	return json.Marshal(out)
}

func decodeSteps(raw []byte) ([]TemplateStep, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var saved []savedStep
	if err := dec.Decode(&saved); err != nil {
		return nil, err
	}
	out := make([]TemplateStep, len(saved))
	for i, st := range saved {
		out[i] = TemplateStep(st.plainStep)
		out[i].passwordRef = st.PasswordRef
	}
	return out, nil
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

// preserveHostCredentials resolves the submitted "password is set" markers
// against the version being edited. A marker without a match stays and is refused.
func preserveHostCredentials(steps, source []TemplateStep) {
	byBinding := map[string]string{}
	for _, st := range source {
		if st.passwordRef != "" {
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

func (s *Service) storeHostPasswords(w http.ResponseWriter, r *http.Request, tx *sql.Tx, scope envScope, base, req TemplateRecord) bool {
	for i := range req.Steps {
		st := &req.Steps[i]
		if hoststep.Fields(st.Type) == nil {
			continue
		}
		if st.passwordRef != "" && base.ID != req.ID {
			httpx.FailField(w, fmt.Sprintf("steps[%d].config.password", i), "复制模板时请重新设置口令")
			return false
		}
		if pass, ok := st.Config["password"].(string); ok {
			digest := stepDigest(*st)
			sealed, err := keyring.SealCredential(s.ConfigCredentialKey, PasswordOwner(scope.env, req.ID, digest), pass)
			if err != nil {
				httpx.FailField(w, fmt.Sprintf("steps[%d].config.password", i), hoststep.MissingKey)
				return false
			}
			st.passwordRef = store.UID()
			if _, err := tx.ExecContext(r.Context(), `INSERT INTO deploy_template_passwords(id,template_id,step_digest,sealed) VALUES($1,$2,$3,$4)`,
				st.passwordRef, req.ID, digest, sealed); err != nil {
				writeFailure(w, err)
				return false
			}
			delete(st.Config, "password")
		}
	}
	return true
}

func sortedConfigKeys(cfg map[string]any) []string {
	return slices.Sorted(maps.Keys(cfg))
}
