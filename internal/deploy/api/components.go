package api

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/openapi"
	"hiops/internal/store"
)

const componentBase = "/environments/{project}/deploy/components"

// ComponentOrigin is a display snapshot. Neither admission nor dispatch follows
// this link; later component edits or removal cannot change a saved template.
type ComponentOrigin struct {
	ID       string `json:"id" label:"来源组件编号" required:"true"`
	Name     string `json:"name" label:"来源组件名称" required:"true"`
	Code     string `json:"code" label:"来源组件编码"`
	Revision int64  `json:"revision" label:"来源组件修订" required:"true"`
}

type ComponentInput struct {
	Name        string         `json:"name" label:"组件名称" required:"true" minLength:"1" maxLength:"64"`
	Code        string         `json:"code" label:"组件编码" required:"true" minLength:"1" maxLength:"64"`
	Category    string         `json:"category,omitempty" label:"分组" maxLength:"64"`
	Description string         `json:"description,omitempty" label:"描述" maxLength:"5000"`
	Disabled    bool           `json:"disabled" label:"已停用"`
	Steps       []TemplateStep `json:"steps" label:"组件步骤" required:"true"`
}

type ComponentVersion struct {
	Revision int64 `json:"revision" required:"true" minimum:"1" label:"组件修订"`
}

type ComponentUpdate struct {
	ComponentInput
	ComponentVersion
	disabledSet bool
}

// Keep the original record fields directly addressable in Go composite literals.
// Old arrays can lack a code. New ComponentInput writes always require one.
type ComponentRecord struct {
	Name           string           `json:"name" label:"组件名称" required:"true"`
	Code           string           `json:"code" label:"组件编码"`
	Category       string           `json:"category,omitempty" label:"分组"`
	Description    string           `json:"description,omitempty" label:"描述"`
	Disabled       bool             `json:"disabled" label:"已停用" required:"true"`
	Steps          []TemplateStep   `json:"steps" label:"组件步骤" required:"true"`
	Revision       int64            `json:"revision" label:"组件修订" required:"true"`
	ID             string           `json:"id" label:"组件编号" required:"true"`
	StepCount      int              `json:"stepCount" label:"步骤数量" required:"true"`
	UpdatedBy      string           `json:"updatedBy" label:"更新人"`
	UpdatedAt      string           `json:"updatedAt" label:"更新时间"`
	ReadOnly       bool             `json:"readOnly" label:"是否只读" required:"true"`
	Insertable     bool             `json:"insertable" label:"是否可插入" required:"true"`
	DisabledReason string           `json:"disabledReason" label:"停用或不可插入原因"`
	LegacySource   *ComponentSource `json:"legacySource,omitempty" label:"旧组件原始内容"`
}

type ComponentSource struct {
	ContentType string `json:"contentType" label:"旧内容格式"`
	Content     string `json:"content" label:"旧内容正文"`
	Redacted    bool   `json:"redacted" label:"是否已脱敏隐藏"`
}

type ComponentList struct {
	Items    []ComponentRecord `json:"items" label:"组件列表" required:"true"`
	Total    int               `json:"total" label:"总数" required:"true"`
	Page     int               `json:"page" label:"页码" required:"true"`
	PageSize int               `json:"pageSize" label:"每页条数" required:"true"`
}

type ComponentArchive struct {
	FormatVersion int             `json:"formatVersion" label:"导出格式版本" required:"true" minimum:"1"`
	Component     ComponentRecord `json:"component" label:"组件内容" required:"true"`
}

type ComponentExpansion struct {
	Steps []TemplateStep `json:"steps" label:"展开后的步骤列表" required:"true"`
}

func init() {
	// Reflect the graph once: list, detail, archive and expansion all refer
	// to the same TemplateStep and ComponentOrigin in generated clients.
	schemas := map[string]any{}
	openapi.ReflectSchema(struct {
		List      ComponentList
		Input     ComponentInput
		Update    ComponentUpdate
		Archive   ComponentArchive
		Expansion ComponentExpansion
		Version   ComponentVersion
	}{}, schemas)
	openapi.RegisterFragment(openapi.Fragment{Name: "deploy_components", Schemas: schemas, Operations: map[string]openapi.OperationOverride{
		"POST " + componentBase:                  {SuccessStatus: "201", RequestSchema: "ComponentInput", ResponseSchema: "ComponentRecord"},
		"POST " + componentBase + "/import":      {SuccessStatus: "201", RequestSchema: "ComponentArchive", ResponseSchema: "ComponentRecord"},
		"GET " + componentBase + "/{id}":         {ResponseSchema: "ComponentRecord"},
		"GET " + componentBase + "/{id}/export":  {ResponseSchema: "ComponentArchive"},
		"PUT " + componentBase + "/{id}":         {RequestSchema: "ComponentUpdate", ResponseSchema: "ComponentRecord"},
		"POST " + componentBase + "/{id}/expand": {RequestSchema: "ComponentVersion", ResponseSchema: "ComponentExpansion"},
		"GET " + componentBase: {ResponseSchema: "ComponentList", QueryParameters: []map[string]any{
			{"name": "q", "in": "query", "description": "组件名称或编码", "schema": map[string]any{"type": "string"}},
			{"name": "usableOnly", "in": "query", "description": "仅列出可展开的组件", "schema": map[string]any{"type": "boolean"}},
			{"name": "page", "in": "query", "schema": map[string]any{"type": "integer", "minimum": 1, "default": 1}},
			{"name": "pageSize", "in": "query", "schema": map[string]any{"type": "integer", "minimum": 1, "default": 100, "maximum": httpx.MaxPageSize}},
		}},
		"DELETE " + componentBase + "/{id}": {QueryParameters: []map[string]any{
			{"name": "revision", "in": "query", "description": "指定时拒绝删除已变更的组件", "schema": map[string]any{"type": "integer", "minimum": 1}},
		}},
	}})
}

func (s *Service) registerComponentRoutes(register func(httpx.RouteSpec, http.HandlerFunc)) {
	route := func(method, suffix, permission, operation, summary string, request, response any, h http.HandlerFunc) {
		register(httpx.RouteSpec{Method: method, Pattern: componentBase + suffix,
			Permission: permission, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "deploy",
			OperationID: operation, Summary: summary, Request: request, Response: response,
			Idempotent: method == http.MethodPost && permission == perm.PermDeployComponentWrt}, h)
	}
	const read, write = perm.PermDeployTemplateRead, perm.PermDeployComponentWrt
	route("GET", "", read, "listDeployComponents", "查询组件模板列表", nil, ComponentList{}, s.handleListComponents)
	route("GET", "/{id}", read, "getDeployComponent", "查看组件步骤及旧内容", nil, ComponentRecord{}, s.handleGetComponent)
	route("GET", "/{id}/export", read, "exportDeployComponent", "导出组件文件", nil, ComponentArchive{}, s.handleExportComponent)
	route("POST", "", write, "createDeployComponent", "新建组件模板", ComponentInput{}, ComponentRecord{}, s.handleCreateComponent)
	route("POST", "/import", write, "importDeployComponent", "导入组件文件", ComponentArchive{}, ComponentRecord{}, s.handleImportComponent)
	route("PUT", "/{id}", write, "updateDeployComponent", "按修订更新组件", ComponentUpdate{}, ComponentRecord{}, s.handleUpdateComponent)
	route("DELETE", "/{id}", write, "deleteDeployComponent", "删除组件模板", nil, nil, s.handleDeleteComponent)
	route("POST", "/{id}/expand", perm.PermDeployTemplateWrite, "expandDeployComponent", "复制独立步骤到模板编辑器", ComponentVersion{}, ComponentExpansion{}, s.handleExpandComponent)
}

type componentScope struct {
	db       *sql.DB
	actor    httpx.Actor
	env, app string
}

func (s *Service) componentScope(w http.ResponseWriter, r *http.Request, role string) (componentScope, bool) {
	w.Header().Set("Cache-Control", "no-store")
	actor, ok := s.ProjectAuth(w, r, role)
	if !ok {
		return componentScope{}, false
	}
	env := r.PathValue("project")
	db, app, err := s.OpenEnvDB(r.Context(), env)
	if err != nil {
		httpx.InternalError(w, err)
		return componentScope{}, false
	}
	return componentScope{db: db, actor: actor, env: env, app: app}, true
}

func componentConflict(w http.ResponseWriter, field, msg string) {
	httpx.FailCode(w, http.StatusConflict, httpx.ErrCodeConflict, msg, map[string]any{"fields": []httpx.FieldError{{Field: field, Message: msg}}})
}

func componentFound(w http.ResponseWriter, err error) bool {
	if err == nil {
		return true
	}
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, 404, "组件不存在")
	} else {
		httpx.InternalError(w, err)
	}
	return false
}

func (s *Service) readComponent(w http.ResponseWriter, r *http.Request, role string) (ComponentRecord, bool) {
	scope, ok := s.componentScope(w, r, role)
	if !ok {
		return ComponentRecord{}, false
	}
	row, err := scope.find(r, scope.db, false)
	if !componentFound(w, err) {
		return ComponentRecord{}, false
	}
	c, err := s.projectComponent(r, row)
	if err != nil {
		httpx.InternalError(w, err)
		return ComponentRecord{}, false
	}
	return c, true
}

func (s *Service) handleGetComponent(w http.ResponseWriter, r *http.Request) {
	if c, ok := s.readComponent(w, r, "viewer"); ok {
		httpx.WriteJSON(w, 200, c)
	}
}

func (s *Service) handleExportComponent(w http.ResponseWriter, r *http.Request) {
	c, ok := s.readComponent(w, r, "viewer")
	if !ok {
		return
	}
	w.Header().Set("Content-Disposition", `attachment; filename="component.json"`)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	httpx.WriteJSON(w, 200, ComponentArchive{FormatVersion: 1, Component: c})
}

func (s *Service) handleListComponents(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.componentScope(w, r, "viewer")
	if !ok {
		return
	}
	pg, ok := httpx.ReadPageParams(w, r, 100, httpx.MaxPageSize)
	if !ok {
		return
	}
	usable := false
	if raw := r.URL.Query().Get("usableOnly"); raw != "" {
		v, err := strconv.ParseBool(raw)
		if err != nil {
			httpx.Fail(w, 400, "usableOnly 须为布尔值")
			return
		}
		usable = v
	}
	rows, err := scope.list(r, pg.Query)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer rows.Close()
	out := ComponentList{Items: []ComponentRecord{}, Page: pg.Page, PageSize: pg.PageSize}
	for rows.Next() {
		var row componentRow
		if err = rows.Scan(&row.family, &row.id, &row.raw); err != nil {
			httpx.InternalError(w, err)
			return
		}
		// Counting an unfiltered page does not need to parse off-page YAML.
		if !usable && (out.Total < pg.Offset() || len(out.Items) >= pg.PageSize) {
			out.Total++
			continue
		}
		c, err := s.projectComponent(r, row)
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		if usable && !c.Insertable {
			continue
		}
		if out.Total >= pg.Offset() && len(out.Items) < pg.PageSize {
			c.LegacySource = nil
			out.Items = append(out.Items, c)
		}
		out.Total++
	}
	if err = rows.Err(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, 200, out)
}

func componentRevision(w http.ResponseWriter, got, want int64) bool {
	if got < 1 {
		httpx.FailField(w, "revision", "请提供当前组件修订")
		return false
	}
	if got != want {
		componentConflict(w, "revision", "组件已变更，请刷新后重试")
		return false
	}
	return true
}

func (s *Service) handleExpandComponent(w http.ResponseWriter, r *http.Request) {
	c, ok := s.readComponent(w, r, "operator")
	if !ok {
		return
	}
	if !c.Insertable {
		componentConflict(w, "steps", c.DisabledReason)
		return
	}
	var v ComponentVersion
	if !httpx.DecodeLimit(w, r, &v, 4096) || !componentRevision(w, v.Revision, c.Revision) {
		return
	}
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok || !s.validateDeployment(w, r, actor.ID, c.Steps, nil, true) {
		return
	}
	// Allocate all keys before rewriting dependencies. Two insertions must
	// never bind the second copy to an identically named step in the first.
	origin := &ComponentOrigin{ID: c.ID, Name: c.Name, Code: c.Code, Revision: c.Revision}
	keys := make(map[string]string, len(c.Steps))
	for _, st := range c.Steps {
		keys[st.Key] = store.UID()
	}
	for i := range c.Steps {
		st := &c.Steps[i]
		st.Key = keys[st.Key]
		st.SourceComponent = origin
		for j, dep := range st.DependsOn {
			st.DependsOn[j] = keys[dep]
		}
	}
	httpx.WriteJSON(w, 200, ComponentExpansion{Steps: c.Steps})
}

func (s *Service) componentFields(r *http.Request, actor string, in *ComponentInput) ([]httpx.FieldError, error) {
	in.Name, in.Code, in.Category = strings.TrimSpace(in.Name), strings.TrimSpace(in.Code), strings.TrimSpace(in.Category)
	var fields httpx.FieldErrors
	for _, f := range []struct {
		key, label, text string
		max              int
		required         bool
	}{
		{"name", "组件名称", in.Name, 64, true}, {"code", "组件编码", in.Code, 64, true},
		{"category", "分组", in.Category, 64, false}, {"description", "描述", in.Description, 5000, false},
	} {
		if f.required && f.text == "" {
			fields.Add(f.key, f.label+"不能为空")
		} else if utf8.RuneCountInString(f.text) > f.max || strings.ContainsRune(f.text, 0) {
			fields.Add(f.key, fmt.Sprintf("%s最长 %d 字且不能含空字符", f.label, f.max))
		}
	}
	if len(in.Steps) == 0 {
		fields.Add("steps", "组件至少需要一个步骤")
	}
	issues, err := s.stepWriteFields(r, in.Steps, stepContext{component: true, actor: actor})
	if err != nil {
		return nil, err
	}
	extra, err := s.configWriteFields(r, actor, in.Steps, nil, true)
	return append(append(fields.List(), issues...), extra...), err
}

func (s *Service) handleCreateComponent(w http.ResponseWriter, r *http.Request) {
	s.saveComponent(w, r, "create")
}
func (s *Service) handleUpdateComponent(w http.ResponseWriter, r *http.Request) {
	s.saveComponent(w, r, "update")
}
func (s *Service) handleImportComponent(w http.ResponseWriter, r *http.Request) {
	s.saveComponent(w, r, "import")
}
