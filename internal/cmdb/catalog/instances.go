package catalog

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const mutationLock int64 = 516462756493

const instancePrefix = Prefix + "/modelinstance"

var builtinInstanceNames = map[string]string{"m_biz": "业务", "m_set": "集群", "m_module": "模块", "m_tenant": "企业", "m_region": "区域", "m_security_area": "安全域"}

func instanceKind(model string) string { return "cmdb_" + model + "_t" }
func (s service) registerInstances(mux *http.ServeMux, wrap func(http.Handler) http.Handler) {
	for _, rule := range []struct{ method, path string }{{"GET", "/list"}, {"GET", "/detail"}, {"POST", ""}, {"PUT", ""}, {"DELETE", ""}} {
		var h http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { s.instanceRequest(w, r, rule.path) })
		if wrap != nil {
			h = wrap(h)
		}
		key := rule.method + " " + instancePrefix + rule.path
		mux.Handle(key, h)
		mux.Handle(key+"/{$}", h)
	}
}
func (s service) instanceRequest(w http.ResponseWriter, r *http.Request, path string) {
	in := doc{}
	if r.Method == "GET" || r.Method == "HEAD" || r.Method == "DELETE" {
		for k, v := range r.URL.Query() {
			if len(v) > 0 {
				in[k] = v[0]
			}
		}
	} else if err := decodeJSON(w, r, &in); err != nil || in == nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if r.Method == "GET" || r.Method == "HEAD" {
		out, e := s.readInstances(r, in, path == "/detail")
		if e != nil {
			out = failure(e)
		}
		writeJSON(w, r, out)
		return
	}
	tx, err := s.beginMutation(r.Context())
	if err != nil {
		writeJSON(w, r, failure(err))
		return
	}
	defer tx.Rollback()
	if s.Permissions && path == "" {
		op := map[string]string{"POST": "save", "PUT": "update", "DELETE": "delete"}[r.Method]
		var granted bool
		var e error
		if s.AuthorizeResource != nil {
			granted, e = s.AuthorizeResource(r.Context(), r, in.str("model_id"), op)
		} else {
			granted, e = instanceGrant(r.Context(), tx, r.Header.Get("userid"), in.str("model_id"), op)
		}
		if e != nil {
			writeJSON(w, r, failure(e))
			return
		}
		if !granted {
			writeJSON(w, r, failure(rejected{400, "暂无修改权限!"}))
			return
		}
	}
	var data any
	if isMasterDataModel(in.str("model_id")) {
		writeJSON(w, r, failure(rejected{400, "企业、区域、安全域已统一由基础数据维护，请在「配置管理 › 基础数据」操作"}))
		return
	}
	switch {
	case r.Method == "DELETE":
		err = deleteInstance(r.Context(), tx, in)
	case r.Method == "POST":
		in["appid"] = requestApp(r)
		in["created_by"] = r.Header.Get("userid")
		in["last_updated_by"] = r.Header.Get("userid")
		in["inst_id"] = newID(false)
		delete(in, "id")
		err = validateInstance(r.Context(), tx, in)
		if err == nil {
			err = saveInstance(r.Context(), tx, in)
		}
		data = in
	case r.Method == "PUT":
		in["last_updated_by"] = r.Header.Get("userid")
		err = patchInstance(r.Context(), tx, in)
		data = in
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		writeJSON(w, r, failure(err))
		return
	}
	out := success(data)
	if row, ok := data.(doc); ok {
		out.Total = int64(len(row))
	}
	writeJSON(w, r, out)
}
func (s service) readInstances(r *http.Request, in doc, detail bool) (result, error) {
	model := in.str("model_id")
	if model == "" && !detail {
		return result{}, invalid("")
	}
	targetModel := model
	if detail {
		kind := in.str("association_type")
		if kind == "" || model == "" {
			return result{}, invalid("")
		}
		parts := strings.Split(kind, "_bk_mainline_")
		peer := parts[0]
		if model == peer {
			if len(parts) < 2 || parts[1] == "" {
				return result{}, invalid("1")
			}
			peer = parts[1]
		}
		targetModel = peer
		if in["inst_id"] == nil {
			return result{}, invalid("value cannot be null")
		}
	}
	page := pageInfo{PageNumber: 1, PageSize: 10}
	for _, item := range []struct {
		k string
		v *int
	}{{"pageNumber", &page.PageNumber}, {"pageSize", &page.PageSize}} {
		if val := in.str(item.k); val != "" {
			n, err := strconv.ParseInt(val, 10, 32)
			if err != nil {
				return result{}, rejected{201, err.Error()}
			}
			if n > 0 {
				*item.v = int(n)
			}
		}
	}
	page.Start = int(int32(page.PageNumber-1) * int32(page.PageSize))
	if isMasterDataModel(targetModel) {
		levels, err := readMasterDataLevels(r.Context(), s.DB, requestApp(r))
		if err != nil {
			return result{}, err
		}
		all := levels[targetModel]
		filtered := make([]doc, 0, len(all))
		for _, row := range all {
			if detail {
				if row.str("belong") != in.str("inst_id") {
					continue
				}
			} else {
				if v := in.str("inst_id"); v != "" && row.str("inst_id") != v {
					continue
				}
				if v := in.str("belong"); v != "" && row.str("belong") != v {
					continue
				}
				if k := in.str("keyword"); hasText(k) {
					if !strings.Contains(row.str("account_id"), k) && !strings.Contains(row.str("obj_name"), k) {
						continue
					}
				}
			}
			filtered = append(filtered, row)
		}
		page.TotalSize = int64(len(filtered))
		start := page.Start
		if start < 0 {
			start = 0
		}
		if start > len(filtered) {
			start = len(filtered)
		}
		end := start + page.PageSize
		if end > len(filtered) {
			end = len(filtered)
		}
		out := success(filtered[start:end])
		out.PageInfo = &page
		return out, nil
	}
	p := where(instanceKind(targetModel))
	if detail {
		p.match("belong", in.str("inst_id"))
	} else {
		p.optional("inst_id", in.str("inst_id"))
		p.optional("belong", in.str("belong"))
		if k := in.str("keyword"); hasText(k) {
			p.Args = append(p.Args, wildcard(k))
			p.Conditions = append(p.Conditions, fmt.Sprintf("(payload->>'account_id' LIKE $%[1]d OR payload->>'obj_name' LIKE $%[1]d)", len(p.Args)))
		}
	}
	if err := s.DB.QueryRowContext(r.Context(), "SELECT count(*) FROM legacy_cmdb_documents WHERE "+p.sql(), p.Args...).Scan(&page.TotalSize); err != nil {
		return result{}, err
	}
	records, err := many(r.Context(), s.DB, p, "seq", page.PageSize, (page.PageNumber-1)*page.PageSize)
	out := success(records)
	out.PageInfo = &page
	return out, err
}
func validateInstance(ctx context.Context, tx *sql.Tx, in doc) error {
	if in["model_id"] == nil {
		return invalid("")
	}
	model := in.str("model_id")
	if !hasText(model) {
		return rejected{400, "required params model_id is blank."}
	}
	p := where(models)
	p.match("uniqueId", model)
	p.add("(payload->>'appid' IN ('cmdb_system',?) OR payload->>'scope'='0')", in.str("appid"))
	row, err := first(ctx, tx, p)
	if err != nil {
		return err
	}
	if row == nil {
		return rejected{400, "required params modelId is not exist."}
	}
	isNative := row["native_model"] == true
	for _, key := range []string{"obj_name", "account_id", "association_type"} {
		if key == "association_type" && (model == "m_security_area" || model == "m_module" || isNative) {
			continue
		}
		if key == "account_id" && isNative && in["external_key"] != nil && hasText(fmt.Sprint(in["external_key"])) {
			in["account_id"] = fmt.Sprint(in["external_key"])
			continue
		}
		if in[key] == nil || !hasText(fmt.Sprint(in[key])) {
			return rejected{400, "required params " + key + " is blank."}
		}
	}
	return nil
}
func isColumnRequired(row doc) bool {
	if b, ok := row["required"].(bool); ok {
		return b
	}
	return strings.EqualFold(strings.TrimSpace(fmt.Sprint(row["required"])), "true")
}
func applyColumns(ctx context.Context, tx *sql.Tx, in doc, creating bool) error {
	p := where(columns)
	p.match("uniqueId", in.str("model_id"))
	rows, err := many(ctx, tx, p, "COALESCE((payload->>'order')::integer,0),seq", 9999, 0)
	if err != nil {
		return err
	}
	for _, row := range rows {
		key := row.str("propertyId")
		rawVal, present := in[key]
		if !present || rawVal == nil || (strings.TrimSpace(fmt.Sprint(rawVal)) == "" && row["fieldType"] != nil) {
			if isColumnRequired(row) && (creating || present) {
				if !present || rawVal == nil || strings.TrimSpace(fmt.Sprint(rawVal)) == "" {
					return rejected{400, "缺少必填属性 " + key}
				}
			}
			if !present || rawVal == nil {
				continue
			}
		}
		v := fmt.Sprint(rawVal)
		t := strings.ToLower(strings.TrimSpace(fmt.Sprint(row["fieldType"])))
		valueType := strings.ToLower(strings.TrimSpace(row.str("valueType")))
		switch t {
		case "1", "2":
			bits := 64
			if t == "1" {
				bits = 32
			}
			x, e := strconv.ParseInt(v, 10, bits)
			if e != nil {
				return invalid(fmt.Sprintf("For input string: %q", v))
			}
			in[key] = x
		case "3", "number":
			x, e := strconv.ParseFloat(v, 64)
			if e != nil || math.IsNaN(x) || math.IsInf(x, 0) {
				return invalid(fmt.Sprintf("For input string: %q", v))
			}
			in[key] = x
		case "4", "boolean":
			switch b := rawVal.(type) {
			case bool:
				in[key] = b
			case string:
				switch strings.ToLower(strings.TrimSpace(b)) {
				case "true":
					in[key] = true
				case "false":
					in[key] = false
				default:
					return invalid("属性类型错误 " + key)
				}
			default:
				return invalid("属性类型错误 " + key)
			}
		case "5":
			var year, month, day int
			if _, e := fmt.Sscanf(v, "%d-%d-%d", &year, &month, &day); e == nil {
				in[key] = time.Date(year, time.Month(month), day, 0, 0, 0, 0, time.Local).UnixMilli()
			} else {
				in[key] = nil
			}
		default:
			if valueType == "text" {
				s, ok := rawVal.(string)
				if !ok || len(s) > 8192 {
					return invalid("属性类型错误 " + key)
				}
				in[key] = s
			} else {
				in[key] = v
			}
		}
	}
	return nil
}
func saveInstance(ctx context.Context, tx *sql.Tx, in doc) error {
	model := in.str("model_id")
	now := stamp()
	in["created_date"], in["last_updated_date"] = now, now
	if name, ok := builtinInstanceNames[model]; ok {
		in["obj_id"], in["inst_name"] = model, name
	}
	if err := applyColumns(ctx, tx, in, true); err != nil {
		return err
	}
	in["id"] = newID(true)
	return persist(ctx, tx, instanceKind(model), in, true)
}
func patchInstance(ctx context.Context, tx *sql.Tx, in doc) error {
	if in["id"] == nil {
		return invalid("The id can not be null.")
	}
	id := in.str("id")
	kind := instanceKind(in.str("model_id"))
	row, err := byID(ctx, tx, kind, id)
	if err != nil {
		return err
	}
	if row == nil {
		return invalid("invalid params, property is not exists.")
	}
	in["last_updated_date"] = stamp()
	delete(in, "id")
	if err = applyColumns(ctx, tx, in, false); err != nil {
		return err
	}
	patch := doc{"id": id}
	for k, v := range in {
		patch[k] = v
	}
	return persist(ctx, tx, kind, patch, false)
}
func deleteInstance(ctx context.Context, tx *sql.Tx, in doc) error {
	if in["id"] == nil {
		return invalid("The id can not be null.")
	}
	id := in.str("id")
	if !hasText(id) {
		return invalid("required params uniqunId is blank")
	}
	model := in.str("model_id")
	kind := instanceKind(model)
	row, err := byID(ctx, tx, kind, id)
	if err != nil {
		return err
	}
	if row == nil {
		return invalid("invalid params, property is not exists.")
	}
	if err = remove(ctx, tx, kind, id); err != nil {
		return err
	}
	child := map[string]string{"m_biz": "m_set", "m_set": "m_module"}[model]
	if child == "" {
		return nil
	}
	grand := map[string]string{"m_biz": "m_module"}[model]
	if grand != "" {
		_, err = tx.ExecContext(ctx, `DELETE FROM legacy_cmdb_documents WHERE kind=$1 AND payload->>'belong' IN (SELECT payload->>'inst_id' FROM legacy_cmdb_documents WHERE kind=$2 AND payload->>'belong'=$3 ORDER BY seq LIMIT 9999)`, instanceKind(grand), instanceKind(child), row.str("inst_id"))
		if err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, "DELETE FROM legacy_cmdb_documents WHERE kind=$1 AND payload->>'belong'=$2", instanceKind(child), row.str("inst_id"))
	return err
}
