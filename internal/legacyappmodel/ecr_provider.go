package legacyappmodel

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// ECRRepository is the resolved original createECR input. Cloud scope is
// checked against the selected environment before any request is constructed.
type ECRRepository struct {
	ProjectID, AccountID, RepoName, Region, Partition, RepoType, RepoDesc string
	Readonly                                                              bool
	OmitRepoType, OmitRepoDesc                                            bool
}

type ECRProviderConfig struct {
	LocalApp      string     `json:"localApp"`
	Endpoint      string     `json:"endpoint"`
	Method        string     `json:"method,omitempty"`
	CreateKey     string     `json:"createKey"`
	QueryKey      string     `json:"queryKey"`
	Authorization string     `json:"authorization,omitempty"`
	ProjectID     string     `json:"projectId,omitempty"`
	AccountID     string     `json:"accountId,omitempty"`
	Region        string     `json:"region,omitempty"`
	Partition     string     `json:"partition,omitempty"`
	Scopes        []ECRScope `json:"scopes,omitempty"`
}

type ECRScope struct {
	ProjectID     string `json:"projectId"`
	AccountID     string `json:"accountId"`
	Region        string `json:"region"`
	Partition     string `json:"partition"`
	Authorization string `json:"authorization,omitempty"`
}

func (s ECRScope) key() ecrScopeKey {
	return ecrScopeKey{s.ProjectID, s.AccountID, s.Region, s.Partition}
}

type ecrScopeKey struct{ project, account, region, partition string }

func (r ECRRepository) scope() ecrScopeKey {
	return ecrScopeKey{r.ProjectID, r.AccountID, r.Region, r.Partition}
}

type ECRProvider struct {
	environment, app, endpoint, site, method string
	createKey, queryKey, binding             string
	authorization                            map[ecrScopeKey]string
	client                                   *http.Client
}

var (
	errECRRegistration = modelError("镜像仓库 Runtime 环境登记无效")
	errECRTarget       = modelError("镜像仓库与本应用的已登记云范围不符")
	errECRVerify       = modelError("无法核验镜像仓库创建回执")
)

func DecodeECRProviders(raw string) (map[string]*ECRProvider, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	if len(raw) > 1<<20 || !utf8.ValidString(raw) {
		return nil, errECRRegistration
	}
	registry, err := decodeModelFileSignatureObject([]byte(raw))
	if err != nil || len(registry) > 256 {
		return nil, errECRRegistration
	}
	out := make(map[string]*ECRProvider, len(registry))
	for env, registered := range registry {
		fields, ok := ecrObject(registered)
		if !ok {
			return nil, errECRRegistration
		}
		for name, raw := range fields {
			if strings.EqualFold(name, "scopes") {
				var scopes []json.RawMessage
				if err := json.Unmarshal(raw, &scopes); err != nil || len(scopes) > 256 {
					return nil, errECRRegistration
				}
				for _, scope := range scopes {
					if _, ok := ecrObject(scope); !ok {
						return nil, errECRRegistration
					}
				}
			}
		}
		var config ECRProviderConfig
		decoder := json.NewDecoder(bytes.NewReader(registered))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&config) != nil || decoder.Decode(new(any)) != io.EOF {
			return nil, errECRRegistration
		}
		provider, err := NewECRProvider(env, config)
		if err != nil {
			return nil, err
		}
		out[env] = provider
	}
	return out, nil
}

// NewECRProvider uses system TLS roots unless a caller supplies an explicit
// root pool. Site registration never disables HTTPS certificate verification.
func NewECRProvider(environment string, config ECRProviderConfig, tlsRoots ...*x509.CertPool) (*ECRProvider, error) {
	if len(tlsRoots) > 1 {
		return nil, errECRRegistration
	}
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12}
	if len(tlsRoots) == 1 && tlsRoots[0] != nil {
		tlsConfig.RootCAs = tlsRoots[0].Clone()
	}
	target, err := url.Parse(config.Endpoint)
	if err != nil || len(config.Endpoint) > 2048 || target.Scheme != "https" || target.Hostname() == "" ||
		target.User != nil || target.Opaque != "" || target.RawQuery != "" || target.ForceQuery ||
		strings.Contains(config.Endpoint, "#") || strings.ContainsFunc(target.Path, unicode.IsControl) ||
		!validECRID(environment) || !validECRID(config.LocalApp) ||
		!validCSBHeader(config.CreateKey) || !validCSBHeader(config.QueryKey) || config.CreateKey == config.QueryKey ||
		config.Authorization != "" && !validCSBHeader(config.Authorization) {
		return nil, errECRRegistration
	}
	if port := target.Port(); port != "" {
		value, err := strconv.ParseUint(port, 10, 16)
		if err != nil || value == 0 {
			return nil, errECRRegistration
		}
		target.Host = net.JoinHostPort(target.Hostname(), strconv.FormatUint(value, 10))
	}
	method := strings.ToUpper(config.Method)
	if method == "" {
		method = http.MethodPost
	}
	if method != http.MethodPost && method != http.MethodPut {
		return nil, errECRRegistration
	}

	scopes := config.Scopes
	if len(scopes) == 0 {
		scopes = []ECRScope{{ProjectID: config.ProjectID, AccountID: config.AccountID, Region: config.Region, Partition: config.Partition}}
	} else if config.ProjectID != "" || config.AccountID != "" || config.Region != "" || config.Partition != "" || len(scopes) > 256 {
		return nil, errECRRegistration
	}
	auth := make(map[ecrScopeKey]string, len(scopes))
	for _, scope := range scopes {
		key := scope.key()
		if !validECRID(key.project) || !validECRID(key.account) || !validECRID(key.region) || !validECRID(key.partition) {
			return nil, errECRRegistration
		}
		if _, duplicate := auth[key]; duplicate {
			return nil, errECRRegistration
		}
		if scope.Authorization == "" {
			scope.Authorization = config.Authorization
		}
		if !validCSBHeader(scope.Authorization) {
			return nil, errECRRegistration
		}
		auth[key] = scope.Authorization
	}
	site := csbSite(target)
	binding := csbStackHash(strings.Join([]string{"ecr-provider-v1", environment, config.LocalApp, site, method,
		config.CreateKey, config.QueryKey}, "\x00"))
	const timeout = 12 * time.Second
	return &ECRProvider{environment: environment, app: config.LocalApp, endpoint: target.String(), site: site, method: method,
		createKey: config.CreateKey, queryKey: config.QueryKey, binding: binding, authorization: auth,
		client: &http.Client{Timeout: timeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			Transport: &http.Transport{
				DialContext:         (&net.Dialer{Timeout: timeout}).DialContext,
				TLSClientConfig:     tlsConfig,
				TLSHandshakeTimeout: timeout, ResponseHeaderTimeout: timeout, MaxResponseHeaderBytes: 16 << 10,
				DisableCompression: true, DisableKeepAlives: true,
			}},
	}, nil
}

func validECRID(id string) bool { return id != "." && id != ".." && validCloudComputeID(id) }

func (p *Provider) WithECRProvider(site *ECRProvider) *Provider {
	if p == nil && site == nil {
		return nil
	}
	var scoped Provider
	if p != nil {
		scoped = *p
	}
	scoped.ecr = site
	return &scoped
}

func (p *Provider) ECRBinding(app string) string {
	if p == nil || p.ecr == nil || p.ecr.app != app {
		return ""
	}
	return p.ecr.binding
}

func (p *Provider) ECRReceiptScope(app string, repo ECRRepository) string {
	if p.ECRBinding(app) == "" || p.ecr.authorization[repo.scope()] == "" {
		return ""
	}
	// The namespace of a remote repository ID is shared by local environments
	// that point at the same endpoint and physical project/account.
	return csbStackHash(strings.Join([]string{"ecr-receipt-v1", p.ecr.site, repo.ProjectID, repo.AccountID}, "\x00"))
}

func (p *Provider) prepareECR(app, binding string, repo ECRRepository) error {
	if binding == "" || p.ECRBinding(app) != binding || p.ecr.authorization[repo.scope()] == "" ||
		repo.RepoName == "" || strings.TrimSpace(repo.RepoName) != repo.RepoName ||
		!validECRText(repo.RepoName, 256, false) || !validECRText(repo.RepoType, 64, false) ||
		!validECRText(repo.RepoDesc, 4096, true) {
		return errECRTarget
	}
	return nil
}

func validECRText(value string, maximum int, multiline bool) bool {
	return utf8.ValidString(value) && len(value) <= maximum && !strings.ContainsFunc(value, func(c rune) bool {
		return unicode.IsControl(c) && (!multiline || c != '\r' && c != '\n' && c != '\t')
	})
}
