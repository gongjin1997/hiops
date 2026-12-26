package catalog

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"time"

	"hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/openapi"
	"hiops/internal/sheet"
)

// MaxBodyBytes 是一条资产定义（模型、拓扑、进程、分组、区域规则）请求体的上限。
const MaxBodyBytes = 64 << 10

// API 是资产各业务接口共用的依赖。
type API struct {
	Routes      *httpx.RouteRegistry
	ProjectAuth func(http.ResponseWriter, *http.Request, string) (httpx.Actor, bool)
	OpenEnvDB   func(context.Context, string) (*sql.DB, string, error)
}

// Handle 在 /environments/{project} 下注册一条资产接口。
func (a API) Handle(m *http.ServeMux, method, pattern, permission, summary string, h http.HandlerFunc, request, response any) {
	httpx.RegisterAPI(m, a.Routes, httpx.RouteSpec{
		Method: method, Pattern: "/environments/{project}" + pattern, Permission: permission,
		Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "cmdb", Summary: summary,
		Request: request, Response: response,
	}, h)
}

// Read 检查只读权限并打开环境库。
func (a API) Read(w http.ResponseWriter, r *http.Request) (Scope, bool) {
	return a.open(w, r, "viewer")
}

// Edit 检查写权限并打开环境库。
func (a API) Edit(w http.ResponseWriter, r *http.Request) (Scope, bool) {
	return a.open(w, r, "operator")
}

func (a API) open(w http.ResponseWriter, r *http.Request, role string) (Scope, bool) {
	actor, ok := a.ProjectAuth(w, r, role)
	if !ok {
		return Scope{}, false
	}
	env := strings.TrimSpace(r.PathValue("project"))
	db, app, err := a.OpenEnvDB(r.Context(), env)
	if err != nil {
		httpx.InternalError(w, err)
		return Scope{}, false
	}
	return Scope{Env: env, App: app, DB: db, Actor: actor}, true
}

// Scope 是一次请求的范围：哪个环境、哪个应用、谁在操作。环境库的连接也能看到控制库的表，
// 所以业务数据和审计写在同一个事务里。
type Scope struct {
	Env, App string
	DB       *sql.DB
	Actor    httpx.Actor
}

// Blocked 是“现在不能做”的原因，带给页面判断用的编码。
type Blocked struct{ Gate, Code, Message string }

func (e Blocked) Error() string { return e.Message }

// Write 在一个事务里执行 change 并提交。change 返回的错误对应到响应：
// 字段错误 422，Blocked 409，业务拒绝按它自己的状态码、没写时 422，sql.ErrNoRows 404（用 missing 做说明）。
// 返回 false 时响应已经写好，数据没有变。
func (s Scope) Write(w http.ResponseWriter, r *http.Request, missing string, change func(*sql.Tx) error) bool {
	err := s.commit(r.Context(), change)
	if err != nil {
		s.fail(w, err, missing)
	}
	return err == nil
}

func (s Scope) commit(ctx context.Context, change func(*sql.Tx) error) error {
	// 用读已提交：等到别人的锁之后，下一条语句要能看见对方刚提交的内容。
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = change(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// Import 读一份表格，在同一事务里写入。没带预览凭据时只预览：照样执行一遍，再回滚。
// action 是审计动作；prepare 在事务里做好准备，返回本次导入的写入方式。
func (s Scope) Import(w http.ResponseWriter, r *http.Request, table sheet.Table, action string, prepare func(*sql.Tx, []sheet.Row) (sheet.Writer, error)) {
	upload, ok := table.Receive(w, r)
	if !ok {
		return
	}
	var result sheet.SheetImportResult
	err := s.commit(r.Context(), func(tx *sql.Tx) error {
		writer, err := prepare(tx, upload.Rows)
		if err != nil {
			return err
		}
		if result, err = upload.Run(r.Context(), tx, writer, reason); err != nil {
			return err
		}
		return s.Audit(r.Context(), tx, action, s.Env, map[string]any{"created": result.Created, "updated": result.Updated})
	})
	if err != nil && !errors.Is(err, sheet.ErrPreview) {
		s.fail(w, err, "记录不存在")
		return
	}
	httpx.WriteJSON(w, http.StatusOK, result)
}

// reason 是业务拒绝的原因。不认识的错误不外传，返回 false。
func reason(err error) (string, bool) {
	var blocked Blocked
	var refused *httpx.ReleaseError
	switch {
	case errors.As(err, &blocked):
		return blocked.Message, true
	case errors.As(err, &refused) && refused.Status < http.StatusInternalServerError:
		return refused.Message, true
	}
	return BusinessErrorMessage(err)
}

// Exports 注册一类记录的导出、模板和导入。
func (a API) Exports(m *http.ServeMux, c SheetRoutes) {
	a.Handle(m, http.MethodPost, c.Path+"/export", c.Read, "导出"+c.Label+"表格", c.Export, sheet.SheetExportRequest{}, nil)
	a.Handle(m, http.MethodGet, c.Path+"/import-template", c.Read, "下载"+c.Label+"导入模板", c.Template, nil, nil)
	httpx.RegisterAPI(m, a.Routes, httpx.RouteSpec{
		Method: http.MethodPost, Pattern: "/environments/{project}" + c.Path + "/import", Permission: c.Write,
		Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "cmdb", Summary: "预览或写入" + c.Label + "导入表格",
		Request: sheet.SheetImportRequest{}, RequestMediaType: "multipart/form-data", Response: sheet.SheetImportResult{},
	}, c.Import)
}

// SheetRoutes 是一类记录的导入导出接口。
type SheetRoutes struct {
	Path, Label, Read, Write string
	Export, Template, Import http.HandlerFunc
}

func (s Scope) fail(w http.ResponseWriter, err error, missing string) {
	if fields, ok := httpx.AsFieldErrors(err); ok {
		httpx.FailFields(w, fields.List())
		return
	}
	var blocked Blocked
	var refused rejected
	switch {
	case errors.As(err, &blocked):
		httpx.FailGate(w, http.StatusConflict, blocked.Message, []httpx.GateViolation{{Gate: blocked.Gate, Code: blocked.Code, Message: blocked.Message}})
	case errors.As(err, &refused):
		status := refused.status
		if status < 400 {
			status = http.StatusUnprocessableEntity
		}
		httpx.Fail(w, status, refused.message)
	case errors.Is(err, sql.ErrNoRows):
		httpx.Fail(w, http.StatusNotFound, missing)
	default:
		InventoryError(w, err)
	}
}

// Audit 把一次成功的改动记进同一个事务。
func (s Scope) Audit(ctx context.Context, tx *sql.Tx, action, id string, detail map[string]any) error {
	return audit.RecordEnv(ctx, tx, s.AuditEvent(action, id, detail))
}

// AuditEvent 让批量写入和单条写入使用相同的审计身份和环境。
func (s Scope) AuditEvent(action, id string, detail map[string]any) audit.Event {
	return audit.Event{
		ProjectID: s.Env, ActorType: s.Actor.SubjectType, ActorID: s.Actor.ID, ActorName: cmp.Or(s.Actor.Name, s.Actor.Username),
		Action: action, ResourceType: "cmdb", ResourceID: id, Outcome: "success", Detail: detail,
	}
}

// Stamp 是写进一条资产定义的归属和更新信息。
func (s Scope) Stamp(id string) Meta {
	return Meta{ID: id, AppID: s.App, UpdatedBy: s.Actor.ID, UpdatedAt: time.Now().UTC().Format(time.RFC3339)}
}

// Meta 是每条资产定义都有的归属和更新信息。
type Meta struct {
	ID        string `json:"id" label:"记录编号"`
	AppID     string `json:"appid" label:"所属应用编号"`
	UpdatedBy string `json:"updatedBy" label:"更新人编号"`
	UpdatedAt string `json:"updatedAt" label:"更新时间"`
}

// Owned 是“这条记录没有写明属于别的应用或环境”的条件。归属有五种旧写法，任何一种
// 写了别人的，都不能改。旧记录可能一个都没写，留在自己的库里，允许改。
// payload 是列表达式，app、env 是占位符，比如 "$2"。
func Owned(payload, app, env string) string {
	agree := func(key, value string) string {
		return "COALESCE(" + payload + "->'" + key + `','null') IN ('null','""',to_jsonb(` + value + `::text))`
	}
	return strings.Join([]string{
		agree("appid", app), agree("appId", app),
		agree("envId", env), agree("environmentId", env), agree("projectId", env),
	}, " AND ")
}

// Visible 是“当前应用看得到这条记录”的条件：自己的、没写归属的。
func Visible(payload, app string) string {
	return "COALESCE(NULLIF(" + payload + "->>'appid',''),NULLIF(" + payload + "->>'appId',''),'') IN (''," + app + ")"
}

// Contract 登记一组接口的请求和响应结构。
type Contract struct {
	Name    string
	Schemas map[string]any
	Ops     map[string]openapi.OperationOverride
	types   *openapi.Reflector
}

// NewContract 按 Go 类型生成结构。请求和响应都不接受没写明的字段。
func NewContract(name string, models ...any) Contract {
	c := Contract{Name: name, Schemas: map[string]any{}, Ops: map[string]openapi.OperationOverride{}}
	c.types = openapi.NewReflector(c.Schemas)
	for _, model := range models {
		c.types.Schema(model)
	}
	return c
}

// Schema 返回一个结构和它的字段表，用来补充反射拿不到的约束。
func (c Contract) Schema(name string) (schema, properties map[string]any) {
	schema = c.Schemas[name].(map[string]any)
	return schema, schema["properties"].(map[string]any)
}

// Sheets 补全一类记录导入导出接口的说明，接口由 API.Exports 注册。
func (c Contract) Sheets(path, label string) {
	base := "/environments/{project}" + path
	file := []string{sheet.MediaType}
	c.Ops["POST "+base+"/export"] = openapi.OperationOverride{SuccessStatus: "200", RequestBodyOptional: true, SuccessMediaTypes: file,
		Description: "把" + label + "导出成 xlsx。传 ids 时只导出这些，省略时导出全部。导出的文件改完可以直接再导入；灰色表头的列只供查看。"}
	c.Ops["GET "+base+"/import-template"] = openapi.OperationOverride{SuccessMediaTypes: file,
		Description: "下载" + label + "的空表：带表头、下拉和填写说明，可选值取自当前环境。"}
	c.Ops["POST "+base+"/import"] = openapi.OperationOverride{SuccessStatus: "200",
		Description: "导入" + label + "。不带 previewId 时只预览：逐行检查，返回会新增、修改哪些和要改的地方，数据不变。没有出错的行时返回 previewId，带上它和同一份文件再请求一次才写入。" +
			"有一行出错整份都不写入；预览之后数据有变化返回 409。有编号的按编号认记录，没有的按名称认；空着的格子不改，填减号是清空。"}
}

// Register 交给接口文档。
func (c Contract) Register() {
	openapi.RegisterFragment(openapi.Fragment{Name: c.Name, Schemas: c.Schemas, Reflected: c.types, Operations: c.Ops})
}

// FirstText 按顺序取第一个非空的字符串字段，用来兼容旧字段名。
func FirstText(doc map[string]any, keys ...string) string {
	for _, key := range keys {
		if text, _ := doc[key].(string); strings.TrimSpace(text) != "" {
			return strings.TrimSpace(text)
		}
	}
	return ""
}
