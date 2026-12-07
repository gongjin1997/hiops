package legacyappmodel

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"strings"
)

// Each model job pins its environment's Runtime operations. The original
// installed-scope EC2 configuration is also a valid source for that environment.
type ModelEC2Provider struct {
	app, binding string
	cloud        *CloudRuntime
}

type ModelEC2ProviderConfig struct {
	LocalApp         string `json:"localApp"`
	Endpoint         string `json:"endpoint"`
	TokenKey         string `json:"tokenKey"`
	CreateKey        string `json:"createKey"`
	JobKey           string `json:"jobKey"`
	DetailKey        string `json:"detailKey"`
	MasterQueryKey   string `json:"masterQueryKey,omitempty"`
	MasterAppID      string `json:"masterAppId,omitempty"`
	ReportKey        string `json:"reportKey,omitempty"`
	ReportAppID      string `json:"reportAppId,omitempty"`
	ReportEnterprise string `json:"reportEnterprise,omitempty"`
}

var errModelEC2Registration = modelError("环境云主机 Runtime 登记无效")

func DecodeModelEC2Providers(raw string) (map[string]*ModelEC2Provider, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	if len(raw) > 1<<20 {
		return nil, errModelEC2Registration
	}
	var rows map[string]ModelEC2ProviderConfig
	decoder := json.NewDecoder(bytes.NewBufferString(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&rows) != nil || rows == nil || len(rows) > 256 || decoder.Decode(new(any)) != io.EOF {
		return nil, errModelEC2Registration
	}
	result := make(map[string]*ModelEC2Provider, len(rows))
	for environment, row := range rows {
		if !validCloudComputeID(environment) || !validCloudComputeID(row.LocalApp) || !validCSBHeader(row.TokenKey) ||
			!validCSBHeader(row.CreateKey) || !validCSBHeader(row.JobKey) || !validCSBHeader(row.DetailKey) {
			return nil, errModelEC2Registration
		}
		cloud, err := WithCloudRuntime(nil, row.Endpoint, row.TokenKey, CloudCatalogSettings{EC2CreateKey: row.CreateKey, EC2JobKey: row.JobKey, EC2DetailKey: row.DetailKey,
			EC2MasterQueryKey: row.MasterQueryKey, EC2MasterAppID: row.MasterAppID,
			EC2ReportKey: row.ReportKey, EC2ReportAppID: row.ReportAppID, EC2ReportEnterprise: row.ReportEnterprise})
		if err != nil {
			return nil, errModelEC2Registration
		}
		result[environment] = newModelEC2Provider(environment, row.LocalApp, cloud.cloudRuntime)
	}
	return result, nil
}

func newModelEC2Provider(environment, app string, c *CloudRuntime) *ModelEC2Provider {
	if c == nil || environment == "" || app == "" || c.catalog.EC2CreateKey == "" || c.catalog.EC2JobKey == "" || c.catalog.EC2DetailKey == "" {
		return nil
	}
	r := c.catalog
	return &ModelEC2Provider{app: app, cloud: c, binding: csbStackHash(strings.Join([]string{"model-ec2-v1", environment, app, c.endpoint, c.tokenKey,
		r.EC2CreateKey, r.EC2JobKey, r.EC2DetailKey, r.EC2MasterQueryKey, r.EC2MasterAppID, r.EC2ReportKey, r.EC2ReportAppID, r.EC2ReportEnterprise,
		r.CommissionIssuerID, r.CommissionSwitchKey, r.CommissionProjects}, "\x00"))}
}

func (p *Provider) WithModelEC2Provider(environment, app string, site *ModelEC2Provider, installed bool) *Provider {
	if site == nil && installed && p != nil {
		site = newModelEC2Provider(environment, app, p.cloudRuntime)
	}
	if p == nil && site == nil {
		return nil
	}
	var scoped Provider
	if p != nil {
		scoped = *p
	}
	scoped.modelEC2 = site
	return &scoped
}

func (p *Provider) modelEC2Site(app string) *ModelEC2Provider {
	if p == nil || p.modelEC2 == nil || p.modelEC2.app != app {
		return nil
	}
	return p.modelEC2
}

func (s service) modelEC2Cloud(app, binding string) (service, bool) {
	site := s.provider.modelEC2Site(app)
	if site == nil || site.binding != binding {
		return service{}, false
	}
	scoped := *s.provider
	scoped.cloudRuntime = site.cloud
	s.provider = &scoped
	return s, true
}

// A local receipt documents the exact cloud account used for this request.
// Token exchange and HTTP I/O run outside database transactions.
func (s service) modelEC2Account(ctx context.Context, tx *sql.Tx, app string, receipt document) (document, error) {
	account, err := resolveEC2CloudAccount(ctx, tx, app, receipt)
	if err != nil {
		return nil, err
	}
	if account.string("id") != receipt.string("cloudAccountId") || pendingCloudAccountAuthorization(account) {
		return nil, modelError("云主机受理时的云账号已变化")
	}
	return account, nil
}
