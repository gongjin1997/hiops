package catalog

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

func AssetPage(r *http.Request, input doc) pageInfo {
	page := pageInfo{PageNumber: 1, PageSize: 10}
	for key, target := range map[string]*int{"pageNumber": &page.PageNumber, "pageSize": &page.PageSize} {
		raw := r.URL.Query().Get(key)
		if input != nil && input[key] != nil {
			raw = JavaValue(input[key])
		}
		number, err := strconv.ParseInt(raw, 10, 32)
		if err == nil && number > 0 {
			*target = int(number)
		}
	}
	page.Start = (page.PageNumber - 1) * page.PageSize
	return page
}

func AssetQuery(r *http.Request) doc {
	params := doc{}
	for key, value := range r.URL.Query() {
		if len(value) > 0 {
			params[key] = value[0]
		}
	}
	return params
}

func AssetPredicate(c assetCatalog, app string, params doc) predicate {
	p := Where(c.kind)
	p.Match(c.appKey, app)
	if id := JavaValue(params["id"]); HasText(id) {
		p.Add("id=?", id)
	}
	for _, key := range strings.Fields(c.queryKeys) {
		if key != c.appKey {
			p.Optional(key, JavaValue(params[key]))
		}
	}
	for _, key := range strings.Fields(c.fuzzyKeys) {
		if value := JavaValue(params[key]); HasText(value) {
			p.Add("position(? in coalesce(payload->>'"+key+"',''))>0", value)
		}
	}
	return p
}

func AssetList(ctx context.Context, q reader, p predicate, order string, pg *pageInfo) (result, error) {
	limit, offset := searchLimit, 0
	if pg != nil {
		total, err := Count(ctx, q, p)
		if err != nil {
			return result{}, err
		}
		pg.TotalSize = total
		limit, offset = pg.PageSize, pg.Start
		if limit > 10000 || offset > 10000-limit {
			return result{}, invalid("Result window is too large, from + size must be less than or equal to: [10000].")
		}
	}
	rows, err := Many(ctx, q, p, order, limit, offset)
	if err != nil {
		return result{}, err
	}
	out := Success(rows)
	out.PageInfo = pg
	return out, nil
}

func CatalogRow(ctx context.Context, q reader, c assetCatalog, app, id string) (doc, error) {
	p := AssetPredicate(c, app, doc{"id": id})
	return First(ctx, q, p)
}

func CatalogLockKey(app string) string { return "cmdb-catalog:" + app }

func CatalogLock(ctx context.Context, tx *sql.Tx, app string) error {
	_, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtext($1))", CatalogLockKey(app))
	return err
}

func assetWrite(s service, r *http.Request, call func(context.Context, *sql.Tx, string, string) (result, error)) (result, error) {
	ctx := r.Context()
	app, actor := RequestApp(r), r.Header.Get("userid")
	if !HasText(app) {
		return result{}, invalid("required params appid is blank")
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return result{}, err
	}
	defer tx.Rollback()
	if err := CatalogLock(ctx, tx, app); err != nil {
		return result{}, err
	}
	out, err := call(ctx, tx, app, actor)
	if err != nil {
		return result{}, err
	}
	return out, tx.Commit()
}

func assetHandler(s service, w http.ResponseWriter, r *http.Request, call func(doc) (result, error)) {
	in := AssetQuery(r)
	if r.Method == http.MethodPost || r.Method == http.MethodPut {
		if err := DecodeJSON(w, r, &in); err != nil || in == nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
	}
	out, err := call(in)
	if err != nil {
		out = Failure(err)
	}
	WriteJSON(w, r, out)
}

func AssetDocument(c assetCatalog, in doc) doc {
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

func AssetChanges(d doc, actor string, created bool) {
	d["last_updated_by"], d["last_updated_date"] = actor, Stamp()
	if created {
		d["created_by"], d["created_date"] = actor, d["last_updated_date"]
	}
}

var accountName = regexp.MustCompile("^[A-Za-z_][A-Za-z0-9_.-]{0,63}$")

func validateNamedAsset(ctx context.Context, tx *sql.Tx, c assetCatalog, app string, d doc) error {
	name := d.Str("name")
	if c.kind == systemUser {
		if !HasText(name) {
			return invalid("invalid params, user name is not null.")
		}
		if !accountName.MatchString(name) {
			return invalid("invalid params, user name is not valid.")
		}
		if !HasText(d.Str("account_type")) {
			return invalid("invalid params, user type is not null.")
		}
		switch d.Str("account_type") {
		case "软件/应用属性主账号", "集成账号", "程序运行账号", "公用特权账号", "公用普通账号", "个人普通账号", "个人特权账号":
		default:
			return invalid("invalid params, user type is not valid.")
		}
	} else {
		if !HasText(name) {
			return invalid("required param name is blank")
		}
		if !HasText(d.Str("process_rule")) {
			return invalid("required param process_rule is blank")
		}
	}
	p := AssetPredicate(c, app, nil)
	p.Match("name", name)
	if c.kind == processCatalog {
		p.Match("process_rule", d.Str("process_rule"))
	}
	found, err := First(ctx, tx, p)
	if err != nil {
		return err
	}
	if found != nil && found.Str("id") != d.Str("id") {
		if c.kind == systemUser {
			return invalid(fmt.Sprintf("user is exists.name:%s,appid:%s", name, app))
		}
		return invalid(fmt.Sprintf("process:%s is exists.process_rule:%s,appid:%s", name, d.Str("process_rule"), app))
	}
	return nil
}

func (s service) NamedAsset(c assetCatalog, w http.ResponseWriter, r *http.Request) {
	assetHandler(s, w, r, func(in doc) (result, error) {
		app := RequestApp(r)
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			pg := AssetPage(r, in)
			return AssetList(r.Context(), s.DB, AssetPredicate(c, app, in), "(payload->>'last_updated_date') DESC NULLS LAST,seq", &pg)
		}
		return assetWrite(s, r, func(ctx context.Context, tx *sql.Tx, app, actor string) (result, error) {
			id := in.Str("id")
			creating := r.Method == http.MethodPost
			var stored doc
			if !creating {
				if !HasText(id) {
					return result{}, invalid("required params id is blank")
				}
				var err error
				stored, err = CatalogRow(ctx, tx, c, app, id)
				if err != nil {
					return result{}, err
				}
				if stored == nil {
					return result{}, invalid("invalid params, " + c.label + " is not exists.")
				}
			}
			if r.Method == http.MethodDelete {
				if c.kind == systemUser {
					if stored.Str("name") == "root" {
						return result{}, invalid("invalid params, not delete root user.")
					}
					p := AssetPredicate(userHostAssets, app, doc{"system_user_oid": stored.Str("system_user_oid")})
					relation, err := First(ctx, tx, p)
					if err != nil {
						return result{}, err
					}
					if relation != nil {
						return result{}, invalid(stored.Str("name") + " exist user host,please delete it first. ")
					}
				} else {
					if _, err := tx.ExecContext(ctx, "DELETE FROM cmdb_processes WHERE kind=$1 AND payload->>'appid'=$2 AND payload->>'process_id'=$3", hostProcessCatalog, app, stored.Str("process_id")); err != nil {
						return result{}, err
					}
				}
				if err := Remove(ctx, tx, c.kind, id); err != nil {
					return result{}, err
				}
				if c.kind == systemUser {
					return Success(assetWire(c, stored)), nil
				}
				return Success(nil), nil
			}
			d := AssetDocument(c, in)
			if creating {
				id = NewID(c.kind == systemUser)
				if c.kind == systemUser {
					d["system_user_oid"] = NewID(false)
					if d["delay_execute"] == nil {
						d["delay_execute"] = false
					}
				} else {
					d["process_id"] = NewID(false)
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
				if creating {
					if msg, ok := BusinessErrorMessage(err); ok {
						return result{}, rejected{400, msg}
					}
				}
				return result{}, err
			}
			AssetChanges(d, actor, creating)
			if err := Persist(ctx, tx, c.kind, d, true); err != nil {
				return result{}, err
			}
			return Success(assetWire(c, d)), nil
		})
	})
}

func (s service) UserHost(w http.ResponseWriter, r *http.Request) {
	assetHandler(s, w, r, func(in doc) (result, error) {
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			pg := AssetPage(r, in)
			return AssetList(r.Context(), s.DB, AssetPredicate(userHostAssets, RequestApp(r), in), "seq", &pg)
		}
		return assetWrite(s, r, func(ctx context.Context, tx *sql.Tx, app, actor string) (result, error) {
			id := in.Str("id")
			creating := r.Method == http.MethodPost
			if !creating && !HasText(id) {
				return result{}, invalid("required params id is blank.")
			}
			if creating {
				if !HasText(in.Str("host_name")) {
					return result{}, rejected{400, "bad request params, host_name is blank or not valid."}
				}
				if !accountName.MatchString(in.Str("name")) {
					return result{}, rejected{400, "bad request params, name is blank or not valid."}
				}
				if !strings.HasPrefix(in.Str("home_dir"), "/") {
					return result{}, rejected{400, "bad request params, home_dir is blank or not valid."}
				}
				p := AssetPredicate(userAssets, app, nil)
				p.Match("name", in.Str("name"))
				user, err := First(ctx, tx, p)
				if err != nil {
					return result{}, err
				}
				if user == nil {
					return result{}, invalid(fmt.Sprintf("user is not exists.name:%s,appid:%s", in.Str("name"), app))
				}
				p = AssetPredicate(userHostAssets, app, doc{"system_user_oid": user.Str("system_user_oid"), "host_name": in.Str("host_name")})
				relation, err := First(ctx, tx, p)
				if err != nil {
					return result{}, err
				}
				if relation != nil {
					return result{}, invalid("该主机已关联该用户!")
				}
				out := doc{"id": NewID(true), "appid": app, "system_user_oid": user.Str("system_user_oid"), "host_name": in["host_name"], "name": in["name"]}
				for _, key := range []string{"uid", "gid", "home_dir", "group_name"} {
					out[key] = in[key]
				}
				AssetChanges(out, actor, true)
				if err := Persist(ctx, tx, systemUserHost, out, true); err != nil {
					return result{}, err
				}
				return Success(out), nil
			}
			current, err := CatalogRow(ctx, tx, userHostAssets, app, id)
			if err != nil {
				return result{}, err
			}
			if current == nil {
				return result{}, invalid("invalid params, user is not exists.")
			}
			if r.Method == http.MethodDelete {
				if current.Str("name") == "root" {
					return result{}, invalid("删除root用户关联的机器前需要先在资产管理删除此机器")
				}
				return Success(nil), Remove(ctx, tx, systemUserHost, id)
			}
			for _, field := range []string{"host_name", "name"} {
				if in[field] != nil && JavaValue(in[field]) != JavaValue(current[field]) {
					return result{}, invalid("bad request params, " + field + " can't update.")
				}
			}
			for _, key := range []string{"uid", "gid", "home_dir", "group_name"} {
				if in[key] != nil {
					current[key] = in[key]
				}
			}
			AssetChanges(current, actor, false)
			return Success(current), Persist(ctx, tx, systemUserHost, current, true)
		})
	})
}
