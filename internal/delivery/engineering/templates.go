package engineering

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"hiops/internal/delivery/wire"
	"hiops/internal/deploy"
	"hiops/internal/httpx"
)

const engineeringTemplatePrefix = httpx.LegacyPrefix + "/model/api/deploy/template"

var errTemplateImportUnconfirmed = errors.New("模板提交结果未确认")

func (s *Service) registerEngineeringTemplates(m *http.ServeMux) {
	for suffix, handler := range map[string]http.HandlerFunc{"/select/" + httpx.LegacyStoreType: s.selectEngineeringTemplates, "/import/" + httpx.LegacyStoreType: s.importEngineeringTemplates, "/import/" + httpx.LegacyStoreType + "/async": s.submitTemplateImport, "/validate/async": s.submitTemplateValidation} {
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
			msg = p.Message
		}
	}
	wire.Write(w, r, wire.Response{Code: code, Data: data, Message: msg})
}

func deliveryKitRow(app string, item deploy.DeliveryKitItem) portalInput {
	row := portalInput{"id": item.ID, "name": item.Name, "appid": app, "version": item.Version, "deployType": "appDeploy", "templateType": item.Type, "status": "noImport"}
	if item.Updated != nil {
		row["lastUpdatedTime"] = item.Updated
	}
	return row
}

func (s *Service) selectEngineeringTemplates(w http.ResponseWriter, r *http.Request) {
	project, e := s.templateProject(r.Context(), r.URL.Query().Get("projectId"))
	if e != nil {
		templateReply(w, r, nil, "", e)
		return
	}
	src := s.engineeringTemplateSource()
	rows := []portalInput{}
	msg := "模板查询成功"
	items, e := src.apps.List(r.Context(), s.legacyAppID(), project.version, src.mode())
	if e != nil {
		msg = "模板查询失败：应用模板制品源不可用"
	} else {
		for _, i := range items {
			rows = append(rows, deliveryKitRow(s.legacyAppID(), i))
		}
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

func (s *Service) importEngineeringTemplates(w http.ResponseWriter, r *http.Request) {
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
	for _, row := range input {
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
	templateReply(w, r, result, "SUCCESS", nil)
}

func templateProblem(e error) string {
	if errors.Is(e, errTemplateImportUnconfirmed) {
		return "模板提交结果未确认，请核对目标模板版本"
	}
	var p *releaseError
	if errors.As(e, &p) {
		return p.Message
	}
	return "模板来源、内容或导入回执无效"
}

func (s *Service) importEngineeringTemplate(ctx context.Context, project engineeringProjectTemplate, actor string, requested portalInput) (portalInput, error) {
	row := make(portalInput, len(requested)+5)
	for k, v := range requested {
		row[k] = v
	}
	if !strings.EqualFold(portalText(row, "deployType"), "appDeploy") {
		return row, basicInvalid("已停用外部 IaC 模板，仅支持导入平台原生模板")
	}
	src := s.engineeringTemplateSource()
	app := s.legacyAppID()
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
	row["status"] = "success"
	row["lastUpdatedTime"] = time.Now().UnixMilli()
	return row, nil
}
