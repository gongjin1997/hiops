package legacyappmodel

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

func (s service) deployIACTemplate(r *http.Request, in document) (reply, error) {
	version := in.string("kittingVersion")
	parameters, ok := in["inputParams"].(map[string]any)
	if !groupKey.MatchString(version) || len(version) > 64 || !ok || len(parameters) > 1000 {
		return reply{}, modelError("请输入有效的齐套版本和模板参数")
	}
	input := make(map[string]document, len(parameters))
	for name, raw := range parameters {
		value, ok := raw.(string)
		if name == "" || !ok {
			return reply{}, modelError("IaC 模板参数须为字符串映射")
		}
		input[name] = document{"key": name, "value": value, "type": "string"}
	}
	ctx, app, actor := modelDeploymentContext(r), appID(r), r.Header.Get("userid")
	if app == "" || actor == "" {
		return reply{}, modelError("缺少当前应用或操作人")
	}
	name := "job" + strings.ReplaceAll(time.Now().Format("20060102150405.000"), ".", "") + "-" + uuid()[:8]
	const action = IACJobPrefix + "/template/deploy"
	if s.provider.XACBinding(app) != "" {
		template, err := decodeIACTemplate(in.string("modelFormat"), in.string("model"))
		if err != nil {
			return reply{}, err
		}
		if err = s.checkModelXACTemplates(ctx, app, actor, template); err != nil {
			return reply{}, err
		}
	}
	result, err := s.admitWithDeploymentDefaults(ctx, app, actor, func(tx *sql.Tx, defaults *deploymentDefaultInputs) (document, error) {
		// Import updates the parsed templates. Decode again if admission had
		// to release its transaction for the registered Runtime list.
		template, err := decodeIACTemplate(in.string("modelFormat"), in.string("model"))
		if err != nil {
			return nil, err
		}
		if _, group := template["appMemberArray"]; group {
			if err := installIACTemplateGroup(ctx, tx, app, actor, template, s.credentialKey); err != nil {
				return nil, err
			}
			run, err := s.submitDeploymentGroupWithDefaults(ctx, tx, app, actor, action, template.string("id"), name, 3000, input, nil, defaults)
			if err != nil {
				return nil, err
			}
			return document{"jobId": run.string("id"), "isGroup": true}, nil
		}
		id := template.string("amId")
		if err := installIACTemplateModels(ctx, tx, app, actor, []document{template}, s.credentialKey); err != nil {
			return nil, err
		}
		args := document{"jobName": name, "regions": "全局参数", "timeOut": "1500"}
		job, err := s.submitDeploymentModelWithDefaults(ctx, tx, app, actor, action, id, args, input, defaults)
		if err != nil {
			return nil, err
		}
		return document{"jobId": job.job.string("jobId"), "isGroup": false}, nil
	})
	if err != nil {
		return reply{}, err
	}
	s.record(r, "iac.template.deploy", result.string("jobId"))
	return reply{Code: "200", Data: result}, nil
}

func decodeIACTemplate(format, raw string) (document, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, modelError("IaC 模板不能为空")
	}
	switch format {
	case "json":
	case "yml", "yaml":
		reader := yaml.NewDecoder(strings.NewReader(raw))
		var data map[string]any
		if err := reader.Decode(&data); err != nil || data == nil || reader.Decode(new(any)) != io.EOF {
			return nil, modelError("IaC 模板须为单个 YAML 对象")
		}
		encoded, err := json.Marshal(data)
		if err != nil || len(encoded) > 4<<20 {
			return nil, modelError("IaC 模板无法转换为 JSON 或大小超出限制")
		}
		raw = string(encoded)
	default:
		return nil, modelError("模板格式仅支持 json、yaml 和 yml")
	}
	template, err := decodeDocument([]byte(raw))
	if err != nil || template == nil {
		return nil, modelError("IaC 模板须为 JSON 对象")
	}
	return template, nil
}

func installIACTemplateModels(ctx context.Context, tx *sql.Tx, app, actor string, models []document, installationKey string) error {
	if len(models) == 0 || len(models) > 100 {
		return modelError("IaC 模板成员数量须为 1 到 100")
	}
	byID := make(map[string]document, len(models))
	for _, model := range models {
		id := model.string("amId")
		if len(id) > 255 || !groupKey.MatchString(id) || byID[id] != nil {
			return modelError("IaC 模板 amId 缺失、无效或重复")
		}
		byID[id] = model
	}
	// Visit supplied dependencies before the normal template validator resolves them.
	visiting, installed := make(map[string]bool), make(map[string]bool)
	var install func(string) error
	install = func(id string) error {
		model := byID[id]
		if model == nil || installed[id] {
			return nil
		}
		if visiting[id] {
			return modelError("IaC 模板存在循环依赖")
		}
		visiting[id] = true
		for _, step := range model.objects("steps") {
			if err := install(stepDependency(step)); err != nil {
				return err
			}
		}
		existing, err := findDocument(ctx, tx, modelFamily, id, "amId", app, false)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if existing == nil {
			if err := ensureIACTemplateIDAvailable(ctx, tx, modelFamily, id); err != nil {
				return err
			}
			model["share"] = "N"
		} else {
			if existing.string("amType") != strings.ToLower(model.string("amType")) {
				return modelError("已存在模板类型与 IaC 模板类型不同")
			}
			model["share"] = existing.string("share")
		}
		model["defaultFlageId"] = "global"
		if err := persistModelFields(ctx, tx, app, actor, id, model, existing != nil, installationKey); err != nil {
			return err
		}
		delete(visiting, id)
		installed[id] = true
		return nil
	}
	for _, model := range models {
		if err := install(model.string("amId")); err != nil {
			return err
		}
	}
	return nil
}

func installIACTemplateGroup(ctx context.Context, tx *sql.Tx, app, actor string, template document, installationKey string) error {
	id := template.string("id")
	if len(id) > 255 || !groupKey.MatchString(id) {
		return modelError("IaC 运行组 ID 无效")
	}
	if err := installIACTemplateModels(ctx, tx, app, actor, template.objects("appMemberArray"), installationKey); err != nil {
		return err
	}
	group, err := findDocument(ctx, tx, modelGroupFamily, id, "id", app, false)
	if errors.Is(err, sql.ErrNoRows) {
		if err := ensureIACTemplateIDAvailable(ctx, tx, modelGroupFamily, id); err != nil {
			return err
		}
		group = document{"id": id, "appId": app, "createBy": actor, "createTime": time.Now().Format(timeFormat), "deployNum": 0}
	} else if err != nil {
		return err
	} else {
		group["lastUpdateBy"], group["lastUpdateTime"] = actor, time.Now().Format(timeFormat)
	}
	template["defaultFlageId"] = "global"
	if err := setGroupFields(ctx, tx, app, group, template); err != nil {
		return err
	}
	var duplicate bool
	if err := tx.QueryRowContext(ctx, `
SELECT EXISTS(SELECT 1 FROM liveops_deployment_doc WHERE family=$1 AND payload->>'appId'=$2
  AND payload->>'groupName'=$3 AND payload->>'groupVersion'=$4 AND id<>$5)`,
		modelGroupFamily, app, group.string("groupName"), group.string("groupVersion"), id).Scan(&duplicate); err != nil {
		return err
	}
	if duplicate {
		return modelError("已有相同版本的运行组存在")
	}
	delete(group, "packageFile")
	delete(group, "stepParams")
	return saveDocument(ctx, tx, modelGroupFamily, id, group)
}

func ensureIACTemplateIDAvailable(ctx context.Context, tx *sql.Tx, family, id string) error {
	var used bool
	err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM liveops_deployment_doc WHERE family=$1 AND id=$2)", family, id).Scan(&used)
	if err != nil {
		return err
	}
	if used {
		return modelError("IaC 模板 ID 已被使用")
	}
	return nil
}
