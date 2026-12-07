package legacyappmodel

import (
	"encoding/json"
	"errors"
	"io"
	"strings"
)

type tenantRuntimeBinding struct {
	Endpoint            string `json:"endpoint"`
	TokenKey            string `json:"tokenKey"`
	EC2JobKey           string `json:"ec2JobKey"`
	EC2DetailKey        string `json:"ec2DetailKey"`
	MasterQueryKey      string `json:"masterQueryKey"`
	TenantCMDBReportKey string `json:"tenantCmdbReportKey"`
}

// WithTenantResourceProvider attaches the environment's recovery connection
// while preserving any service identities, dispatch and reporting configuration.
// An installed cloud Runtime already handles its own environment.
func (p *Provider) WithTenantResourceProvider(binding *Provider) *Provider {
	if binding == nil || binding.cloudRuntime == nil || (p != nil && p.cloudRuntime != nil) {
		return p
	}
	var combined Provider
	if p != nil {
		combined = *p
	}
	combined.cloudRuntime = binding.cloudRuntime
	return &combined
}

// DecodeTenantResourceProviders registers only the cloud operations needed to
// continue tenant resources. Each connection is scoped by a fixed environment.
func DecodeTenantResourceProviders(raw string) (map[string]*Provider, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var bindings map[string]tenantRuntimeBinding
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.DisallowUnknownFields()
	if len(raw) > 1<<20 || decoder.Decode(&bindings) != nil || bindings == nil || decoder.Decode(new(any)) != io.EOF {
		return nil, errors.New("租户资源多环境提供方配置无效")
	}
	result := make(map[string]*Provider, len(bindings))
	for env, binding := range bindings {
		if !validCloudComputeID(env) || binding.Endpoint == "" || binding.TokenKey == "" ||
			binding.EC2JobKey == "" || binding.EC2DetailKey == "" {
			return nil, errors.New("租户资源提供方须登记环境、HTTPS 地址和云作业查询操作")
		}
		provider, err := WithCloudRuntime(nil, binding.Endpoint, binding.TokenKey, CloudCatalogSettings{
			EC2JobKey: binding.EC2JobKey, EC2DetailKey: binding.EC2DetailKey,
			MasterQueryKey: binding.MasterQueryKey, TenantCMDBReportKey: binding.TenantCMDBReportKey,
		})
		if err != nil {
			return nil, err
		}
		result[env] = provider
	}
	return result, nil
}
