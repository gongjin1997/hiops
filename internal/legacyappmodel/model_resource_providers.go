package legacyappmodel

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

const (
	modelResourcePlugin = "local-model-resource"
	modelResourcePrefix = "model-resource:"
)

var (
	errACLProviderConfig     = errors.New("LIVEOPS_APPDEPLOY_ACL_PROVIDERS 环境登记无效")
	errDNSBindProviderConfig = errors.New("LIVEOPS_APPDEPLOY_DNS_BIND_PROVIDERS 环境登记无效")
	errGaussOpProviderConfig = errors.New("LIVEOPS_APPDEPLOY_GAUSS_OP_PROVIDERS 环境登记无效")
	validDNSZonePattern      = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9.-]{0,252}$`)
)

func parseStrictHTTPSProviderURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Host == "" || u.User != nil ||
		u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return "", errors.New("provider endpoint must be a clean https URL")
	}
	return strings.TrimRight(u.String(), "/"), nil
}

func newResourceHTTPClient() *http.Client {
	return &http.Client{
		Timeout: 15 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func buildHICHeader(appID, account, projectID, userID string) string {
	m := map[string]string{
		"appid":        appID,
		"account":      account,
		"benefitappid": appID,
		"projectid":    projectID,
	}
	if userID != "" {
		m["userid"] = userID
	}
	raw, _ := json.Marshal(m)
	return string(raw)
}

// ---------- ACL Provider (aclRuleCreate / checkVpcJob / aclRuleDel) ----------

type ACLProviderConfig struct {
	Endpoint         string `json:"endpoint"`
	LocalApp         string `json:"localApp"`
	FindACLKey       string `json:"findAclKey"`
	CreateACLRuleKey string `json:"createAclRuleKey"`
	CheckJobKey      string `json:"checkJobKey"`
	DeleteACLRuleKey string `json:"deleteAclRuleKey"`
	Authorization    string `json:"authorization,omitempty"`
}

type ACLProvider struct {
	environment, app, endpoint string
	findKey, createKey         string
	checkKey, deleteKey        string
	auth, binding              string
	client                     *http.Client
}

type ACLRuleRequest struct {
	RuleType        string `json:"rule_type"`
	Action          string `json:"action"`
	Protocol        string `json:"protocol"`
	SourceIP        string `json:"source_ip_address"`
	SourcePort      string `json:"source_port"`
	DestinationIP   string `json:"destination_ip_address"`
	DestinationPort string `json:"destination_port"`
	RegionCode      string `json:"region_code"`
	SecurityArea    string `json:"security_area_code"`
	Description     string `json:"description"`
	Director        string `json:"department_director"`
}

func DecodeACLProviders(raw string) (map[string]*ACLProvider, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	if len(raw) > 1<<20 {
		return nil, errACLProviderConfig
	}
	if _, err := decodeESImportObject([]byte(raw)); err != nil {
		return nil, errACLProviderConfig
	}
	var configs map[string]ACLProviderConfig
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&configs); err != nil || configs == nil {
		return nil, errACLProviderConfig
	}
	out := make(map[string]*ACLProvider, len(configs))
	for env, cfg := range configs {
		p, err := NewACLProvider(env, cfg, nil)
		if err != nil {
			return nil, err
		}
		out[env] = p
	}
	return out, nil
}

func NewACLProvider(env string, cfg ACLProviderConfig, client *http.Client) (*ACLProvider, error) {
	endpoint, err := parseStrictHTTPSProviderURL(cfg.Endpoint)
	if err != nil || !validCloudComputeID(env) || !validCloudComputeID(cfg.LocalApp) ||
		strings.TrimSpace(cfg.FindACLKey) == "" || strings.TrimSpace(cfg.CreateACLRuleKey) == "" ||
		strings.TrimSpace(cfg.CheckJobKey) == "" || strings.TrimSpace(cfg.DeleteACLRuleKey) == "" ||
		strings.ContainsAny(cfg.Authorization, "\r\n") {
		return nil, errACLProviderConfig
	}
	if client == nil {
		client = newResourceHTTPClient()
	}
	sum := sha256.Sum256([]byte(strings.Join([]string{"acl-v1", env, cfg.LocalApp, endpoint, cfg.FindACLKey, cfg.CreateACLRuleKey, cfg.CheckJobKey, cfg.DeleteACLRuleKey}, "\x00")))
	return &ACLProvider{
		environment: env, app: cfg.LocalApp, endpoint: endpoint,
		findKey: cfg.FindACLKey, createKey: cfg.CreateACLRuleKey,
		checkKey: cfg.CheckJobKey, deleteKey: cfg.DeleteACLRuleKey,
		auth: cfg.Authorization, binding: hex.EncodeToString(sum[:16]), client: client,
	}, nil
}

func (p *ACLProvider) sendRuntime(ctx context.Context, appKey, actor, app, account, projectID string, extraHeaders map[string]string, payload any) (int, document, error) {
	var body io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return 0, nil, err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.endpoint, body)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("appKey", appKey)
	req.Header.Set("userid", actor)
	req.Header.Set("appid", app)
	req.Header.Set("x-hic-info", buildHICHeader(app, account, projectID, ""))
	if p.auth != "" {
		req.Header.Set("Authorization", p.auth)
	}
	for k, v := range extraHeaders {
		req.Header.Set(k, v)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	var out document
	if err := json.Unmarshal(raw, &out); err != nil {
		return resp.StatusCode, nil, fmt.Errorf("acl provider invalid JSON (HTTP %d)", resp.StatusCode)
	}
	return resp.StatusCode, out, nil
}

func (p *ACLProvider) FindACL(ctx context.Context, app, actor, account, projectID string) (string, error) {
	status, out, err := p.sendRuntime(ctx, p.findKey, actor, app, account, projectID, nil, nil)
	if err != nil || status != http.StatusOK {
		return "", errors.New("获取 acl id 失败")
	}
	if code := out.string("code"); code != "" && code != "200" {
		return "", errors.New("获取 acl id 失败")
	}
	data := objectField(out, "data")
	items := data.objects("data")
	if len(items) == 0 {
		items = out.objects("data")
	}
	if len(items) == 0 || items[0].string("id") == "" {
		return "", errors.New("获取 acl id 失败")
	}
	return items[0].string("id"), nil
}

func (p *ACLProvider) CreateACLRule(ctx context.Context, app, actor, account, projectID, aclID string, rule ACLRuleRequest) (ruleID, vpcJobID string, alreadyExists bool, err error) {
	payload := map[string]any{
		"data": map[string]any{
			"type":       "acl_rule",
			"attributes": rule,
		},
	}
	status, out, err := p.sendRuntime(ctx, p.createKey, actor, app, account, projectID, map[string]string{"aclId": aclID}, payload)
	if err != nil || status != http.StatusOK {
		return "", "", false, errors.New("提交 acl 规则失败")
	}
	if code := out.string("code"); code != "" && code != "200" {
		return "", "", false, errors.New("提交 acl 规则失败")
	}
	inner := objectField(objectField(out, "data"), "data")
	attrs := objectField(inner, "attributes")
	if id := inner.string("id"); id != "" {
		return id, attrs.string("job_id"), false, nil
	}
	if attrs.string("result_code") == "11050015" {
		return "", "", true, nil
	}
	desc := attrs.string("result_description")
	if desc == "" {
		desc = "acl 规则创建被拒绝"
	}
	return "", "", false, errors.New(desc)
}

func (p *ACLProvider) CheckACLJob(ctx context.Context, app, actor, account, projectID, vpcJobID string) (int, error) {
	status, out, err := p.sendRuntime(ctx, p.checkKey, actor, app, account, projectID, map[string]string{"jobId": vpcJobID}, nil)
	if err != nil || status != http.StatusOK {
		return -1, errors.New("查询 acl 作业状态失败")
	}
	if code := out.string("code"); code != "" && code != "200" {
		return -1, errors.New("查询 acl 作业状态失败")
	}
	attrs := objectField(objectField(objectField(out, "data"), "data"), "attributes")
	raw, ok := attrs["status"]
	if !ok || raw == nil {
		return -1, errors.New("acl 作业回执缺少 status 字段")
	}
	switch v := raw.(type) {
	case float64:
		return int(v), nil
	case int:
		return v, nil
	default:
		return -1, errors.New("acl 作业状态格式无效")
	}
}

func (p *ACLProvider) DeleteACLRule(ctx context.Context, app, actor, account, projectID, aclID, ruleID string) error {
	status, out, err := p.sendRuntime(ctx, p.deleteKey, actor, app, account, projectID, map[string]string{"aclId": aclID, "ruleId": ruleID}, nil)
	if err != nil || status != http.StatusOK {
		return errors.New("删除 acl 规则失败")
	}
	if code := out.string("code"); code != "" && code != "200" {
		return errors.New("删除 acl 规则失败")
	}
	return nil
}

// ---------- DNS Bind Provider (dnsBind / dnsCheck IaaS dnstv1) ----------

type DNSBindProviderConfig struct {
	Endpoint      string   `json:"endpoint"`
	LocalApp      string   `json:"localApp"`
	Authorization string   `json:"authorization,omitempty"`
	AllowedZones  []string `json:"allowedZones,omitempty"`
}

type DNSBindProvider struct {
	environment, app, endpoint string
	auth, binding              string
	allowedZones               map[string]bool
	client                     *http.Client
}

func DecodeDNSBindProviders(raw string) (map[string]*DNSBindProvider, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	if len(raw) > 1<<20 {
		return nil, errDNSBindProviderConfig
	}
	if _, err := decodeESImportObject([]byte(raw)); err != nil {
		return nil, errDNSBindProviderConfig
	}
	var configs map[string]DNSBindProviderConfig
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&configs); err != nil || configs == nil {
		return nil, errDNSBindProviderConfig
	}
	out := make(map[string]*DNSBindProvider, len(configs))
	for env, cfg := range configs {
		p, err := NewDNSBindProvider(env, cfg, nil)
		if err != nil {
			return nil, err
		}
		out[env] = p
	}
	return out, nil
}

func NewDNSBindProvider(env string, cfg DNSBindProviderConfig, client *http.Client) (*DNSBindProvider, error) {
	endpoint, err := parseStrictHTTPSProviderURL(cfg.Endpoint)
	if err != nil || !validCloudComputeID(env) || !validCloudComputeID(cfg.LocalApp) || strings.ContainsAny(cfg.Authorization, "\r\n") {
		return nil, errDNSBindProviderConfig
	}
	zones := map[string]bool{}
	for _, z := range cfg.AllowedZones {
		z = strings.ToLower(strings.TrimSpace(z))
		if z == "" || !validDNSZonePattern.MatchString(z) {
			return nil, errDNSBindProviderConfig
		}
		zones[z] = true
	}
	if client == nil {
		client = newResourceHTTPClient()
	}
	sum := sha256.Sum256([]byte(strings.Join([]string{"dnsbind-v1", env, cfg.LocalApp, endpoint}, "\x00")))
	return &DNSBindProvider{
		environment: env, app: cfg.LocalApp, endpoint: endpoint,
		auth: cfg.Authorization, binding: hex.EncodeToString(sum[:16]),
		allowedZones: zones, client: client,
	}, nil
}

func (p *DNSBindProvider) zoneAllowed(zone string) bool {
	if len(p.allowedZones) == 0 {
		return validDNSZonePattern.MatchString(zone)
	}
	return p.allowedZones[strings.ToLower(strings.TrimSpace(zone))]
}

func (p *DNSBindProvider) CreateRecord(ctx context.Context, app, actor, account, projectID, zone, shortName, regionCode, vip string) (requestID, thirdJobID, resultCode string, err error) {
	if !p.zoneAllowed(zone) {
		return "", "", "", errors.New("目标 DNS 域名区未在当前环境白名单登记")
	}
	payload := map[string]any{
		"data": map[string]any{
			"type": "records",
			"attributes": map[string]any{
				"short_name":  shortName,
				"domain_type": "Region",
				"region_code": strings.TrimPrefix(regionCode, "hc_"),
				"type":        "A",
				"value":       vip,
				"ttl":         "600",
				"description": "liveops自动化开租",
			},
		},
	}
	rawBody, err := json.Marshal(payload)
	if err != nil {
		return "", "", "", err
	}
	target := p.endpoint + "/internal/iaas/network/dns/dnstv1/" + url.PathEscape(zone) + "/records"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(rawBody))
	if err != nil {
		return "", "", "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-hic-info", buildHICHeader(app, account, projectID, actor))
	if p.auth != "" {
		req.Header.Set("authorization", p.auth)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return "", "", "", err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", "", "", err
	}
	var out document
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", "", "", fmt.Errorf("dns provider invalid JSON (HTTP %d)", resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", "", "", fmt.Errorf("dns 绑定请求失败 (HTTP %d)", resp.StatusCode)
	}
	inner := objectField(out, "data")
	if nested := objectField(inner, "data"); len(nested) > 0 {
		inner = nested
	}
	attrs := objectField(inner, "attributes")
	return inner.string("id"), attrs.string("job_id"), attrs.string("result_code"), nil
}

func (p *DNSBindProvider) CheckJob(ctx context.Context, app, actor, account, projectID, thirdJobID string) (string, error) {
	target := p.endpoint + "/internal/iaas/network/dns/dnstv1/jobs/" + url.PathEscape(thirdJobID)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("x-hic-info", buildHICHeader(app, account, projectID, actor))
	if p.auth != "" {
		req.Header.Set("authorization", p.auth)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	var out document
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", fmt.Errorf("dns job check invalid JSON (HTTP %d)", resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("dns 作业检查失败 (HTTP %d)", resp.StatusCode)
	}
	inner := objectField(out, "data")
	if nested := objectField(inner, "data"); len(nested) > 0 {
		inner = nested
	}
	attrs := objectField(inner, "attributes")
	return attrs.string("response_code"), nil
}

// ---------- GaussOp Provider (createGaussManageListenner + gaussCheckListenner) ----------

type GaussOpProviderConfig struct {
	Endpoint      string `json:"endpoint"`
	LocalApp      string `json:"localApp"`
	ProviderApp   string `json:"providerApp"`
	CreateKey     string `json:"createKey"`
	QueryKey      string `json:"queryKey"`
	Region        string `json:"region,omitempty"`
	Bucket        string `json:"bucket,omitempty"`
	SFSRoot       string `json:"sfsRoot,omitempty"`
	Authorization string `json:"authorization,omitempty"`
}

type GaussOpProvider struct {
	environment, app, providerApp string
	endpoint, createKey, queryKey string
	region, bucket, sfsRoot       string
	auth, binding                 string
	client                        *http.Client
}

func DecodeGaussOpProviders(raw string) (map[string]*GaussOpProvider, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	if len(raw) > 1<<20 {
		return nil, errGaussOpProviderConfig
	}
	if _, err := decodeESImportObject([]byte(raw)); err != nil {
		return nil, errGaussOpProviderConfig
	}
	var configs map[string]GaussOpProviderConfig
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&configs); err != nil || configs == nil {
		return nil, errGaussOpProviderConfig
	}
	out := make(map[string]*GaussOpProvider, len(configs))
	for env, cfg := range configs {
		p, err := NewGaussOpProvider(env, cfg, nil)
		if err != nil {
			return nil, err
		}
		out[env] = p
	}
	return out, nil
}

func NewGaussOpProvider(env string, cfg GaussOpProviderConfig, client *http.Client) (*GaussOpProvider, error) {
	endpoint, err := parseStrictHTTPSProviderURL(cfg.Endpoint)
	if err != nil || !validCloudComputeID(env) || !validCloudComputeID(cfg.LocalApp) ||
		strings.TrimSpace(cfg.CreateKey) == "" || strings.TrimSpace(cfg.QueryKey) == "" ||
		strings.ContainsAny(cfg.Authorization, "\r\n") {
		return nil, errGaussOpProviderConfig
	}
	providerApp := strings.TrimSpace(cfg.ProviderApp)
	if providerApp == "" {
		providerApp = cfg.LocalApp
	}
	if client == nil {
		client = newResourceHTTPClient()
	}
	sum := sha256.Sum256([]byte(strings.Join([]string{"gaussop-v1", env, cfg.LocalApp, endpoint, cfg.CreateKey, cfg.QueryKey}, "\x00")))
	return &GaussOpProvider{
		environment: env, app: cfg.LocalApp, providerApp: providerApp,
		endpoint: endpoint, createKey: cfg.CreateKey, queryKey: cfg.QueryKey,
		region: strings.TrimSpace(cfg.Region), bucket: strings.TrimSpace(cfg.Bucket),
		sfsRoot: strings.TrimSpace(cfg.SFSRoot), auth: cfg.Authorization,
		binding: hex.EncodeToString(sum[:16]), client: client,
	}, nil
}

func (p *GaussOpProvider) CreateDeploy(ctx context.Context, actor string, payload document) (string, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.endpoint, bytes.NewReader(raw))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("appKey", p.createKey)
	req.Header.Set("userid", actor)
	req.Header.Set("appid", p.providerApp)
	if p.auth != "" {
		req.Header.Set("Authorization", p.auth)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	var out document
	if err := json.Unmarshal(body, &out); err != nil {
		return "", fmt.Errorf("gauss provider invalid JSON (HTTP %d)", resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK || (out.string("code") != "" && out.string("code") != "200") {
		return "", errors.New("提交 GaussDB CSB 编排任务失败")
	}
	id := objectField(objectField(out, "data"), "data").string("id")
	if id == "" {
		id = objectField(out, "data").string("id")
	}
	if id == "" {
		return "", errors.New("GaussDB 提交回执缺少 gaussJid")
	}
	return id, nil
}

func (p *GaussOpProvider) CheckDeploy(ctx context.Context, actor, gaussJid string) (string, string, error) {
	raw, _ := json.Marshal(map[string]string{"id": gaussJid})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.endpoint, bytes.NewReader(raw))
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("appKey", p.queryKey)
	req.Header.Set("userid", actor)
	req.Header.Set("appid", p.providerApp)
	if p.auth != "" {
		req.Header.Set("Authorization", p.auth)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", "", err
	}
	var out document
	if err := json.Unmarshal(body, &out); err != nil {
		return "", "", fmt.Errorf("gauss check invalid JSON (HTTP %d)", resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK || (out.string("code") != "" && out.string("code") != "200") {
		return "", "", errors.New("查询 GaussDB 编排状态失败")
	}
	data := objectField(objectField(out, "data"), "data")
	if len(data) == 0 {
		data = objectField(out, "data")
	}
	status := strings.ToLower(strings.TrimSpace(data.string("status")))
	msg := data.string("message")
	switch status {
	case "success", "succeeded", "completed", "complete":
		return "success", msg, nil
	case "fail", "failed", "error", "canceled":
		return "fail", msg, nil
	default:
		return "running", msg, nil
	}
}

// ---------- Provider Attachments ----------

func (p *Provider) WithACLProvider(provider *ACLProvider) *Provider {
	if provider == nil {
		return p
	}
	out := &Provider{}
	if p != nil {
		*out = *p
	}
	out.acl = provider
	return out
}

func (p *Provider) WithDNSBindProvider(provider *DNSBindProvider) *Provider {
	if provider == nil {
		return p
	}
	out := &Provider{}
	if p != nil {
		*out = *p
	}
	out.dnsBind = provider
	return out
}

func (p *Provider) WithGaussOpProvider(provider *GaussOpProvider) *Provider {
	if provider == nil {
		return p
	}
	out := &Provider{}
	if p != nil {
		*out = *p
	}
	out.gaussOp = provider
	return out
}

func (p *Provider) ACLBinding(app string) string {
	if p == nil || p.acl == nil || p.acl.app != app {
		return ""
	}
	return p.acl.binding
}

func (p *Provider) DNSBindBinding(app string) string {
	if p == nil || p.dnsBind == nil || p.dnsBind.app != app {
		return ""
	}
	return p.dnsBind.binding
}

func (p *Provider) GaussOpBinding(app string) string {
	if p == nil || p.gaussOp == nil || p.gaussOp.app != app {
		return ""
	}
	return p.gaussOp.binding
}
