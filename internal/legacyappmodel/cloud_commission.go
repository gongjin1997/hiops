package legacyappmodel

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
)

func (s service) cloudTokenForAccount(ctx context.Context, app string, row document) (string, error) {
	if pendingCloudAccountAuthorization(row) {
		return "", modelError("云连接授权仍待核对")
	}
	if s.provider == nil || s.provider.cloudRuntime == nil {
		return "", modelError("未配置云授权连接")
	}
	cloud := s.provider.cloudRuntime
	if row.string("useCommission") != "true" {
		credential, err := s.openManualCloudCredential(app, row)
		if err != nil {
			return "", err
		}
		return cloud.requestToken(ctx, row, credential)
	}
	role := row.string("commissionRole")
	project := row.string("project")
	if role != "Owner" && role != "Manager" {
		return "", modelError("已登记的云委托角色无效")
	}
	issuer, originalToken, err := s.cloudCommissionSession(ctx, app, project)
	if err != nil {
		return "", err
	}
	token, err := cloud.requestCommissionToken(ctx, issuer.string("project"), project, role, originalToken)
	if err != nil {
		return "", err
	}
	if token == "" {
		return "", modelError("云项目未授权该委托角色")
	}
	return token, nil
}

func (s service) queryCloudCommissionRoles(r *http.Request, id, project string) (reply, error) {
	ctx, app := r.Context(), appID(r)
	if id != "" {
		account, err := s.readOwnedCloudConnection(ctx, app, id)
		if err != nil {
			return reply{}, err
		}
		if project != "" && project != account.string("project") {
			return reply{}, modelError("委托项目与已登记账号不一致")
		}
		project = account.string("project")
	}
	issuer, token, err := s.cloudCommissionSession(ctx, app, project)
	if err != nil {
		return reply{}, err
	}
	available := []string{}
	for _, role := range []string{"Manager", "Owner"} {
		grant, err := s.provider.cloudRuntime.requestCommissionToken(ctx, issuer.string("project"), project, role, token)
		if err != nil {
			return reply{}, err
		}
		if grant != "" {
			available = append(available, role)
		}
	}
	return reply{Code: "200", Data: available}, nil
}

func (s service) readOwnedCloudConnection(ctx context.Context, app, id string) (document, error) {
	var raw []byte
	err := s.db.QueryRowContext(ctx, `
SELECT payload FROM liveops_deployment_doc WHERE family=$1 AND id=$2 AND payload->>'appId'=$3`, cloudAccountFamily, id, app).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, modelError("当前应用没有相应的云连接账号")
	}
	if err != nil {
		return nil, err
	}
	account, err := decodeDocument(raw)
	if err != nil {
		return nil, err
	}
	if account == nil {
		return nil, modelError("云连接账号数据无效")
	}
	account["id"] = id
	return account, nil
}

func (s service) cloudCommissionSession(ctx context.Context, app, target string) (document, string, error) {
	if s.provider == nil || s.provider.cloudRuntime == nil || app == "" {
		return nil, "", modelError("未配置云委托签发方")
	}
	cloud := s.provider.cloudRuntime
	if _, allowed := cloud.commissionProjects[target]; !allowed {
		return nil, "", modelError("云委托项目未获环境配置授权")
	}
	issuer, err := s.readOwnedCloudConnection(ctx, app, cloud.catalog.CommissionIssuerID)
	if err != nil {
		return nil, "", err
	}
	secret, err := s.openManualCloudCredential(app, issuer)
	if err != nil {
		return nil, "", err
	}
	token, err := cloud.requestToken(ctx, issuer, secret)
	return issuer, token, err
}

func (c *CloudRuntime) requestCommissionToken(ctx context.Context, issuerProject, target, role, token string) (string, error) {
	raw, err := json.Marshal(document{"data": document{
		"type":       "assumeRoleToken",
		"attributes": document{"roleName": role, "principal": target},
	}})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(raw))
	if err != nil {
		return "", modelError("云委托请求无效")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("authorization", token)
	req.Header.Set("appkey", c.catalog.CommissionSwitchKey)
	req.Header.Set("appid", issuerProject)
	res, err := c.client.Do(req)
	if err != nil {
		return "", modelError("云委托提供方不可用")
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusForbidden {
		return "", nil
	}
	if res.StatusCode != http.StatusOK {
		return "", modelError("云委托提供方未返回授权结果")
	}
	payload, err := io.ReadAll(io.LimitReader(res.Body, (128<<10)+1))
	if err != nil || len(payload) > 128<<10 {
		return "", modelError("云委托响应无效")
	}
	response, err := decodeDocument(payload)
	if err != nil || response == nil {
		return "", modelError("云委托响应无效")
	}
	if code := response.string("code"); code != "" {
		switch code {
		case "401", "403":
			return "", nil
		case "200":
		default:
			return "", modelError("云委托提供方未返回授权结果")
		}
		response = objectField(response, "data")
	}
	grant := strings.TrimSpace(response.string("access_token"))
	if grant == "" || len(grant) > 32<<10 || strings.ContainsAny(grant, "\r\n\x00") {
		return "", modelError("云委托提供方未返回有效令牌")
	}
	return grant, nil
}
