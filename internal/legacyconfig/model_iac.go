package legacyconfig

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"liveops/internal/legacymodel"
)

type IaCProvider interface {
	Do(context.Context, string, string, url.Values, any) (map[string]any, error)
}

type iaCModelPaths struct {
	lookup, create, update, detail, start, refresh string
	checkPreviousStack                             bool
}

func configuredModelIaCPaths() iaCModelPaths {
	checkPrevious, _ := strconv.ParseBool(os.Getenv("LIVEOPS_IAC_MODEL_CHECK_PREVIOUS_STACK"))
	return iaCModelPaths{
		checkPreviousStack: checkPrevious,
		lookup:             modelIaCPath("LIVEOPS_IAC_MODEL_TEMPLATE_LOOKUP_PATH", "/rest/v2/template/list"),
		create:             modelIaCPath("LIVEOPS_IAC_MODEL_TEMPLATE_CREATE_PATH", "/rest/v2/template/create"),
		update:             modelIaCPath("LIVEOPS_IAC_MODEL_TEMPLATE_UPDATE_PATH", "/rest/v2/template/version/create"),
		detail:             modelIaCPath("LIVEOPS_IAC_MODEL_TEMPLATE_DETAIL_PATH", "/rest/v2/template/detail"),
		start:              modelIaCPath("LIVEOPS_IAC_MODEL_START_PATH", "/rest/v1/stack/apply"),
		refresh:            modelIaCPath("LIVEOPS_IAC_MODEL_REFRESH_PATH", "/rest/v1/stack/eaas/info"),
	}
}

func modelIaCPath(setting, fallback string) string {
	if configured := strings.TrimSpace(os.Getenv(setting)); configured != "" {
		return configured
	}
	return fallback
}

func (s service) iacCall(ctx context.Context, method, path string, query url.Values, body any) (any, error) {
	if s.iac == nil || !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") || strings.ContainsAny(path, "?#\\") {
		return nil, errors.New("IaC 提供方接口未配置")
	}
	out, err := s.iac.Do(ctx, method, path, query, body)
	if err != nil {
		return nil, errors.New("IaC 提供方请求失败")
	}
	if code, exists := out["code"]; exists && fmt.Sprint(code) != "200" && fmt.Sprint(code) != "0" {
		return nil, errors.New("IaC 提供方拒绝请求")
	}
	return out["data"], nil
}

func nextIaCTemplateVersion(version string) (string, error) {
	parts := strings.Split(strings.TrimPrefix(strings.ToLower(version), "v"), ".")
	if len(parts) != 3 {
		return "", errors.New("IaC 模板版本无效")
	}
	versionParts := [3]int{}
	for i, raw := range parts {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 || n > 99 {
			return "", errors.New("IaC 模板版本无效")
		}
		versionParts[i] = n
	}
	for i := len(versionParts) - 1; i >= 0; i-- {
		versionParts[i]++
		if versionParts[i] <= 99 {
			return fmt.Sprintf("v%d.%d.%d", versionParts[0], versionParts[1], versionParts[2]), nil
		}
		versionParts[i] = 0
	}
	return "", errors.New("IaC 模板版本超出范围")
}

func iacText(payload map[string]any, key string) string {
	switch v := payload[key].(type) {
	case string:
		return v
	case json.Number:
		return string(v)
	}
	return ""
}

func applyIaCInputs(template map[string]any, inputs []map[string]any) error {
	if len(inputs) == 0 {
		return nil
	}
	spec, ok := template["spec"].(map[string]any)
	if !ok {
		return errors.New("IaC 模板缺少 spec")
	}
	data, _ := spec["data"].(map[string]any)
	if data == nil {
		data = map[string]any{}
		spec["data"] = data
	}
	for _, item := range inputs {
		name := iacText(item, "name")
		if strings.TrimSpace(name) == "" || len(name) > 255 {
			return errors.New("部署参数名称无效")
		}
		field, ok := data[name].(map[string]any)
		if !ok {
			field = map[string]any{"type": "string", "description": ""}
			data[name] = field
		}
		field["value"] = iacText(item, "value")
	}
	return nil
}

func (s service) dispatchModelIaC(ctx context.Context, app, name, description string, content map[string]any, input []map[string]any) (modelObject, error) {
	paths := s.iacModelPaths
	for _, path := range []string{paths.lookup, paths.create, paths.update, paths.detail, paths.start, paths.refresh} {
		if !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") || strings.ContainsAny(path, "?#\\") {
			return nil, errors.New("IaC 提供方接口未配置")
		}
	}
	if description == "" {
		description = "liveops后场部署更新"
	}
	existing, err := s.iacCall(ctx, http.MethodGet, paths.lookup, url.Values{"name": {name}}, nil)
	if err != nil {
		return nil, err
	}
	templateID, templateVersion := "", "v1.0.0"
	if rows, ok := existing.([]any); ok {
		for _, value := range rows {
			item, ok := value.(map[string]any)
			if ok && strings.EqualFold(iacText(item, "name"), name) {
				templateID = iacText(item, "id")
				templateVersion, err = nextIaCTemplateVersion(iacText(item, "version"))
				if err != nil {
					return nil, err
				}
				break
			}
		}
	} else if existing != nil {
		return nil, errors.New("IaC 模板列表格式无效")
	}
	if templateID == "" {
		got, err := s.iacCall(ctx, http.MethodPost, paths.create, nil, modelObject{
			"content": content, "name": name, "version": templateVersion, "type": "private", "description": description,
		})
		if err != nil {
			return nil, err
		}
		item, _ := got.(map[string]any)
		templateID = iacText(item, "templateId")
		if templateID == "" {
			return nil, errors.New("IaC 模板回执缺少编号")
		}
	} else if _, err := s.iacCall(ctx, http.MethodPost, paths.update, url.Values{"id": {templateID}},
		modelObject{"content": content, "version": templateVersion, "description": description}); err != nil {
		return nil, err
	}
	raw, err := s.iacCall(ctx, http.MethodGet, paths.detail, url.Values{"id": {templateID}, "version": {templateVersion}}, nil)
	if err != nil {
		return nil, err
	}
	selected, ok := raw.(map[string]any)
	if !ok {
		return nil, errors.New("IaC 模板详情格式无效")
	}
	if template, ok := selected["content"].(map[string]any); ok {
		selected = template
	}
	if err := applyIaCInputs(selected, input); err != nil {
		return nil, err
	}
	previousUpdate := int64(0)
	if paths.checkPreviousStack {
		before, err := s.iacCall(ctx, http.MethodGet, paths.refresh, url.Values{"name": {name}}, nil)
		if err == nil {
			stack, _ := before.(map[string]any)
			previousUpdate = iacUpdateTime(stack)
		}
	}
	raw, err = s.iacCall(ctx, http.MethodPost, paths.start, nil, selected)
	if err != nil {
		return nil, err
	}
	callback, _ := raw.(map[string]any)
	stackID := iacText(callback, "id")
	if stackID == "" || len(stackID) > 256 {
		return nil, errors.New("IaC 部署回执缺少堆栈编号")
	}
	if previousUpdate == 0 {
		previousUpdate, _ = strconv.ParseInt(iacText(callback, "stackPrevUpdateTime"), 10, 64)
	}
	out := modelObject{
		"status": "success", "msg": "发起部署成功",
		"deployParameter":   modelObject{"appid": app, "id": templateID, "version": templateVersion, "templateName": name},
		"callbackParameter": modelObject{"id": stackID, "appid": app, "stackPrevUpdateTime": previousUpdate},
	}
	return out, nil
}

func (s service) startModelDeployment(r *http.Request) response {
	app, problem := appID(r)
	if problem != nil {
		return *problem
	}
	actor, problem := userID(r)
	if problem != nil {
		return *problem
	}
	id := strings.TrimSpace(r.URL.Query().Get("modelId"))
	if id == "" {
		return fail("modelId不能为空")
	}
	raw, err := readEnvironmentFile(r.Body)
	if err != nil {
		return unreadableBody()
	}
	var input []map[string]any
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.UseNumber()
	if err := decoder.Decode(&input); err != nil || input == nil || len(input) > 4096 || decoder.Decode(new(any)) != io.EOF {
		return unreadableBody()
	}
	for _, item := range input {
		if name := iacText(item, "name"); strings.TrimSpace(name) == "" || len(name) > 255 {
			return fail("部署参数名称无效")
		}
	}
	ctx := r.Context()
	var name, version, source, description, detail string
	err = s.db.QueryRowContext(ctx, `SELECT coalesce(m.name,''),coalesce(m.version,''),coalesce(m.source,''),coalesce(m.description,''),coalesce(d.detail,'')
 FROM config_model m JOIN config_model_detail d ON d.id=m.id WHERE m.id=$1 AND m.app_id=$2`, id, app).
		Scan(&name, &version, &source, &description, &detail)
	if errors.Is(err, sql.ErrNoRows) {
		return legacyError("配置模型不存在")
	}
	if err != nil {
		return databaseFailure()
	}
	if !strings.EqualFold(source, "iac") {
		return legacyError("暂不支持的部署类型" + source)
	}
	var content map[string]any
	if json.Unmarshal([]byte(detail), &content) != nil || len(content) == 0 {
		return fail("IaC 模型详情格式无效")
	}
	deployment, err := legacymodel.NewID()
	if err != nil {
		return systemFailure()
	}
	// Persist an indeterminate receipt before the external mutation. A timeout
	// or process stop after dispatch must not be presented as a completed job.
	initial := `{"status":"unknown","msg":"等待 IaC 提供方确认"}`
	if _, err = s.db.ExecContext(ctx, `INSERT INTO config_model_deploy
 (id,model_id,name,version,source,app_id,description,deploy_result,created_by,created_time,last_updated_by,last_updated_time)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,now(),$9,now())`, deployment, id, name, version, source, app, description, initial, actor); err != nil {
		return databaseFailure()
	}
	out, dispatchError := s.dispatchModelIaC(ctx, app, name, description, content, input)
	if dispatchError != nil {
		// The available HTTP contract cannot determine whether the provider
		// applied a mutation before a connection failure.
		out = modelObject{"status": "unknown", "msg": "IaC 部署结果待核对", "errorInfo": dispatchError.Error()}
	}
	record, err := json.Marshal(out)
	if err != nil {
		return systemFailure()
	}
	receiptContext, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	result, err := s.db.ExecContext(receiptContext, `UPDATE config_model_deploy SET deploy_result=$3,last_updated_time=now()
 WHERE id=$1 AND app_id=$2`, deployment, app, string(record))
	if err != nil {
		return databaseFailure()
	}
	if count, err := result.RowsAffected(); err != nil || count != 1 {
		return databaseFailure()
	}
	if dispatchError != nil {
		return response{Code: "5000", Data: deployment, Message: "IaC 部署结果待核对"}
	}
	return success(deployment)
}

func (s service) refreshModelIaC(ctx context.Context, stack string, previous int64) (modelObject, error) {
	out, err := s.iacCall(ctx, http.MethodGet, s.iacModelPaths.refresh, url.Values{"id": {stack}}, nil)
	if err != nil {
		return nil, err
	}
	data, _ := out.(map[string]any)
	status := strings.ToUpper(iacText(data, "status"))
	updateTime := iacUpdateTime(data)
	finish := status != "" && status != "UPDATING" && status != "RUNNING" && status != "INIT"
	if previous > 0 && updateTime > 0 && updateTime <= previous {
		finish = false
	}
	return modelObject{"finish": finish, "success": finish && status == "SUCCESS", "deployResult": modelObject{"id": stack, "status": status, "updateTime": data["updateTime"]}}, nil
}

func iacUpdateTime(data map[string]any) int64 {
	update, _ := strconv.ParseInt(iacText(data, "updateTime"), 10, 64)
	return update
}
