package api

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/openapi"
	"hiops/internal/store"
)

const componentBase = "/environments/{environment}/deploy/components"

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
}

// ComponentRecord is one stored component.
type ComponentRecord struct {
	ID string `json:"id" label:"组件编号" required:"true"`
	ComponentInput
	Revision  int64  `json:"revision" label:"组件修订" required:"true"`
	StepCount int    `json:"stepCount" label:"步骤数量" required:"true"`
	UpdatedBy string `json:"updatedBy" label:"更新人"`
	UpdatedAt string `json:"updatedAt" label:"更新时间"`
}

type ComponentList struct {
	Items    []ComponentRecord `json:"items" label:"组件列表" required:"true"`
	Total    int               `json:"total" label:"总数" required:"true"`
	Page     int               `json:"page" label:"页码" required:"true"`
	PageSize int               `json:"pageSize" label:"每页条数" required:"true"`
}

// exportFormat is written into exported template and component files, and
// checked when one is imported.
const exportFormat = 1

const wrongExportFile = "请选择从本系统导出的文件"

type ComponentArchive struct {
	FormatVersion int            `json:"formatVersion" label:"导出格式版本" required:"true" minimum:"1"`
	Component     ComponentInput `json:"component" label:"组件内容" required:"true"`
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
			{"name": "usableOnly", "in": "query", "description": "只列没有停用的组件", "schema": map[string]any{"type": "boolean"}},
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
			Permission: permission, Scope: httpx.ScopeEnvironment, Tag: "deploy",
			OperationID: operation, Summary: summary, Request: request, Response: response,
			Idempotent: method == http.MethodPost && permission == perm.PermDeployComponentWrt}, h)
	}
	const read, write = perm.PermDeployTemplateRead, perm.PermDeployComponentWrt
	route("GET", "", read, "listDeployComponents", "查询组件模板列表", nil, ComponentList{}, s.handleListComponents)
	route("GET", "/{id}", read, "getDeployComponent", "查看组件", nil, ComponentRecord{}, s.handleGetComponent)
	route("GET", "/{id}/export", read, "exportDeployComponent", "导出组件文件", nil, ComponentArchive{}, s.handleExportComponent)
	route("POST", "", write, "createDeployComponent", "新建组件模板", ComponentInput{}, ComponentRecord{}, s.saveComponent("create"))
	route("POST", "/import", write, "importDeployComponent", "导入组件文件", ComponentArchive{}, ComponentRecord{}, s.saveComponent("import"))
	route("PUT", "/{id}", write, "updateDeployComponent", "按修订更新组件", ComponentUpdate{}, ComponentRecord{}, s.saveComponent("update"))
	route("DELETE", "/{id}", write, "deleteDeployComponent", "删除组件模板", nil, nil, s.handleDeleteComponent)
	route("POST", "/{id}/expand", perm.PermDeployTemplateWrite, "expandDeployComponent", "复制独立步骤到模板编辑器", ComponentVersion{}, ComponentExpansion{}, s.handleExpandComponent)
}

func componentConflict(w http.ResponseWriter, field, msg string) {
	httpx.FailCode(w, http.StatusConflict, httpx.ErrCodeConflict, msg, map[string]any{"fields": []httpx.FieldError{{Field: field, Message: msg}}})
}

func componentFound(w http.ResponseWriter, r *http.Request, err error) bool {
	if err == nil {
		return true
	}
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, 404, "组件不存在")
	} else {
		httpx.ReadError(w, r, err)
	}
	return false
}

const componentColumns = `id,name,code,category,description,disabled,revision,steps,updated_by,updated_at`

func scanComponent(row rowScanner) (ComponentRecord, error) {
	var c ComponentRecord
	var steps []byte
	var updated time.Time
	err := row.Scan(&c.ID, &c.Name, &c.Code, &c.Category, &c.Description, &c.Disabled, &c.Revision, &steps, &c.UpdatedBy, &updated)
	if err != nil {
		return ComponentRecord{}, err
	}
	if c.Steps, err = decodeSteps(steps); err != nil {
		return ComponentRecord{}, fmt.Errorf("读取组件 %s 的步骤: %w", c.ID, err)
	}
	c.UpdatedAt, c.StepCount = wireTime(updated), len(c.Steps)
	return c, nil
}

func readComponent(ctx context.Context, q reader, id string) (ComponentRecord, error) {
	return scanComponent(q.QueryRowContext(ctx, `SELECT `+componentColumns+` FROM deploy_components WHERE id=$1 AND deleted_at IS NULL`, id))
}

// component reads the component named in the path.
func (s *Service) component(w http.ResponseWriter, r *http.Request, level perm.Level) (envScope, ComponentRecord, bool) {
	scope, ok := s.open(w, r, level)
	if !ok {
		return scope, ComponentRecord{}, false
	}
	c, err := readComponent(r.Context(), scope.db, r.PathValue("id"))
	return scope, c, componentFound(w, r, err)
}

func (s *Service) handleGetComponent(w http.ResponseWriter, r *http.Request) {
	if _, c, ok := s.component(w, r, perm.LevelRead); ok {
		httpx.WriteJSON(w, 200, c)
	}
}

func (s *Service) handleExportComponent(w http.ResponseWriter, r *http.Request) {
	_, c, ok := s.component(w, r, perm.LevelRead)
	if !ok {
		return
	}
	w.Header().Set("Content-Disposition", `attachment; filename="component.json"`)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	httpx.WriteJSON(w, 200, ComponentArchive{FormatVersion: exportFormat, Component: c.ComponentInput})
}

func (s *Service) handleListComponents(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.open(w, r, perm.LevelRead)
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
	tx, err := scope.snapshot(r.Context())
	if err != nil {
		httpx.ReadError(w, r, err)
		return
	}
	defer tx.Rollback()
	const match = ` FROM deploy_components WHERE deleted_at IS NULL AND NOT (disabled AND $2)
 AND ($1='' OR strpos(lower(name),lower($1))>0 OR strpos(lower(code),lower($1))>0) `
	out := ComponentList{Items: []ComponentRecord{}, Page: pg.Page, PageSize: pg.PageSize}
	if err := tx.QueryRowContext(r.Context(), `SELECT count(*)`+match, pg.Query, usable).Scan(&out.Total); err != nil {
		httpx.ReadError(w, r, err)
		return
	}
	rows, err := tx.QueryContext(r.Context(), `SELECT `+componentColumns+match+`ORDER BY seq DESC LIMIT $3 OFFSET $4`, pg.Query, usable, pg.PageSize, pg.Offset())
	if err != nil {
		httpx.ReadError(w, r, err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		c, err := scanComponent(rows)
		if err != nil {
			httpx.ReadError(w, r, err)
			return
		}
		out.Items = append(out.Items, c)
	}
	if err = rows.Err(); err != nil {
		httpx.ReadError(w, r, err)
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
	scope, c, ok := s.component(w, r, perm.LevelOperate)
	if !ok {
		return
	}
	if c.Disabled {
		componentConflict(w, "steps", "组件已停用")
		return
	}
	var v ComponentVersion
	if !httpx.DecodeLimit(w, r, &v, 4096) || !componentRevision(w, v.Revision, c.Revision) {
		return
	}
	if !s.validateDeployment(w, r, scope.actor.ID, c.Steps, nil, true) {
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

// saveComponent returns the handler for one way of writing a component.
func (s *Service) saveComponent(op string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		scope, ok := s.open(w, r, perm.LevelOperate)
		if !ok {
			return
		}
		var in ComponentUpdate
		if op == "import" {
			var file ComponentArchive
			if !readBody(w, r, &file, false) {
				return
			}
			if file.FormatVersion != exportFormat {
				httpx.FailField(w, "formatVersion", wrongExportFile)
				return
			}
			in.ComponentInput = file.Component
		} else if !readBody(w, r, &in, false) {
			return
		}
		issues, err := s.componentFields(r, scope.actor.ID, &in.ComponentInput)
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		tx := scope.begin(w, r, perm.PermDeployComponentWrt, nil)
		if tx == nil {
			return
		}
		defer tx.Rollback()
		id, revision, status := store.UID(), int64(1), http.StatusCreated
		if op == "update" {
			id, status = r.PathValue("id"), http.StatusOK
			old, err := readComponent(r.Context(), tx, id)
			if !componentFound(w, r, err) || !componentRevision(w, in.Revision, old.Revision) {
				return
			}
			revision = old.Revision + 1
		}
		if len(issues) > 0 {
			httpx.FailFields(w, issues)
			return
		}
		if !scope.checkRepositoryFiles(w, r, tx, in.Steps) || !componentUnique(w, r, tx, id, in.ComponentInput) {
			return
		}
		steps, err := encodeSteps(in.Steps)
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		saved, err := scanComponent(tx.QueryRowContext(r.Context(), `INSERT INTO deploy_components(id,name,code,category,description,disabled,revision,steps,updated_by,updated_at)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,now())
 ON CONFLICT (id) DO UPDATE SET name=excluded.name,code=excluded.code,category=excluded.category,description=excluded.description,disabled=excluded.disabled,
  revision=excluded.revision,steps=excluded.steps,updated_by=excluded.updated_by,updated_at=excluded.updated_at
 RETURNING `+componentColumns, id, in.Name, in.Code, in.Category, in.Description, in.Disabled, revision, string(steps), scope.actor.ID))
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		if scope.commit(w, r, tx, "deploy.component."+op, saved.ID, map[string]any{"revision": saved.Revision}) {
			httpx.WriteJSON(w, status, saved)
		}
	}
}

func componentUnique(w http.ResponseWriter, r *http.Request, tx *sql.Tx, id string, in ComponentInput) bool {
	var code, name bool
	err := tx.QueryRowContext(r.Context(), `SELECT coalesce(bool_or(code=$2),false),coalesce(bool_or(name=$3),false)
 FROM deploy_components WHERE deleted_at IS NULL AND id<>$1`, id, in.Code, in.Name).Scan(&code, &name)
	switch {
	case err != nil:
		httpx.InternalError(w, err)
	case code:
		componentConflict(w, "code", "当前环境已存在相同组件编码")
	case name:
		componentConflict(w, "name", "当前环境已存在同名组件")
	default:
		return true
	}
	return false
}

// handleDeleteComponent hides the component from lists and pickers (D61). The
// row stays with who removed it and when; saved templates are not affected.
func (s *Service) handleDeleteComponent(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.open(w, r, perm.LevelOperate)
	if !ok {
		return
	}
	var version int64
	if raw := strings.TrimSpace(r.URL.Query().Get("revision")); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n < 1 {
			httpx.FailField(w, "revision", "组件修订须为正整数")
			return
		}
		version = n
	}
	tx := scope.begin(w, r, perm.PermDeployComponentWrt, nil)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	c, err := readComponent(r.Context(), tx, r.PathValue("id"))
	if !componentFound(w, r, err) || version != 0 && !componentRevision(w, version, c.Revision) {
		return
	}
	if _, err := (exactWriter{tx}).ExecContext(r.Context(), `UPDATE deploy_components SET deleted_by=$2,deleted_at=now() WHERE id=$1`, c.ID, scope.actor.ID); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if scope.commit(w, r, tx, "deploy.component.delete", c.ID, map[string]any{"revision": c.Revision}) {
		httpx.WriteJSON(w, 200, map[string]bool{"deleted": true})
	}
}
