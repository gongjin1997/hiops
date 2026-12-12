package iam

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/lib/pq"
	auditpkg "hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/store"
)

//go:embed access_policies.sql
var accessPoliciesSchema string

type policyRequest struct {
	ctx        context.Context
	tx         *sql.Tx
	env, actor string
	in         portalInput
	r          *http.Request
}
type policyOperation struct {
	method, route string
	write         bool
	run           func(policyRequest) (portalInput, error)
}

func policyRoutes() []policyOperation {
	return []policyOperation{
		{"GET", "rolesmanager", false, policyRequest.roles}, {"POST", "rolesmanager", true, policyRequest.role}, {"PUT", "rolesmanager", true, policyRequest.role}, {"DELETE", "rolesmanager", true, policyRequest.role},
		{"GET", "permmanager", false, policyRequest.permissions}, {"POST", "permmanager", true, policyRequest.permission}, {"PUT", "permmanager", true, policyRequest.permission}, {"DELETE", "permmanager", true, policyRequest.permission},
		{"GET", "userrolemanager", false, policyRequest.members}, {"POST", "userrolemanager/searchone", false, policyRequest.members}, {"POST", "userrolemanager", true, policyRequest.member}, {"PUT", "userrolemanager", true, policyRequest.member}, {"DELETE", "userrolemanager", true, policyRequest.member},
		{"POST", "rolepermmanager/searchByRole", false, policyRequest.rolePermissions}, {"POST", "rolepermmanager/updatePermListForRole", true, policyRequest.replaceRolePermissions},
		{"POST", "authManager/query", false, policyRequest.rulesView}, {"POST", "authManager/add", true, policyRequest.changeRule}, {"POST", "authManager/edit", true, policyRequest.changeRule}, {"DELETE", "authManager/delete", true, policyRequest.removeRules}, {"DELETE", "authManager/deleteApi", true, policyRequest.removeAPI}, {"POST", "authManager/findAuthConditions", false, policyRequest.conditions},
		{"GET", "projectAuth", false, policyRequest.bindings}, {"POST", "projectAuth", true, policyRequest.binding}, {"PUT", "projectAuth", true, policyRequest.binding}, {"DELETE", "projectAuth", true, policyRequest.binding}, {"POST", "projectAuth/save", true, policyRequest.binding}, {"DELETE", "projectAuth/{id}", true, policyRequest.binding},
	}
}

// The native settings URL pins an explicit environment even when another tab changes
// the session selection. The published business URL uses the selected environment.
func (s *Service) RegisterAccessPolicies(m *http.ServeMux, native bool) {
	for _, op := range policyRoutes() {
		handler := func(w http.ResponseWriter, r *http.Request) {
			a, ok := s.Actor(w, r)
			if !ok {
				return
			}
			env := r.PathValue("env")
			if !native {
				env = s.LegacyProject()
			}
			in := portalInput{}
			if r.Method != "GET" && r.Method != "HEAD" && r.PathValue("id") == "" {
				in, ok = readPortalInput(w, r)
				if !ok {
					return
				}
			}
			opts := &sql.TxOptions{ReadOnly: !op.write}
			if !op.write {
				opts.Isolation = sql.LevelRepeatableRead
			}
			tx, err := s.DB.BeginTx(r.Context(), opts)
			if err != nil {
				httpx.InternalError(w, err)
				return
			}
			defer tx.Rollback()
			admin := a.IsAdmin
			if op.write {
				_, admin, err = LockLocalSession(r, tx, a.ID, false)
				if err == nil {
					err = store.LockReleaseProject(r.Context(), tx, env)
				}
			}
			var allowed bool
			if err == nil {
				err = tx.QueryRowContext(r.Context(), store.EnvironmentAdministrationQuery, env, a.ID, admin).Scan(&allowed)
			}
			if err != nil {
				httpx.ChangeHTTP(w, err)
				return
			}
			if !allowed {
				httpx.Fail(w, 403, "需要该环境的管理权限")
				return
			}
			req := policyRequest{r.Context(), tx, env, a.ID, in, r}
			out, err := op.run(req)
			if err == nil && op.write {
				err = auditpkg.Record(r.Context(), tx, env, a.ID, "system.policy."+op.method, op.route+" "+portalText(out, "id"))
			}
			if err == nil {
				err = tx.Commit()
			}
			portalBusinessResponse(w, out, policyBusinessError(err))
		}
		if native {
			platformPerm := perm.PermSystemEnvironmentRead
			if op.write {
				platformPerm = perm.PermSystemEnvironmentWrite
			}
			s.registerDeclared(m, httpx.RouteSpec{
				Method:             op.method,
				Pattern:            "/system/environments/{env}/policies/" + op.route,
				Permission:         perm.PermEnvPolicyWrite,
				PlatformPermission: platformPerm,
				Scope:              httpx.ScopeEnvironment,
				EnvParam:           "env",
			}, handler)
		} else {
			m.HandleFunc(op.method+" "+s.OriginalSystemPrefix+"/"+op.route, handler)
		}
	}
}
func policyBusinessError(err error) error {
	var pg *pq.Error
	if errors.As(err, &pg) {
		switch pg.Code {
		case "23505":
			return PolicyError("编码、名称或授权关系已存在")
		case "23503":
			return PolicyError("引用的记录不存在或仍在使用")
		case "22001", "22P02", "22003":
			return PolicyError("字段格式或长度不符合要求")
		}
	}
	return err
}
func PolicyError(message string) error        { return &httpx.ReleaseError{Status: 422, Message: message} }
func (p policyRequest) str(key string) string { return strings.TrimSpace(portalText(p.in, key)) }
func (p policyRequest) number(keys ...string) (int64, error) {
	for _, key := range keys {
		if val := p.str(key); val != "" {
			n, err := strconv.ParseInt(val, 10, 64)
			if err != nil || n <= 0 {
				return 0, PolicyError("编号无效")
			}
			return n, nil
		}
	}
	return 0, PolicyError("缺少编号")
}
func (p policyRequest) body() json.RawMessage { b, _ := json.Marshal(p.in); return b }
func (p policyRequest) page(query string, args ...any) (portalInput, error) {
	page, size, err := portalPaging(p.r)
	if err != nil {
		return nil, err
	}
	var total int64
	if err = p.tx.QueryRowContext(p.ctx, "SELECT count(*) FROM ("+query+") listed", args...).Scan(&total); err != nil {
		return nil, err
	}
	pos := len(args) + 1
	rows, err := store.ProjectRows(p.ctx, p.tx, query+" LIMIT $"+strconv.Itoa(pos)+" OFFSET $"+strconv.Itoa(pos+1), append(args, size, (page-1)*size)...)
	return portalInput{"status": "0000", "list": rows, "total": total, "pageNum": page, "pageSize": size}, err
}
func (p policyRequest) record(query string, args ...any) (portalInput, error) {
	rows, err := store.ProjectRows(p.ctx, p.tx, query, args...)
	if err != nil {
		return nil, err
	}
	if len(rows) != 1 {
		return nil, sql.ErrNoRows
	}
	return portalInput{"status": "0000", "result": 1, "data": rows[0]}, nil
}
func (p policyRequest) applied(res sql.Result, err error, id int64) (portalInput, error) {
	if err != nil {
		return nil, err
	}
	n, err := res.RowsAffected()
	if n == 0 && err == nil {
		return nil, sql.ErrNoRows
	}
	return portalInput{"status": "0000", "result": n, "id": id}, err
}

var accessCode = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,31}$`)

func validateAccessLabel(code, name string) error {
	if !accessCode.MatchString(code) || name == "" || utf8.RuneCountInString(name) > 32 {
		return PolicyError("编码或名称无效")
	}
	switch strings.ToLower(code) {
	case "admin", "default", "administrator", "operator", "viewer", "common.default.search", "common.admin.operate":
		return PolicyError("该编码由系统管理")
	}
	return nil
}

const roleFields = `id AS "roleId",id::text AS key,code AS "roleCode",name AS "roleName",enabled,description,0 AS "isDefault",creator AS "createdBy",updater AS "lastUpdatedBy",created AS "createdDate",updated AS "lastUpdatedDate"`

func (p policyRequest) roles() (portalInput, error) {
	q := p.r.URL.Query()
	return p.page("SELECT "+roleFields+` FROM iam_policy_roles WHERE env=$1 AND ($2='' OR strpos(lower(code),lower($2))>0) AND ($3='' OR strpos(lower(name||' '||code),lower($3))>0) AND ($4='' OR strpos(lower(name),lower($4))>0) ORDER BY id DESC`, p.env, q.Get("roleCode"), q.Get("keyword"), q.Get("roleName"))
}
func (p policyRequest) role() (portalInput, error) {
	id, err := p.number("roleId", "id")
	method := p.r.Method
	if method == "DELETE" {
		if err != nil {
			return nil, err
		}
		res, e := p.tx.ExecContext(p.ctx, "DELETE FROM iam_policy_roles WHERE env=$1 AND id=$2", p.env, id)
		return p.applied(res, e, id)
	}
	if def := p.str("isDefault"); (def != "" && def != "0" && def != "false") || p.str("iamRole") != "" {
		return nil, PolicyError("请在系统管理中明确授予成员权限")
	}
	code, name := p.str("roleCode"), p.str("roleName")
	if method == "POST" {
		if err = validateAccessLabel(code, name); err != nil {
			return nil, err
		}
		err = p.tx.QueryRowContext(p.ctx, `INSERT INTO iam_policy_roles(env,code,name,description,enabled,creator,updater)
 VALUES($1,$2,$3,coalesce($4::jsonb->>'description',''),coalesce(($4::jsonb->>'enabled')::boolean,true),$5,$5) RETURNING id`, p.env, code, name, p.body(), p.actor).Scan(&id)
	} else if err == nil {
		if _, ok := p.in["roleName"]; ok && (name == "" || utf8.RuneCountInString(name) > 32) {
			return nil, PolicyError("权限组名称无效")
		}
		err = p.tx.QueryRowContext(p.ctx, `UPDATE iam_policy_roles SET name=coalesce($3::jsonb->>'roleName',name),description=coalesce($3::jsonb->>'description',description),
 enabled=coalesce(($3::jsonb->>'enabled')::boolean,enabled),updater=$4,updated=now() WHERE env=$1 AND id=$2 AND ($5='' OR code=$5) RETURNING id`, p.env, id, p.body(), p.actor, code).Scan(&id)
	}
	if err != nil {
		return nil, err
	}
	out, err := p.record("SELECT "+roleFields+" FROM iam_policy_roles WHERE env=$1 AND id=$2", p.env, id)
	if err == nil {
		out["id"] = id
	}
	return out, err
}

const permFields = `id AS "permId",code AS "permCode",name AS "permName",url AS "permUrl",kind AS "permType",controlled AS "isNeedPermControl",description,creator AS "createdBy",updater AS "lastUpdatedBy",created AS "createdDate",updated AS "lastUpdatedDate"`

func (p policyRequest) permissions() (portalInput, error) {
	q := p.r.URL.Query()
	return p.page("SELECT "+permFields+` FROM iam_policy_permissions WHERE env=$1 AND ($2='' OR code=$2) AND ($3='' OR strpos(lower(name||' '||code),lower($3))>0) ORDER BY id`, p.env, q.Get("permCode"), q.Get("keyword"))
}
func (p policyRequest) permission() (portalInput, error) {
	id, err := p.number("permId", "id")
	method := p.r.Method
	if method == "DELETE" {
		if err != nil {
			return nil, err
		}
		res, e := p.tx.ExecContext(p.ctx, "DELETE FROM iam_policy_permissions WHERE env=$1 AND id=$2", p.env, id)
		return p.applied(res, e, id)
	}
	if method == "PUT" && err != nil {
		return nil, err
	}
	code, name := p.str("permCode"), p.str("permName")
	if method == "PUT" {
		var oldCode, oldName string
		if err = p.tx.QueryRowContext(p.ctx, "SELECT code,name FROM iam_policy_permissions WHERE env=$1 AND id=$2", p.env, id).Scan(&oldCode, &oldName); err != nil {
			return nil, err
		}
		if _, specified := p.in["permCode"]; !specified {
			code = oldCode
		}
		if _, specified := p.in["permName"]; !specified {
			name = oldName
		}
	}
	if err = validateAccessLabel(code, name); err != nil {
		return nil, err
	}
	if method == "POST" {
		err = p.tx.QueryRowContext(p.ctx, `INSERT INTO iam_policy_permissions(env,code,name,description,url,kind,controlled,creator,updater)
 VALUES($1,$2,$3,coalesce($4::jsonb->>'description',''),coalesce($4::jsonb->>'permUrl',''),coalesce($4::jsonb->>'permType',''),coalesce(($4::jsonb->>'isNeedPermControl')::boolean,true),$5,$5) RETURNING id`, p.env, code, name, p.body(), p.actor).Scan(&id)
	} else {
		err = p.tx.QueryRowContext(p.ctx, `UPDATE iam_policy_permissions SET code=$3,name=$4,description=coalesce($5::jsonb->>'description',description),
 url=coalesce($5::jsonb->>'permUrl',url),kind=coalesce($5::jsonb->>'permType',kind),controlled=coalesce(($5::jsonb->>'isNeedPermControl')::boolean,controlled),
 updater=$6,updated=now() WHERE env=$1 AND id=$2 RETURNING id`, p.env, id, code, name, p.body(), p.actor).Scan(&id)
	}
	if err != nil {
		return nil, err
	}
	out, err := p.record("SELECT "+permFields+" FROM iam_policy_permissions WHERE env=$1 AND id=$2", p.env, id)
	if err == nil {
		out["id"] = id
	}
	return out, err
}

var sourceCode = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
var policyURI = regexp.MustCompile(`^/?[a-zA-Z0-9_*/.%&?=-]+$`)
var policyVerbs = map[string]bool{"GET": true, "POST": true, "PUT": true, "PATCH": true, "DELETE": true, "OPTIONS": true}

var nativeLibraryRule = regexp.MustCompile("^/(?:" + httpx.LegacyPathSegment + "/)?api/v1/system/environments/[a-zA-Z0-9._*-]+/delivery-files(?:/content)?$")

func validPolicyURI(uri string) bool {
	return len(uri) >= 3 && len(uri) <= 256 && policyURI.MatchString(uri) && !strings.Contains(uri, "..") && !strings.Contains(uri, "//") &&
		((!strings.HasPrefix(uri, httpx.LegacyPrefix+"/api/") && !strings.HasPrefix(uri, "/api/")) || nativeLibraryRule.MatchString(uri))
}
