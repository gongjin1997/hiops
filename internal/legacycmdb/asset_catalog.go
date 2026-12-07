package legacycmdb

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
)

const (
	processCatalog     = "cmdb_process_t"
	hostProcessCatalog = "cmdb_host_process_t"
	bizCatalog         = "cmdb_biz_group_t"
	tableViewCatalog   = "cmdb_model_table_show_t"
)

type assetCatalog struct {
	kind, label, appKey  string
	queryKeys, fuzzyKeys string
	bodyFields           map[string]string
}

var processAssets = assetCatalog{processCatalog, "process", "appid", "process_id appid group_id protocol port run_user is_scan", "process_rule host_name name", map[string]string{
	"processId": "process_id", "processRule": "process_rule", "protocol": "protocol", "port": "port", "name": "name", "workPath": "work_path",
	"command": "command", "runUser": "run_user", "runningStatus": "running_status", "delayExecute": "delay_execute", "logPath": "log_path",
	"isScan": "is_scan", "groupId": "group_id", "groupName": "group_name",
}}
var userAssets = assetCatalog{systemUser, "user", "appid", "system_user_oid appid account_type uid gid group disabled", "name", map[string]string{
	"systemUserOid": "system_user_oid", "name": "name", "group": "group", "homeDir": "home_dir", "uid": "uid", "gid": "gid",
	"description": "description", "accountType": "account_type", "disabled": "disabled", "delayExecute": "delay_execute",
}}
var userHostAssets = assetCatalog{systemUserHost, "user-host", "appid", "system_user_oid appid host_name uid gid group_name", "name", nil}
var hostProcessAssets = assetCatalog{hostProcessCatalog, "host process", "appid", "appid process_id", "name host_name process_rule", nil}
var businessAssets = assetCatalog{bizCatalog, "BizGroup", "appid", "instId instName objId objName accountId type groupType sourceType visible location", "", nil}

func assetPage(r *http.Request, input doc) pageInfo {
	page := pageInfo{PageNumber: 1, PageSize: 10}
	for key, target := range map[string]*int{"pageNumber": &page.PageNumber, "pageSize": &page.PageSize} {
		raw := r.URL.Query().Get(key)
		if input != nil && input[key] != nil {
			raw = javaValue(input[key])
		}
		number, err := strconv.ParseInt(raw, 10, 32)
		if err == nil && number > 0 {
			*target = int(number)
		}
	}
	page.Start = (page.PageNumber - 1) * page.PageSize
	return page
}

func assetQuery(r *http.Request) doc {
	params := doc{}
	for key, value := range r.URL.Query() {
		if len(value) > 0 {
			params[key] = value[0]
		}
	}
	return params
}

func assetPredicate(c assetCatalog, app string, params doc) predicate {
	p := where(c.kind)
	p.match(c.appKey, app)
	if id := javaValue(params["id"]); hasText(id) {
		p.add("id=?", id)
	}
	for _, key := range strings.Fields(c.queryKeys) {
		if key != c.appKey {
			p.optional(key, javaValue(params[key]))
		}
	}
	for _, key := range strings.Fields(c.fuzzyKeys) {
		if value := javaValue(params[key]); hasText(value) {
			p.add("position(? in coalesce(payload->>'"+key+"',''))>0", value)
		}
	}
	return p
}

func assetList(ctx context.Context, q reader, p predicate, order string, pg *pageInfo) (result, error) {
	limit, offset := searchLimit, 0
	if pg != nil {
		if err := q.QueryRowContext(ctx, "SELECT count(*) FROM legacy_cmdb_documents WHERE "+p.sql(), p.args...).Scan(&pg.TotalSize); err != nil {
			return result{}, err
		}
		limit, offset = pg.PageSize, pg.Start
		if limit > 10000 || offset > 10000-limit {
			return result{}, invalid("Result window is too large, from + size must be less than or equal to: [10000].")
		}
	}
	rows, err := many(ctx, q, p, order, limit, offset)
	if err != nil {
		return result{}, err
	}
	out := success(rows)
	out.PageInfo = pg
	return out, nil
}

func catalogRow(ctx context.Context, q reader, c assetCatalog, app, id string) (doc, error) {
	p := assetPredicate(c, app, doc{"id": id})
	return first(ctx, q, p)
}

func catalogLockKey(app string) string { return "cmdb-catalog:" + app }

func catalogLock(ctx context.Context, tx *sql.Tx, app string) error {
	_, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtext($1))", catalogLockKey(app))
	return err
}

func assetWrite(s service, r *http.Request, call func(context.Context, *sql.Tx, string, string) (result, error)) (result, error) {
	ctx := r.Context()
	app, actor := requestApp(r), r.Header.Get("userid")
	if !hasText(app) {
		return result{}, invalid("required params appid is blank")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return result{}, err
	}
	defer tx.Rollback()
	if err := catalogLock(ctx, tx, app); err != nil {
		return result{}, err
	}
	out, err := call(ctx, tx, app, actor)
	if err != nil {
		return result{}, err
	}
	return out, tx.Commit()
}

func assetHandler(s service, w http.ResponseWriter, r *http.Request, call func(doc) (result, error)) {
	in := assetQuery(r)
	if r.Method == http.MethodPost || r.Method == http.MethodPut {
		if err := decodeJSON(w, r, &in); err != nil || in == nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
	}
	out, err := call(in)
	if err != nil {
		out = failure(err)
	}
	writeJSON(w, r, out)
}

func assetDocument(c assetCatalog, in doc) doc {
	out := doc{}
	if c.bodyFields == nil {
		for key, value := range in {
			out[key] = value
		}
		return out
	}
	for from, to := range c.bodyFields {
		if value, ok := in[from]; ok {
			out[to] = value
		}
	}
	return out
}

func assetWire(c assetCatalog, stored doc) doc {
	if c.bodyFields == nil {
		return stored
	}
	out := doc{"id": stored["id"], "appid": stored["appid"], "createdBy": stored["created_by"], "lastUpdatedBy": stored["last_updated_by"],
		"createdDate": stored["created_date"], "lastUpdatedDate": stored["last_updated_date"]}
	for from, to := range c.bodyFields {
		out[from] = stored[to]
	}
	return out
}

func assetChanges(d doc, actor string, created bool) {
	d["last_updated_by"], d["last_updated_date"] = actor, stamp()
	if created {
		d["created_by"], d["created_date"] = actor, d["last_updated_date"]
	}
}

var accountName = regexp.MustCompile("^[A-Za-z_][A-Za-z0-9_.-]{0,63}$")

func validateNamedAsset(ctx context.Context, tx *sql.Tx, c assetCatalog, app string, d doc) error {
	name := d.str("name")
	if c.kind == systemUser {
		if !hasText(name) {
			return invalid("invalid params, user name is not null.")
		}
		if !accountName.MatchString(name) {
			return invalid("invalid params, user name is not valid.")
		}
		if !hasText(d.str("account_type")) {
			return invalid("invalid params, user type is not null.")
		}
		switch d.str("account_type") {
		case "软件/应用属性主账号", "集成账号", "程序运行账号", "公用特权账号", "公用普通账号", "个人普通账号", "个人特权账号":
		default:
			return invalid("invalid params, user type is not valid.")
		}
	} else {
		if !hasText(name) {
			return invalid("required param name is blank")
		}
		if !hasText(d.str("process_rule")) {
			return invalid("required param process_rule is blank")
		}
	}
	p := assetPredicate(c, app, nil)
	p.match("name", name)
	if c.kind == processCatalog {
		p.match("process_rule", d.str("process_rule"))
	}
	found, err := first(ctx, tx, p)
	if err != nil {
		return err
	}
	if found != nil && found.str("id") != d.str("id") {
		if c.kind == systemUser {
			return invalid(fmt.Sprintf("user is exists.name:%s,appid:%s", name, app))
		}
		return invalid(fmt.Sprintf("process:%s is exists.process_rule:%s,appid:%s", name, d.str("process_rule"), app))
	}
	return nil
}

func (s service) namedAsset(c assetCatalog, w http.ResponseWriter, r *http.Request) {
	assetHandler(s, w, r, func(in doc) (result, error) {
		app := requestApp(r)
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			pg := assetPage(r, in)
			return assetList(r.Context(), s.db, assetPredicate(c, app, in), "(payload->>'last_updated_date') DESC NULLS LAST,seq", &pg)
		}
		return assetWrite(s, r, func(ctx context.Context, tx *sql.Tx, app, actor string) (result, error) {
			id := in.str("id")
			creating := r.Method == http.MethodPost
			var stored doc
			if !creating {
				if !hasText(id) {
					return result{}, invalid("required params id is blank")
				}
				var err error
				stored, err = catalogRow(ctx, tx, c, app, id)
				if err != nil {
					return result{}, err
				}
				if stored == nil {
					return result{}, invalid("invalid params, " + c.label + " is not exists.")
				}
			}
			if r.Method == http.MethodDelete {
				if c.kind == systemUser {
					if stored.str("name") == "root" {
						return result{}, invalid("invalid params, not delete root user.")
					}
					p := assetPredicate(userHostAssets, app, doc{"system_user_oid": stored.str("system_user_oid")})
					relation, err := first(ctx, tx, p)
					if err != nil {
						return result{}, err
					}
					if relation != nil {
						return result{}, invalid(stored.str("name") + " exist user host,please delete it first. ")
					}
				} else {
					if _, err := tx.ExecContext(ctx, "DELETE FROM legacy_cmdb_documents WHERE kind=$1 AND payload->>'appid'=$2 AND payload->>'process_id'=$3", hostProcessCatalog, app, stored.str("process_id")); err != nil {
						return result{}, err
					}
				}
				if err := remove(ctx, tx, c.kind, id); err != nil {
					return result{}, err
				}
				if c.kind == systemUser {
					return success(assetWire(c, stored)), nil
				}
				return success(nil), nil
			}
			d := assetDocument(c, in)
			if creating {
				id = newID(c.kind == systemUser)
				if c.kind == systemUser {
					d["system_user_oid"] = newID(false)
					if d["delay_execute"] == nil {
						d["delay_execute"] = false
					}
				} else {
					d["process_id"] = newID(false)
				}
			} else {
				for key, value := range d {
					if value != nil && key != "system_user_oid" && key != "process_id" {
						stored[key] = value
					}
				}
				d = stored
			}
			d["id"], d["appid"] = id, app
			if err := validateNamedAsset(ctx, tx, c, app, d); err != nil {
				if creating && IsBusinessError(err) {
					return result{}, rejected{400, err.Error()}
				}
				return result{}, err
			}
			assetChanges(d, actor, creating)
			if err := persist(ctx, tx, c.kind, d, true); err != nil {
				return result{}, err
			}
			return success(assetWire(c, d)), nil
		})
	})
}

func (s service) userHost(w http.ResponseWriter, r *http.Request) {
	assetHandler(s, w, r, func(in doc) (result, error) {
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			pg := assetPage(r, in)
			return assetList(r.Context(), s.db, assetPredicate(userHostAssets, requestApp(r), in), "seq", &pg)
		}
		return assetWrite(s, r, func(ctx context.Context, tx *sql.Tx, app, actor string) (result, error) {
			id := in.str("id")
			creating := r.Method == http.MethodPost
			if !creating && !hasText(id) {
				return result{}, invalid("required params id is blank.")
			}
			if creating {
				if !hasText(in.str("host_name")) {
					return result{}, rejected{400, "bad request params, host_name is blank or not valid."}
				}
				if !accountName.MatchString(in.str("name")) {
					return result{}, rejected{400, "bad request params, name is blank or not valid."}
				}
				if !strings.HasPrefix(in.str("home_dir"), "/") {
					return result{}, rejected{400, "bad request params, home_dir is blank or not valid."}
				}
				p := assetPredicate(userAssets, app, nil)
				p.match("name", in.str("name"))
				user, err := first(ctx, tx, p)
				if err != nil {
					return result{}, err
				}
				if user == nil {
					return result{}, invalid(fmt.Sprintf("user is not exists.name:%s,appid:%s", in.str("name"), app))
				}
				p = assetPredicate(userHostAssets, app, doc{"system_user_oid": user.str("system_user_oid"), "host_name": in.str("host_name")})
				relation, err := first(ctx, tx, p)
				if err != nil {
					return result{}, err
				}
				if relation != nil {
					return result{}, invalid("该主机已关联该用户!")
				}
				out := doc{"id": newID(true), "appid": app, "system_user_oid": user.str("system_user_oid"), "host_name": in["host_name"], "name": in["name"]}
				for _, key := range []string{"uid", "gid", "home_dir", "group_name"} {
					out[key] = in[key]
				}
				assetChanges(out, actor, true)
				if err := persist(ctx, tx, systemUserHost, out, true); err != nil {
					return result{}, err
				}
				return success(out), nil
			}
			current, err := catalogRow(ctx, tx, userHostAssets, app, id)
			if err != nil {
				return result{}, err
			}
			if current == nil {
				return result{}, invalid("invalid params, user is not exists.")
			}
			if r.Method == http.MethodDelete {
				if current.str("name") == "root" {
					return result{}, invalid("删除root用户关联的机器前需要先在资产管理删除此机器")
				}
				return success(nil), remove(ctx, tx, systemUserHost, id)
			}
			for _, field := range []string{"host_name", "name"} {
				if in[field] != nil && javaValue(in[field]) != javaValue(current[field]) {
					return result{}, invalid("bad request params, " + field + " can't update.")
				}
			}
			for _, key := range []string{"uid", "gid", "home_dir", "group_name"} {
				if in[key] != nil {
					current[key] = in[key]
				}
			}
			assetChanges(current, actor, false)
			return success(current), persist(ctx, tx, systemUserHost, current, true)
		})
	})
}
