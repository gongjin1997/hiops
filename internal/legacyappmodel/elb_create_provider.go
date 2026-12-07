package legacyappmodel

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// ELBCreateCloudScope comes from the environment's first confirmed EC2 host.
type ELBCreateCloudScope struct {
	AppID        string `json:"providerApp"`
	ProjectID    string `json:"projectId"`
	Account      string `json:"account"`
	AccountName  string `json:"accountName"`
	Region       string `json:"region"`
	SecurityArea string `json:"securityArea"`
}

type ELBCreateIAMConfig struct {
	Enterprise string `json:"enterprise"`
	Project    string `json:"project"`
	Account    string `json:"account"`
	Secret     string `json:"secret"`
}

type ELBCreateScopeRegistration struct {
	ELBCreateCloudScope
	BackendCIDRs  []string            `json:"backendCidrs"`
	Authorization string              `json:"authorization,omitempty"`
	IAM           *ELBCreateIAMConfig `json:"iam,omitempty"`
}

type ELBCreateProviderConfig struct {
	Endpoint       string                       `json:"endpoint"`
	LocalApp       string                       `json:"localApp"`
	HICEnvironment string                       `json:"hicEnvironment"`
	HICRegion      string                       `json:"hicRegion"`
	IAMEndpoint    string                       `json:"iamEndpoint,omitempty"`
	IAMTokenKey    string                       `json:"iamTokenKey,omitempty"`
	Scopes         []ELBCreateScopeRegistration `json:"scopes"`
}

type ELBCreateOperation string

const (
	ELBCreateLoadBalancer      ELBCreateOperation = "loadbalancer"
	ELBCreateListenerOperation ELBCreateOperation = "listener"
	ELBCreateServerGroup       ELBCreateOperation = "servergroup"
	ELBCreateGetVIP            ELBCreateOperation = "vip"
)

type ELBCreateOutcome string

const (
	ELBCreateAccepted ELBCreateOutcome = "accepted"
	ELBCreateWaiting  ELBCreateOutcome = "waiting"
	ELBCreateRejected ELBCreateOutcome = "rejected"
	ELBCreateUnknown  ELBCreateOutcome = "unknown"
	ELBCreateNotSent  ELBCreateOutcome = "not-sent"
)

type ELBCreateProgress struct {
	LoadBalancerID string
	ListenerID     string
	ListenerIndex  int
}

type ELBCreateReceipt struct {
	Outcome ELBCreateOutcome
	ID      string
	VIP     string
}

type ELBCreateProvider struct {
	endpoint, app, hicEnvironment, hicRegion, binding string
	scopes                                            map[ELBCreateCloudScope]ELBCreateScopeRegistration
	wire                                              *RuntimeGlobalParameterProvider
	iam                                               *CloudRuntime
}

const elbCreatePath = "/internal/iaas/network/elb/elbtv1/loadbalancers"

var (
	errELBCreateRegistration = modelError("原 ELB 逐资源提供方或作用域登记无效")
	errELBCreateScope        = modelError("原 ELB 逐资源请求与当前环境或已登记云范围不匹配")
	errELBCreateInput        = modelError("原 ELB 逐资源输入或监听配置无效")
)

func DecodeELBCreateProviders(raw string) (map[string]*ELBCreateProvider, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	if len(raw) > 1<<20 {
		return nil, errELBCreateRegistration
	}
	if _, err := decodeESImportObject([]byte(raw)); err != nil {
		return nil, errELBCreateRegistration
	}
	var configs map[string]ELBCreateProviderConfig
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&configs); err != nil || configs == nil {
		return nil, errELBCreateRegistration
	}
	providers := make(map[string]*ELBCreateProvider, len(configs))
	for environment, cfg := range configs {
		p, err := NewELBCreateProvider(environment, cfg, nil)
		if err != nil {
			return nil, err
		}
		providers[environment] = p
	}
	return providers, nil
}

func canonicalELBCreateEndpoint(value string, allowPath bool) (string, bool) {
	u, err := url.Parse(value)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Opaque != "" || u.ForceQuery ||
		u.RawQuery != "" || u.Fragment != "" || u.RawPath != "" || !allowPath && u.Path != "" && u.Path != "/" {
		return "", false
	}
	hostname := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if u.Port() != "" && u.Port() != "443" {
		u.Host = net.JoinHostPort(hostname, u.Port())
	} else if strings.Contains(hostname, ":") {
		u.Host = "[" + hostname + "]"
	} else {
		u.Host = hostname
	}
	if !allowPath {
		u.Path = ""
	}
	return u.String(), true
}

func NewELBCreateProvider(environment string, cfg ELBCreateProviderConfig, transport http.RoundTripper) (*ELBCreateProvider, error) {
	endpoint, ok := canonicalELBCreateEndpoint(cfg.Endpoint, false)
	if !ok || !validHistoricalEC2ID(environment) || !validHistoricalEC2ID(cfg.LocalApp) ||
		!validCSBHeader(cfg.HICEnvironment) || !validCSBHeader(cfg.HICRegion) || len(cfg.Scopes) == 0 || len(cfg.Scopes) > 100 {
		return nil, errELBCreateRegistration
	}
	client := &http.Client{Transport: transport, Timeout: 15 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	p := &ELBCreateProvider{endpoint: endpoint, app: cfg.LocalApp, hicEnvironment: cfg.HICEnvironment, hicRegion: cfg.HICRegion,
		scopes: make(map[ELBCreateCloudScope]ELBCreateScopeRegistration), wire: &RuntimeGlobalParameterProvider{client: client}}
	if cfg.IAMEndpoint != "" || cfg.IAMTokenKey != "" {
		iamEndpoint, ok := canonicalELBCreateEndpoint(cfg.IAMEndpoint, true)
		if !ok || !validCSBHeader(cfg.IAMTokenKey) {
			return nil, errELBCreateRegistration
		}
		p.iam = &CloudRuntime{endpoint: iamEndpoint, tokenKey: cfg.IAMTokenKey, client: client}
	}
	var scopeHashes []string
	for _, registered := range cfg.Scopes {
		scope := registered.ELBCreateCloudScope
		_, duplicate := p.scopes[scope]
		if duplicate || !validHistoricalEC2ID(scope.AppID) || !validCloudComputeID(scope.ProjectID) ||
			!validCSBHeader(scope.Account) || !validCSBHeader(scope.AccountName) ||
			!cloudELBName.MatchString(scope.Region) || strings.TrimPrefix(scope.Region, "hc_") == "" ||
			!cloudELBName.MatchString(scope.SecurityArea) || len(registered.BackendCIDRs) == 0 || len(registered.BackendCIDRs) > 100 ||
			(registered.Authorization != "") == (registered.IAM != nil) {
			return nil, errELBCreateRegistration
		}
		registered.BackendCIDRs = slices.Clone(registered.BackendCIDRs)
		for i, raw := range registered.BackendCIDRs {
			prefix, err := netip.ParsePrefix(raw)
			if err != nil || prefix.Bits() == 0 || prefix.Addr().Is4In6() {
				return nil, errELBCreateRegistration
			}
			registered.BackendCIDRs[i] = prefix.Masked().String()
		}
		slices.Sort(registered.BackendCIDRs)
		registered.BackendCIDRs = slices.Compact(registered.BackendCIDRs)
		identity := []string{"registered-authorization"}
		if registered.IAM != nil {
			iam := *registered.IAM
			if p.iam == nil || !validCloudComputeID(iam.Project) || !validCSBHeader(iam.Enterprise) ||
				!validCSBHeader(iam.Account) || !validCSBHeader(iam.Secret) {
				return nil, errELBCreateRegistration
			}
			registered.IAM = &iam
			identity = []string{"iam", p.iam.endpoint, p.iam.tokenKey, iam.Enterprise, iam.Project, iam.Account}
		} else if !validCSBHeader(registered.Authorization) {
			return nil, errELBCreateRegistration
		}
		input, _ := json.Marshal([]any{scope, registered.BackendCIDRs, identity})
		scopeHashes = append(scopeHashes, csbStackHash(string(input)))
		p.scopes[scope] = registered
	}
	slices.Sort(scopeHashes)
	p.binding = csbStackHash(strings.Join(append([]string{"elb-create-v1", environment, p.app, endpoint, p.hicEnvironment, p.hicRegion}, scopeHashes...), "\x00"))
	return p, nil
}

func (p *Provider) WithELBCreateProvider(binding *ELBCreateProvider) *Provider {
	if p == nil && binding == nil {
		return nil
	}
	var scoped Provider
	if p != nil {
		scoped = *p
	}
	scoped.elbCreate = binding
	return &scoped
}

func (p *Provider) ELBCreateBinding(app string) string {
	if p == nil || p.elbCreate == nil || p.elbCreate.app != app {
		return ""
	}
	return p.elbCreate.binding
}

// ELBCreateReceiptScope is stable across credential rotations and separates
// remote ID namespaces for registered providers and their cloud projects.
func (p *Provider) ELBCreateReceiptScope(app string, cloud ELBCreateCloudScope) string {
	if p.ELBCreateBinding(app) == "" {
		return ""
	}
	if _, ok := p.elbCreate.scopes[cloud]; !ok {
		return ""
	}
	// The provider's resource namespace is shared by every local environment
	// that uses this site and cloud project, independent of credential mode.
	return csbStackHash(strings.Join([]string{"elb-create-receipt-v1", p.elbCreate.endpoint,
		p.elbCreate.hicEnvironment, p.elbCreate.hicRegion, cloud.AppID, cloud.ProjectID}, "\x00"))
}

func (p *Provider) PrepareELBCreate(app, binding string, cloud ELBCreateCloudScope, in ELBCreateInput) error {
	if binding == "" || binding != p.ELBCreateBinding(app) {
		return errELBCreateScope
	}
	registered, ok := p.elbCreate.scopes[cloud]
	if !ok {
		return errELBCreateScope
	}
	return validateResolvedELBCreate(in, registered.BackendCIDRs)
}

func (p *Provider) CallELBCreate(ctx context.Context, app, binding, actor string, cloud ELBCreateCloudScope, in ELBCreateInput,
	op ELBCreateOperation, progress ELBCreateProgress, permit func(context.Context) (bool, error)) (ELBCreateReceipt, error) {
	notSent := ELBCreateReceipt{Outcome: ELBCreateNotSent}
	if err := p.PrepareELBCreate(app, binding, cloud, in); err != nil {
		return notSent, err
	}
	if !validCSBHeader(actor) {
		return notSent, errELBCreateScope
	}
	method, suffix, body, err := prepareELBCreateOperation(cloud, in, op, progress)
	if err != nil || method == http.MethodPost && permit == nil {
		return notSent, errELBCreateInput
	}
	conn := p.elbCreate
	wire, err := json.Marshal(body)
	if err != nil {
		return notSent, errELBCreateInput
	}
	var req *http.Request
	if method == http.MethodGet {
		req, err = http.NewRequestWithContext(ctx, method, conn.endpoint+elbCreatePath+suffix, nil)
	} else {
		req, err = http.NewRequestWithContext(ctx, method, conn.endpoint+elbCreatePath+suffix, bytes.NewReader(wire))
	}
	if err != nil {
		return notSent, errELBCreateInput
	}
	req.GetBody = nil
	account := cloud.AccountName
	if op == ELBCreateLoadBalancer {
		account = cloud.Account
	}
	hicInfo, _ := json.Marshal(document{"appid": cloud.AppID, "userid": actor, "projectid": cloud.ProjectID, "account": account})
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-HIC-Scope", "internal")
	req.Header.Set("X-HIC-Rtype", "sync")
	req.Header.Set("X-HIC-Env", conn.hicEnvironment)
	req.Header.Set("X-HIC-Region", conn.hicRegion)
	req.Header.Set("X-HIC-Info", string(hicInfo))
	registered := conn.scopes[cloud]
	token := registered.Authorization
	if iam := registered.IAM; iam != nil {
		token, err = conn.iam.requestToken(ctx, document{"enterprise": iam.Enterprise, "project": iam.Project, "account": iam.Account}, iam.Secret)
		if err != nil || !validCSBHeader(token) {
			return notSent, errELBCreateScope
		}
	}
	req.Header.Set("Authorization", token)
	if method == http.MethodPost {
		ok, err := permit(ctx)
		if err != nil || !ok {
			return notSent, err
		}
	}
	if ctx.Err() != nil {
		return notSent, ctx.Err()
	}
	status, reply := conn.wire.send(req)
	return interpretELBCreateReply(status, reply, cloud, op, progress), nil
}

func elbCreateStableName(prefix string, in ELBCreateInput, index int) string {
	raw := sha256.Sum256([]byte(in.TaskID + "\x00" + strconv.Itoa(index)))
	return prefix + strconv.FormatUint(binary.BigEndian.Uint64(raw[:8])%1_000_000_000_000_000, 10)
}

func prepareELBCreateOperation(cloud ELBCreateCloudScope, in ELBCreateInput, op ELBCreateOperation, at ELBCreateProgress) (string, string, document, error) {
	method, remainder, dataType := http.MethodPost, "", ""
	body, attrs := document{}, document{}
	switch op {
	case ELBCreateLoadBalancer:
		if at.LoadBalancerID != "" || at.ListenerID != "" {
			return "", "", nil, errELBCreateInput
		}
		dataType = "loadbalancer"
		attrs = document{"name": elbCreateStableName("elb-", in, -1), "instanceType": "2", "networkType": "1",
			"regionCode": strings.TrimPrefix(cloud.Region, "hc_"), "securityCode": cloud.SecurityArea}
	case ELBCreateGetVIP:
		if !validCSBStackReceiptID(at.LoadBalancerID) {
			return "", "", nil, errELBCreateInput
		}
		return http.MethodGet, "/" + at.LoadBalancerID, nil, nil
	case ELBCreateListenerOperation, ELBCreateServerGroup:
		if !validCSBStackReceiptID(at.LoadBalancerID) || at.ListenerIndex < 0 || at.ListenerIndex >= len(in.Listeners) {
			return "", "", nil, errELBCreateInput
		}
		listener := in.Listeners[at.ListenerIndex]
		remainder = "/" + at.LoadBalancerID + "/listeners"
		body["loadBalancerId"] = at.LoadBalancerID
		if op == ELBCreateListenerOperation {
			if at.ListenerID != "" {
				return "", "", nil, errELBCreateInput
			}
			dataType = "listener"
			attrs = listener.wireAttributes()
		} else {
			if !validCSBStackReceiptID(at.ListenerID) {
				return "", "", nil, errELBCreateInput
			}
			dataType = "servergroup"
			remainder += "/" + at.ListenerID + "/serverGroups"
			body["listenerId"] = at.ListenerID
			backends := make([]document, 0, len(in.Backends))
			for _, host := range in.Backends {
				backends = append(backends, document{"port": listener.BackendPort, "ip": host.IP, "serverName": host.HostName, "weight": 1, "type": 1})
			}
			attrs = document{"serverGroupName": elbCreateStableName("server-group-", in, at.ListenerIndex), "backendServers": backends}
		}
	default:
		return "", "", nil, errELBCreateInput
	}
	body["data"] = document{"type": dataType, "attributes": attrs}
	return method, remainder, body, nil
}

func interpretELBCreateReply(status int, outer document, cloud ELBCreateCloudScope, op ELBCreateOperation, at ELBCreateProgress) ELBCreateReceipt {
	unknown := ELBCreateReceipt{Outcome: ELBCreateUnknown}
	if csbStackHTTPRejection(status) {
		return ELBCreateReceipt{Outcome: ELBCreateRejected}
	}
	if status != http.StatusOK || outer == nil {
		return unknown
	}
	data, attrs := objectField(outer, "data"), document(nil)
	if data != nil {
		attrs = objectField(data, "attributes")
	}
	if data == nil && objectField(outer, "error") != nil && outer["data"] == nil {
		return ELBCreateReceipt{Outcome: ELBCreateRejected}
	}
	if attrs == nil || !elbCreateReplyScope(outer, data, attrs, cloud, at) {
		return unknown
	}
	switch op {
	case ELBCreateGetVIP:
		if explicit, exists := data["id"]; exists && explicit != at.LoadBalancerID {
			return unknown
		}
		if outer["error"] != nil {
			return unknown
		}
		raw, present := attrs["vipList"]
		if !present || raw == nil {
			return ELBCreateReceipt{Outcome: ELBCreateWaiting}
		}
		vips, ok := raw.([]any)
		if !ok {
			return unknown
		}
		if len(vips) == 0 {
			return ELBCreateReceipt{Outcome: ELBCreateWaiting}
		}
		row, ok := cloudELBObject(vips[0])
		if !ok {
			return unknown
		}
		vip := row.string("vip")
		if vip == "" && (row["vip"] == nil || row["vip"] == "") {
			return ELBCreateReceipt{Outcome: ELBCreateWaiting}
		}
		if !validELBCreateVIP(vip) {
			return unknown
		}
		return ELBCreateReceipt{Outcome: ELBCreateAccepted, ID: at.LoadBalancerID, VIP: vip}
	case ELBCreateLoadBalancer:
		loadBalancerID, _ := data["loadBalancerId"].(string)
		if explicit, exists := data["id"]; exists && explicit != loadBalancerID {
			return unknown
		}
		return elbCreateWriteResult(outer, data, attrs, "status", "success", "loadBalancerId")
	case ELBCreateListenerOperation:
		return elbCreateWriteResult(outer, data, attrs, "resultCode", "2000033", "id")
	case ELBCreateServerGroup:
		return elbCreateWriteResult(outer, data, attrs, "resultCode", "3000010", "id")
	}
	return unknown
}

// FastJSON's getString preserves the first VIP as a scalar. Each downstream
// component (for example an A record) validates its own input type.
func validELBCreateVIP(value string) bool {
	return value != "" && len(value) <= 128 && strings.IndexFunc(value, unicode.IsControl) < 0
}

func elbCreateWriteResult(outer, data, attrs document, field, success, idKey string) ELBCreateReceipt {
	status := attrs.string(field)
	id, _ := data[idKey].(string)
	if outer["error"] == nil && status == success && validCSBStackReceiptID(id) {
		return ELBCreateReceipt{Outcome: ELBCreateAccepted, ID: id}
	}
	if outer["error"] == nil && status != "" && status != success && data[idKey] == nil && data["id"] == nil && data["loadBalancerId"] == nil {
		return ELBCreateReceipt{Outcome: ELBCreateRejected}
	}
	return ELBCreateReceipt{Outcome: ELBCreateUnknown}
}

func elbCreateReplyScope(outer, data, attrs document, cloud ELBCreateCloudScope, at ELBCreateProgress) bool {
	expected := map[string]string{"appid": cloud.AppID, "appId": cloud.AppID, "projectid": cloud.ProjectID, "projectId": cloud.ProjectID}
	if at.LoadBalancerID != "" {
		expected["loadBalancerId"] = at.LoadBalancerID
	}
	if at.ListenerID != "" {
		expected["listenerId"] = at.ListenerID
	}
	for _, row := range []document{outer, data, attrs} {
		for key, wanted := range expected {
			if supplied, exists := row[key]; exists && supplied != wanted {
				return false
			}
		}
	}
	return true
}
