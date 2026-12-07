package legacyappmodel

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf16"
)

type RuntimeWriteOutcome string

const (
	RuntimeWriteSuccess  RuntimeWriteOutcome = "success"
	RuntimeWriteRejected RuntimeWriteOutcome = "rejected"
	RuntimeWriteUnknown  RuntimeWriteOutcome = "unknown"
	RuntimeWriteNotSent  RuntimeWriteOutcome = "not-sent"
)

type RuntimeGlobalParameter struct {
	Key         string
	Description *string
	Encrypt     *bool
	Value       *string
}

type RuntimeGlobalParameterConfig struct {
	Endpoint           string                           `json:"endpoint"`
	Method             string                           `json:"method"`
	LocalApp           string                           `json:"localApp"`
	TargetApp          string                           `json:"targetApp"`
	ProviderApp        string                           `json:"providerApp"`
	SetKey             string                           `json:"setKey"`
	QueryKey           string                           `json:"queryKey"`
	QueryMethod        string                           `json:"queryMethod"`
	QueryAuthorization string                           `json:"queryAuthorization"`
	Authorization      string                           `json:"authorization"`
	IAM                *RuntimeGlobalParameterIAMConfig `json:"iam"`
}

type RuntimeGlobalParameterIAMConfig struct {
	TokenKey   string `json:"tokenKey"`
	Enterprise string `json:"enterprise"`
	Account    string `json:"account"`
	Secret     string `json:"secret"`
}

type RuntimeGlobalParameterProvider struct {
	config RuntimeGlobalParameterConfig
	scope  string
	client *http.Client
}

var (
	errRuntimeGlobalRegistration = errors.New("原 Runtime 全局配置环境登记无效")
	runtimeGlobalParameterKey    = regexp.MustCompile(`^[a-zA-Z0-9._-]{1,64}$`)
)

func DecodeRuntimeGlobalParameterProviders(raw string) (map[string]*RuntimeGlobalParameterProvider, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	if len(raw) > 1<<20 {
		return nil, errRuntimeGlobalRegistration
	}
	if _, err := decodeESImportObject([]byte(raw)); err != nil {
		return nil, errRuntimeGlobalRegistration
	}
	var configs map[string]RuntimeGlobalParameterConfig
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&configs); err != nil || configs == nil {
		return nil, errRuntimeGlobalRegistration
	}
	providers := make(map[string]*RuntimeGlobalParameterProvider, len(configs))
	for environment, config := range configs {
		provider, err := NewRuntimeGlobalParameterProvider(environment, config, nil)
		if err != nil {
			return nil, err
		}
		providers[environment] = provider
	}
	return providers, nil
}

// NewRuntimeGlobalParameterProvider registers one exact environment and target
// application. Transport is optional and can provide an isolated TLS trust root.
func NewRuntimeGlobalParameterProvider(environment string, config RuntimeGlobalParameterConfig, transport http.RoundTripper) (*RuntimeGlobalParameterProvider, error) {
	endpoint, err := url.Parse(config.Endpoint)
	if err != nil || endpoint.Scheme != "https" || endpoint.Hostname() == "" || endpoint.User != nil ||
		endpoint.RawQuery != "" || endpoint.ForceQuery || endpoint.Fragment != "" || endpoint.Opaque != "" ||
		!validHistoricalEC2ID(environment) || !validHistoricalEC2ID(config.LocalApp) ||
		!validHistoricalEC2ID(config.TargetApp) || !validHistoricalEC2ID(config.ProviderApp) || !validCSBHeader(config.SetKey) {
		return nil, errRuntimeGlobalRegistration
	}
	config.Endpoint = endpoint.String()
	config.Method = strings.ToUpper(config.Method)
	if config.Method == "" {
		config.Method = http.MethodPost
	}
	if config.Method != http.MethodPost && config.Method != http.MethodPut {
		return nil, errRuntimeGlobalRegistration
	}
	if config.Authorization != "" && (!validCSBHeader(config.Authorization) || config.IAM != nil) {
		return nil, errRuntimeGlobalRegistration
	}
	if config.QueryKey == "" {
		if config.QueryMethod != "" || config.QueryAuthorization != "" {
			return nil, errRuntimeGlobalRegistration
		}
	} else {
		config.QueryMethod = strings.ToUpper(config.QueryMethod)
		if config.QueryMethod == "" {
			config.QueryMethod = config.Method
		}
		if !validCSBHeader(config.QueryKey) || strings.EqualFold(config.QueryKey, config.SetKey) ||
			config.IAM != nil && strings.EqualFold(config.QueryKey, config.IAM.TokenKey) ||
			config.QueryMethod != http.MethodGet && config.QueryMethod != http.MethodPost && config.QueryMethod != http.MethodPut ||
			config.QueryAuthorization != "" && !validCSBHeader(config.QueryAuthorization) {
			return nil, errRuntimeGlobalRegistration
		}
	}
	// The read operation is supplemental. Adding it cannot rebind a pending write.
	scope := []string{environment, config.LocalApp, config.TargetApp, config.ProviderApp, config.Method, config.Endpoint, config.SetKey}
	if config.Authorization != "" {
		scope = append(scope, "static-authorization")
	}
	if config.IAM != nil {
		iam := *config.IAM
		if !validCSBHeader(iam.TokenKey) || !validCSBHeader(iam.Enterprise) ||
			!validCSBHeader(iam.Account) || !validCSBHeader(iam.Secret) {
			return nil, errRuntimeGlobalRegistration
		}
		config.IAM = &iam
		scope = append(scope, iam.TokenKey, iam.Enterprise, iam.Account)
	}
	hash := sha256.Sum256([]byte(strings.Join(scope, "\x00")))
	return &RuntimeGlobalParameterProvider{
		config: config,
		scope:  hex.EncodeToString(hash[:]),
		client: &http.Client{
			Timeout:   10 * time.Second,
			Transport: transport,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}, nil
}

func (p *Provider) WithRuntimeGlobalParameterProvider(binding *RuntimeGlobalParameterProvider) *Provider {
	if p == nil && binding == nil {
		return nil
	}
	var scoped Provider
	if p != nil {
		scoped = *p
	}
	scoped.runtimeGlobalParameters = binding
	return &scoped
}

func (p *Provider) RuntimeGlobalParameterBinding(app string) string {
	if p == nil || p.runtimeGlobalParameters == nil || p.runtimeGlobalParameters.config.LocalApp != app {
		return ""
	}
	return p.runtimeGlobalParameters.scope
}

func (p *Provider) RuntimeGlobalParameterTargetAllowed(app, requested string) bool {
	return p.RuntimeGlobalParameterBinding(app) != "" &&
		(requested == "" || requested == app || requested == p.runtimeGlobalParameters.config.TargetApp)
}

// SetRuntimeGlobalParameter only sends to the registered binding. A write with
// an ambiguous outcome must be reconciled by the caller before any new send.
func (p *Provider) SetRuntimeGlobalParameter(ctx context.Context, app, binding string, in RuntimeGlobalParameter) (RuntimeWriteOutcome, error) {
	return p.setRuntimeGlobalParameter(ctx, app, binding, in, nil)
}

func (p *Provider) setRuntimeGlobalParameter(ctx context.Context, app, binding string, in RuntimeGlobalParameter,
	beforeWrite func(context.Context) (bool, error)) (RuntimeWriteOutcome, error) {
	if binding == "" || p.RuntimeGlobalParameterBinding(app) != binding {
		return RuntimeWriteRejected, modelError("原 Runtime 全局配置登记与作业归属不匹配")
	}
	if !runtimeGlobalParameterKey.MatchString(in.Key) ||
		in.Description != nil && len(utf16.Encode([]rune(*in.Description))) > 256 {
		return RuntimeWriteRejected, modelError("原 Runtime 全局配置键或说明无效")
	}
	provider := p.runtimeGlobalParameters
	config := provider.config
	authorization := config.Authorization
	if config.IAM != nil {
		var ok bool
		authorization, ok = provider.iamAuthorization(ctx)
		if !ok {
			return RuntimeWriteRejected, modelError("原 Runtime 鉴权未完成，未发送配置")
		}
	}
	body := document{"appid": config.TargetApp, "key": in.Key}
	if in.Description != nil {
		body["description"] = *in.Description
	}
	if in.Encrypt != nil {
		body["encrypt"] = *in.Encrypt
	}
	if in.Value != nil {
		body["value"] = *in.Value
	}
	req, err := provider.request(ctx, config.Method, config.SetKey, "admin", authorization, body)
	if err != nil {
		return RuntimeWriteRejected, modelError("无法准备原 Runtime 全局配置写入")
	}
	if beforeWrite != nil {
		allowed, err := beforeWrite(ctx)
		if err != nil {
			return RuntimeWriteNotSent, err
		}
		if !allowed {
			return RuntimeWriteNotSent, modelError("原 Runtime 全局配置写入未通过发送前检查")
		}
	}
	status, response := provider.send(req)
	if status == http.StatusOK && strings.EqualFold(response.string("data"), "success") {
		if allowed, present := response["success"].(bool); !present || allowed {
			return RuntimeWriteSuccess, nil
		}
		return RuntimeWriteUnknown, modelError("原 Runtime 全局配置回执相互矛盾")
	}
	if runtimeGlobalParameterRejected(status, response) {
		return RuntimeWriteRejected, modelError("原 Runtime 拒绝写入全局配置")
	}
	return RuntimeWriteUnknown, modelError("原 Runtime 全局配置写入结果待核对")
}

// ConfirmRuntimeGlobalParameter checks the current target's state. It never
// sends the configuration write again or uses the write's authorisation.
func (p *Provider) ConfirmRuntimeGlobalParameter(ctx context.Context, app, binding string, in RuntimeGlobalParameter) (bool, error) {
	if binding == "" || p.RuntimeGlobalParameterBinding(app) != binding {
		return false, modelError("原 Runtime 全局配置登记与作业归属不匹配")
	}
	config := p.runtimeGlobalParameters.config
	if config.QueryKey == "" || in.Value == nil || !runtimeGlobalParameterKey.MatchString(in.Key) {
		return false, nil
	}
	provider := p.runtimeGlobalParameters
	req, err := provider.request(ctx, config.QueryMethod, config.QueryKey, "admin", config.QueryAuthorization, nil)
	if err != nil {
		return false, modelError("原 Runtime 全局配置查询不可用")
	}
	// IacParamService supplies these two additional headers to sendRuntime.
	req.Header.Set("appid", config.TargetApp)
	req.Header.Set("key", in.Key)
	status, response := provider.send(req)
	if status != http.StatusOK || response == nil {
		return false, modelError("原 Runtime 全局配置查询未提供可核对回执")
	}
	if response["success"] == false || response["code"] != nil && response.string("code") != "200" {
		return false, nil
	}
	rows := response.objects("data")
	if len(rows) != 1 {
		return false, nil
	}
	row := rows[0]
	value, present := row["value"].(string)
	if row["appid"] != config.TargetApp || row["key"] != in.Key || !present ||
		value != *in.Value || strings.Contains(value, "***") || row["masked"] == true || row["redacted"] == true {
		return false, nil
	}
	if in.Description != nil && row["description"] != *in.Description {
		return false, nil
	}
	return in.Encrypt == nil || row["encrypt"] == *in.Encrypt, nil
}

func (p *Provider) runtimeGlobalParameterQuery(app string) *RuntimeGlobalParameterProvider {
	if p.RuntimeGlobalParameterBinding(app) == "" || p.runtimeGlobalParameters.config.QueryKey == "" {
		return nil
	}
	return p.runtimeGlobalParameters
}

// ConfigService lists defaults for the target application without an item key.
func (p *RuntimeGlobalParameterProvider) listDefaults(ctx context.Context) ([]document, error) {
	config := p.config
	req, err := p.request(ctx, config.QueryMethod, config.QueryKey, "admin", config.QueryAuthorization, nil)
	if err != nil {
		return nil, modelError("原 Runtime 全局配置查询不可用")
	}
	req.Header.Set("appid", config.TargetApp)
	status, body := p.send(req)
	if status != http.StatusOK || body == nil || body["success"] == false || body["code"] != nil && body.string("code") != "200" {
		return nil, modelError("原 Runtime 全局配置查询失败")
	}
	if body["data"] == nil {
		return nil, nil
	}
	if _, ok := body["data"].([]any); !ok {
		return nil, modelError("原 Runtime 全局配置查询回执格式无效")
	}
	var rows []document
	for _, row := range body.objects("data") {
		if row == nil || row["appid"] != nil && row["appid"] != config.TargetApp ||
			row["appId"] != nil && row["appId"] != config.TargetApp || row["masked"] == true || row["redacted"] == true {
			continue
		}
		switch row["value"].(type) {
		case string, json.Number, float64, bool:
		default:
			continue
		}
		value := row.string("value")
		encryption := strings.ToLower(strings.TrimSpace(row.string("encrypt")))
		protected := encryption == "true" || encryption == "1"
		if row["encrypt"] == nil && value == "****" || protected && strings.Contains(value, "***") {
			continue
		}
		rows = append(rows, document{"key": row.string("key"), "value": value, "protected": protected})
	}
	return rows, nil
}

func runtimeGlobalParameterRejected(status int, response document) bool {
	switch status {
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound,
		http.StatusMethodNotAllowed, http.StatusUnsupportedMediaType, http.StatusUnprocessableEntity:
		return true
	case http.StatusOK:
		if rejected, present := response["success"].(bool); present && !rejected {
			return true
		}
		switch strings.ToLower(response.string("data")) {
		case "fail", "failed", "failure", "error", "reject", "rejected":
			return true
		}
	}
	return false
}

func (p *RuntimeGlobalParameterProvider) iamAuthorization(ctx context.Context) (string, bool) {
	status, response := p.iamTokenResponse(ctx)
	token, _ := response["access_token"].(string)
	return token, status == http.StatusOK && validCSBHeader(token)
}

func (p *RuntimeGlobalParameterProvider) iamTokenResponse(ctx context.Context) (int, document) {
	config, iam := p.config, p.config.IAM
	return p.call(ctx, iam.TokenKey, "createService", "", document{
		"data": document{"type": "JWT-Token", "attributes": document{
			"method": "CREATE", "enterprise": iam.Enterprise, "project": config.ProviderApp,
			"account": iam.Account, "secret": iam.Secret,
		}},
	})
}

func (p *RuntimeGlobalParameterProvider) call(ctx context.Context, key, user, authorization string, body document) (int, document) {
	req, err := p.request(ctx, p.config.Method, key, user, authorization, body)
	if err != nil {
		return 0, nil
	}
	return p.send(req)
}

func (p *RuntimeGlobalParameterProvider) request(ctx context.Context, method, key, user, authorization string, body document) (*http.Request, error) {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, p.config.Endpoint, reader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("appKey", key)
	req.Header.Set("appid", p.config.ProviderApp)
	req.Header.Set("userid", user)
	if authorization != "" {
		req.Header.Set("authorization", authorization)
	}
	return req, nil
}

func (p *RuntimeGlobalParameterProvider) send(req *http.Request) (int, document) {
	result, err := p.client.Do(req)
	if err != nil {
		return 0, nil
	}
	defer result.Body.Close()
	if result.StatusCode != http.StatusOK {
		return result.StatusCode, nil
	}
	const limit = 1 << 20
	response, err := io.ReadAll(io.LimitReader(result.Body, limit+1))
	if err != nil || len(response) > limit {
		return result.StatusCode, nil
	}
	parsed, _ := decodeESImportObject(response)
	return result.StatusCode, parsed
}
