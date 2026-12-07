package legacyappmodel

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"liveops/internal/legacyobject"
)

// CloudRuntime is the configured cloud IAM token gateway. Its destination
// and operation key are deployment settings, independent of browser inputs.
type CloudRuntime struct {
	accountAuthorization *cloudAccountAuthorization
	endpoint             string
	tokenKey             string
	catalog              CloudCatalogSettings
	commissionProjects   map[string]struct{}
	saltCommands         map[saltCommandKey]saltCommandRegistration
	subscriptionReport   *url.URL
	rolePreflight        []cloudRolePreflight
	client               *http.Client
}

func WithCloudRuntime(provider *Provider, endpoint, tokenKey string, catalog ...CloudCatalogSettings) (*Provider, error) {
	var settings CloudCatalogSettings
	if len(catalog) > 0 {
		settings = catalog[0]
	}
	if endpoint == "" && tokenKey == "" && settings == (CloudCatalogSettings{}) {
		return provider, nil
	}
	for _, setting := range []string{settings.AttachmentListKey, settings.AttachmentDownloadKey, settings.AttachmentBucket, settings.AttachmentRoot, settings.SaltAPIKey, settings.SaltLoginKey, settings.SaltMasterAppID, settings.SaltScriptRoot, settings.SaltFileRoot, settings.ImageKey, settings.FlavorTypesKey, settings.FlavorsKey, settings.RoleListKey, settings.CommissionSwitchKey, settings.CommissionIssuerID, settings.HWCVPCKey, settings.HWCSubnetKey, settings.HWCECSKey, settings.HWCJobKey, settings.HWCProject, settings.HWCRegion, settings.HWCReportKey, settings.EC2CreateKey, settings.EC2JobKey, settings.EC2DetailKey, settings.OrderCreateKey, settings.OrderAccountID, settings.DefaultCloud, settings.Environment, settings.HICRegion} {
		if len(setting) > 255 || strings.ContainsAny(setting, "\r\n\x00") {
			return nil, errors.New("云资源提供方设置无效")
		}
	}
	if settings.AttachmentDownloadKey != "" && !filepath.IsAbs(settings.AttachmentRoot) {
		return nil, errors.New("原制品下载需要已配置的绝对共享目录")
	}
	if len(settings.HWCAdminPassword) > 255 || strings.ContainsRune(settings.HWCAdminPassword, 0) {
		return nil, errors.New("云主机初始凭据设置无效")
	}
	if settings.HWCECSKey != "" || settings.HWCJobKey != "" || settings.HWCAdminPassword != "" {
		if settings.HWCECSKey == "" || settings.HWCJobKey == "" || settings.HWCAdminPassword == "" {
			return nil, errors.New("开通服务 ECS 需要已配置的申请、查询动作和初始凭据")
		}
	}
	if settings.HWCReportKey != "" && !validCloudComputeID(settings.OrderAccountID) {
		return nil, errors.New("开通服务订购回传需要已登记的操作账号")
	}
	if settings.MasterSaveKey != "" || settings.MasterAPIPattern != "" {
		if err := validateResourceMasterSettings(settings); err != nil {
			return nil, err
		}
	}
	if key := settings.MasterQueryKey; key != "" && (strings.TrimSpace(key) == "" || len(key) > 255 || strings.ContainsAny(key, "\r\n\x00")) {
		return nil, errors.New("Master 查询操作设置无效")
	}
	if key := settings.TenantCMDBReportKey; key != "" && (strings.TrimSpace(key) == "" || len(key) > 255 || strings.ContainsAny(key, "\r\n\x00")) {
		return nil, errors.New("租户资源 CMDB 上报操作设置无效")
	}
	if settings.EC2ReportKey != "" || settings.EC2ReportAppID != "" || settings.EC2ReportEnterprise != "" {
		if !validCloudComputeID(settings.EC2ReportAppID) || !validCloudComputeID(settings.EC2ReportEnterprise) ||
			strings.TrimSpace(settings.EC2ReportKey) == "" || len(settings.EC2ReportKey) > 255 || strings.ContainsAny(settings.EC2ReportKey, "\r\n\x00") {
			return nil, errors.New("独立云主机回传需要原操作、服务应用和企业设置")
		}
	}
	if settings.EC2MasterQueryKey != "" || settings.EC2MasterAppID != "" {
		if !validCloudComputeID(settings.EC2MasterAppID) || strings.TrimSpace(settings.EC2MasterQueryKey) == "" ||
			len(settings.EC2MasterQueryKey) > 255 || strings.ContainsAny(settings.EC2MasterQueryKey, "\r\n\x00") {
			return nil, errors.New("独立云主机 Master 查询需要原操作键和服务应用")
		}
	}
	accountAuthorization, err := readCloudAccountAuthorization(settings)
	if err != nil {
		return nil, err
	}
	var subscriptionReport *url.URL
	if raw := settings.SubscriptionReportURL; raw != "" {
		endpoint, err := url.Parse(raw)
		if err != nil || endpoint.Scheme != "https" || endpoint.Hostname() == "" || endpoint.User != nil ||
			endpoint.RawQuery != "" || endpoint.Fragment != "" || endpoint.Opaque != "" {
			return nil, errors.New("原订购回传需要部署配置的 HTTPS 端点")
		}
		subscriptionReport = endpoint
	}
	preflight, err := parseCloudRolePreflight(settings.RolePreflight)
	if err != nil {
		return nil, err
	}
	commands, err := parseSaltCommandRegistry(settings.SaltCommands)
	if err != nil {
		return nil, err
	}
	commissionProjects := map[string]struct{}{}
	if settings.CommissionSwitchKey != "" || settings.CommissionIssuerID != "" || settings.CommissionProjects != "" {
		if settings.CommissionSwitchKey == "" || settings.CommissionIssuerID == "" || len(settings.CommissionProjects) > 8192 {
			return nil, errors.New("云委托需要同时配置签发账号、操作键和允许的项目")
		}
		for _, project := range strings.Split(settings.CommissionProjects, ",") {
			project = strings.TrimSpace(project)
			if len(project) > 255 || !groupKey.MatchString(project) {
				return nil, errors.New("云委托项目列表无效")
			}
			commissionProjects[project] = struct{}{}
		}
	}
	target, err := url.Parse(endpoint)
	if err != nil || target.Scheme != "https" || target.Hostname() == "" || target.User != nil ||
		target.Opaque != "" || target.Fragment != "" || target.RawQuery != "" {
		return nil, errors.New("云 IAM 提供方需要已配置的 HTTPS 地址")
	}
	withoutCloudIdentity := settings
	withoutCloudIdentity.SaltAPIKey, withoutCloudIdentity.SaltLoginKey, withoutCloudIdentity.SaltMasterAppID = "", "", ""
	withoutCloudIdentity.SaltScriptRoot, withoutCloudIdentity.SaltFileRoot, withoutCloudIdentity.SaltCommands = "", "", ""
	withoutCloudIdentity.AttachmentListKey, withoutCloudIdentity.AttachmentDownloadKey = "", ""
	withoutCloudIdentity.AttachmentBucket, withoutCloudIdentity.AttachmentRoot = "", ""
	requiresToken := settings == (CloudCatalogSettings{}) || withoutCloudIdentity != (CloudCatalogSettings{})
	if requiresToken && strings.TrimSpace(tokenKey) == "" || strings.ContainsAny(tokenKey, "\r\n") {
		return nil, errors.New("云 IAM 提供方操作键无效")
	}
	out := Provider{}
	if provider != nil {
		out = *provider
	}
	out.cloudRuntime = &CloudRuntime{
		accountAuthorization: accountAuthorization, endpoint: target.String(), tokenKey: tokenKey, catalog: settings, commissionProjects: commissionProjects, saltCommands: commands, subscriptionReport: subscriptionReport, rolePreflight: preflight,
		client: &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
	}
	return &out, nil
}

func (s service) checkCloudAccount(r *http.Request, in document) (reply, error) {
	id, app := in.string("id"), appID(r)
	enterprise := fieldAlias(in, "enterprise", "enterpriseId")
	if enterprise == "" {
		enterprise = r.Header.Get("enterprise")
	}
	project := fieldAlias(in, "project", "projectId")
	if project == "" {
		project = r.Header.Get("project")
	}
	if app == "" || id == "" && (enterprise == "" || project == "") || len(id) > 255 || len(enterprise) > 255 || len(project) > 255 {
		return reply{}, modelError("请指定云连接账号或企业和项目")
	}
	ctx := r.Context()
	rows, err := s.db.QueryContext(ctx, `
SELECT id,payload FROM liveops_deployment_doc WHERE family=$1 AND payload->>'appId'=$2
 AND ($3='' OR id=$3) AND ($4='' OR payload->>'enterprise'=$4)
 AND ($5='' OR payload->>'project'=$5) LIMIT 2`, cloudAccountFamily, app, id, enterprise, project)
	if err != nil {
		return reply{}, err
	}
	accounts, err := readDocuments(rows, "id")
	if err != nil {
		return reply{}, err
	}
	switch len(accounts) {
	case 0:
		return reply{}, modelError("当前的企业和项目下没有可访问的云连接账号")
	case 1:
	default:
		return reply{}, modelError("存在多个云连接账号，请指定账号标识")
	}
	row := accounts[0]
	if s.provider == nil || s.provider.cloudRuntime == nil {
		return reply{}, modelError("未配置云 IAM 令牌提供方")
	}
	if _, err := s.cloudTokenForAccount(ctx, app, row); err != nil {
		return reply{}, err
	}
	s.record(r, "cloud.account.check", row.string("id"))
	return reply{Code: "200", Message: "Token获取正常"}, nil
}

func (s service) openManualCloudCredential(app string, row document) (string, error) {
	if row.string("credentialMode") != "manual" || row.string("useCommission") != "false" {
		return "", modelError("历史或委托账号需要原云授权提供方处理")
	}
	encoded, err := base64.StdEncoding.DecodeString(row.string("sealedSecret"))
	if err != nil || len(encoded) == 0 {
		return "", modelError("云连接账号密钥记录无效")
	}
	credential, err := legacyobject.OpenCredential(s.credentialKey, cloudCredentialOwner(app, row.string("id")), encoded)
	if err != nil {
		return "", modelError("无法解密已登记的云连接账号密钥")
	}
	return credential, nil
}

func (c *CloudRuntime) requestToken(ctx context.Context, account document, credential string) (string, error) {
	project := account.string("project")
	body, err := json.Marshal(document{"data": document{
		"type": "JWT-Token",
		"attributes": document{"method": "CREATE", "enterprise": account.string("enterprise"),
			"project": project, "account": account.string("account"), "secret": credential},
	}})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return "", modelError("云 IAM 令牌请求无效")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("appid", project)
	req.Header.Set("appKey", c.tokenKey)
	req.Header.Set("userid", "createService")
	res, err := c.client.Do(req)
	if err != nil {
		return "", modelError("云 IAM 令牌提供方不可用")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return "", modelError("云 IAM 提供方未接受当前账号凭据")
	}
	payload, err := io.ReadAll(io.LimitReader(res.Body, (128<<10)+1))
	if err != nil || len(payload) > 128<<10 {
		return "", modelError("云 IAM 令牌响应格式无效")
	}
	answer, err := decodeDocument(payload)
	if err != nil || answer == nil {
		return "", modelError("云 IAM 令牌响应格式无效")
	}
	if code := answer.string("code"); code != "" {
		if code != "200" {
			return "", modelError("云 IAM 提供方未接受当前账号凭据")
		}
		answer = objectField(answer, "data")
	}
	token := strings.TrimSpace(answer.string("access_token"))
	if token == "" || len(token) > 32<<10 || strings.ContainsAny(token, "\r\n\x00") {
		return "", modelError("云 IAM 提供方未返回有效令牌")
	}
	return token, nil
}
