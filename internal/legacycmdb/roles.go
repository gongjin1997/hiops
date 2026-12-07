package legacycmdb

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
)

const RolePath = Prefix + "/authority/role"
const roleKind = "cmdb_role"

var roleNames = map[string]string{"officialUser": "正式用户", "adminUser": "系统用户", "temporaryUser": "临时用户"}
var accountID = regexp.MustCompile("^[a-zA-Z0-9@_.-]{1,32}$")
var roleQueryName = regexp.MustCompile("^[一-龥_a-zA-Z0-9]*$")
var roleKeys = []string{"id", "roleCode", "roleName", "enabled", "modelConfig", "systemConfig", "w3AccountList", "description", "w3Account", "createdBy", "createdDate", "lastUpdatedBy", "lastUpdatedDate"}

func roleWire(row doc) doc {
	v := doc{}
	for _, k := range roleKeys {
		v[k] = row[k]
	}
	if groups, ok := row["modelConfig"].([]any); ok {
		list := []doc{}
		for _, g := range groups {
			obj, _ := g.(map[string]any)
			gd := wire("modelgroup", obj)
			gd["modelPermList"] = nil
			if models, ok := obj["modelPermList"].([]any); ok {
				perms := []doc{}
				for _, m := range models {
					entry, _ := m.(map[string]any)
					md := wire("model", entry)
					md["operations"] = entry["operations"]
					perms = append(perms, md)
				}
				gd["modelPermList"] = perms
			}
			list = append(list, gd)
		}
		v["modelConfig"] = list
	}
	return v
}
func roleFilter(v doc) predicate {
	p := where(roleKind)
	for _, k := range []string{"id", "roleCode", "enabled"} {
		p.optional(k, v.str(k))
	}
	if s := v.str("roleName"); hasText(s) {
		p.add("payload->>'roleName' LIKE ?", wildcard(s))
	}
	if u := v.str("w3Account"); hasText(u) {
		p.add("EXISTS (SELECT 1 FROM jsonb_array_elements_text(COALESCE(payload->'w3AccountList','[]'::jsonb)) x WHERE x LIKE ?)", wildcard(u))
	}
	return p
}
func (s service) registerRoles(mux *http.ServeMux, wrap func(http.Handler) http.Handler) {
	for _, rule := range []struct{ verb, path string }{{"GET", RolePath}, {"POST", RolePath}, {"PUT", RolePath}, {"DELETE", RolePath}, {"PUT", RolePath + "/updatePerm"}} {
		var h http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { s.roleRequest(w, r, rule.path == RolePath+"/updatePerm") })
		if wrap != nil {
			h = wrap(h)
		}
		key := rule.verb + " " + rule.path
		mux.Handle(key, h)
		mux.Handle(key+"/{$}", h)
	}
}
func (s service) roleRequest(w http.ResponseWriter, r *http.Request, perm bool) {
	in := doc{}
	if r.Method == "GET" || r.Method == "HEAD" || r.Method == "DELETE" {
		for k, v := range r.URL.Query() {
			if len(v) > 0 {
				in[k] = v[0]
			}
		}
	} else {
		if e := decodeJSON(w, r, &in); e != nil || in == nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		for k := range in {
			if !slices.Contains(roleKeys, k) {
				delete(in, k)
			}
		}
	}
	if r.Method == "GET" || r.Method == "HEAD" {
		res, err := s.listRoles(r, in)
		if err != nil {
			res = failure(err)
		}
		writeJSON(w, r, res)
		return
	}
	tx, err := s.beginMutation(r.Context())
	if err != nil {
		writeJSON(w, r, failure(err))
		return
	}
	defer tx.Rollback()
	out := success(nil)
	switch r.Method {
	case "DELETE":
		id := in.str("id")
		if !hasText(id) {
			err = invalid("required params id is blank")
		} else {
			var row doc
			row, err = first(r.Context(), tx, roleFilter(in))
			if err == nil && row == nil {
				err = invalid("invalid params id, Role is not exists")
			}
			if err == nil {
				err = remove(r.Context(), tx, roleKind, id)
			}
		}
	default:
		var data doc
		data, err = writeRole(tx, r, in, perm)
		if err == nil {
			out = success(roleWire(data))
		}
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		out = failure(err)
	}
	writeJSON(w, r, out)
}
func (s service) listRoles(r *http.Request, in doc) (result, error) {
	for _, f := range []struct{ k, msg string }{{"roleName", "角色名称只能包含中英文字母_"}, {"w3Account", "角色成员只能包含中英文字母_"}} {
		if !roleQueryName.MatchString(in.str(f.k)) {
			return result{}, rejected{201, f.msg}
		}
	}
	pg := pageInfo{PageNumber: 1, PageSize: 10}
	for _, f := range []struct {
		k string
		p *int
	}{{"pageNumber", &pg.PageNumber}, {"pageSize", &pg.PageSize}} {
		if v := in.str(f.k); v != "" {
			n, e := strconv.ParseInt(v, 10, 32)
			if e != nil {
				return result{}, rejected{201, e.Error()}
			}
			if n > 0 {
				*f.p = int(n)
			}
		}
	}
	pg.Start = (pg.PageNumber - 1) * pg.PageSize
	p := roleFilter(in)
	if err := s.db.QueryRowContext(r.Context(), "SELECT least(count(*),9999) FROM legacy_cmdb_documents WHERE "+p.sql(), p.args...).Scan(&pg.TotalSize); err != nil {
		return result{}, err
	}
	rows, err := many(r.Context(), s.db, p, "seq", pg.PageSize, pg.Start)
	views := make([]doc, 0, len(rows))
	for _, row := range rows {
		views = append(views, roleWire(row))
	}
	out := success(views)
	out.PageInfo = &pg
	return out, err
}
func commonRoleValidation(in doc, status int) error {
	code, name := in.str("roleCode"), in.str("roleName")
	switch {
	case !hasText(name):
		return rejected{status, "required params roleName is blank"}
	case !hasText(code):
		return rejected{status, "required params roleCode is blank"}
	case roleNames[code] == "":
		return rejected{status, "roleCode is not exit"}
	case roleNames[code] != name:
		return rejected{status, "roleName is not exit"}
	}
	members, ok := in["w3AccountList"].([]any)
	if !ok {
		return invalid("")
	}
	for _, x := range members {
		a, ok := x.(string)
		if !ok || !accountID.MatchString(a) {
			return rejected{status, "W3账号长度不能长于32且只能包含英文数字@_.-"}
		}
	}
	return nil
}
func validateModelPerms(ctx context.Context, tx *sql.Tx, v any) error {
	list, ok := v.([]any)
	if !ok {
		return invalid("")
	}
	for _, item := range list {
		g, _ := item.(map[string]any)
		perms, _ := g["modelPermList"].([]any)
		for _, item := range perms {
			m, _ := item.(map[string]any)
			ops, _ := m["operations"].([]any)
			if len(ops) == 0 || !hasText(doc(m).str("uniqueId")) {
				return invalid("ModelConfig message is wrong")
			}
		}
	}
	for _, item := range list {
		g, _ := item.(map[string]any)
		p := where(groups)
		p.match("uniqueId", doc(g).str("uniqueId"))
		row, err := first(ctx, tx, p)
		if err != nil {
			return err
		}
		if row == nil {
			return invalid("invalid params modelConfig::uniqueId, modelConfig::uniqueId is not exists")
		}
		perms, ok := g["modelPermList"].([]any)
		if !ok {
			return invalid("")
		}
		for _, item := range perms {
			m, _ := item.(map[string]any)
			p := where(models)
			p.match("uniqueId", doc(m).str("uniqueId"))
			row, err := first(ctx, tx, p)
			if err != nil {
				return err
			}
			if row == nil {
				return invalid("invalid params modelPermList::uniqueId, modelPermList::uniqueId is not exists")
			}
			ops, _ := m["operations"].([]any)
			for _, v := range ops {
				if javaLength(fmt.Sprint(v)) > 12 {
					return invalid("invalid params operation,operation is longer than 12")
				}
			}
		}
	}
	return nil
}
func writeRole(tx *sql.Tx, r *http.Request, in doc, perm bool) (doc, error) {
	create := r.Method == "POST"
	ctx := r.Context()
	if !perm {
		status := -1
		if create {
			status = 400
		}
		if e := commonRoleValidation(in, status); e != nil {
			return nil, e
		}
	}
	user, now := r.Header.Get("userid"), stamp()
	if create {
		row, e := first(ctx, tx, roleFilter(in))
		if e != nil {
			return nil, e
		}
		if row != nil {
			return nil, rejected{400, fmt.Sprintf("Role is exists.\n roleName: %s,roleCode: %s, please use the editing function", in.str("roleName"), in.str("roleCode"))}
		}
		in["id"], in["enabled"], in["createdBy"], in["createdDate"] = newID(true), "1", user, now
	} else {
		id := in.str("id")
		if !hasText(id) {
			msg := "required params id is blank"
			if perm {
				msg += "."
			}
			return nil, invalid(msg)
		}
		if !perm {
			if in["modelConfig"] != nil {
				return nil, invalid("You can not update model perm list in this api")
			}
			if in["systemConfig"] != nil {
				return nil, invalid("You can not update system perm list in this api")
			}
		}
		prior, e := byID(ctx, tx, roleKind, id)
		if e != nil {
			return nil, e
		}
		if prior == nil {
			msg := "invalid params, role is not exists"
			if perm {
				msg = "invalid params id, role is not exists"
			}
			return nil, invalid(msg)
		}
		if perm {
			if err := validateModelPerms(ctx, tx, in["modelConfig"]); err != nil {
				return nil, err
			}
		}
		if prior.str("createdBy") == "" {
			in["createdBy"] = user
		}
		if prior.str("createdDate") == "" {
			in["createdDate"] = now
		}
	}
	in["lastUpdatedBy"], in["lastUpdatedDate"] = user, now
	err := persist(ctx, tx, roleKind, in, create)
	return in, err
}

// Match the authenticated account and requested model before allowing the operation.
func instanceGrant(ctx context.Context, tx *sql.Tx, user, model, verb string) (bool, error) {
	if user == "" || model == "" {
		return false, nil
	}
	p := where(roleKind)
	p.match("roleCode", "officialUser")
	p.add("jsonb_exists(payload->'w3AccountList',?)", user)
	rows, err := many(ctx, tx, p, "seq", 1, 0)
	if err != nil || len(rows) == 0 {
		return false, err
	}
	if rows[0].str("enabled") == "0" {
		return false, nil
	}
	groups, _ := rows[0]["modelConfig"].([]any)
	for _, value := range groups {
		group, _ := value.(map[string]any)
		models, _ := group["modelPermList"].([]any)
		for _, value := range models {
			m, _ := value.(map[string]any)
			if doc(m).str("uniqueId") != model {
				continue
			}
			ops, _ := m["operations"].([]any)
			for _, op := range ops {
				if op == verb {
					return true, nil
				}
			}
		}
	}
	return false, nil
}
