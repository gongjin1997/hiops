package legacyappmodel

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Provider performs explicitly enabled app deployment integrations.
type Provider struct {
	scriptRuntime           *CloudRuntime
	scriptEnv, scriptApp    string
	packageRuntime          *CloudRuntime
	packageEnv, packageApp  string
	cloudRuntime            *CloudRuntime
	csbOrderRead            *CSBOrderReader
	runtimeGlobalParameters *RuntimeGlobalParameterProvider
	masterReport            *MasterReportProvider
	historicalDNS           *HistoricalDNSReader
	historicalGauss         *HistoricalGaussReader
	csbStack                *CSBStackProvider
	xac                     *XACProvider

	ecs            *ECSProvider
	eks            *EKSProvider
	component      *ComponentProvider
	ecr            *ECRProvider
	elbCreate      *ELBCreateProvider
	modelEC2       *ModelEC2Provider
	acl            *ACLProvider
	dnsBind        *DNSBindProvider
	gaussOp        *GaussOpProvider
	serviceIngress []subscriptionIngressBinding
	report         *url.URL
	dispatch       *url.URL
	token          string
	client         *http.Client
	credentialKey  string
	disableCSB     bool
}

func (p *Provider) WithCSBDisabled(disabled bool) *Provider {
	if !disabled {
		return p
	}
	var out Provider
	if p != nil {
		out = *p
	}
	out.disableCSB = true
	return &out
}

func (p *Provider) CSBDisabled() bool {
	return p != nil && p.disableCSB
}

func NewProvider(reportURL, dispatchURL, token, credentialKey string) (*Provider, error) {
	parse := func(raw string) (*url.URL, error) {
		if raw == "" {
			return nil, nil
		}
		value, err := url.Parse(raw)
		if err != nil || (value.Scheme != "http" && value.Scheme != "https") || value.Host == "" || value.User != nil ||
			value.Fragment != "" || value.RawQuery != "" || value.Opaque != "" {
			return nil, errors.New("应用部署提供方地址无效")
		}
		return value, nil
	}
	report, err := parse(reportURL)
	if err != nil {
		return nil, err
	}
	dispatch, err := parse(dispatchURL)
	if err != nil {
		return nil, err
	}
	if report == nil && dispatch == nil {
		return nil, nil
	}
	if strings.TrimSpace(token) == "" || strings.ContainsAny(token, "\r\n") {
		return nil, errors.New("应用部署提供方令牌未配置或无效")
	}
	return &Provider{
		report: report, dispatch: dispatch, token: token, credentialKey: credentialKey,
		client: &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}, nil
}

func (p *Provider) post(ctx context.Context, endpoint *url.URL, key, app, actor string, body document) (document, error) {
	return p.postWithReceipt(ctx, endpoint, key, app, actor, body, false)
}

func (p *Provider) postSubscriptionResult(ctx context.Context, endpoint *url.URL, key, app, actor string, body document) (document, error) {
	return p.postWithReceipt(ctx, endpoint, key, app, actor, body, true)
}

func (p *Provider) postWithReceipt(ctx context.Context, endpoint *url.URL, key, app, actor string, body document, terminal bool) (document, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint.String(), bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+p.token)
	req.Header.Set("Idempotency-Key", key)
	req.Header.Set("appid", app)
	req.Header.Set("userid", actor)
	res, err := p.client.Do(req)
	if err != nil {
		return nil, modelError("提供方连接失败，操作结果待核对")
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return nil, modelError("提供方拒绝请求")
	}
	if terminal && res.StatusCode != http.StatusOK && res.StatusCode != http.StatusNoContent {
		return nil, modelError("订购结果回传尚未得到确认")
	}
	if res.StatusCode == http.StatusNoContent {
		return document{}, nil
	}
	bodyBytes, err := io.ReadAll(io.LimitReader(res.Body, (1<<20)+1))
	if err != nil || len(bodyBytes) > 1<<20 {
		return nil, modelError("提供方响应读取失败或过大")
	}
	if len(bytes.TrimSpace(bodyBytes)) == 0 {
		return document{}, nil
	}
	result, err := decodeDocument(bodyBytes)
	if err != nil || result == nil {
		return nil, modelError("提供方响应格式无效")
	}
	if code := result.string("code"); code != "" && code != "200" && (!terminal && code != "202" || terminal && code != "204") {
		return nil, modelError("提供方未接受请求")
	}
	if terminal && (result.string("success") == "false" || result["errors"] != nil) {
		return nil, modelError("提供方未确认订购结果")
	}
	return result, nil
}
