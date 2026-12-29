// Package envapi 是环境内业务接口的统一写法：检查权限、打开环境库、在一个事务里写数据和审计、
// 出错对应哪个响应、表格导入导出、接口说明。
package envapi

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/lib/pq"

	"hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/store"
)

// MaxBodyBytes 是一条业务记录请求体的上限。
const MaxBodyBytes = 64 << 10

// API 是一组环境接口共用的依赖。
type API struct {
	Routes      *httpx.RouteRegistry
	ProjectAuth httpx.ProjectAuth
	OpenEnvDB   func(context.Context, string) (*sql.DB, error)
	// Tag 是接口文档里的分组，也是审计记录的资源类型。
	Tag string
}

// Handle 在 /environments/{environment} 下注册一条接口。
func (a API) Handle(m *http.ServeMux, method, pattern, permission, summary string, h http.HandlerFunc, request, response any) {
	httpx.RegisterAPI(m, a.Routes, httpx.RouteSpec{
		Method: method, Pattern: "/environments/{environment}" + pattern, Permission: permission,
		Scope: httpx.ScopeEnvironment, Tag: a.Tag, Summary: summary,
		Request: request, NoRequestBody: method == http.MethodPost && request == nil, Response: response,
	}, h)
}

// Read 检查只读权限并打开环境库。
func (a API) Read(w http.ResponseWriter, r *http.Request) (Scope, bool) {
	return a.open(w, r, perm.LevelRead)
}

// Edit 检查写权限并打开环境库。
func (a API) Edit(w http.ResponseWriter, r *http.Request) (Scope, bool) {
	return a.open(w, r, perm.LevelOperate)
}

// Manage 检查环境管理员权限并打开环境库。
func (a API) Manage(w http.ResponseWriter, r *http.Request) (Scope, bool) {
	return a.open(w, r, perm.LevelManage)
}

func (a API) open(w http.ResponseWriter, r *http.Request, minimum perm.Level) (Scope, bool) {
	actor, ok := a.ProjectAuth(w, r, minimum)
	if !ok {
		return Scope{}, false
	}
	env := strings.TrimSpace(r.PathValue("environment"))
	db, err := a.OpenEnvDB(r.Context(), env)
	if err != nil {
		httpx.ReadError(w, r, err)
		return Scope{}, false
	}
	return Scope{Env: env, DB: db, Actor: actor, resource: a.Tag}, true
}

// Scope 是一次请求的范围：哪个环境、谁在操作。环境库的连接也能看到控制库的表，
// 所以业务数据和审计写在同一个事务里。
type Scope struct {
	Env      string
	DB       *sql.DB
	Actor    httpx.Actor
	resource string
}

// Blocked 是“现在不能做”的原因，带给页面判断用的编码。
type Blocked struct{ Gate, Code, Message string }

func (e Blocked) Error() string { return e.Message }

// Use 是还用着一条记录的一类东西。Text 是说法，里面的 %d 是数量。
type Use struct {
	N    int
	Text string
}

// InUse 在还有东西用着 name 时返回 Blocked，把它们都写明。
func InUse(gate, name string, uses ...Use) error {
	var parts []string
	for _, use := range uses {
		if use.N > 0 {
			parts = append(parts, fmt.Sprintf(use.Text, use.N))
		}
	}
	if len(parts) == 0 {
		return nil
	}
	return Blocked{Gate: gate, Code: "in_use", Message: "“" + name + "”还有" + strings.Join(parts, "、") + "，不能删除"}
}

// Write 在一个事务里执行 change 并提交。change 返回的错误对应到响应：字段错误 422，Blocked 409，
// 业务拒绝按它自己的状态码，sql.ErrNoRows 404（用 missing 做说明）。返回 false 时响应已经写好，数据没有变。
func (s Scope) Write(w http.ResponseWriter, r *http.Request, missing string, change func(*sql.Tx) error) bool {
	err := s.commit(r.Context(), change)
	if err != nil {
		Fail(w, err, missing)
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

// NamedResource 用于以 id、name 标识的环境资源。表名只取注册时指定的业务表。
type NamedResource struct {
	Table   string
	Action  string
	Missing string
}

// RecordEdit 是一次新增或整条修改。各资源自行检查业务约束和关联，再在同一事务里记审计。
type RecordEdit struct {
	Scope
	ID       string
	Creating bool
	Action   string
}

// 已有目标但没写入，不能当作目标不存在。只有写入未返回记录时才补查。
func (n NamedResource) writeError(ctx context.Context, tx *sql.Tx, id string, creating bool, err error) error {
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if !creating {
		var found int
		if err := tx.QueryRowContext(ctx, `SELECT 1 FROM `+pq.QuoteIdentifier(n.Table)+` WHERE id=$1`, id).Scan(&found); err != nil {
			return err
		}
	}
	return store.ErrWriteCount
}

// SaveNamed 读入当前方法的请求类型，提交成功后才返回写入结果。
func (a API) SaveNamed(w http.ResponseWriter, r *http.Request, n NamedResource, in, out any, save func(context.Context, *sql.Tx, RecordEdit) error) {
	scope, ok := a.Edit(w, r)
	if !ok || !httpx.DecodeLimit(w, r, in, MaxBodyBytes) {
		return
	}
	ctx, status := r.Context(), http.StatusOK
	e := RecordEdit{Scope: scope, ID: r.PathValue("id"), Action: n.Action + ".update", Creating: r.Method == http.MethodPost}
	if e.Creating {
		e.ID, e.Action, status = store.UID(), n.Action+".create", http.StatusCreated
	}
	if scope.Write(w, r, n.Missing, func(tx *sql.Tx) error {
		return n.writeError(ctx, tx, e.ID, e.Creating, save(ctx, tx, e))
	}) {
		httpx.WriteJSON(w, status, out)
	}
}

// DeleteCheck 先锁定记录，再检查引用。需要保留的额外审计字段写入 detail。
type DeleteCheck func(ctx context.Context, tx *sql.Tx, env, id string, detail map[string]any) error

// DeleteNamed 处理按编号删除的环境资源，按实际删除的记录写审计。
func (a API) DeleteNamed(n NamedResource, check DeleteCheck) http.HandlerFunc {
	query := `DELETE FROM ` + pq.QuoteIdentifier(n.Table) + ` WHERE id=$1 RETURNING name`
	return func(w http.ResponseWriter, r *http.Request) {
		scope, ok := a.Edit(w, r)
		if !ok {
			return
		}
		ctx, id := r.Context(), r.PathValue("id")
		if scope.Write(w, r, n.Missing, func(tx *sql.Tx) error {
			detail := map[string]any{}
			if check != nil {
				if err := check(ctx, tx, scope.Env, id, detail); err != nil {
					return err
				}
			}
			var name string
			if err := tx.QueryRowContext(ctx, query, id).Scan(&name); err != nil {
				return n.writeError(ctx, tx, id, false, err)
			}
			detail["name"] = name
			return scope.Audit(ctx, tx, n.Action+".delete", id, detail)
		}) {
			httpx.WriteJSON(w, http.StatusOK, map[string]string{"deleted": id})
		}
	}
}

// Fail 把读写时的错误对应到响应，规则和 Write 一样。
func Fail(w http.ResponseWriter, err error, missing string) {
	if fields, ok := httpx.AsFieldErrors(err); ok {
		httpx.FailFields(w, fields.List())
		return
	}
	var blocked Blocked
	switch {
	case errors.As(err, &blocked):
		httpx.FailGate(w, http.StatusConflict, blocked.Message, []httpx.GateViolation{{Gate: blocked.Gate, Code: blocked.Code, Message: blocked.Message}})
	case errors.Is(err, sql.ErrNoRows):
		httpx.Fail(w, http.StatusNotFound, missing)
	default:
		httpx.StoreError(w, err)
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
		Action: action, ResourceType: s.resource, ResourceID: id, Outcome: "success", Detail: detail,
	}
}
