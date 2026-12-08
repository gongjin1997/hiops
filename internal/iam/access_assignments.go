package iam

import (
	"database/sql"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/lib/pq"
	"hiops/internal/httpx"
	"hiops/internal/store"
)

const memberFields = `m.id AS "userRoleId",d.number AS "userId",m.role_id AS "roleId",r.name AS "roleName",r.code AS "roleCode",u.id AS "userUuid",u.username AS "w3Account",u.name AS "userName",m.description`
const memberSource = ` FROM ` + store.LegacyTablePrefix + `access_members m JOIN ` + store.LegacyTablePrefix + `access_roles r ON (r.env,r.id)=(m.env,m.role_id)
 JOIN users u ON u.id=m.user_id JOIN ` + store.LegacyTablePrefix + `account_directory d ON d.user_id=m.user_id WHERE m.env=$1`

func (p policyRequest) members() (portalInput, error) {
	q := p.r.URL.Query()
	user, role, record := q.Get("userId"), "", ""
	if p.r.Method == "POST" {
		user, role, record = p.str("userId"), p.str("roleId"), p.str("userRoleId")
	}
	if p.r.Method != "POST" && user == "" {
		return portalInput{"status": "0000", "list": []any{}, "total": 0}, nil
	}
	rows, err := projectRows(p.ctx, p.tx, "SELECT "+memberFields+memberSource+` AND ($2='' OR d.number::text=$2 OR u.id=$2) AND ($3='' OR m.role_id::text=$3) AND ($4='' OR m.id::text=$4) ORDER BY m.id`, p.env, user, role, record)
	return portalInput{"status": "0000", "list": rows, "total": len(rows)}, err
}
func (p policyRequest) member() (portalInput, error) {
	method := p.r.Method
	id, err := p.number("userRoleId", "id")
	if method == "DELETE" {
		if err != nil {
			return nil, err
		}
		res, e := p.tx.ExecContext(p.ctx, "DELETE FROM "+store.LegacyTablePrefix+"access_members WHERE env=$1 AND id=$2", p.env, id)
		return p.applied(res, e, id)
	}
	var user string
	var role int64
	if method == "PUT" {
		if err != nil {
			return nil, err
		}
		if err = p.tx.QueryRowContext(p.ctx, "SELECT user_id,role_id FROM "+store.LegacyTablePrefix+"access_members WHERE env=$1 AND id=$2", p.env, id).Scan(&user, &role); err != nil {
			return nil, err
		}
	}
	if key := p.str("userId"); key != "" {
		err = p.tx.QueryRowContext(p.ctx, `SELECT m.user_id FROM memberships m JOIN `+store.LegacyTablePrefix+`account_directory d ON d.user_id=m.user_id JOIN users u ON u.id=m.user_id
 WHERE m.project_id=$1 AND (d.number::text=$2 OR m.user_id=$2) AND u.account_status<>'disabled' AND u.id<>'demo-user'`, p.env, key).Scan(&user)
		if err != nil {
			return nil, err
		}
	}
	if _, ok := p.in["roleId"]; ok {
		role, err = p.number("roleId")
		if err != nil {
			return nil, err
		}
	}
	if user == "" || role <= 0 {
		return nil, policyError("请选择环境成员及权限组")
	}
	if method == "POST" {
		err = p.tx.QueryRowContext(p.ctx, `INSERT INTO `+store.LegacyTablePrefix+`access_members(env,user_id,role_id,description,creator,updater)
 VALUES($1,$2,$3,$4,$5,$5) RETURNING id`, p.env, user, role, p.str("description"), p.actor).Scan(&id)
	} else {
		err = p.tx.QueryRowContext(p.ctx, `UPDATE `+store.LegacyTablePrefix+`access_members SET user_id=$3,role_id=$4,description=coalesce($5::jsonb->>'description',description),updater=$6,updated=now()
 WHERE env=$1 AND id=$2 RETURNING id`, p.env, id, user, role, p.body(), p.actor).Scan(&id)
	}
	if err != nil {
		return nil, err
	}
	out, err := p.record("SELECT "+memberFields+memberSource+" AND m.id=$2", p.env, id)
	if err == nil {
		out["id"] = id
	}
	return out, err
}
func (p policyRequest) rolePermissions() (portalInput, error) {
	id, err := p.number("id")
	if err != nil {
		return nil, err
	}
	out, err := p.record(`SELECT id AS "roleId",name AS "roleName" FROM `+store.LegacyTablePrefix+`access_roles WHERE env=$1 AND id=$2`, p.env, id)
	if err != nil {
		return nil, err
	}
	out["list"], err = projectRows(p.ctx, p.tx, `SELECT r.id AS "roleId",r.name AS "roleName",a.id AS "permId",a.name AS "permName" FROM `+store.LegacyTablePrefix+`access_role_permissions p
 JOIN `+store.LegacyTablePrefix+`access_roles r ON (r.env,r.id)=(p.env,p.role_id) JOIN `+store.LegacyTablePrefix+`access_permissions a ON (a.env,a.id)=(p.env,p.perm_id)
 WHERE p.env=$1 AND p.role_id=$2 ORDER BY a.id`, p.env, id)
	return out, err
}
func (p policyRequest) replaceRolePermissions() (portalInput, error) {
	id, err := p.number("id")
	if err != nil {
		return nil, err
	}
	var exists bool
	if err = p.tx.QueryRowContext(p.ctx, "SELECT EXISTS(SELECT 1 FROM "+store.LegacyTablePrefix+"access_roles WHERE env=$1 AND id=$2)", p.env, id).Scan(&exists); err != nil {
		return nil, err
	}
	if !exists {
		return nil, sql.ErrNoRows
	}
	if value, specified := p.in["expectedPermIds"]; specified {
		raw, e := json.Marshal(value)
		if e != nil {
			return nil, e
		}
		var stable bool
		if _, ok := value.([]any); !ok {
			return nil, policyError("权限项快照无效")
		}
		e = p.tx.QueryRowContext(p.ctx, `SELECT ARRAY(SELECT perm_id FROM `+store.LegacyTablePrefix+`access_role_permissions WHERE env=$1 AND role_id=$2 ORDER BY perm_id)
 = ARRAY(SELECT DISTINCT value::bigint FROM jsonb_array_elements_text($3::jsonb) ORDER BY 1)`, p.env, id, raw).Scan(&stable)
		if e != nil {
			return nil, e
		}
		if !stable {
			return nil, policyError("权限组已更新，请重新打开后修改")
		}
	}
	list, ok := p.in["rolePermList"].([]any)
	if !ok {
		return nil, policyError("缺少权限项列表")
	}
	var ids []int64
	for _, v := range list {
		item, ok := v.(map[string]any)
		if !ok {
			return nil, policyError("权限项无效")
		}
		n, err := strconv.ParseInt(portalText(item, "permId"), 10, 64)
		if err != nil || n <= 0 {
			return nil, policyError("权限编号无效")
		}
		ids = append(ids, n)
	}
	if _, err = p.tx.ExecContext(p.ctx, "DELETE FROM "+store.LegacyTablePrefix+"access_role_permissions WHERE env=$1 AND role_id=$2", p.env, id); err != nil {
		return nil, err
	}
	_, err = p.tx.ExecContext(p.ctx, "INSERT INTO "+store.LegacyTablePrefix+"access_role_permissions SELECT $1,$2,x FROM (SELECT DISTINCT unnest($3::bigint[]) x) v", p.env, id, pq.Array(ids))
	return portalInput{"status": "0000", "id": id, "message": "Success"}, err
}

const bindingFields = `id,source AS enterprise,source_name AS "enterpriseName",env AS project, name AS "projectName",enabled::int AS "` + httpx.LegacyFieldIsEnabled + `",
 env AS "environmentId",creator AS "createdBy",updater AS "lastUpdatedBy",created AS "createdDate",updated AS "lastUpdatedDate"`

func (p policyRequest) bindings() (portalInput, error) {
	q := p.r.URL.Query()
	return p.page("SELECT "+bindingFields+` FROM `+store.LegacyTablePrefix+`environment_bindings WHERE env=$1 AND ($2='' OR source=$2) AND ($3='' OR env=$3) AND ($4='' OR strpos(lower(source_name),lower($4))>0)
 AND ($5='' OR strpos(lower(name),lower($5))>0) AND ($6='' OR enabled::int::text=$6) ORDER BY id DESC`, p.env, q.Get("enterprise"), q.Get("project"), q.Get("enterpriseName"), q.Get("projectName"), q.Get(httpx.LegacyFieldIsEnabled))
}
func (p policyRequest) binding() (portalInput, error) {
	id, err := p.number("id")
	method := p.r.Method
	if pathID := p.r.PathValue("id"); pathID != "" {
		id, err = strconv.ParseInt(pathID, 10, 64)
		if err != nil || id <= 0 {
			return nil, policyError("编号无效")
		}
	}
	if method == "DELETE" {
		if err != nil {
			return nil, err
		}
		res, e := p.tx.ExecContext(p.ctx, "DELETE FROM "+store.LegacyTablePrefix+"environment_bindings WHERE env=$1 AND id=$2", p.env, id)
		return p.applied(res, e, id)
	}
	create := method == "POST" && (!strings.HasSuffix(p.r.URL.Path, "/save") || p.str("id") == "")
	if !create && err != nil {
		return nil, err
	}
	if target := p.str("project"); target != "" && target != p.env {
		return nil, policyError("绑定只适用于当前环境")
	}
	source := p.str("enterprise")
	if create {
		if source == "" || len(source) > 64 || !sourceCode.MatchString(source) {
			return nil, policyError("来源标识无效")
		}
		err = p.tx.QueryRowContext(p.ctx, `INSERT INTO `+store.LegacyTablePrefix+`environment_bindings(env,source,source_name,name,enabled,creator,updater)
 SELECT id,$2::text,coalesce(nullif($3::jsonb->>'enterpriseName',''),$2::text),coalesce(nullif($3::jsonb->>'projectName',''),name),coalesce(($3::jsonb->>'`+httpx.LegacyFieldIsEnabled+`')::boolean,true),$4,$4 FROM projects WHERE id=$1 RETURNING id`, p.env, source, p.body(), p.actor).Scan(&id)
	} else {
		err = p.tx.QueryRowContext(p.ctx, `UPDATE `+store.LegacyTablePrefix+`environment_bindings SET source_name=coalesce($3::jsonb->>'enterpriseName',source_name),name=coalesce($3::jsonb->>'projectName',name),enabled=coalesce(($3::jsonb->>'`+httpx.LegacyFieldIsEnabled+`')::boolean,enabled),updater=$4,updated=now()
 WHERE env=$1 AND id=$2 AND ($5='' OR source=$5) RETURNING id`, p.env, id, p.body(), p.actor, source).Scan(&id)
	}
	if err != nil {
		return nil, err
	}
	out, err := p.record("SELECT "+bindingFields+" FROM "+store.LegacyTablePrefix+"environment_bindings WHERE env=$1 AND id=$2", p.env, id)
	if err == nil {
		out["id"] = id
	}
	return out, err
}

const ruleFields = `id,uri AS "uriPattern",method,perm_id AS "permId",creator AS "createdBy",updater AS "lastUpdatedBy",created AS "createdDate",updated AS "lastUpdatedDate"`

func (p policyRequest) changeRule() (portalInput, error) {
	uri, method := p.str("uriPattern"), p.str("method")
	perm, err := p.number("permId")
	if err != nil {
		return nil, err
	}
	if !validPolicyURI(uri) || !policyVerbs[method] {
		return nil, policyError("接口路径或方法无效")
	}
	var id int64
	if strings.HasSuffix(p.r.URL.Path, "/edit") {
		id, err = p.number("id")
		if err != nil {
			return nil, err
		}
		err = p.tx.QueryRowContext(p.ctx, `UPDATE `+store.LegacyTablePrefix+`access_rules SET uri=$3,method=$4,perm_id=$5,updater=$6,updated=now() WHERE env=$1 AND id=$2 RETURNING id`, p.env, id, uri, method, perm, p.actor).Scan(&id)
	} else {
		err = p.tx.QueryRowContext(p.ctx, `INSERT INTO `+store.LegacyTablePrefix+`access_rules(env,uri,method,perm_id,creator,updater) VALUES($1,$2,$3,$4,$5,$5) RETURNING id`, p.env, uri, method, perm, p.actor).Scan(&id)
	}
	if err != nil {
		return nil, err
	}
	out, err := p.record("SELECT "+ruleFields+" FROM "+store.LegacyTablePrefix+"access_rules WHERE env=$1 AND id=$2", p.env, id)
	if err == nil {
		out["id"] = id
	}
	return out, err
}
func (p policyRequest) removeRules() (portalInput, error) {
	perm, err := p.number("permId")
	if err != nil {
		return nil, err
	}
	list, ok := p.in["ids"].([]any)
	if !ok || len(list) == 0 {
		return nil, policyError("请选择接口规则")
	}
	ids := make([]int64, 0, len(list))
	for _, v := range list {
		key, ok := v.(json.Number)
		if !ok {
			return nil, policyError("规则编号无效")
		}
		id, e := key.Int64()
		if e != nil || id <= 0 {
			return nil, policyError("规则编号无效")
		}
		ids = append(ids, id)
	}
	res, err := p.tx.ExecContext(p.ctx, "DELETE FROM "+store.LegacyTablePrefix+"access_rules WHERE env=$1 AND perm_id=$2 AND id=ANY($3)", p.env, perm, pq.Array(ids))
	out, err := p.applied(res, err, perm)
	if err == nil {
		out["data"] = portalInput{"count": out["result"]}
	}
	return out, err
}
func (p policyRequest) removeAPI() (portalInput, error) {
	uri, m := p.str("uriPattern"), p.str("method")
	if !validPolicyURI(uri) || !policyVerbs[m] {
		return nil, policyError("接口路径或方法无效")
	}
	res, err := p.tx.ExecContext(p.ctx, "DELETE FROM "+store.LegacyTablePrefix+"access_rules WHERE env=$1 AND uri=$2 AND method=$3", p.env, uri, m)
	return p.applied(res, err, 0)
}
func (p policyRequest) rulesView() (portalInput, error) {
	kind := p.str("type")
	keyName, ok := map[string]string{"user": "userid", "role": "roleCode", "perm": "permId"}[kind]
	key := p.str(keyName)
	if !ok || key == "" {
		return nil, policyError("缺少有效的查询类型或查询条件")
	}
	rows, err := projectRows(p.ctx, p.tx, `WITH marked AS (
 SELECT a.*,CASE $2 WHEN 'perm' THEN a.perm_id::text=$3
 WHEN 'role' THEN $3='admin' OR EXISTS(SELECT 1 FROM `+store.LegacyTablePrefix+`access_role_permissions g JOIN `+store.LegacyTablePrefix+`access_roles r ON (r.env,r.id)=(g.env,g.role_id) WHERE (g.env,g.perm_id)=(a.env,a.perm_id) AND r.enabled AND r.code=$3)
 ELSE EXISTS(SELECT 1 FROM memberships m JOIN users u ON u.id=m.user_id WHERE m.project_id=a.env AND (u.id=$3 OR u.username=$3) AND u.account_status='active' AND (m.role='admin' OR EXISTS(SELECT 1 FROM `+store.LegacyTablePrefix+`effective_permissions e WHERE (e.env,e.user_id,e.perm_id)=(a.env,u.id,a.perm_id)))) END AS auth FROM `+store.LegacyTablePrefix+`access_rules a WHERE a.env=$1)
 SELECT DISTINCT ON(uri,method) uri AS "uriPattern",method,auth,CASE WHEN $2='perm' AND auth THEN id END AS id,CASE WHEN $2='perm' AND auth THEN perm_id END AS "permId",
 CASE WHEN $2='perm' AND auth THEN creator ELSE '' END AS "createdBy",CASE WHEN $2='perm' AND auth THEN updater ELSE '' END AS "lastUpdatedBy",
 CASE WHEN $2='perm' AND auth THEN created::text ELSE '' END AS "createdDate",CASE WHEN $2='perm' AND auth THEN updated::text ELSE '' END AS "lastUpdatedDate" FROM marked ORDER BY uri,method,auth DESC,id`, p.env, kind, key)
	return portalInput{"status": "0000", "data": rows}, err
}
func (p policyRequest) conditions() (portalInput, error) {
	uri, method := p.str("uriPattern"), p.str("method")
	if !validPolicyURI(uri) || !policyVerbs[method] {
		return nil, policyError("接口路径或方法无效")
	}
	perms, err := projectRows(p.ctx, p.tx, `SELECT p.id,p.name FROM `+store.LegacyTablePrefix+`access_rules a JOIN `+store.LegacyTablePrefix+`access_permissions p ON (p.env,p.id)=(a.env,a.perm_id) WHERE a.env=$1 AND a.uri=$2 AND a.method=$3 ORDER BY p.id`, p.env, uri, method)
	if err != nil {
		return nil, err
	}
	roles, err := projectRows(p.ctx, p.tx, `SELECT DISTINCT r.id,r.code AS name FROM `+store.LegacyTablePrefix+`access_rules a JOIN `+store.LegacyTablePrefix+`access_role_permissions g ON (g.env,g.perm_id)=(a.env,a.perm_id)
 JOIN `+store.LegacyTablePrefix+`access_roles r ON (r.env,r.id)=(g.env,g.role_id) WHERE a.env=$1 AND a.uri=$2 AND a.method=$3 AND r.enabled ORDER BY r.id`, p.env, uri, method)
	if err != nil {
		return nil, err
	}
	roles = append(roles, json.RawMessage(`{"id":0,"name":"admin","system":true}`))
	return portalInput{"status": "0000", "data": portalInput{"perms": perms, "roles": roles}}, nil
}
