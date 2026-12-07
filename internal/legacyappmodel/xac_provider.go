package legacyappmodel

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

type XACProviderConfig struct {
	Endpoint          string      `json:"endpoint"`
	Method            string      `json:"method,omitempty"`
	LocalApp          string      `json:"localApp"`
	TargetEnvironment string      `json:"targetEnvironment,omitempty"`
	Authorization     string      `json:"authorization"`
	CreateKey         string      `json:"createKey"`
	QueryKey          string      `json:"queryKey"`
	ValidateKey       string      `json:"validateKey"`
	Targets           []XACTarget `json:"targets"`
}

type XACTarget struct {
	StackName      string              `json:"stackName"`
	TemplateSHA256 string              `json:"templateSha256"`
	RenderedSHA256 []string            `json:"renderedSha256,omitempty"`
	Inputs         []string            `json:"inputs,omitempty"`
	Outputs        []CSBStackParameter `json:"outputs,omitempty"`
	Parameters     []XACParameterRule  `json:"parameters,omitempty"`
}

type XACParameterRule struct {
	Key  string `json:"key"`
	Type string `json:"type"`
}

type XACProvider struct {
	config       XACProviderConfig
	targets      map[string][]XACTarget
	binding      string
	receiptScope string
	client       *http.Client
}

var (
	errXACRegistration = errors.New("XAC 环境登记无效")
	errXACTarget       = modelError("XAC 应用、环境、栈、模板或参数与登记不符")
	errXACActor        = modelError("XAC 原操作账号无效")
	errXACVerify       = errors.New("XAC 模板校验服务暂不可用或回执无法验证")
	xacIdentifier      = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]{0,127}$`)
	xacStackName       = regexp.MustCompile(`^[一-齅a-zA-Z0-9._-]{2,32}$`)
	xacStaticEnv       = regexp.MustCompile(`^[a-zA-Z0-9._-]{2,32}$`)
	xacSafeToken       = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$`)
	xacInteger         = regexp.MustCompile(`^-?(0|[1-9][0-9]{0,18})$`)
)

func DecodeXACProviders(raw string) (map[string]*XACProvider, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	if len(raw) > maxXACRenderedTemplate {
		return nil, errXACRegistration
	}
	if _, err := decodeESImportObject([]byte(raw)); err != nil {
		return nil, errXACRegistration
	}
	var configs map[string]XACProviderConfig
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&configs); err != nil {
		return nil, errXACRegistration
	}
	providers := make(map[string]*XACProvider, len(configs))
	seen := make(map[[4]string]string)
	for env, cfg := range configs {
		provider, err := NewXACProvider(env, cfg, nil)
		if err != nil {
			return nil, err
		}
		for _, target := range cfg.Targets {
			key := [4]string{provider.receiptScope, provider.config.LocalApp, provider.config.TargetEnvironment, target.StackName}
			if existing, ok := seen[key]; ok && existing != env {
				return nil, errXACRegistration
			}
			seen[key] = env
		}
		providers[env] = provider
	}
	return providers, nil
}

func NewXACProvider(environment string, cfg XACProviderConfig, transport http.RoundTripper) (*XACProvider, error) {
	if cfg.TargetEnvironment == "" {
		cfg.TargetEnvironment = environment
	}
	if cfg.Method == "" {
		cfg.Method = http.MethodPost
	}
	cfg.Method = strings.ToUpper(cfg.Method)
	endpoint, err := xacEndpoint(cfg.Endpoint)
	if err != nil || !validHistoricalEC2ID(environment) || !xacStaticEnv.MatchString(cfg.LocalApp) ||
		!validHistoricalEC2ID(cfg.LocalApp) || !validXACEnvironmentLabel(cfg.TargetEnvironment) ||
		!validCSBHeader(cfg.Authorization) || !validCSBHeader(cfg.CreateKey) || !validCSBHeader(cfg.QueryKey) ||
		!validCSBHeader(cfg.ValidateKey) || strings.EqualFold(cfg.CreateKey, cfg.QueryKey) ||
		strings.EqualFold(cfg.CreateKey, cfg.ValidateKey) || strings.EqualFold(cfg.QueryKey, cfg.ValidateKey) ||
		(cfg.Method != http.MethodGet && cfg.Method != http.MethodPost) || len(cfg.Targets) == 0 || len(cfg.Targets) > 100 {
		return nil, errXACRegistration
	}
	cfg.Endpoint = endpoint
	p := &XACProvider{config: cfg, targets: make(map[string][]XACTarget), client: &http.Client{
		Timeout: 15 * time.Second, Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
	p.config.Targets = nil
	identity := []string{"xac-v1", environment, endpoint, cfg.LocalApp, cfg.TargetEnvironment, cfg.CreateKey, cfg.QueryKey, cfg.ValidateKey, cfg.Method}
	targetIDs := make([]string, 0, len(cfg.Targets))
	for _, source := range cfg.Targets {
		target, err := normalizeXACTarget(source)
		if err != nil || slices.ContainsFunc(p.targets[target.TemplateSHA256], func(previous XACTarget) bool {
			return previous.StackName == target.StackName
		}) {
			return nil, errXACRegistration
		}
		p.targets[target.TemplateSHA256] = append(p.targets[target.TemplateSHA256], target)
		raw, err := json.Marshal(target)
		if err != nil {
			return nil, errXACRegistration
		}
		targetIDs = append(targetIDs, csbStackHash(string(raw)))
	}
	slices.Sort(targetIDs)
	p.binding = csbStackHash(strings.Join(append(identity, targetIDs...), "\x00"))
	p.receiptScope = csbStackHash(strings.Join([]string{"xac-receipts-v1", endpoint, cfg.CreateKey}, "\x00"))
	return p, nil
}

func xacEndpoint(raw string) (string, error) {
	endpoint, err := url.Parse(raw)
	if err != nil || endpoint.Scheme != "https" || endpoint.Hostname() == "" || endpoint.User != nil ||
		endpoint.Opaque != "" || endpoint.RawQuery != "" || endpoint.ForceQuery || endpoint.Fragment != "" || endpoint.RawPath != "" {
		return "", errXACRegistration
	}
	host := strings.ToLower(strings.TrimSuffix(endpoint.Hostname(), "."))
	if host == "" {
		return "", errXACRegistration
	}
	switch port := endpoint.Port(); {
	case port != "" && port != "443":
		endpoint.Host = net.JoinHostPort(host, port)
	case strings.Contains(host, ":"):
		endpoint.Host = "[" + host + "]"
	default:
		endpoint.Host = host
	}
	if endpoint.Path == "" {
		endpoint.Path = "/"
	}
	return endpoint.String(), nil
}

func normalizeXACTarget(target XACTarget) (XACTarget, error) {
	if !xacStackName.MatchString(target.StackName) || target.StackName == ".." || !validCSBStackHash(target.TemplateSHA256) ||
		len(target.Inputs) > 100 || len(target.Outputs) > 100 || len(target.Parameters) > len(target.Inputs) ||
		len(target.RenderedSHA256) > 100 {
		return XACTarget{}, errXACRegistration
	}
	target.Inputs = slices.Clone(target.Inputs)
	seenInputs := make(map[string]bool, len(target.Inputs))
	for _, key := range target.Inputs {
		if !xacIdentifier.MatchString(key) || seenInputs[key] {
			return XACTarget{}, errXACRegistration
		}
		seenInputs[key] = true
	}
	target.Outputs = slices.Clone(target.Outputs)
	seenOutputs := make(map[string]bool, len(target.Outputs))
	for _, out := range target.Outputs {
		if !xacIdentifier.MatchString(out.Key) || strings.TrimSpace(out.Value) == "" ||
			!validXACTemplateText(out.Value) || seenOutputs[out.Key] {
			return XACTarget{}, errXACRegistration
		}
		seenOutputs[out.Key] = true
	}
	target.RenderedSHA256 = slices.Clone(target.RenderedSHA256)
	for _, digest := range target.RenderedSHA256 {
		if !validCSBStackHash(digest) {
			return XACTarget{}, errXACRegistration
		}
	}
	slices.Sort(target.RenderedSHA256)
	target.RenderedSHA256 = slices.Compact(target.RenderedSHA256)
	target.Parameters = slices.Clone(target.Parameters)
	rules := make(map[string]bool, len(target.Parameters))
	for _, rule := range target.Parameters {
		if !seenInputs[rule.Key] || rules[rule.Key] || !slices.Contains([]string{"token", "integer", "boolean"}, rule.Type) {
			return XACTarget{}, errXACRegistration
		}
		rules[rule.Key] = true
	}
	if len(target.RenderedSHA256) == 0 && len(rules) != len(target.Inputs) {
		return XACTarget{}, errXACRegistration
	}
	slices.SortFunc(target.Parameters, func(a, b XACParameterRule) int { return strings.Compare(a.Key, b.Key) })
	return target, nil
}

func (p *Provider) WithXACProvider(reg *XACProvider) *Provider {
	if p == nil && reg == nil {
		return nil
	}
	var scoped Provider
	if p != nil {
		scoped = *p
	}
	scoped.xac = reg
	return &scoped
}

func (p *Provider) XACBinding(app string) string {
	if p == nil || p.xac == nil || p.xac.config.LocalApp != app {
		return ""
	}
	return p.xac.binding
}

func (p *Provider) XACReceiptScope(app string) string {
	if p.XACBinding(app) == "" {
		return ""
	}
	return p.xac.receiptScope
}

func (p *Provider) validateXACDefinition(app, binding string, spec xacModelSpec) error {
	_, err := p.xacTarget(app, binding, spec, true)
	return err
}

func (p *Provider) xacTarget(app, binding string, spec xacModelSpec, definition bool) (XACTarget, error) {
	if binding == "" || p.XACBinding(app) != binding || !validXACTemplateText(spec.Template) ||
		!xacMatchesDefinition(spec.App, app, definition) || !xacMatchesDefinition(spec.Environment, p.xac.config.TargetEnvironment, definition) {
		return XACTarget{}, errXACTarget
	}
	for _, target := range p.xac.targets[csbStackHash(spec.Template)] {
		if xacMatchesDefinition(spec.Stack, target.StackName, definition) && matchXACParameters(spec, target) {
			return target, nil
		}
	}
	return XACTarget{}, errXACTarget
}

func validXACEnvironmentLabel(label string) bool {
	n := len(utf16.Encode([]rune(label)))
	return utf8.ValidString(label) && n >= 2 && n <= 32 && strings.TrimSpace(label) == label && !strings.ContainsFunc(label, unicode.IsControl)
}

func xacMatchesDefinition(value, registered string, definition bool) bool {
	if value == registered {
		return true
	}
	if !definition || len(value) > 512 {
		return false
	}
	parts := controlVariable.Split(value, -1)
	if len(parts) < 2 || !strings.HasPrefix(registered, parts[0]) {
		return false
	}
	rest := registered[len(parts[0]):]
	for _, literal := range parts[1 : len(parts)-1] {
		_, remaining, found := strings.Cut(rest, literal)
		if !found {
			return false
		}
		rest = remaining
	}
	return strings.HasSuffix(rest, parts[len(parts)-1])
}

func matchXACParameters(spec xacModelSpec, target XACTarget) bool {
	if len(spec.Inputs) != len(target.Inputs) || len(spec.Outputs) != len(target.Outputs) {
		return false
	}
	// Both sections are ordered in the original template compiler.
	for i, in := range spec.Inputs {
		if in.Key != target.Inputs[i] || !validXACTemplateText(in.Value) {
			return false
		}
	}
	for i, out := range spec.Outputs {
		if out.Key != target.Outputs[i].Key || out.Value != target.Outputs[i].Value {
			return false
		}
	}
	return true
}

func (p *Provider) prepareXAC(app, binding string, spec xacModelSpec) (string, error) {
	target, _, err := p.renderXACDeploy(app, binding, spec)
	return target.StackName, err
}

func (p *Provider) renderXACDeploy(app, binding string, spec xacModelSpec) (XACTarget, document, error) {
	target, err := p.xacTarget(app, binding, spec, false)
	if err != nil {
		return XACTarget{}, nil, err
	}
	for _, rule := range target.Parameters {
		for _, input := range spec.Inputs {
			if rule.Key == input.Key && !validXACParameter(rule.Type, input.Value) {
				return XACTarget{}, nil, errXACTarget
			}
		}
	}
	body, err := buildXACDeployBody(spec.Template, target.StackName, spec.Inputs, spec.Outputs)
	if err != nil {
		return XACTarget{}, nil, errXACTarget
	}
	if len(target.RenderedSHA256) > 0 {
		data := body["data"].(document)
		attrs := data["attributes"].(document)
		raw, err := base64.StdEncoding.DecodeString(attrs.string("template_body"))
		if err != nil || !slices.Contains(target.RenderedSHA256, csbStackHash(string(raw))) {
			return XACTarget{}, nil, errXACTarget
		}
	}
	return target, body, nil
}

func validXACParameter(kind, value string) bool {
	switch kind {
	case "token":
		return xacSafeToken.MatchString(value)
	case "integer":
		if !xacInteger.MatchString(value) {
			return false
		}
		_, err := strconv.ParseInt(value, 10, 64)
		return err == nil
	case "boolean":
		return value == "true" || value == "false"
	}
	return false
}
