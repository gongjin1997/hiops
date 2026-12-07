package legacyappmodel

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

type CSBStackParameter struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

type CSBStackOutput = CSBStackParameter

type CSBStackInput struct {
	ECS           *ecsModelStep         `json:"ecs,omitempty"`
	EKS           *eksModelStep         `json:"eks,omitempty"`
	Component     *modelComponentStep   `json:"component,omitempty"`
	ECR           *ecrModelStep         `json:"ecr,omitempty"`
	XAC           *xacModelSpec         `json:"xac,omitempty"`
	Directory     []resourceNode        `json:"directoryNodes,omitempty"`
	FunctionReads cloudELBFunctionReads `json:"functionReads,omitzero"`
	Resource      document              `json:"resource,omitempty"`
	BodyFormat    string                `json:"bodyFormat"`
	DeployBody    string                `json:"deployBody"`
	Inputs        []CSBStackParameter   `json:"inputs"`
	Outputs       []CSBStackOutput      `json:"outPuts"`
}

type CSBStackTarget struct {
	componentCount int
	StackName      string                  `json:"stackName"`
	BodyFormat     string                  `json:"bodyFormat"`
	TemplateSHA256 string                  `json:"templateSha256"`
	RenderedSHA256 []string                `json:"renderedSha256"`
	Outputs        []CSBStackOutput        `json:"outputs"`
	Parameters     []CSBStackParameterRule `json:"parameters,omitempty"`
}

type CSBStackProviderConfig struct {
	ResourceTargets     []CSBResourceTarget              `json:"resourceTargets,omitempty"`
	Endpoint            string                           `json:"endpoint"`
	Method              string                           `json:"method"`
	LocalApp            string                           `json:"localApp"`
	ProviderApp         string                           `json:"providerApp"`
	CreateKey           string                           `json:"createKey"`
	QueryKey            string                           `json:"queryKey"`
	QueryScope          string                           `json:"queryScope"`
	Authorization       string                           `json:"authorization"`
	IAM                 *RuntimeGlobalParameterIAMConfig `json:"iam"`
	Targets             []CSBStackTarget                 `json:"targets"`
	AuthorizationTenant string                           `json:"authorizationTenant"`
	JobEnterprise       string                           `json:"jobEnterprise"`
}

type CSBStackOutcome string

const (
	CSBStackNotSent   CSBStackOutcome = "not-sent"
	CSBStackAccepted  CSBStackOutcome = "accepted"
	CSBStackWaiting   CSBStackOutcome = "waiting"
	CSBStackSucceeded CSBStackOutcome = "succeeded"
	CSBStackFailed    CSBStackOutcome = "failed"
	CSBStackRejected  CSBStackOutcome = "rejected"
	CSBStackUnknown   CSBStackOutcome = "unknown"
)

type CSBStackReceipt struct {
	ComponentServices map[string]string
	// Private XAC provider progress, stored only in the protected work record.
	Message    string
	Outcome    CSBStackOutcome
	ID, Status string
	// Terminal records the original stack lifecycle, independently of the step result.
	Terminal bool
	Outputs  map[string]any
	// ResourceCounts contains only known status buckets and approved resource names.
	ResourceCounts map[string]int
}

type CSBStackProvider struct {
	resources     map[resourceTargetKey]CSBResourceTarget
	resourceScope string
	config        CSBStackProviderConfig
	scope         string
	targets       map[string]CSBStackTarget
	wire          *RuntimeGlobalParameterProvider
	receiptScope  string
}

const maxCSBStackBody = 1 << 20

var (
	errCSBStackRegistration = errors.New("原 CSB 资源栈环境登记无效")
	errCSBStackTarget       = modelError("原 CSB 资源栈、模板或参数与环境登记不匹配")
	errCSBStackActor        = modelError("原 CSB 资源栈操作人无效")
	errCSBStackIAM          = modelError("原 CSB 资源栈授权暂不可用")
	csbStackToken           = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)
	csbStackFunction        = regexp.MustCompile(`\{Fn::(?:envVal|randomPass|randomEcsPwd|randomGaussPwd|randomRedisPwd|getToken)(?:\(\w*(?:,\w+)?\))?\}`)
)

func DecodeCSBStackProviders(raw string) (map[string]*CSBStackProvider, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	if len(raw) > maxCSBStackBody {
		return nil, errCSBStackRegistration
	}
	if _, err := decodeESImportObject([]byte(raw)); err != nil {
		return nil, errCSBStackRegistration
	}
	var configs map[string]CSBStackProviderConfig
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&configs); err != nil || configs == nil {
		return nil, errCSBStackRegistration
	}
	providers := make(map[string]*CSBStackProvider, len(configs))
	type writeScope struct{ owner, stack string }
	seen := map[writeScope]string{}
	for environment, config := range configs {
		p, err := NewCSBStackProvider(environment, config, nil)
		if err != nil {
			return nil, err
		}
		var names []string
		for _, target := range p.targets {
			names = append(names, target.StackName)
		}
		for key := range p.resources {
			names = append(names, key.name)
		}
		for _, name := range names {
			scope := writeScope{p.receiptScope, name}
			if owner, exists := seen[scope]; exists && owner != environment {
				return nil, errCSBStackRegistration
			}
			seen[scope] = environment
		}
		providers[environment] = p
	}
	return providers, nil
}

func NewCSBStackProvider(environment string, cfg CSBStackProviderConfig, transport http.RoundTripper) (*CSBStackProvider, error) {
	endpoint, err := url.Parse(cfg.Endpoint)
	if err != nil || endpoint.Scheme != "https" || endpoint.Hostname() == "" || endpoint.User != nil ||
		endpoint.Opaque != "" || endpoint.RawQuery != "" || endpoint.ForceQuery || endpoint.Fragment != "" ||
		!validHistoricalEC2ID(environment) || !validHistoricalEC2ID(cfg.LocalApp) ||
		!validCSBHeader(cfg.CreateKey) || !validCSBHeader(cfg.QueryKey) || strings.EqualFold(cfg.CreateKey, cfg.QueryKey) ||
		len(cfg.Targets)+len(cfg.ResourceTargets) < 1 || len(cfg.Targets) > 100 || len(cfg.ResourceTargets) > 100 ||
		cfg.Authorization != "" && (!validCSBHeader(cfg.Authorization) || cfg.IAM != nil) ||
		cfg.AuthorizationTenant != "" && (cfg.Authorization == "" || !validCSBHeader(cfg.AuthorizationTenant)) ||
		cfg.JobEnterprise != "" && !validCSBStackContextID(cfg.JobEnterprise) {
		return nil, errCSBStackRegistration
	}
	if cfg.Method != "" && !strings.EqualFold(cfg.Method, http.MethodGet) && !strings.EqualFold(cfg.Method, http.MethodPost) ||
		cfg.QueryScope != "" && cfg.QueryScope != "id" && cfg.QueryScope != "metadata" {
		return nil, errCSBStackRegistration
	}
	if cfg.QueryScope == "" {
		cfg.QueryScope = "metadata"
	}
	// JDK8 writes a nonempty body even when the site configured GET. Both old
	// operations therefore use POST on the wire. Normalize the default TLS port.
	host := strings.ToLower(strings.TrimSuffix(endpoint.Hostname(), "."))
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
	if endpoint.RawPath != "" {
		return nil, errCSBStackRegistration
	}
	cfg.Endpoint = endpoint.String()
	cfg.Method = http.MethodPost
	physical := []string{"csb-stack-receipts-v1", cfg.Endpoint, cfg.CreateKey, cfg.LocalApp}
	identity := []string{"csb-stack-v1", environment, cfg.LocalApp, cfg.Endpoint, cfg.CreateKey, cfg.QueryKey, cfg.QueryScope}
	if cfg.JobEnterprise != "" {
		identity = append(identity, "job-enterprise", cfg.JobEnterprise)
	}
	if cfg.IAM != nil {
		iam := *cfg.IAM
		if !validHistoricalEC2ID(cfg.ProviderApp) || !validCSBHeader(iam.TokenKey) || !validCSBHeader(iam.Enterprise) ||
			!validCSBHeader(iam.Account) || !validCSBHeader(iam.Secret) || strings.EqualFold(iam.TokenKey, cfg.CreateKey) ||
			strings.EqualFold(iam.TokenKey, cfg.QueryKey) {
			return nil, errCSBStackRegistration
		}
		cfg.IAM = &iam
		physical = append(physical, cfg.ProviderApp, iam.Enterprise)
		identity = append(identity, cfg.ProviderApp, iam.TokenKey, iam.Enterprise, iam.Account)
	} else if cfg.Authorization != "" {
		if cfg.AuthorizationTenant != "" {
			physical = append(physical, cfg.AuthorizationTenant)
		}
		identity = append(identity, "static-authorization", cfg.AuthorizationTenant)
	}
	wire := &RuntimeGlobalParameterProvider{config: RuntimeGlobalParameterConfig{
		Endpoint: cfg.Endpoint, Method: cfg.Method, ProviderApp: cfg.ProviderApp, IAM: cfg.IAM,
	}, client: &http.Client{Timeout: 15 * time.Second, Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	p := &CSBStackProvider{config: cfg, targets: map[string]CSBStackTarget{}, wire: wire}
	targetIdentities := make([]string, 0, len(cfg.Targets))
	for _, target := range cfg.Targets {
		target.BodyFormat = strings.ToLower(target.BodyFormat)
		source := target.BodyFormat + ":" + target.TemplateSHA256
		if !csbStackToken.MatchString(target.StackName) || !validCSBStackHash(target.TemplateSHA256) ||
			target.BodyFormat != "json" && target.BodyFormat != "yaml" || len(target.RenderedSHA256) > 100 ||
			p.targets[source].StackName != "" || !validCSBStackOutputs(target.Outputs) {
			return nil, errCSBStackRegistration
		}
		target.Parameters, err = normalizeCSBStackRules(target.Parameters)
		if err != nil {
			return nil, errCSBStackRegistration
		}
		target.RenderedSHA256 = slices.Clone(target.RenderedSHA256)
		if len(target.RenderedSHA256) == 0 && len(target.Parameters) == 0 {
			target.RenderedSHA256 = []string{target.TemplateSHA256}
		}
		for _, rendered := range target.RenderedSHA256 {
			if !validCSBStackHash(rendered) {
				return nil, errCSBStackRegistration
			}
		}
		slices.Sort(target.RenderedSHA256)
		target.RenderedSHA256 = slices.Compact(target.RenderedSHA256)
		target.Outputs = slices.Clone(target.Outputs)
		slices.SortFunc(target.Outputs, func(a, b CSBStackOutput) int { return strings.Compare(a.Key, b.Key) })
		p.targets[source] = target
		raw, _ := json.Marshal(target)
		targetIdentities = append(targetIdentities, csbStackHash(string(raw)))
	}
	slices.Sort(targetIdentities)
	p.receiptScope = csbStackHash(strings.Join(physical, "\x00"))
	p.scope = csbStackHash(strings.Join(append(identity, targetIdentities...), "\x00"))
	p.config.Targets, p.config.ResourceTargets = nil, nil
	if err := p.configureResources(cfg.ResourceTargets); err != nil {
		return nil, err
	}
	return p, nil
}

func csbStackHash(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

func validCSBStackHash(value string) bool {
	raw, err := hex.DecodeString(value)
	return err == nil && len(raw) == sha256.Size && strings.ToLower(value) == value
}

func validCSBStackOutputs(outputs []CSBStackOutput) bool {
	if len(outputs) > 100 {
		return false
	}
	seen := make(map[string]bool, len(outputs))
	for _, out := range outputs {
		item, field, ok := strings.Cut(out.Value, ".")
		if !csbStackToken.MatchString(out.Key) || !ok || item == "" || field == "" || len(out.Value) > 512 ||
			!utf8.ValidString(out.Value) || strings.ContainsRune(out.Value, 0) || seen[out.Key] {
			return false
		}
		seen[out.Key] = true
	}
	return true
}

func (p *Provider) WithCSBStackProvider(reg *CSBStackProvider) *Provider {
	if p == nil && reg == nil {
		return nil
	}
	var scoped Provider
	if p != nil {
		scoped = *p
	}
	scoped.csbStack = reg
	return &scoped
}

func (p *Provider) CSBStackBinding(app string) string {
	if p == nil || p.csbStack == nil || p.csbStack.config.LocalApp != app {
		return ""
	}
	return p.csbStack.scope
}

// CSBStackReceiptScope identifies the remote ID namespace shared by a provider's
// approved stacks. It is independent of configured templates and credential values.
func (p *Provider) CSBStackReceiptScope(app string) string {
	if p == nil || p.csbStack == nil || p.csbStack.config.LocalApp != app {
		return ""
	}
	return p.csbStack.receiptScope
}

func (p *Provider) csbStackTemplate(app, binding string, in CSBStackInput) (CSBStackTarget, error) {
	if !p.currentStackBinding(app, binding) || in.Resource != nil || len(in.DeployBody) > maxCSBStackBody ||
		!utf8.ValidString(in.DeployBody) || !validCSBStackOutputs(in.Outputs) || len(in.Inputs) > 100 {
		return CSBStackTarget{}, errCSBStackTarget
	}
	format := strings.ToLower(in.BodyFormat)
	target, exists := p.csbStack.targets[format+":"+csbStackHash(in.DeployBody)]
	if !exists || csbStackFunction.MatchString(in.DeployBody) {
		return CSBStackTarget{}, errCSBStackTarget
	}
	for _, param := range in.Inputs {
		if !csbStackToken.MatchString(param.Key) || len(param.Value) > maxCSBStackBody || !utf8.ValidString(param.Value) ||
			strings.ContainsRune(param.Value, 0) || csbStackFunction.MatchString(param.Value) {
			return CSBStackTarget{}, errCSBStackTarget
		}
	}
	for _, output := range in.Outputs {
		if !slices.Contains(target.Outputs, output) {
			return CSBStackTarget{}, errCSBStackTarget
		}
	}
	if len(target.Parameters) > 0 {
		if _, ok := csbStackRuleTemplate(target, in.DeployBody); !ok {
			return CSBStackTarget{}, errCSBStackTarget
		}
	}
	return target, nil
}

func (p *Provider) ValidateCSBStackTemplate(app, binding string, in CSBStackInput) (string, error) {
	target, err := p.csbStackTemplate(app, binding, in)
	return target.StackName, err
}

func (p *Provider) renderCSBStack(app, binding, actor string, in CSBStackInput) (CSBStackTarget, string, error) {
	if in.Resource != nil {
		return p.renderCSBResource(app, binding, in.Resource)
	}
	target, in, err := p.csbStackContextTemplate(app, binding, actor, in)
	if err != nil {
		return target, "", err
	}
	body := in.DeployBody
	for _, param := range in.Inputs {
		token := "$${" + param.Key + "}"
		if strings.Contains(param.Value, "\x00") ||
			len(body)+strings.Count(body, token)*(len(param.Value)-len(token)) > maxCSBStackBody {
			return target, "", errCSBStackTarget
		}
		body = strings.ReplaceAll(body, token, param.Value)
	}
	exact := slices.Contains(target.RenderedSHA256, csbStackHash(body))
	if !exact && !csbStackCheckRules(target, in, body) || csbStackFunction.MatchString(body) ||
		csbStackDocumentName(target.BodyFormat, body) != target.StackName {
		return target, "", errCSBStackTarget
	}
	return target, body, nil
}

func csbStackDocumentName(format, body string) string {
	if format == "json" {
		obj, err := decodeESImportObject([]byte(body))
		if err != nil {
			return ""
		}
		metadata, _ := obj["metadata"].(map[string]any)
		name, _ := metadata["name"].(string)
		return name
	}
	var obj struct {
		Metadata struct {
			Name string `yaml:"name"`
		} `yaml:"metadata"`
	}
	d := yaml.NewDecoder(strings.NewReader(body))
	if d.Decode(&obj) != nil || d.Decode(new(yaml.Node)) != io.EOF {
		return ""
	}
	return obj.Metadata.Name
}

func (p *Provider) PrepareCSBStack(app, binding string, in CSBStackInput) (string, error) {
	return p.PrepareCSBStackForActor(app, binding, "", in)
}

func (p *Provider) PrepareCSBStackForActor(app, binding, actor string, in CSBStackInput) (string, error) {
	target, _, err := p.renderCSBStack(app, binding, actor, in)
	return target.StackName, err
}

func (p *Provider) SubmitCSBStack(ctx context.Context, app, binding, actor string, in CSBStackInput,
	beforeSend func(context.Context) (bool, error)) (CSBStackReceipt, error) {
	target, body, err := p.renderCSBStack(app, binding, actor, in)
	if err != nil {
		return CSBStackReceipt{Outcome: CSBStackNotSent}, err
	}
	cfg := p.csbStack.config
	contentType := "application/json"
	if target.BodyFormat == "yaml" {
		contentType = "application/x-yaml"
	}
	req, err := p.csbStack.request(ctx, cfg.CreateKey, actor, contentType, "", body)
	if err != nil {
		return CSBStackReceipt{Outcome: CSBStackNotSent}, err
	}
	if beforeSend != nil {
		ok, err := beforeSend(ctx)
		if err != nil || !ok {
			return CSBStackReceipt{Outcome: CSBStackNotSent}, err
		}
	}
	status, reply := p.csbStack.wire.send(req)
	if csbStackHTTPRejection(status) {
		return CSBStackReceipt{Outcome: CSBStackRejected, Terminal: true}, nil
	}
	if status != http.StatusOK || reply == nil {
		return CSBStackReceipt{Outcome: CSBStackUnknown}, nil
	}
	data, _ := reply["data"].(map[string]any)
	id, _ := data["id"].(string)
	if in.Resource != nil && (!iacReplyOK(reply, true) || !iacReplyOK(data, false)) {
		return CSBStackReceipt{Outcome: CSBStackUnknown}, nil
	}
	if !validCSBStackReceiptID(id) || !csbStackReplyNonContradictory(reply) || !csbStackIdentity(reply, data, nil, id, cfg.LocalApp, target.StackName, false) {
		return CSBStackReceipt{Outcome: CSBStackUnknown}, nil
	}
	return CSBStackReceipt{Outcome: CSBStackAccepted, ID: id}, nil
}

func (p *CSBStackProvider) request(ctx context.Context, key, actor, contentType, id, body string) (*http.Request, error) {
	if !validCSBHeader(actor) {
		return nil, errCSBStackActor
	}
	auth := p.config.Authorization
	if p.config.IAM != nil {
		var ok bool
		auth, ok = p.wire.confirmedIAMAuthorization(ctx)
		if !ok {
			return nil, errCSBStackIAM
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.config.Endpoint, bytes.NewBufferString(body))
	if err != nil {
		return nil, errCSBStackRegistration
	}
	req.GetBody = nil
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("appid", p.config.LocalApp)
	req.Header.Set("userid", actor)
	req.Header.Set("appKey", key)
	if id != "" {
		req.Header.Set("id", id)
	}
	if auth != "" {
		req.Header.Set("authorization", auth)
	}
	return req, nil
}

func validCSBStackReceiptID(id string) bool {
	return csbStackToken.MatchString(id) && id != "." && id != ".."
}

func csbStackHTTPRejection(code int) bool {
	switch code {
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusMethodNotAllowed,
		http.StatusUnsupportedMediaType, http.StatusUnprocessableEntity:
		return true
	}
	return false
}

func (p *Provider) CheckCSBStack(ctx context.Context, app, binding, actor, id string, in CSBStackInput) (CSBStackReceipt, error) {
	target, _, err := p.renderCSBStack(app, binding, actor, in)
	if err != nil || !validCSBStackReceiptID(id) {
		return CSBStackReceipt{Outcome: CSBStackNotSent}, errCSBStackTarget
	}
	cfg := p.csbStack.config
	req, err := p.csbStack.request(ctx, cfg.QueryKey, actor, "application/json", id, "{}")
	if err != nil {
		return CSBStackReceipt{Outcome: CSBStackNotSent}, err
	}
	status, reply := p.csbStack.wire.send(req)
	if csbStackHTTPRejection(status) {
		return CSBStackReceipt{Outcome: CSBStackRejected}, nil
	}
	metadata, _ := reply["metadata"].(map[string]any)
	if status != http.StatusOK || metadata == nil || !csbStackReplyNonContradictory(reply) || !csbStackIdentity(reply, nil, metadata, id, cfg.LocalApp, target.StackName, cfg.QueryScope != "id") {
		return CSBStackReceipt{Outcome: CSBStackUnknown}, nil
	}
	if in.Resource != nil {
		if nested, present := reply["data"]; present {
			row, ok := nested.(map[string]any)
			if !ok || !iacReplyOK(row, false) || !csbStackIdentity(reply, row, metadata, id, cfg.LocalApp, target.StackName, cfg.QueryScope != "id") {
				return CSBStackReceipt{Outcome: CSBStackUnknown}, nil
			}
		}
		return csbResourceReceipt(in.Resource, reply, metadata, target.componentCount, id), nil
	}
	switch state, _ := metadata["status"].(string); state {
	case "BUILDING", "UPDATING", "INIT", "RUNNING", "DELETING":
		return CSBStackReceipt{Outcome: CSBStackWaiting, ID: id, Status: state, ResourceCounts: csbStackResourceCounts(reply, target.Outputs)}, nil
	case "FAILED", "CANCELED", "DELETED", "DELETE_FAIL":
		return CSBStackReceipt{Outcome: CSBStackFailed, ID: id, Status: state, Terminal: state != "DELETE_FAIL", ResourceCounts: csbStackResourceCounts(reply, target.Outputs)}, nil
	case "SUCCESS":
		out, ok := csbStackOutputs(reply, in.Outputs)
		if ok {
			return CSBStackReceipt{Outcome: CSBStackSucceeded, ID: id, Status: state, Terminal: true, Outputs: out, ResourceCounts: csbStackResourceCounts(reply, target.Outputs)}, nil
		}
	}
	return CSBStackReceipt{Outcome: CSBStackUnknown}, nil
}

func csbStackReplyNonContradictory(reply document) bool {
	if result, present := reply["code"]; present && reply.string("code") != "200" && result != "0000" {
		return false
	}
	return reply["success"] != false
}

func csbStackIdentity(root, data, metadata map[string]any, id, app, stack string, strict bool) bool {
	var seenID, seenApp, seenStack bool
	for i, row := range []map[string]any{root, data, metadata} {
		for key, value := range row {
			switch strings.ToLower(key) {
			case "list", "items", "results":
				return false
			case "id", "jobid", "deployid":
				if value != id {
					return false
				}
				seenID = true
			case "appid":
				if value != app {
					return false
				}
				seenApp = true
			case "stackname", "name":
				if !strings.EqualFold(key, "stackName") && i != 2 {
					continue
				}
				if value != stack {
					return false
				}
				seenStack = true
			}
		}
	}
	return !strict || seenID && seenApp && seenStack
}

// A resource is approved when it is present in the registered output contract.
// Keep the counts independent from task output values and redact all payloads.
func csbStackResourceCounts(reply document, approved []CSBStackOutput) map[string]int {
	allowed := make(map[string]struct{}, len(approved))
	for _, out := range approved {
		resource, _, _ := strings.Cut(out.Value, ".")
		allowed[resource] = struct{}{}
	}
	counts := map[string]int{}
	for _, status := range []string{"imported", "success", "building", "updating", "init", "running", "failed", "canceled", "deleted", "deleting", "delete_fail"} {
		rows, _ := reply[status].(map[string]any)
		for name := range rows {
			if _, ok := allowed[name]; ok {
				counts[status]++
			}
		}
	}
	return counts
}

func csbStackOutputs(reply document, outputs []CSBStackOutput) (map[string]any, bool) {
	selected := make(map[string]any, len(outputs))
	success, _ := reply["success"].(map[string]any)
	imported, _ := reply["imported"].(map[string]any)
	if reply["success"] != nil && success == nil || reply["imported"] != nil && imported == nil {
		return nil, false
	}
	for _, out := range outputs {
		resource, key, _ := strings.Cut(out.Value, ".")
		entry := success[resource]
		if replacement, exists := imported[resource]; exists {
			entry = replacement
		}
		row, _ := entry.(map[string]any)
		if entry != nil && row == nil {
			return nil, false
		}
		selected[out.Key] = row[key]
	}
	return selected, true
}
