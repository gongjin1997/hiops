package legacyappmodel

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
)

func (s service) queryCloudRoles(r *http.Request, in document) (reply, error) {
	ctx, app := r.Context(), appID(r)
	id, project := in.string("id"), in.string("project")
	account, enterprise := in.string("account"), in.string("enterprise")
	for _, value := range []string{id, project, account, enterprise} {
		if len(value) > 255 || strings.ContainsAny(value, "\r\n\x00") {
			return reply{}, modelError("云角色查询条件无效")
		}
	}
	if in.string("useCommission") == "true" {
		return s.queryCloudCommissionRoles(r, id, project)
	}
	if app == "" || id == "" && (account == "" || project == "" || enterprise == "") {
		return reply{}, modelError("请指定云连接账号，或企业、项目和账号")
	}
	if s.provider == nil || s.provider.cloudRuntime == nil || s.provider.cloudRuntime.catalog.RoleListKey == "" {
		return reply{}, modelError("未配置云角色查询提供方")
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT id, payload FROM liveops_deployment_doc
 WHERE family=$1 AND payload->>'appId'=$2
   AND ($3='' OR id=$3) AND ($4='' OR payload->>'project'=$4)
   AND ($5='' OR payload->>'account'=$5) AND ($6='' OR payload->>'enterprise'=$6)
 LIMIT 2`, cloudAccountFamily, app, id, project, account, enterprise)
	if err != nil {
		return reply{}, err
	}
	matches, err := readDocuments(rows, "id")
	if err != nil {
		return reply{}, err
	}
	var row document
	var credential string
	if len(matches) == 0 && id == "" {
		row, credential, err = s.cloudRoleCandidate(r, in)
	} else if len(matches) == 1 {
		row = matches[0]
		if row.string("useCommission") == "true" {
			return reply{}, modelError("委托账号需要使用原委托角色查询")
		}
		credential, err = s.openManualCloudCredential(app, row)
	} else {
		return reply{}, modelError("当前应用没有唯一匹配的云连接账号")
	}
	if err != nil {
		return reply{}, err
	}
	cloud := s.provider.cloudRuntime
	token, err := cloud.requestToken(ctx, row, credential)
	if err != nil {
		return cloudRoleFailure("IAM账号或密码不正确"), nil
	}
	roles, err := cloud.requestRoles(ctx, row, token)
	if err != nil {
		return cloudRoleFailure("该账号未授予足够的角色权限，或云角色提供方查询失败"), nil
	}
	return reply{Code: "200", Data: roles}, nil
}

func cloudRoleFailure(message string) reply {
	return reply{Code: "1001", Fields: document{"message": message, "msg": message, "data": []string{}}}
}

func (c *CloudRuntime) requestRoles(ctx context.Context, account document, token string) ([]string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewBufferString("{}"))
	if err != nil {
		return nil, err
	}
	project := account.string("project")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", token)
	req.Header.Set("project", project)
	req.Header.Set("appid", project)
	req.Header.Set("appKey", c.catalog.RoleListKey)
	res, err := c.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, modelError("云角色提供方拒绝查询")
	}
	payload, err := io.ReadAll(io.LimitReader(res.Body, (256<<10)+1))
	if err != nil || len(payload) > 256<<10 {
		return nil, modelError("云角色响应格式无效")
	}
	response, err := decodeDocument(payload)
	if err != nil || response == nil {
		return nil, modelError("云角色响应格式无效")
	}
	if status := response.string("code"); status != "" && status != "200" {
		return nil, modelError("云角色提供方未确认查询")
	}
	// Runtime proxies the provider's JSON:API list inside its data wrapper.
	data := objectField(response, "data")
	if data == nil {
		data = response
	}
	entries, ok := data["data"].([]any)
	if !ok {
		return nil, modelError("云角色响应缺少角色列表")
	}
	roles := []string{}
	seen := make(map[string]bool, 2)
	for _, raw := range entries {
		role, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		attrs := objectField(document(role), "attributes")
		name := attrs.string("role_name")
		if attrs.string("account_name") == account.string("account") && (name == "Manager" || name == "Owner") && !seen[name] {
			roles = append(roles, name)
			seen[name] = true
		}
	}
	return roles, nil
}
