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
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

var errComponentRegistration = modelError("容器组件环境登记无效")
var errComponentTarget = modelError("容器组件的集群或云账号不属于当前环境登记")
var errComponentReceipt = modelError("容器组件回执无法核对")

type ComponentRuntimeContext struct {
	BenefitApp string `json:"benefitApp"`
	Enterprise string `json:"enterprise"`
	Account    string `json:"account"`
}
type ComponentClusterConfig struct {
	ComponentKubeConfig
	ComponentRuntimeContext
	ID              string                    `json:"id"`
	Backend         string                    `json:"backend"`
	CreateKey       string                    `json:"createKey,omitempty"`
	QueryKey        string                    `json:"queryKey,omitempty"`
	HICApp          string                    `json:"hicApp,omitempty"`
	Method          string                    `json:"method,omitempty"`
	AllowedContexts []ComponentRuntimeContext `json:"allowedContexts,omitempty"`
}
type ComponentProviderConfig struct {
	LocalApp string                   `json:"localApp"`
	Clusters []ComponentClusterConfig `json:"clusters"`
}
type ComponentProvider struct {
	app, binding string
	clusters     map[string]*componentSite
}
type componentSite struct {
	app, id, binding, physical string
	kube                       *componentKube
	runtime                    *componentRuntime
}
type componentRuntime struct {
	endpoint, method, authorization, createKey, queryKey, hicApp string
	defaultContext                                               ComponentRuntimeContext
	contexts                                                     map[ComponentRuntimeContext]bool
	client                                                       *http.Client
}

func DecodeComponentProviders(raw string) (map[string]*ComponentProvider, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	if len(raw) > 1<<20 || !utf8.ValidString(raw) {
		return nil, errComponentRegistration
	}
	registry, err := decodeModelFileSignatureObject([]byte(raw))
	if err != nil || len(registry) > 256 {
		return nil, errComponentRegistration
	}
	out := make(map[string]*ComponentProvider, len(registry))
	for env, data := range registry {
		fields, ok := ecrObject(data)
		if !ok {
			return nil, errComponentRegistration
		}
		var entries []json.RawMessage
		if json.Unmarshal(fields["clusters"], &entries) != nil || len(entries) > 256 {
			return nil, errComponentRegistration
		}
		for _, entry := range entries {
			keys, ok := ecrObject(entry)
			if !ok {
				return nil, errComponentRegistration
			}
			for _, key := range []string{"allowedContexts", "servicePorts"} {
				if items, has := keys[key]; has {
					var list []json.RawMessage
					if json.Unmarshal(items, &list) != nil || len(list) > 256 {
						return nil, errComponentRegistration
					}
					for _, item := range list {
						if _, ok := ecrObject(item); !ok {
							return nil, errComponentRegistration
						}
					}
				}
			}
		}
		var config ComponentProviderConfig
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&config) != nil || decoder.Decode(new(any)) != io.EOF {
			return nil, errComponentRegistration
		}
		site, err := NewComponentProvider(env, config)
		if err != nil {
			return nil, err
		}
		out[env] = site
	}
	return out, nil
}

func NewComponentProvider(env string, cfg ComponentProviderConfig) (*ComponentProvider, error) {
	if !validECRID(env) || !validECRID(cfg.LocalApp) || len(cfg.Clusters) == 0 || len(cfg.Clusters) > 256 {
		return nil, errComponentRegistration
	}
	p := &ComponentProvider{app: cfg.LocalApp, binding: resourceNetworkID("component-provider-v1", env, cfg.LocalApp), clusters: make(map[string]*componentSite)}
	for _, c := range cfg.Clusters {
		if !validECRID(c.ID) || p.clusters[c.ID] != nil {
			return nil, errComponentRegistration
		}
		site, err := newComponentSite(p.app, c)
		if err != nil {
			return nil, err
		}
		p.clusters[c.ID] = site
	}
	return p, nil
}

func newComponentSite(app string, c ComponentClusterConfig) (*componentSite, error) {
	endpoint, err := url.Parse(c.Endpoint)
	if err != nil || len(c.Endpoint) > 2048 || endpoint.Scheme != "https" || endpoint.Hostname() == "" || endpoint.User != nil || endpoint.Opaque != "" || endpoint.RawQuery != "" || endpoint.ForceQuery || strings.Contains(c.Endpoint, "#") || strings.ContainsFunc(endpoint.Path, unicode.IsControl) || !validCSBHeader(c.Authorization) {
		return nil, errComponentRegistration
	}
	site := &componentSite{app: app, id: c.ID, physical: csbSite(endpoint)}
	switch c.Backend {
	case "kubernetes":
		if c.CreateKey != "" || c.QueryKey != "" || c.Method != "" || c.HICApp != "" || c.ComponentRuntimeContext != (ComponentRuntimeContext{}) || len(c.AllowedContexts) != 0 {
			return nil, errComponentRegistration
		}
		k, err := newComponentKube(c.ComponentKubeConfig, nil)
		if err != nil {
			return nil, err
		}
		site.kube = k
		site.physical = resourceNetworkID("component-namespace-v1", site.physical, c.Namespace)
		images, types := slices.Clone(k.imagePrefixes), slices.Clone(k.serviceTypes)
		slices.Sort(images)
		slices.Sort(types)
		site.binding = resourceNetworkID("component-kubernetes-v1", site.physical, c.ID, xacOutputDigest(k.ports), xacOutputDigest(images), xacOutputDigest(types))
	case "runtime":
		if c.Namespace != "" || len(c.ImagePrefixes) != 0 || len(c.ServiceTypes) != 0 || len(c.ServicePorts) != 0 || !validECRID(c.HICApp) || !validCSBHeader(c.CreateKey) || !validCSBHeader(c.QueryKey) || c.CreateKey == c.QueryKey || len(c.AllowedContexts) > 256 {
			return nil, errComponentRegistration
		}
		method := strings.ToUpper(c.Method)
		if method == "" {
			method = http.MethodPost
		}
		if method != http.MethodPost && method != http.MethodPut {
			return nil, errComponentRegistration
		}
		d := c.ComponentRuntimeContext
		if d.BenefitApp == "" {
			d.BenefitApp = app
		}
		allowed := map[ComponentRuntimeContext]bool{}
		for _, h := range append([]ComponentRuntimeContext{d}, c.AllowedContexts...) {
			if !validECRID(h.BenefitApp) || !validECRID(h.Enterprise) || !validECRID(h.Account) || allowed[h] {
				return nil, errComponentRegistration
			}
			allowed[h] = true
		}
		conf := &tls.Config{MinVersion: tls.VersionTLS12}
		if c.CAPEM != "" {
			conf.RootCAs = x509.NewCertPool()
			if len(c.CAPEM) > 1<<16 || !conf.RootCAs.AppendCertsFromPEM([]byte(c.CAPEM)) {
				return nil, errComponentRegistration
			}
		}
		const timeout = 12 * time.Second
		client := &http.Client{Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }, Transport: &http.Transport{TLSClientConfig: conf, DialContext: (&net.Dialer{Timeout: timeout}).DialContext, TLSHandshakeTimeout: timeout, ResponseHeaderTimeout: timeout, MaxResponseHeaderBytes: 16 << 10, DisableCompression: true, DisableKeepAlives: true}}
		site.runtime = &componentRuntime{endpoint: c.Endpoint, method: method, authorization: c.Authorization, createKey: c.CreateKey, queryKey: c.QueryKey, hicApp: c.HICApp, contexts: allowed, defaultContext: d, client: client}
		// Exclude credentials and TLS trust from deployment identity to allow rotation.
		// A change to an account grant is rechecked against the sealed selection.
		site.binding = resourceNetworkID("component-runtime-v1", site.physical, c.ID, method, c.CreateKey, c.QueryKey, c.HICApp, xacOutputDigest(d))
	default:
		return nil, errComponentRegistration
	}
	return site, nil
}
func (p *Provider) WithComponentProvider(c *ComponentProvider) *Provider {
	if p == nil && c == nil {
		return nil
	}
	var scoped Provider
	if p != nil {
		scoped = *p
	}
	scoped.component = c
	return &scoped
}
func (p *Provider) ComponentBinding(app string) string {
	if p == nil || p.component == nil || p.component.app != app {
		return ""
	}
	return p.component.binding
}
func (p *Provider) componentSite(app, id string) *componentSite {
	if p.ComponentBinding(app) == "" {
		return nil
	}
	return p.component.clusters[id]
}
func (p *Provider) componentTargets(app string) map[string]string {
	if p.ComponentBinding(app) == "" {
		return nil
	}
	out := map[string]string{}
	for id, site := range p.component.clusters {
		out[id] = site.binding
		if site.runtime != nil {
			for h := range site.runtime.contexts {
				out[componentContextKey(id, h)] = site.binding
			}
		}
	}
	if p.EKSBinding(app) != "" {
		for id, source := range p.eks.sites {
			if p.eksDestination(app, source) != nil {
				out[eksComponentKey(id)] = source.binding
			}
		}
	}
	return out
}
func componentContextKey(cluster string, h ComponentRuntimeContext) string {
	return cluster + "\x00" + xacOutputDigest(h)
}
func (site *componentSite) prepare(m *modelComponentStep, param document) error {
	if site.kube != nil {
		if err := site.kube.validate(m.Spec); err != nil {
			return err
		}
	} else {
		if m.Spec.ImageName == "" || !validECRText(m.Spec.ImageName, 4096, false) {
			return errComponentTarget
		}
		h := site.runtime.defaultContext
		if param.string("type") == "string" && param["value"] != nil && param["value"] != "" {
			value, ok := param["value"].(string)
			if !ok || len(value) > 16384 {
				return errComponentTarget
			}
			fields, valid := ecrObject([]byte(value))
			if !valid {
				return errComponentTarget
			}
			h = ComponentRuntimeContext{BenefitApp: ecrAttribute(fields, "benifitprojectid"), Enterprise: ecrAttribute(fields, "enterpriseid"), Account: ecrAttribute(fields, "accountid")}
		}
		if !site.runtime.contexts[h] {
			return errComponentTarget
		}
		m.Context = h
	}
	m.Target = site.binding
	return nil
}
func (site *componentSite) matches(m *modelComponentStep) bool {
	return m != nil && m.Target == site.binding && m.registrationID() == site.id && (site.kube != nil || site.runtime.contexts[m.Context])
}
func (site *componentSite) scope(m *modelComponentStep) string {
	if !site.matches(m) {
		return ""
	}
	if site.kube != nil {
		return site.physical
	}
	return resourceNetworkID("component-runtime-job-v1", site.physical, site.runtime.hicApp, m.Context.BenefitApp, m.Context.Enterprise, m.Context.Account)
}
func (s service) currentComponentCall(call deploymentStepCall) bool {
	m := call.stack.Input.Component
	if m == nil {
		return false
	}
	target := s.provider.preparedComponentSite(call.app, m)
	return target != nil && s.provider.ComponentBinding(call.app) == call.stackBinding && call.stack.ReceiptScope != "" && target.scope(m) == call.stack.ReceiptScope
}
