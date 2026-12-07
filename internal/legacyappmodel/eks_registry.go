package legacyappmodel

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"unicode/utf8"
)

var errEKSRegistration = modelError("建群服务的环境登记无效")
var errEKSSiteSelection = modelError("建群参数未匹配本环境受理时的集群站点")

type EKSRuntimeConfig struct {
	Endpoint      string `json:"endpoint"`
	Authorization string `json:"authorization"`
	CreateKey     string `json:"createKey"`
	QueryKey      string `json:"queryKey"`
	Method        string `json:"method,omitempty"`
	CAPEM         string `json:"caPEM,omitempty"`
}
type EKSClusterSiteConfig struct {
	ID              string `json:"id"`
	ComponentTarget string `json:"componentTarget,omitempty"`
	// Match refers to the resolved original DTO fields, including the four HIC
	// identity fields. Two registrations must never accept the same business plan.
	Match      map[string]string `json:"match"`
	Runtime    *EKSRuntimeConfig `json:"runtime,omitempty"`
	ClusterAPI *EKSCAPIConfig    `json:"clusterAPI,omitempty"`
}
type EKSProviderConfig struct {
	LocalApp string                 `json:"localApp"`
	Sites    []EKSClusterSiteConfig `json:"sites"`
}
type EKSProvider struct {
	app, binding string
	sites        map[string]*eksRegisteredSite
}
type eksRegisteredSite struct {
	id, binding, componentTarget string
	match                        EKSPlan
	runtime                      *eksRuntimeSite
	capi                         *eksCAPI
}

func decodeEKSRegistrationValue(decoder *json.Decoder, depth int) bool {
	if depth > 32 {
		return false
	}
	tok, err := decoder.Token()
	if err != nil {
		return false
	}
	delimiter, nested := tok.(json.Delim)
	if !nested {
		return true
	}
	switch delimiter {
	case '{':
		fields := map[string]struct{}{}
		for decoder.More() {
			key, err := decoder.Token()
			name, ok := key.(string)
			if err != nil || !ok {
				return false
			}
			folded := strings.ToLower(name)
			if _, exists := fields[folded]; exists {
				return false
			}
			fields[folded] = struct{}{}
			if !decodeEKSRegistrationValue(decoder, depth+1) {
				return false
			}
		}
	case '[':
		for decoder.More() {
			if !decodeEKSRegistrationValue(decoder, depth+1) {
				return false
			}
		}
	default:
		return false
	}
	end, err := decoder.Token()
	return err == nil && (delimiter == '{' && end == json.Delim('}') || delimiter == '[' && end == json.Delim(']'))
}

func DecodeEKSProviders(raw string) (map[string]*EKSProvider, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	if len(raw) > 1<<20 || !utf8.ValidString(raw) {
		return nil, errEKSRegistration
	}
	reader := json.NewDecoder(strings.NewReader(raw))
	reader.UseNumber()
	if !decodeEKSRegistrationValue(reader, 0) {
		return nil, errEKSRegistration
	}
	if _, err := reader.Token(); err != io.EOF {
		return nil, errEKSRegistration
	}
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.DisallowUnknownFields()
	var config map[string]EKSProviderConfig
	if err := decoder.Decode(&config); err != nil || config == nil || len(config) > 256 {
		return nil, errEKSRegistration
	}
	providers := make(map[string]*EKSProvider, len(config))
	for environment, c := range config {
		p, err := NewEKSProvider(environment, c)
		if err != nil {
			return nil, errEKSRegistration
		}
		providers[environment] = p
	}
	return providers, nil
}

func NewEKSProvider(environment string, config EKSProviderConfig) (*EKSProvider, error) {
	if !validECRID(environment) || !validECRID(config.LocalApp) || len(config.Sites) == 0 || len(config.Sites) > 256 {
		return nil, errEKSRegistration
	}
	p := &EKSProvider{app: config.LocalApp, binding: resourceNetworkID("eks-provider-v1", environment, config.LocalApp), sites: map[string]*eksRegisteredSite{}}
	fieldNames := map[string]bool{}
	for _, field := range eksTemplateFields {
		fieldNames[field.key] = true
	}
	for _, c := range config.Sites {
		if !validECRID(c.ID) || c.ComponentTarget != "" && !validECRID(c.ComponentTarget) || p.sites[c.ID] != nil || (c.Runtime == nil) == (c.ClusterAPI == nil) {
			return nil, errEKSRegistration
		}
		match := make(EKSPlan, len(c.Match))
		for key, value := range c.Match {
			if !fieldNames[key] || !validECRText(value, 4096, true) {
				return nil, errEKSRegistration
			}
			match[key] = value
		}
		tenant := match.runtimeTenant()
		if !tenant.valid() {
			return nil, errEKSRegistration
		}
		for _, existing := range p.sites {
			if eksRoutesOverlap(existing.match, match) {
				return nil, errEKSRegistration
			}
		}
		site := &eksRegisteredSite{id: c.ID, match: match, componentTarget: c.ComponentTarget}
		var transportIdentity string
		if cfg := c.Runtime; cfg != nil {
			gateway, err := newEKSRuntimeSite(eksRuntimeRegistration{Environment: environment, LocalApp: config.LocalApp, Endpoint: cfg.Endpoint, Authorization: cfg.Authorization, CreateKey: cfg.CreateKey, QueryKey: cfg.QueryKey, Method: cfg.Method, CAPEM: cfg.CAPEM, Tenants: []eksRuntimeTenant{tenant}})
			if err != nil {
				return nil, errEKSRegistration
			}
			site.runtime = gateway
			transportIdentity = gateway.binding
		} else {
			// Clone the registration before giving it to the adapter. A caller that
			// reuses its config maps may not mutate the site after admission.
			copyBytes, err := json.Marshal(c.ClusterAPI)
			if err != nil {
				return nil, errEKSRegistration
			}
			var cfg EKSCAPIConfig
			if json.NewDecoder(bytes.NewReader(copyBytes)).Decode(&cfg) != nil {
				return nil, errEKSRegistration
			}
			management, err := newEKSCAPI(cfg)
			if err != nil {
				return nil, errEKSRegistration
			}
			site.capi = management
			transportIdentity = xacOutputDigest(management.registrationHash)
		}
		site.binding = resourceNetworkID("eks-registered-site-v1", p.binding, c.ID, transportIdentity, xacOutputDigest(match))
		if site.componentTarget != "" {
			site.binding = resourceNetworkID(site.binding, site.componentTarget)
		}
		p.sites[c.ID] = site
	}
	return p, nil
}

func eksRoutesOverlap(left, right EKSPlan) bool {
	for key, a := range left {
		if b, common := right[key]; common && a != b {
			return false
		}
	}
	return true
}
func (s *eksRegisteredSite) matches(p EKSPlan) bool {
	if s == nil {
		return false
	}
	for key, want := range s.match {
		if got, has := p[key]; !has || got != want {
			return false
		}
	}
	return true
}

func (p *Provider) WithEKSProvider(c *EKSProvider) *Provider {
	if p == nil && c == nil {
		return nil
	}
	var scoped Provider
	if p != nil {
		scoped = *p
	}
	scoped.eks = c
	return &scoped
}
func (p *Provider) EKSBinding(app string) string {
	if p == nil || p.eks == nil || p.eks.app != app {
		return ""
	}
	return p.eks.binding
}
func (p *Provider) eksTargets(app string) map[string]string {
	if p.EKSBinding(app) == "" {
		return nil
	}
	result := make(map[string]string, len(p.eks.sites))
	for id, site := range p.eks.sites {
		result[id] = site.binding
		if dest := p.eksDestination(app, site); dest != nil {
			result[eksComponentKey(id)] = dest.binding
		}
	}
	return result
}

// Compare against the frozen registration of this job. Adding unrelated
// regions or rotating credentials leaves the previously selected site usable.
func (p *Provider) selectEKSSite(app string, admitted map[string]string, plan EKSPlan) (*eksRegisteredSite, error) {
	if p.EKSBinding(app) == "" || len(admitted) == 0 {
		return nil, errEKSSiteSelection
	}
	for id, site := range p.eks.sites {
		if admitted[id] == site.binding && site.matches(plan) {
			if site.capi != nil {
				if err := site.capi.validate(plan); err != nil {
					return nil, errEKSSiteSelection
				}
			}
			return site, nil
		}
	}
	return nil, errEKSSiteSelection
}

// Stored by the job, with the original attempt. A bare user-supplied cluster
// ID, an acknowledgement from a different site, or a changed plan cannot attach.
type eksSiteReceipt struct {
	Site    string         `json:"site"`
	Plan    string         `json:"plan"`
	Runtime *eksRuntimeAck `json:"runtime,omitempty"`
	UID     string         `json:"uid,omitempty"`
}

func (site *eksRegisteredSite) pending(plan EKSPlan, actor, attempt string) (eksSiteReceipt, error) {
	if !site.matches(plan) || !validCSBHeader(actor) || !validXACAttempt(attempt) {
		return eksSiteReceipt{}, errEKSSiteSelection
	}
	rec := eksSiteReceipt{Site: site.binding, Plan: resourceNetworkID("eks-pending-v1", site.binding, actor, attempt, xacOutputDigest(plan))}
	if site.runtime != nil {
		if !site.runtime.allowed(plan, actor, attempt) {
			return eksSiteReceipt{}, errEKSSiteSelection
		}
		rec.Runtime = &eksRuntimeAck{Binding: site.runtime.attemptBinding(plan, actor, attempt)}
	} else if err := site.capi.validate(plan); err != nil {
		return eksSiteReceipt{}, errEKSSiteSelection
	}
	return rec, nil
}

func (site *eksRegisteredSite) submit(ctx context.Context, plan EKSPlan, actor, attempt string, before func(context.Context) (bool, error)) (eksSiteReceipt, CSBStackOutcome, error) {
	rec, err := site.pending(plan, actor, attempt)
	if err != nil || before == nil {
		return eksSiteReceipt{}, CSBStackNotSent, errEKSSiteSelection
	}
	if site.runtime != nil {
		ack, out, err := site.runtime.submit(ctx, plan, actor, attempt, before)
		if ack.Binding != "" {
			rec.Runtime = &ack
		}
		return rec, out, err
	}
	result, err := site.capi.submit(ctx, plan, attempt, before)
	if result.Outcome == CSBStackAccepted {
		rec.UID = result.ID
	}
	return rec, result.Outcome, err
}

// All output values originate in a fresh observation. This method performs only
// reads, including recovery of a CAPI acknowledgement whose response was lost.
func (site *eksRegisteredSite) observe(ctx context.Context, plan EKSPlan, key, actor, attempt string, rec eksSiteReceipt) (eksSiteReceipt, CSBStackReceipt, map[string]string, error) {
	pending, err := site.pending(plan, actor, attempt)
	if err != nil || pending.Site != rec.Site || pending.Plan != rec.Plan || validateEKSOutput(document{"outParam": key}) != nil {
		return rec, CSBStackReceipt{Outcome: CSBStackNotSent}, nil, errEKSSiteSelection
	}
	if site.runtime != nil {
		if rec.Runtime == nil || rec.UID != "" || rec.Runtime.Binding != pending.Runtime.Binding {
			return rec, CSBStackReceipt{Outcome: CSBStackNotSent}, nil, errEKSSiteSelection
		}
		result := site.runtime.observe(ctx, plan, actor, attempt, *rec.Runtime)
		outputs, ok := site.runtime.terminalOutputs(plan, key, actor, attempt, *rec.Runtime, result)
		if !ok {
			return rec, result, nil, nil
		}
		return rec, result, outputs, nil
	}
	if rec.Runtime != nil {
		return rec, CSBStackReceipt{Outcome: CSBStackNotSent}, nil, errEKSSiteSelection
	}
	if rec.UID == "" {
		id, found, err := site.capi.recover(ctx, plan, attempt)
		if err != nil || !found {
			return rec, CSBStackReceipt{Outcome: CSBStackUnknown}, nil, err
		}
		rec.UID = id
	}
	result, err := site.capi.observe(ctx, plan, attempt, rec.UID)
	if err != nil || result.Outcome != CSBStackSucceeded || !result.Terminal {
		return rec, result, nil, err
	}
	if result.ID != rec.UID || !validECRID(result.ID) {
		return rec, CSBStackReceipt{Outcome: CSBStackUnknown}, nil, errEKSSiteSelection
	}
	header, err := json.Marshal(plan.runtimeTenant().hic(false))
	if err != nil {
		return rec, CSBStackReceipt{Outcome: CSBStackUnknown}, nil, err
	}
	values := map[string]string{key: result.ID}
	values[eksHeaderOutput] = string(header)
	return rec, result, values, nil
}
