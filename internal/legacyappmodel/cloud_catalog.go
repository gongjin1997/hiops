package legacyappmodel

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
)

// CloudCatalogSettings contains the operator-configured Runtime operation keys
// from QueryImagesService and IaasService.
type CloudCatalogSettings struct {
	AccountAuthKey, AccountAuthToken, AccountAuthProjects, AccountAuthOperations                         string
	AttachmentListKey, AttachmentDownloadKey, AttachmentBucket, AttachmentRoot                           string
	RolePreflight, SubscriptionReportURL                                                                 string
	SaltAPIKey, SaltLoginKey, SaltMasterAppID, SaltScriptRoot, SaltFileRoot, SaltCommands                string
	ImageKey, FlavorTypesKey, FlavorsKey, RoleListKey                                                    string
	CommissionSwitchKey, CommissionIssuerID, CommissionProjects                                          string
	HWCVPCKey, HWCSubnetKey, HWCProject, HWCRegion, HWCECSKey, HWCJobKey, HWCAdminPassword, HWCReportKey string
	EC2CreateKey, EC2JobKey, EC2DetailKey                                                                string
	MasterSaveKey, MasterQueryKey, MasterAPIPattern                                                      string
	TenantCMDBReportKey                                                                                  string
	EC2ReportKey, EC2ReportAppID, EC2ReportEnterprise                                                    string
	EC2MasterQueryKey, EC2MasterAppID                                                                    string
	OrderCreateKey, OrderAccountID, DefaultCloud                                                         string
	Environment, HICRegion                                                                               string
}

func (c CloudCatalogSettings) key(kind string) string {
	switch kind {
	case "images":
		return c.ImageKey
	case "flavorTypes":
		return c.FlavorTypesKey
	case "flavors":
		return c.FlavorsKey
	}
	return ""
}

func (s service) cloudCatalogEnabled(kind string) bool {
	return s.provider != nil && s.provider.cloudRuntime != nil && s.provider.cloudRuntime.catalog.key(kind) != ""
}

func (s service) queryCloudCatalog(r *http.Request, in document, kind string) (reply, error) {
	ctx, app := r.Context(), appID(r)
	project := fieldAlias(in, "appId", "appid")
	account := fieldAlias(in, "account", "accountId")
	if app == "" || project == "" || account == "" {
		return reply{Code: "200", Data: []document{}}, nil
	}
	fields := map[string]string{
		"account": account, "project": project,
		"bizType":      fieldAlias(in, "bizTypeCode", "bizType"),
		"region":       fieldAlias(in, "regionCode", "region"),
		"az":           fieldAlias(in, "azCode", "az"),
		"securityArea": fieldAlias(in, "securityArea", "securityAreaCode"),
		"imageType":    fieldAlias(in, "type", "imageType"),
		"flavorType":   fieldAlias(in, "flavorTypeCode", "flavorType"),
		"projectId":    fieldAlias(in, "projectId", "project"),
		"userid":       r.Header.Get("userid"),
	}
	for _, value := range fields {
		if len(value) > 255 || strings.ContainsAny(value, "\r\n\x00") {
			return reply{}, modelError("云规格查询条件无效")
		}
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id,payload FROM liveops_deployment_doc WHERE family=$1 AND payload->>'appId'=$2
 AND payload->>'project'=$3 AND payload->>'account'=$4 LIMIT 2`, cloudAccountFamily, app, project, account)
	if err != nil {
		return reply{}, err
	}
	matches, err := readDocuments(rows, "id")
	if err != nil {
		return reply{}, err
	}
	if len(matches) != 1 {
		return reply{}, modelError("当前应用没有唯一匹配的云连接账号")
	}
	row := matches[0]
	cloud := s.provider.cloudRuntime
	token, err := s.cloudTokenForAccount(ctx, app, row)
	if err != nil {
		return reply{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cloud.endpoint, bytes.NewReader([]byte("{}")))
	if err != nil {
		return reply{}, modelError("云规格 Runtime 请求无效")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("appKey", cloud.catalog.key(kind))
	req.Header.Set("Authorization", token)
	if kind == "images" {
		req.Header.Set("appid", app)
		for header, name := range map[string]string{
			"account": "account", "project": "project", "biztype": "bizType", "regioncode": "region",
			"securityareacode": "securityArea", "type": "imageType", "flavortype": "flavorType",
		} {
			req.Header.Set(header, fields[name])
		}
	} else {
		req.Header.Set("appid", project)
		req.Header.Set("userid", fields["userid"])
		req.Header.Set("account-id", account)
		req.Header.Set("region-code", fields["region"])
		req.Header.Set("az-code", fields["az"])
		if kind == "flavorTypes" {
			req.Header.Set("biz-typ-code", fields["bizType"])
		} else {
			req.Header.Set("biz-type-code", fields["bizType"])
			req.Header.Set("flavor-type-code", fields["flavorType"])
		}
		req.Header.Set("X-HIC-Scope", "internal")
		req.Header.Set("X-HIC-Env", cloud.catalog.Environment)
		req.Header.Set("X-HIC-Region", cloud.catalog.HICRegion)
		req.Header.Set("X-HIC-Rtype", "sync")
		hicInfo, _ := json.Marshal(document{"userid": fields["userid"], "appid": project, "projectid": fields["projectId"], "account": account})
		req.Header.Set("X-HIC-Info", string(hicInfo))
	}
	res, err := cloud.client.Do(req)
	if err != nil {
		return reply{}, modelError("云规格 Runtime 提供方不可用")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return reply{}, modelError("云规格 Runtime 提供方拒绝请求")
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, (2<<20)+1))
	if err != nil || len(raw) > 2<<20 {
		return reply{}, modelError("云规格 Runtime 响应无效")
	}
	answer, err := decodeDocument(raw)
	if err != nil || answer == nil {
		return reply{}, modelError("云规格 Runtime 响应无效")
	}
	if status := answer.string("code"); status != "" && status != "200" {
		return reply{}, modelError("云规格 Runtime 未确认查询")
	}
	var data []any
	switch body := answer["data"].(type) {
	case []any:
		data = body
	case map[string]any:
		d := document(body)
		if status := d.string("code"); status != "" && status != "200" {
			return reply{}, modelError("云规格提供方未确认查询")
		}
		data, _ = d["data"].([]any)
	}
	if data == nil || len(data) > 10000 {
		return reply{}, modelError("云规格 Runtime 响应列表无效")
	}
	return reply{Code: "200", Data: filterCloudCatalog(data, kind)}, nil
}

// Expose only display fields from the configured provider. Its nested error
// messages or credential records are never passed through to the editor.
func filterCloudCatalog(data []any, kind string) []document {
	result := make([]document, 0, len(data))
	for _, item := range data {
		body, ok := item.(map[string]any)
		if !ok {
			continue
		}
		source := document(body)
		row := document{}
		for _, key := range []string{"id", "code", "value", "name", "label", "osType", "os_type", "platform", "status", "vcpus", "ram", "cpu", "memory",
			"imageId", "imageName", "image_id", "image_name", "flavor", "flavorCode", "flavorName", "flavor_code", "flavor_name",
			"flavorType", "flavorTypeCode", "flavorTypeName", "flavor_type_code", "flavor_type_name"} {
			switch v := source[key].(type) {
			case string, bool, float64, json.Number:
				row[key] = v
			}
		}
		if kind == "images" {
			for _, key := range []string{"imageVolumes", "volumes"} {
				if source[key] == nil {
					continue
				}
				volumes := []document{}
				for _, v := range source.objects(key) {
					volume := document{}
					for _, field := range []string{"id", "name", "size", "type", "volume_size", "volume_category", "volume_type", "device", "encrypted"} {
						switch value := v[field].(type) {
						case string, bool, float64, json.Number:
							volume[field] = value
						}
					}
					volumes = append(volumes, volume)
				}
				row[key] = volumes
			}
		}
		if len(row) != 0 {
			result = append(result, row)
		}
	}
	return result
}
