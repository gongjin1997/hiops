package api

import (
	"encoding/json"
	"maps"
	"net/http"
	"strconv"
	"strings"

	"hiops/internal/deploy/apicall"
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/iam/token"
	"hiops/internal/store"
)

func (s *Service) apiPlatform() *apicall.Platform {
	if s.ExecutionService == nil || s.ExecutionService.Registry == nil {
		return nil
	}
	impl, _ := s.ExecutionService.Registry.Get(execution.APICallType)
	p, _ := impl.(*apicall.Platform)
	return p
}

func apiResolver(defs []TemplateParam, group []TemplateParam, values map[string]string, component bool, used map[string]bool) apicall.ResolveScalar {
	return func(name string) (any, bool) {
		if component {
			return "reference", true
		}
		for _, p := range group {
			if p.Key == name && p.Sensitive {
				return nil, false
			}
		}
		for _, d := range defs {
			if d.Key != name {
				continue
			}
			if d.Sensitive || d.rawSensitiveInvalid || d.Type != ParamTypeString && d.Type != ParamTypeBool {
				return nil, false
			}
			if values == nil {
				return "reference", true
			}
			if used != nil {
				used[name] = true
			}
			value, ok := values[name]
			if !ok || value == "" {
				return nil, false
			}
			if d.Type == ParamTypeBool {
				b, err := strconv.ParseBool(value)
				return b, err == nil
			}
			return value, true
		}
		return nil, false
	}
}

// Used by every template/component write and by both deployment paths.
func (s *Service) prepareAPI(r *http.Request, e stepErrors, c stepContext, defs []TemplateParam, key string) (json.RawMessage, int) {
	st := e.st
	if st.Policy.RetryCount != 0 {
		e.add("policy.retryCount", "接口调用不能自动重发")
	}
	if st.Policy.FailureTolerancePercent != 0 {
		e.add("policy.failureTolerancePercent", "接口调用不能容忍部分失败")
	}
	if st.Policy.OnFailure == execution.OnFailureContinue {
		e.add("policy.onFailure", "接口调用失败后须停止并核对")
	}
	if len(st.inputErrors) != 0 {
		return nil, 0
	}
	if st.Config == nil {
		e.add("type", "请选择当前环境的接口调用规则并填写请求")
		return nil, 0
	}
	if c.inspect {
		return nil, 0
	}
	p := s.apiPlatform()
	if p == nil || !p.Descriptor().Available {
		e.add("type", "当前接口调用能力未启用")
		return nil, 0
	}
	env := r.PathValue("environment")
	if c.app == "" {
		_, app, err := s.OpenEnvDB(r.Context(), env)
		if err != nil {
			e.add("type", "接口规则所属环境不可用")
			return nil, 0
		}
		c.app = app
	}
	tokenValue, _ := token.IsIAMBearerToken(r.Header.Get("Authorization"))
	tokenID, err := apicall.TokenID(r, s.ControlDB, c.actor, tokenValue)
	if err != nil {
		e.add("type", "无法核实原调用身份")
		return nil, 0
	}
	path := e.path + ".config"
	if st.flat && !st.fromStore {
		path = e.path
	}
	input, err := json.Marshal(st.Config)
	if err != nil {
		e.add("config", "请求配置无效")
		return nil, 0
	}
	scope := apicall.Scope{Env: env, App: c.app, Actor: c.actor, Step: key}
	values := c.values
	if key != "" && values == nil {
		values = map[string]string{}
	}
	return p.Prepare(r.Context(), scope, input, path, tokenID, c.confirm, st.Policy.TimeoutSeconds, apiResolver(defs, c.definitions, values, c.component, c.apiParams), e.fields)
}

func (s *Service) prepareAPISpecs(r *http.Request, builder stepContext, fields *httpx.FieldErrors, tpl TemplateRecord, member int, prefix string, specs []execution.StepSpec) {
	for i := range tpl.Steps {
		st := &tpl.Steps[i]
		if st.Type != execution.APICallType || st.Disable {
			continue
		}
		e := atStep(fields, st, member, i)
		if tpl.storedApp == "" || tpl.storedApp != builder.app {
			e.add("type", "模板不属于当前应用")
			continue
		}
		key := prefix + stepKey(*st, i)
		sealed, timeout := s.prepareAPI(r, e, builder, tpl.Parameters, key)
		for j := range specs {
			if specs[j].Key == key && specs[j].ExecutorType == execution.APICallType {
				specs[j].Input = sealed
				specs[j].PreparedAPI = len(sealed) > 0
				specs[j].Policy.TimeoutSeconds = timeout
				break
			}
		}
	}
}

func includesAPI(templates []TemplateRecord) bool {
	for _, t := range templates {
		for _, st := range t.Steps {
			if st.Type == execution.APICallType && !st.Disable {
				return true
			}
		}
	}
	return false
}

// Never emit top-level apiUrl/body/header into the shared legacy model.
const storedAPIKey = "platformCallV1"

func protectLegacyAPI(st *TemplateStep) {
	if st.Type != execution.APICallType {
		return
	}
	cfg, ok := st.Config[storedAPIKey].(map[string]any)
	if !ok || !st.flat || len(st.Config) != 1 || len(st.inputErrors) != 0 || len(st.extra) != 0 {
		st.Config, st.extra = nil, nil
		return
	}
	raw, err := json.Marshal(cfg)
	if err != nil || !apicall.SafeStoredInput(raw) {
		st.Config, st.extra = nil, nil
		return
	}
	st.Config = cfg
}

func (st *TemplateStep) checkAPIWire(raw []byte) {
	if st.Type != execution.APICallType {
		return
	}
	if !apicall.UnambiguousJSON(raw) || len(st.extra) > 0 || len(st.inputErrors) > 0 {
		st.inputErrors = []httpx.FieldError{{Field: "config", Message: "接口步骤存在重复、混合或不支持的属性"}}
	}
	for k := range st.Config {
		if strings.TrimSpace(k) != k {
			st.issue("config", "接口参数名无效")
			break
		}
	}
}

// A cache miss may resolve the same POST to entirely different steps.
// Always look up both historical key formats. Keep the API key independent
// of the path, including its special no-replay handling in the kernel.
func stackRunKeys(r *http.Request, actor string, steps []execution.StepSpec) (primary, alternate string) {
	key := strings.TrimSpace(r.Header.Get(httpx.IdempotencyKeyHeader))
	if key == "" {
		return "", ""
	}
	api := "api-run:" + store.TokenDigest(actor+"\x00"+key)
	stack := "stack-run:" + store.TokenDigest(actor+"\x00"+r.URL.Path+"\x00"+key)
	for _, st := range steps {
		if st.PreparedAPI {
			return api, stack
		}
	}
	return stack, api
}

// The clear stack mirror is visible to readers. Retain unrelated non-sensitive
// parameters while keeping sensitive/protected declarations and values used by
// sealed API/host requests out of the persisted public stack record.
func (c stepContext) stackParameters() map[string]string {
	if len(c.values) == 0 {
		return c.values
	}
	var redact map[string]bool
	mark := func(k string) {
		k = strings.TrimSpace(k)
		if k == "" {
			return
		}
		if redact == nil {
			redact = map[string]bool{}
		}
		redact[k] = true
	}
	for k := range c.apiParams {
		mark(k)
	}
	for k, ok := range c.protected {
		if ok {
			mark(k)
		}
	}
	for _, def := range c.definitions {
		if def.Sensitive || def.rawSensitiveInvalid {
			mark(def.Key)
		}
	}
	for _, def := range c.groupDefs {
		if def.Sensitive || def.rawSensitiveInvalid {
			mark(def.Key)
		}
	}
	if len(redact) == 0 {
		return c.values
	}
	result := maps.Clone(c.values)
	for k := range redact {
		delete(result, k)
	}
	return result
}
