package api

import (
	"encoding/json"
	"maps"
	"net/http"
	"strconv"

	"hiops/internal/deploy/apicall"
	"hiops/internal/deploy/contract"
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/iam/token"
)

func (s *Service) apiPlatform() *apicall.Platform {
	if s.ExecutionService == nil || s.ExecutionService.Registry == nil {
		return nil
	}
	impl, _ := s.ExecutionService.Registry.Get(execution.APICallType)
	p, _ := impl.(*apicall.Platform)
	return p
}

func (c stepContext) apiValue(name string) (any, bool) {
	value, ok := c.scalarParam(name)
	if !ok {
		return nil, false
	}
	if !c.run {
		return "reference", true
	}
	c.sealedParams[name] = true
	if c.definitions[name].Type == contract.ParamTypeBool {
		b, err := strconv.ParseBool(value)
		return b, err == nil
	}
	return value, true
}

// Used by every template/component write and by both deployment paths.
func (s *Service) prepareAPI(r *http.Request, e stepErrors, c stepContext, key string) (json.RawMessage, int) {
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
	p := s.apiPlatform()
	if p == nil || !p.Descriptor().Available {
		e.add("type", "当前接口调用能力未启用")
		return nil, 0
	}
	env := r.PathValue("environment")
	tokenValue, _ := token.IsIAMBearerToken(r.Header.Get("Authorization"))
	tokenID, err := apicall.TokenID(r, s.DB, c.actor, tokenValue)
	if err != nil {
		e.add("type", "无法核实原调用身份")
		return nil, 0
	}
	path := e.path + ".config"
	input, err := json.Marshal(st.Config)
	if err != nil {
		e.add("config", "请求配置无效")
		return nil, 0
	}
	scope := apicall.Scope{Env: env, Actor: c.actor, Step: key}
	return p.Prepare(r.Context(), scope, input, path, tokenID, c.confirm, st.Policy.TimeoutSeconds, c.apiValue, e.fields)
}

func (s *Service) prepareAPISpecs(r *http.Request, builder stepContext, fields *httpx.FieldErrors, tpl TemplateRecord, member int, prefix string, specs []execution.StepSpec) {
	for i := range tpl.Steps {
		st := &tpl.Steps[i]
		if st.Type != execution.APICallType || st.Disable {
			continue
		}
		e := atStep(fields, st, member, i)
		key := prefix + st.Key
		sealed, timeout := s.prepareAPI(r, e, builder, key)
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

// The clear stack mirror is visible to readers. Retain unrelated non-sensitive
// parameters while keeping sensitive/protected declarations and values used by
// sealed API/host requests out of the persisted public stack record.
func (c stepContext) stackParameters() map[string]string {
	if len(c.values) == 0 {
		return c.values
	}
	result := maps.Clone(c.values)
	for key := range result {
		if c.sealedParams[key] || c.definitions[key].Sensitive {
			delete(result, key)
		}
	}
	return result
}
