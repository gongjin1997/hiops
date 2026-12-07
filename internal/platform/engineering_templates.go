package platform

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"liveops/internal/iacprovider"
	"liveops/internal/legacyappmodel"
	"liveops/internal/legacyconfig"
	"liveops/internal/legacymodel"
)

const engineeringTemplatePrefix = "/liveops/model/api/deploy/template"

var errTemplateImportUnconfirmed = errors.New("模板提交结果未确认")

func (s *Server) registerEngineeringTemplates(m *http.ServeMux) {
	for suffix, handler := range map[string]http.HandlerFunc{"/select/obs": s.selectEngineeringTemplates, "/import/obs": s.importEngineeringTemplates, "/import/obs/async": s.submitTemplateImport, "/validate/async": s.submitTemplateValidation} {
		m.Handle("POST "+engineeringTemplatePrefix+suffix, s.legacyAccess(handler))
		m.Handle("POST "+engineeringTemplatePrefix+suffix+"/{$}", s.legacyAccess(handler))
	}
}

func templateReply(w http.ResponseWriter, r *http.Request, data any, msg string, e error) {
	code := "200"
	if e != nil {
		code, msg = "201", "工程模板操作失败"
		var p *releaseError
		if errors.As(e, &p) {
			msg = p.message
		}
	}
	legacymodel.Write(w, r, legacymodel.Response{Code: code, Data: data, Message: msg})
}

func deliveryKitRow(app string, item legacyappmodel.DeliveryKitItem) portalInput {
	row := portalInput{"id": item.ID, "name": item.Name, "appid": app, "version": item.Version, "deployType": "appDeploy", "templateType": item.Type, "status": "noImport"}
	if item.Updated != nil {
		row["lastUpdatedTime"] = item.Updated
	}
	return row
}

func (s *Server) selectEngineeringTemplates(w http.ResponseWriter, r *http.Request) {
	project, e := s.templateProject(r.Context(), r.URL.Query().Get("projectId"))
	if e != nil {
		templateReply(w, r, nil, "", e)
		return
	}
	src := s.engineeringTemplateSource()
	rows := []portalInput{}
	msg := "liveops查询成功；"
	items, e := src.apps.List(r.Context(), s.legacyAppID(), project.version, src.mode())
	if e != nil {
		msg = "liveops查询失败：应用模板制品源不可用；"
	} else {
		for _, i := range items {
			rows = append(rows, deliveryKitRow(s.legacyAppID(), i))
		}
	}
	iac, e := src.selectIaC(r.Context(), project.version)
	if e != nil {
		msg += "iac查询失败：IaC 模板制品源不可用；"
	} else {
		msg += "iac查询成功；"
		rows = append(rows, iac...)
	}
	sort.SliceStable(rows, func(i, j int) bool {
		return strings.ToLower(portalText(rows[i], "name")) < strings.ToLower(portalText(rows[j], "name"))
	})
	templateReply(w, r, rows, msg, nil)
}

func readEngineeringTemplateList(w http.ResponseWriter, r *http.Request, list any) bool {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20))
	d.UseNumber()
	if d.Decode(list) != nil || d.Decode(new(any)) != io.EOF {
		templateReply(w, r, nil, "", basicInvalid("模板列表格式无效"))
		return false
	}
	return true
}

func (s *Server) importEngineeringTemplates(w http.ResponseWriter, r *http.Request) {
	project, e := s.templateProject(r.Context(), r.URL.Query().Get("projectId"))
	if e != nil {
		templateReply(w, r, nil, "", e)
		return
	}
	var input []portalInput
	if !readEngineeringTemplateList(w, r, &input) {
		return
	}
	if len(input) == 0 || len(input) > 1024 {
		templateReply(w, r, nil, "", basicInvalid("请选择一至 1024 个模板"))
		return
	}
	result := make([]portalInput, 0, len(input))
	// The original returns application templates first, followed by IaC templates.
	for _, kind := range []string{"appDeploy", "iac"} {
		for _, row := range input {
			if !strings.EqualFold(portalText(row, "deployType"), kind) {
				continue
			}
			updated, e := s.importEngineeringTemplate(r.Context(), project, r.Header.Get("userid"), row)
			if e != nil {
				updated["status"] = "fail"
				updated["message"] = templateProblem(e)
				if errors.Is(e, errTemplateImportUnconfirmed) {
					updated["outcomeUnknown"] = true
				}
			}
			result = append(result, updated)
		}
	}
	templateReply(w, r, result, "SUCCESS", nil)
}

func templateProblem(e error) string {
	if errors.Is(e, errTemplateImportUnconfirmed) {
		return "模板提交结果未确认，请核对目标模板版本"
	}
	var p *releaseError
	if errors.As(e, &p) {
		return p.message
	}
	return "模板来源、内容或导入回执无效"
}

func (s *Server) importEngineeringTemplate(ctx context.Context, project engineeringProjectTemplate, actor string, requested portalInput) (portalInput, error) {
	row := make(portalInput, len(requested)+5)
	for k, v := range requested {
		row[k] = v
	}
	src := s.engineeringTemplateSource()
	app := s.legacyAppID()
	if strings.EqualFold(portalText(row, "deployType"), "appDeploy") {
		if named := portalText(row, "appid"); named != "" && named != app {
			return row, basicInvalid("模板不属于当前环境的应用")
		}
		item, e := src.apps.Import(ctx, app, actor, project.version, src.mode(), portalText(row, "id"), portalText(row, "templateType"))
		if e != nil {
			return row, e
		}
		for k, v := range deliveryKitRow(app, item) {
			row[k] = v
		}
		row["message"] = "应用部署导入模板成功"
	} else {
		content, name, e := src.document(ctx, project.version, portalText(row, "filePath"))
		if e != nil {
			return row, e
		}
		var id, version, prior string
		description := project.description
		if s.options.IaCProvider != nil {
			id, version, prior, e = s.importExternalTemplate(ctx, description, name, content)
		} else {
			tx, err := s.DB.BeginTx(ctx, nil)
			if err != nil {
				return row, err
			}
			defer tx.Rollback()
			data, err := json.Marshal(content)
			if err != nil {
				return row, err
			}
			id, version, prior, e = legacyconfig.ImportDeliveryTemplate(ctx, tx, app, actor, name, description, string(data))
			if e == nil {
				_, e = tx.ExecContext(ctx, "INSERT INTO audit_events(project_id,actor,action,target) VALUES($1,$2,'delivery.template.import',$3)", s.legacyProject(), actor, id)
			}
			if e == nil {
				e = tx.Commit()
			}
		}
		if e != nil {
			return row, e
		}
		row["name"], row["id"], row["version"] = name, id, version
		row["message"] = "新增导入成功"
		if prior != "" {
			row["sourceVersion"] = prior
			row["message"] = "更新导入成功"
		}
	}
	row["status"] = "success"
	row["lastUpdatedTime"] = time.Now().UnixMilli()
	return row, nil
}

func (s *Server) importExternalTemplate(ctx context.Context, description, name string, content map[string]any) (id, version, prior string, e error) {
	provider := s.options.IaCProvider
	list, e := provider.Do(ctx, "GET", "/rest/v2/template/list", url.Values{"name": {name}}, nil)
	if e != nil {
		return
	}
	if !engineeringIaCAccepted(list) {
		e = basicInvalid("IaC 提供方未确认模板查询")
		return
	}
	items, ok := list["data"].([]any)
	if !ok {
		e = basicInvalid("IaC 模板查询回执缺少列表")
		return
	}
	for _, item := range items {
		obj, _ := item.(map[string]any)
		if !strings.EqualFold(portalText(obj, "name"), name) {
			continue
		}
		if id != "" || portalText(obj, "id") == "" || portalText(obj, "version") == "" {
			e = basicInvalid("IaC 模板名称未唯一匹配有效版本")
			return
		}
		id, prior = portalText(obj, "id"), portalText(obj, "version")
	}
	version, e = iacprovider.NextTemplateVersion(prior)
	if e != nil {
		return
	}
	target := "/rest/v2/template/create"
	query := url.Values{}
	body := portalInput{"content": content, "version": version, "description": description}
	if prior == "" {
		body["name"] = name
		body["type"] = "private"
	} else {
		target = "/rest/v2/template/version/create"
		query.Set("id", id)
	}
	reply, err := provider.Do(ctx, "POST", target, query, body)
	if err != nil {
		return "", "", "", errTemplateImportUnconfirmed
	}
	if !engineeringIaCAccepted(reply) {
		return "", "", "", basicInvalid("IaC 提供方未确认模板导入")
	}
	if prior == "" {
		obj, _ := reply["data"].(map[string]any)
		id = portalText(obj, "templateId")
		if id == "" {
			return "", "", "", errTemplateImportUnconfirmed
		}
	}
	return
}

func engineeringIaCAccepted(reply map[string]any) bool {
	code := portalText(reply, "code")
	return code == "" || code == "200" || code == "0" || code == "0000" || strings.EqualFold(code, "success")
}
