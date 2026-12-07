package legacyappmodel

import (
	"context"
	"encoding/json"
	"io"
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

var (
	errECSRegistration  = modelError("ECS 站点登记无效")
	errECSSiteSelection = modelError("ECS 参数未匹配本环境登记的站点和资源范围")
	errECSDispatch      = modelError("ECS 申请缺少有效的操作人或派发记录")
	ecsWireHostName     = regexp.MustCompile("^[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?$")
)

type ECSVolumeLimit struct {
	MinGB int `json:"minGB"`
	MaxGB int `json:"maxGB"`
}

type ECSSiteConfig struct {
	ID              string                    `json:"id"`
	Endpoint        string                    `json:"endpoint"`
	Authorization   string                    `json:"authorization"`
	CreateKey       string                    `json:"createKey"`
	QueryKey        string                    `json:"queryKey"`
	RecoveryKey     string                    `json:"recoveryKey,omitempty"`
	ImportKey       string                    `json:"importKey,omitempty"`
	HICScope        bool                      `json:"hicScope,omitempty"`
	AllowImport     bool                      `json:"allowImport,omitempty"`
	ImportExist     string                    `json:"importExist,omitempty"`
	Heat            *ECSHeatConfig            `json:"heat,omitempty"`
	CAPEM           string                    `json:"caPEM,omitempty"`
	Region          string                    `json:"region"`
	AZ              string                    `json:"az"`
	VPC             string                    `json:"vpc"`
	Subnet          string                    `json:"subnet"`
	Account         string                    `json:"account"`
	Enterprise      string                    `json:"enterprise"`
	Benefit         string                    `json:"benefit"`
	ComponentType   string                    `json:"componentType,omitempty"`
	CloudInit       string                    `json:"cloudInit,omitempty"`
	MaxCount        int                       `json:"maxCount,omitempty"`
	Images          []string                  `json:"images"`
	DefaultImage    string                    `json:"defaultImage,omitempty"`
	Flavors         []string                  `json:"flavors"`
	DefaultFlavor   string                    `json:"defaultFlavor,omitempty"`
	RootVolumes     map[string]ECSVolumeLimit `json:"rootVolumes"`
	DefaultRootType string                    `json:"defaultRootType,omitempty"`
	DefaultRootSize int                       `json:"defaultRootSize,omitempty"`
	DataVolumes     map[string]ECSVolumeLimit `json:"dataVolumes,omitempty"`
	ImportActors    []string                  `json:"importActors,omitempty"`
}

type ECSProviderConfig struct {
	LocalApp string          `json:"localApp"`
	Sites    []ECSSiteConfig `json:"sites"`
}

type ECSProvider struct {
	app, binding string
	sites        map[string]*ecsRegisteredSite
}

type ecsRegisteredSite struct {
	id, binding, receiptScope, app string
	config                         ECSSiteConfig
	wire                           *eksRuntimeSite
	backend                        ecsSiteBackend
}

type ecsSiteBackend interface {
	submit(context.Context, ECSPlan, string, string, func(context.Context) (bool, error)) (CSBStackReceipt, error)
	observe(context.Context, ECSPlan, string, string, string) (CSBStackReceipt, []ECSHost, error)
	confirm(context.Context, ECSPlan, string, string, string) (bool, error)
}

func DecodeECSProviders(raw string) (map[string]*ECSProvider, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	if len(raw) > maxCSBStackBody || !utf8.ValidString(raw) {
		return nil, errECSRegistration
	}
	tokens := json.NewDecoder(strings.NewReader(raw))
	tokens.UseNumber()
	if !decodeEKSRegistrationValue(tokens, 0) {
		return nil, errECSRegistration
	}
	if _, err := tokens.Token(); err != io.EOF {
		return nil, errECSRegistration
	}
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.DisallowUnknownFields()
	var configs map[string]ECSProviderConfig
	if err := decoder.Decode(&configs); err != nil || configs == nil || len(configs) > 256 {
		return nil, errECSRegistration
	}
	providers := make(map[string]*ECSProvider, len(configs))
	for env, config := range configs {
		provider, err := NewECSProvider(env, config)
		if err != nil {
			return nil, err
		}
		providers[env] = provider
	}
	return providers, nil
}

func NewECSProvider(environment string, config ECSProviderConfig) (*ECSProvider, error) {
	if !validECRID(environment) || !validECRID(config.LocalApp) || len(config.Sites) == 0 || len(config.Sites) > 256 {
		return nil, errECSRegistration
	}
	provider := &ECSProvider{
		app: config.LocalApp, binding: resourceNetworkID("ecs-provider-v1", environment, config.LocalApp),
		sites: make(map[string]*ecsRegisteredSite, len(config.Sites)),
	}
	for _, site := range config.Sites {
		if provider.sites[site.ID] != nil {
			return nil, errECSRegistration
		}
		registered, err := newECSRegisteredSite(environment, provider, site)
		if err != nil {
			return nil, err
		}
		provider.sites[site.ID] = registered
	}
	return provider, nil
}

func newECSRegisteredSite(environment string, provider *ECSProvider, c ECSSiteConfig) (*ecsRegisteredSite, error) {
	for _, value := range []string{c.ID, c.Region, c.AZ, c.VPC, c.Subnet, c.Account, c.Enterprise, c.Benefit} {
		if !validECRID(value) {
			return nil, errECSRegistration
		}
	}
	if c.ComponentType == "" {
		c.ComponentType = "hcs.ec2"
	}
	if c.MaxCount == 0 {
		c.MaxCount = 10
	}
	if !validECRID(c.ComponentType) || c.MaxCount < 1 || c.MaxCount > 10 || len(c.CloudInit) > 16<<10 ||
		!utf8.ValidString(c.CloudInit) || strings.ContainsRune(c.CloudInit, 0) ||
		!ecsValidAllowlist(c.Images, c.DefaultImage) || !ecsValidAllowlist(c.Flavors, c.DefaultFlavor) ||
		len(c.RootVolumes) == 0 || !ecsValidVolumeLimits(c.RootVolumes) || !ecsValidVolumeLimits(c.DataVolumes) ||
		c.DefaultRootType != "" && c.RootVolumes[c.DefaultRootType].MinGB == 0 ||
		c.DefaultRootSize != 0 && !c.RootVolumes[c.DefaultRootType].allows(c.DefaultRootSize) ||
		c.ImportExist != "" && !strings.EqualFold(c.ImportExist, "true") && !strings.EqualFold(c.ImportExist, "false") ||
		!c.AllowImport && (c.ImportKey != "" || len(c.ImportActors) != 0 || strings.EqualFold(c.ImportExist, "true")) || len(c.ImportActors) > 256 {
		return nil, errECSRegistration
	}
	for _, actor := range c.ImportActors {
		if !validCSBHeader(actor) {
			return nil, errECSRegistration
		}
	}
	keys := map[string]bool{}
	for _, key := range []string{c.CreateKey, c.QueryKey, c.RecoveryKey, c.ImportKey} {
		if key == "" {
			continue
		}
		folded := strings.ToLower(key)
		if !validCSBHeader(key) || keys[folded] {
			return nil, errECSRegistration
		}
		keys[folded] = true
	}
	c.Images = ecsSortedValues(c.Images)
	c.Flavors = ecsSortedValues(c.Flavors)
	c.ImportActors = ecsSortedValues(c.ImportActors)
	c.RootVolumes, c.DataVolumes = maps.Clone(c.RootVolumes), maps.Clone(c.DataVolumes)
	if c.AllowImport && c.ImportExist == "" {
		c.ImportExist = "true"
	}
	site := &ecsRegisteredSite{id: c.ID, app: provider.app, config: c}
	// Keep in-flight requests tied to their site while allowing credential rotation.
	binding := c
	binding.Endpoint, binding.Authorization, binding.CAPEM, binding.Heat = "", "", "", nil
	if c.Heat != nil {
		if c.Endpoint != "" || c.Authorization != "" || c.CAPEM != "" || len(keys) != 0 || c.HICScope {
			return nil, errECSRegistration
		}
		backend, identity, scope, err := newECSHeatSite(site, *c.Heat)
		if err != nil || backend == nil || identity == "" || scope == "" {
			return nil, errECSRegistration
		}
		site.config.Heat = nil
		site.backend, site.receiptScope = backend, scope
		site.binding = resourceNetworkID("ecs-registered-site-v1", provider.binding, identity, xacOutputDigest(binding))
		return site, nil
	}
	tenant := eksRuntimeTenant{App: provider.app, Enterprise: c.Enterprise, Account: c.Account, Benefit: c.Benefit}
	wire, err := newEKSRuntimeSite(eksRuntimeRegistration{
		Environment: environment, LocalApp: provider.app, Endpoint: c.Endpoint,
		Authorization: c.Authorization, CreateKey: c.CreateKey, QueryKey: c.QueryKey,
		CAPEM: c.CAPEM, Tenants: []eksRuntimeTenant{tenant},
	})
	if err != nil {
		return nil, errECSRegistration
	}
	site.wire = wire
	site.receiptScope = resourceNetworkID("ecs-receipts-v1", csbSiteForECS(wire.endpoint), provider.app, c.Enterprise, c.Account, c.Benefit)
	site.binding = resourceNetworkID("ecs-registered-site-v1", provider.binding, wire.binding, xacOutputDigest(binding))
	return site, nil
}

func ecsSortedValues(values []string) []string {
	result := slices.Clone(values)
	slices.Sort(result)
	return slices.Compact(result)
}

func ecsValidAllowlist(values []string, defaultValue string) bool {
	if len(values) < 1 || len(values) > 256 || defaultValue != "" && !slices.Contains(values, defaultValue) {
		return false
	}
	for _, value := range values {
		if !validECRID(value) {
			return false
		}
	}
	return true
}

func ecsValidVolumeLimits(volumes map[string]ECSVolumeLimit) bool {
	if len(volumes) > 64 {
		return false
	}
	for typ, limit := range volumes {
		if !validECRID(typ) || limit.MinGB < 1 || limit.MaxGB < limit.MinGB {
			return false
		}
	}
	return true
}

func (v ECSVolumeLimit) allows(size int) bool {
	return v.MinGB > 0 && size >= v.MinGB && size <= v.MaxGB
}

func (s *ecsRegisteredSite) prepare(p ECSPlan) (ECSPlan, error) {
	if s == nil || !validECRID(p.SourceName) || p.Count < 1 || p.Count > s.config.MaxCount {
		return ECSPlan{}, errECSSiteSelection
	}
	c := s.config
	for got, registered := range map[*string]string{&p.Region: c.Region, &p.AZ: c.AZ, &p.VPC: c.VPC, &p.Subnet: c.Subnet} {
		if *got != "" && *got != registered {
			return ECSPlan{}, errECSSiteSelection
		}
		*got = registered
	}
	if p.ImageRef == "" {
		p.ImageRef = c.DefaultImage
	}
	if p.Flavor == "" {
		p.Flavor = c.DefaultFlavor
	}
	if p.RootType == "" {
		p.RootType = c.DefaultRootType
	}
	if p.RootSize == nil && c.DefaultRootSize != 0 {
		size := c.DefaultRootSize
		p.RootSize = &size
	}
	// The archived create handler cannot dispatch a typed data disk without
	// its size. Surface the missing field before creating any cloud resource.
	if p.DataType != "" && p.DataSize == nil {
		return ECSPlan{}, errECSSiteSelection
	}
	if s.backend != nil && (!ecsHeatStackName.MatchString(p.SourceName) || len(p.SourceName) > 255) {
		return ECSPlan{}, errECSSiteSelection
	}
	if p.DataType == "" || *p.DataSize <= 0 {
		p.DataType, p.DataSize = "", nil
	}
	root := c.RootVolumes[p.RootType]
	if !slices.Contains(c.Images, p.ImageRef) || !slices.Contains(c.Flavors, p.Flavor) ||
		root.MinGB == 0 || p.RootSize == nil && s.backend != nil || p.RootSize != nil && !root.allows(*p.RootSize) ||
		p.DataType != "" && !c.DataVolumes[p.DataType].allows(*p.DataSize) {
		return ECSPlan{}, errECSSiteSelection
	}
	for _, name := range p.hostNames() {
		if !ecsWireHostName.MatchString(name) {
			return ECSPlan{}, errECSSiteSelection
		}
	}
	return p, nil
}

func (s *ecsRegisteredSite) scope() string {
	return s.receiptScope
}

func (p *Provider) WithECSProvider(c *ECSProvider) *Provider {
	if p == nil && c == nil {
		return nil
	}
	var scoped Provider
	if p != nil {
		scoped = *p
	}
	scoped.ecs = c
	return &scoped
}

func (p *Provider) ECSBinding(app string) string {
	if p == nil || p.ecs == nil || p.ecs.app != app {
		return ""
	}
	return p.ecs.binding
}

func (p *Provider) ecsTargets(app string) map[string]string {
	if p.ECSBinding(app) == "" {
		return nil
	}
	targets := make(map[string]string, len(p.ecs.sites))
	for id, site := range p.ecs.sites {
		targets[id] = site.binding
	}
	return targets
}

func (p *Provider) selectECSSite(app string, admitted map[string]string, plan ECSPlan) (*ecsRegisteredSite, error) {
	if p.ECSBinding(app) == "" {
		return nil, errECSSiteSelection
	}
	var selected *ecsRegisteredSite
	for id, site := range p.ecs.sites {
		if admitted[id] != site.binding {
			continue
		}
		if _, err := site.prepare(plan); err != nil {
			continue
		}
		if selected != nil {
			return nil, errECSSiteSelection
		}
		selected = site
	}
	if selected == nil {
		return nil, errECSSiteSelection
	}
	return selected, nil
}
