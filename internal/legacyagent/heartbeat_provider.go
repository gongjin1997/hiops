package legacyagent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// HeartbeatProviderConfig binds original Basement operations to the
// environment and application that own the local node directory.
type HeartbeatProviderConfig struct {
	Project     string             `json:"-"`
	AppID       string             `json:"appId"`
	URL         string             `json:"url"`
	AgentKey    string             `json:"agentKey"`
	RouterKey   string             `json:"routerKey"`
	Token       string             `json:"token"`
	LoginKey    string             `json:"loginKey"`
	LoginAuth   string             `json:"loginAuth"`
	ReportKey   string             `json:"reportKey"`
	RoleRuntime *RoleRuntimeConfig `json:"roleRuntime,omitempty"`
	RoleScan    *RoleScanConfig    `json:"roleScan,omitempty"`
}

type HeartbeatProvider struct {
	config    HeartbeatProviderConfig
	client    *http.Client
	mu        sync.Mutex
	token     string
	loginDone chan struct{}
	siteRoles map[siteRoleID]RoleRuntimeTarget
}

func NewHeartbeatProvider(config HeartbeatProviderConfig) (*HeartbeatProvider, error) {
	endpoint, err := url.Parse(config.URL)
	if err != nil || endpoint.Scheme != "https" || endpoint.Hostname() == "" || endpoint.User != nil || endpoint.Opaque != "" ||
		endpoint.Fragment != "" || endpoint.RawQuery != "" || endpoint.ForceQuery || !heartbeatHeader(config.Project) || !heartbeatHeader(config.AppID) {
		return nil, errors.New("invalid heartbeat provider binding")
	}
	for _, value := range []string{config.AgentKey, config.RouterKey, config.Token, config.LoginKey, config.ReportKey} {
		if value != "" && !heartbeatHeader(value) {
			return nil, errors.New("invalid heartbeat provider header")
		}
	}
	if config.AgentKey == "" && config.RouterKey == "" && config.RoleRuntime == nil && config.RoleScan == nil || (config.LoginKey == "") != (config.LoginAuth == "") ||
		config.Token == "" && config.LoginKey == "" || config.LoginKey != "" && (config.LoginKey == config.AgentKey || config.LoginKey == config.RouterKey) ||
		config.AgentKey != "" && config.AgentKey == config.RouterKey {
		return nil, errors.New("invalid heartbeat provider operation configuration")
	}
	if config.ReportKey != "" && ((config.AgentKey == "" && (config.RoleRuntime == nil || config.RoleRuntime.InstallKey == "")) ||
		config.ReportKey == config.AgentKey || config.ReportKey == config.RouterKey ||
		config.ReportKey == config.LoginKey || config.ReportKey == config.Token) {
		return nil, errors.New("invalid heartbeat report operation configuration")
	}
	if err := validateRoleScanConfig(config); err != nil {
		return nil, err
	}
	if config.RoleScan != nil {
		scan := *config.RoleScan
		config.RoleScan = &scan
	}
	targets, err := configuredSiteRoles(config)
	if err != nil {
		return nil, err
	}
	if config.RoleRuntime != nil {
		// The deployed action keys and allowlist cannot change through caller
		// references after the endpoint's binding has been validated.
		runtime := *config.RoleRuntime
		runtime.Targets = nil
		config.RoleRuntime = &runtime
	}
	return &HeartbeatProvider{config: config, token: config.Token, siteRoles: targets, client: &http.Client{
		Timeout: 35 * time.Second,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}}, nil
}

func DecodeHeartbeatProviders(raw string) (map[string]*HeartbeatProvider, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	start, err := dec.Token()
	if err != nil || start != json.Delim('{') {
		return nil, errors.New("invalid heartbeat provider configuration")
	}
	providers := make(map[string]*HeartbeatProvider)
	for dec.More() {
		key, err := dec.Token()
		project, ok := key.(string)
		if err != nil || !ok || providers[project] != nil {
			return nil, errors.New("invalid heartbeat provider environment key")
		}
		var config HeartbeatProviderConfig
		if err := dec.Decode(&config); err != nil {
			return nil, errors.New("invalid heartbeat provider configuration")
		}
		config.Project = project
		provider, err := NewHeartbeatProvider(config)
		if err != nil {
			return nil, err
		}
		providers[project] = provider
	}
	if end, err := dec.Token(); err != nil || end != json.Delim('}') || dec.Decode(new(any)) != io.EOF {
		return nil, errors.New("invalid heartbeat provider configuration")
	}
	return providers, nil
}

func heartbeatHeader(value string) bool {
	if value == "" || len(value) > 8192 || strings.TrimSpace(value) != value {
		return false
	}
	for _, char := range value {
		if char < 0x20 || char == 0x7f {
			return false
		}
	}
	return true
}

func (p *HeartbeatProvider) Matches(project, appID string) bool {
	return p != nil && p.config.Project == project && p.config.AppID == appID
}

func (p *HeartbeatProvider) operation(kind string) string {
	switch kind {
	case "agent":
		return p.config.AgentKey
	case "router":
		return p.config.RouterKey
	default:
		return ""
	}
}

const maxHeartbeatResponse = 16 << 20

type heartbeatHost struct {
	Name          string          `json:"hostName"`
	IP            string          `json:"ip"`
	Version       *string         `json:"version"`
	RouterChain   []string        `json:"routerChain"`
	AgentFilePort json.RawMessage `json:"agentFilePort"`
}

var (
	errHeartbeatRejected = errors.New("heartbeat provider rejected the query")
	errHeartbeatInvalid  = errors.New("invalid heartbeat provider response")
	errHeartbeatUnknown  = errors.New("heartbeat provider query failed")
)

func (p *HeartbeatProvider) readSnapshot(ctx context.Context, kind, actor string) (map[string]heartbeatHost, error) {
	key := p.operation(kind)
	if key == "" || !heartbeatHeader(actor) {
		return nil, errHeartbeatRejected
	}
	token, err := p.credential(ctx, actor, "")
	if err != nil {
		return nil, err
	}
	status, data, err := p.request(ctx, key, actor, token, []byte("{}"))
	if err == nil && status == http.StatusUnauthorized && p.config.LoginKey != "" {
		token, err = p.credential(ctx, actor, token)
		if err != nil {
			return nil, err
		}
		status, data, err = p.request(ctx, key, actor, token, []byte("{}"))
	}
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, errHeartbeatRejected
	}
	return decodeHeartbeatSnapshot(data)
}

func (p *HeartbeatProvider) credential(ctx context.Context, actor, rejected string) (string, error) {
	for {
		p.mu.Lock()
		if token := p.token; token != "" && token != rejected {
			p.mu.Unlock()
			return token, nil
		}
		if p.config.LoginKey == "" {
			p.mu.Unlock()
			return "", errHeartbeatRejected
		}
		if done := p.loginDone; done != nil {
			p.mu.Unlock()
			select {
			case <-done:
				continue
			case <-ctx.Done():
				return "", errHeartbeatUnknown
			}
		}
		done := make(chan struct{})
		p.loginDone = done
		p.mu.Unlock()

		token, err := p.login(ctx, actor)
		p.mu.Lock()
		if err == nil {
			p.token = token
		}
		p.loginDone = nil
		close(done)
		p.mu.Unlock()
		return token, err
	}
}

func (p *HeartbeatProvider) login(ctx context.Context, actor string) (string, error) {
	data, err := json.Marshal(map[string]string{"auth": p.config.LoginAuth, "eauth": "privetkey"})
	if err != nil {
		return "", errHeartbeatUnknown
	}
	status, payload, err := p.request(ctx, p.config.LoginKey, actor, "", data)
	if err != nil {
		return "", err
	}
	if status != http.StatusOK {
		return "", errHeartbeatRejected
	}
	var result struct {
		Return []struct{ Token string } `json:"return"`
	}
	if json.Unmarshal(payload, &result) != nil || len(result.Return) == 0 || !heartbeatHeader(result.Return[0].Token) {
		return "", errHeartbeatInvalid
	}
	return result.Return[0].Token, nil
}

func (p *HeartbeatProvider) request(ctx context.Context, key, actor, token string, data []byte) (int, []byte, error) {
	return p.requestWithLimit(ctx, key, actor, token, data, maxHeartbeatResponse)
}

func (p *HeartbeatProvider) requestWithLimit(ctx context.Context, key, actor, token string, data []byte, maxResponse int64) (int, []byte, error) {
	// The released Java client sets GET and writes the empty JSON body through
	// HttpURLConnection. OpenJDK 8 sends that combination as POST with "{}".
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.config.URL, bytes.NewReader(data))
	if err != nil {
		return 0, nil, errHeartbeatUnknown
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("appKey", key)
	req.Header.Set("appid", p.config.AppID)
	req.Header.Set("userid", actor)
	if token != "" {
		req.Header.Set("X-Auth-Token", token)
	}
	res, err := p.client.Do(req)
	if err != nil {
		return 0, nil, errHeartbeatUnknown
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return res.StatusCode, nil, nil
	}
	payload, err := io.ReadAll(io.LimitReader(res.Body, maxResponse+1))
	if err != nil || int64(len(payload)) > maxResponse {
		return 0, nil, errHeartbeatInvalid
	}
	return res.StatusCode, payload, nil
}

func decodeHeartbeatSnapshot(payload []byte) (map[string]heartbeatHost, error) {
	var result struct {
		Code json.RawMessage `json:"code"`
		Data json.RawMessage `json:"data"`
	}
	if json.Unmarshal(payload, &result) != nil {
		return nil, errHeartbeatInvalid
	}
	if result.Code != nil && string(result.Code) != "200" && string(result.Code) != `"200"` {
		return nil, errHeartbeatRejected
	}
	d := json.NewDecoder(bytes.NewReader(result.Data))
	if start, err := d.Token(); err != nil || start != json.Delim('{') {
		return nil, errHeartbeatInvalid
	}
	hosts := map[string]heartbeatHost{}
	for d.More() {
		key, err := d.Token()
		name, ok := key.(string)
		if err != nil || !ok || !hostNamePattern.MatchString(name) || len(name) > 64 {
			return nil, errHeartbeatInvalid
		}
		if _, duplicate := hosts[name]; duplicate {
			return nil, errHeartbeatInvalid
		}
		var host heartbeatHost
		if err := d.Decode(&host); err != nil || host.Name != name || len(host.RouterChain) > 64 ||
			(host.Version != nil && (len(*host.Version) > 256 || strings.ContainsRune(*host.Version, 0))) {
			return nil, errHeartbeatInvalid
		}
		hosts[name] = host
	}
	if end, err := d.Token(); err != nil || end != json.Delim('}') || d.Decode(new(any)) != io.EOF {
		return nil, errHeartbeatInvalid
	}
	if len(hosts) > 10000 {
		return nil, fmt.Errorf("%w: too many hosts", errHeartbeatInvalid)
	}
	return hosts, nil
}
