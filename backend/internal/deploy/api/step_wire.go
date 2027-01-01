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

// 步骤和策略只接受一种写法。保留字段原文，避免数字精度丢失或重名键互相覆盖。
// 错误先记在步骤上，由调用方补全模板或组件里的下标。
func (st *TemplateStep) UnmarshalJSON(raw []byte) error {
	*st = TemplateStep{}
	obj, repeated, ok := httpx.JSONMembers(raw)
	if !ok {
		st.issue("type", "步骤须为对象")
		return nil
	}
	for _, key := range sortedConfigKeys(obj) {
		v := obj[key]
		if repeated[key] || httpx.JSONNull(v) {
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
		case "disable":
			dst = &st.Disable
		case "dependsOn":
			dst = &st.DependsOn
		case "sourceComponent":
			dst = &st.SourceComponent
		case "policy":
			st.readPolicy(v)
			continue
		case "config":
			_, dup, valid := httpx.JSONMembers(v)
			if !valid {
				st.issue(key, "步骤属性须为对象")
				continue
			}
			for _, k := range sortedConfigKeys(dup) {
				st.issue("config."+k, "属性重复")
			}
			dst = &st.Config
		default:
			st.issue(key, "请将类型专用字段放入 config")
			continue
		}
		dec := json.NewDecoder(bytes.NewReader(v))
		dec.UseNumber()
		dec.DisallowUnknownFields()
		if dec.Decode(dst) != nil {
			st.issue(key, "字段类型无效")
		}
	}
	st.Type = strings.TrimSpace(st.Type)
	if st.Type == execution.APICallType && !apicall.UnambiguousJSON(raw) {
		st.inputErrors = []httpx.FieldError{{Field: "config", Message: "接口步骤存在重复或混合的属性"}}
	}
	return nil
}

func (st *TemplateStep) readPolicy(raw json.RawMessage) {
	fields, dup, ok := httpx.JSONMembers(raw)
	if !ok {
		st.issue("policy", "执行策略须为对象")
		return
	}
	p := &st.Policy
	dst := map[string]any{
		"retryCount": &p.RetryCount, "retryIntervalSeconds": &p.RetryIntervalSeconds,
		"startAfterSeconds": &p.StartAfterSeconds, "onFailure": &p.OnFailure,
		"timeoutSeconds": &p.TimeoutSeconds, "batchSize": &p.BatchSize,
		"maxConcurrency": &p.MaxConcurrency, "failureTolerancePercent": &p.FailureTolerancePercent,
		"cancelOthersOnFailure": &p.CancelOthersOnFailure,
	}
	for _, k := range sortedConfigKeys(fields) {
		v := fields[k]
		if dup[k] || dst[k] == nil || httpx.JSONNull(v) || json.Unmarshal(v, dst[k]) != nil || k == "timeoutSeconds" && p.TimeoutSeconds <= 0 {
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
			sealed, err := keyring.SealCredential(s.CredentialKey, PasswordOwner(scope.env, req.ID, digest), pass)
			if err != nil {
				httpx.FailField(w, fmt.Sprintf("steps[%d].config.password", i), hoststep.MissingKey)
				return false
			}
			st.passwordRef = store.UID()
			if _, err := tx.ExecContext(r.Context(), `INSERT INTO deploy_template_passwords(environment_id,id,template_id,step_digest,sealed) VALUES($1,$2,$3,$4,$5)`, scope.env,
				st.passwordRef, req.ID, digest, sealed); err != nil {
				writeFailure(w, r, err)
				return false
			}
			delete(st.Config, "password")
		}
	}
	return true
}

func sortedConfigKeys[V any](cfg map[string]V) []string {
	return slices.Sorted(maps.Keys(cfg))
}
