package legacyappmodel

import (
	"encoding/json"
	"errors"
	"net/netip"
	"slices"
	"strconv"
	"strings"
)

// Safe subsets of the original 1.9.13.297 Java entities and their explicit
// nested objects. Known executable, free-form and secret fields are dropped.
type esImportFields struct {
	id   string
	keep string
	drop string
}

var esImportSchemas = map[string]esImportFields{
	resourceOrderFamily:  {"id", "account accountName projectId projectName serviceName stackName template version macNum macAliasName hwcloud hwProjectId hwVpcId hwSubNetId region availabilityZone imageRef volumeSize flavorRef deployAppId deployConfId cidrVpc cidrSubNet gatewayIp hwProjectIdByOp regionByOp netWorkIdByOp execLogs macList", "description auth execShell subScription tasks"},
	resourceTaskFamily:   {"taskId", "opsId taskName taskType orderBy timeOut execBody macList execResult", "tableHeader"},
	ec2TaskFamily:        {"id", "templateId ec2List taskName report modeType masterId masterIp taskId opsId pip subscribeId subSubscribeId enterprise appid userId projectId account bizType region availabilityZone securityArea flavor imageId number alias flavorType securityAreaName imageName regionName azName accountName projectName enterpriseName createdAppid createdBy lastUpdatedBy createdDate lastUpdatedDate templateName", "logText log description extendParam imageVolumes volumes"},
	modelJobFamily:       {"jobId", "jobName groupId opsId parentId regions envName version amId amName amType amVersion timeOut environmentId subscribeId subSubscribeId pluginType", "hostAll inputParams taskList logText"},
	"dp_appmodel_task_t": {"taskId", "jobId opsId taskName taskType execBody timeOut autoGoNext apigSign", "execUser hostInfos"},
	taskLogFamily:        {"logId", "taskId taskType", "jid hostName hostIp filePath execResult"},
}

const esImportCommonFields = "appId appName status createBy lastUpdateBy lasteUpdateBy createTime createDate lastUpdateTime lasteUpadteDate enterpriseId enterpriseName fourNumber fourNumberType startDate endDate"

func projectESImportDocument(key esImportKey, src document) (document, error) {
	rules, ok := esImportSchemas[key.family]
	if !ok {
		return nil, errors.New("索引没有受支持的 AppDeploy 实体")
	}
	keep := strings.Fields(rules.id + " " + rules.keep + " " + esImportCommonFields)
	drop := strings.Fields(rules.drop + " _class")
	dst := make(document)
	for field, value := range src {
		switch {
		case slices.Contains(drop, field):
			continue
		case !slices.Contains(keep, field):
			return nil, errors.New("_source 含非原实体字段")
		case value == nil:
			continue
		}
		var err error
		dst[field], err = projectESImportField(key.family, field, value)
		if err != nil {
			return nil, err
		}
	}
	if id, exists := dst[rules.id]; exists && id != key.id {
		return nil, errors.New("_source ID 与 _id 不一致")
	}
	if state := dst.string("status"); state != "" {
		switch strings.ToLower(state) {
		case "start", "create", "running", "success", "fail", "stop", "timeout":
			dst["status"] = strings.ToLower(state)
		default:
			return nil, errors.New("原状态不在支持范围")
		}
	}
	dst[rules.id] = key.id
	if key.family == resourceTaskFamily && src.string("taskType") == "createEC2" {
		if id := csbAcceptedOrder(src["execResult"]); id != "" {
			dst["csbOrderReceipt"] = id
		}
	}
	if key.family == resourceTaskFamily && src.string("taskType") == csbReportKind && dst.string("status") == "success" {
		// Legacy V1 marked a step successful before separately persisting
		// the sealed request and HTTP wrapper. A successful step alone can
		// also be the legitimate no-subscription branch.
		body, receipt := csbObject(src["execBody"]), csbObject(src["execResult"])
		wrapped, ok := receipt["data"].(string)
		if len(body) == 1 && body.string("pasStr") != "" && len(receipt) == 1 && ok {
			if httpReply := csbObject(wrapped); httpReply.string("code") == "200" {
				dst[historicalReportHTTPStatus] = "200"
			}
		}
	}
	if key.family == taskFamily && dst.string("taskType") == historicalDNSTaskType && dst.string("status") == "running" {
		// CreateIacDnsService stores the accepted provider ID in this field.
		// The rest of the original task body remains discarded.
		body, _ := decodeESImportObject([]byte(src.string("execBody")))
		if id := body.string("deployId"); validHistoricalEC2ID(id) {
			dst[historicalDNSDeployID] = id
		}
	}
	if key.family == taskFamily && dst.string("taskType") == historicalGaussTaskType {
		if tag := gaussImportedTag(src.string("execBody")); tag != "" {
			dst[historicalGaussTag] = tag
		}
	}
	if key.family == taskLogFamily {
		return dst, projectGaussImportLog(dst, src)
	}
	return dst, nil
}

func projectESImportField(family, field string, value any) (any, error) {
	switch field {
	case "execLogs", "macList", "ec2List":
		return projectESImportArray(field, value)
	case "execBody":
		if family == "dp_appmodel_task_t" {
			if _, ok := value.(string); !ok {
				return nil, errors.New("原模型任务 execBody 应为文本")
			}
			// This text can contain scripts, command arguments and credentials.
			return "{}", nil
		}
		return projectESImportResourceBody(value)
	case "execResult":
		v, err := projectESImportObject(value, "job_id jobId taskId")
		return map[string]any(v), err
	case "orderBy", "volumeSize":
		n, ok := value.(json.Number)
		parsed, err := strconv.ParseInt(string(n), 10, 32)
		if !ok || err != nil || parsed < 0 {
			return nil, errors.New("原序号或大小必须为非负整数")
		}
		return parsed, nil
	case "autoGoNext", "apigSign":
		if b, ok := value.(bool); ok {
			return b, nil
		}
		return nil, errors.New("原布尔字段类型错误")
	default:
		v, ok := value.(string)
		if !ok || len(v) > 4096 {
			return nil, errors.New("原文本字段类型或大小无效")
		}
		return v, nil
	}
}

const esImportResourceLinkFields = "taskId job_id jobId opsId appid appModuleId appModuleName enterprise enterpriseName account accountName project_id projectId alias region regionName az azName security_area securityAreaName flavor flavorType image_id imageName e4Type modeType bizType number"

func projectESImportResourceBody(v any) (any, error) {
	if raw, ok := v.(string); ok {
		if raw == "-" || raw == "" {
			return raw, nil
		}
		data, err := decodeESImportObject([]byte(raw))
		if err != nil {
			return nil, errors.New("资源步骤 execBody 文本须为 JSON 对象")
		}
		approved, err := projectESImportObject(map[string]any(data), esImportResourceLinkFields)
		if err != nil {
			return nil, err
		}
		out, err := json.Marshal(approved)
		return string(out), err
	}
	obj, err := projectESImportObject(v, esImportResourceLinkFields)
	return map[string]any(obj), err
}

func projectESImportArray(kind string, v any) (any, error) {
	array, ok := v.([]any)
	if !ok || len(array) > 4096 {
		return nil, errors.New("原列表字段无效")
	}
	out := make([]any, 0, len(array))
	for _, raw := range array {
		switch kind {
		case "execLogs":
			row, err := projectESImportObject(raw, "type date logText")
			if err != nil {
				return nil, err
			}
			// Only exact original E4X success messages may carry semantics.
			switch row.string("type") {
			case "modify_e4x_ec2":
				if row.string("logText") != "开始替换e4x机器nginx配置成功1!" {
					delete(row, "logText")
				}
			case "testPing_e4x_ec2":
				if row.string("logText") != "testPing e4x机器正常!" {
					delete(row, "logText")
				}
			default:
				delete(row, "logText")
			}
			out = append(out, map[string]any(row))
		default:
			row, err := projectESImportObject(raw, "id job_id ip_address host_name status type e4Type security_area "+esImportResourceLinkFields)
			if err != nil {
				return nil, err
			}
			if ip := row.string("ip_address"); ip != "" && ip != "default" {
				if _, err := netip.ParseAddr(ip); err != nil {
					return nil, errors.New("原机器地址无效")
				}
			}
			out = append(out, map[string]any(row))
		}
	}
	return out, nil
}

func projectESImportObject(v any, whitelist string) (document, error) {
	obj, ok := v.(map[string]any)
	if !ok {
		return nil, errors.New("原嵌套对象字段类型无效")
	}
	out := make(document)
	for _, key := range strings.Fields(whitelist) {
		value, present := obj[key]
		if !present || value == nil {
			continue
		}
		switch v := value.(type) {
		case string:
			if len(v) <= 4096 {
				out[key] = v
				continue
			}
		case json.Number:
			if key == "number" {
				out[key] = v.String()
				continue
			}
		}
		return nil, errors.New("原对象标量类型无效")
	}
	return out, nil
}
