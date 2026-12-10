package preparation

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
	"hiops/internal/observe"
)

//go:embed service_list.sql
var CatalogSchema string

const CatalogPrefix = httpx.LegacyPrefix + "/model/api/deploy/service/list"
const CatalogTable = "delivery_services"

var serviceCols = []wire.Column{
	{Key: "serviceName", SQL: "service_name", Title: "服务名称", Width: 20},
	{Key: "serviceLevel", SQL: "service_level", Title: "服务层级", Width: 15},
	{Key: "appId", SQL: "app_id", Title: "APPID", Width: 35},
	{Key: "templateMatch", SQL: "template_match", Title: "模型匹配", Width: 20},
	{Key: "deployType", SQL: "deploy_type", Title: "模型类型", Width: 15},
	{Key: "testType", SQL: "test_type", Title: "拨测类型", Width: 15},
	{Key: "testScriptId", SQL: "test_script_id", Title: "拨测脚本ID", Width: 30},
	{Key: "startDelay", SQL: "start_delay", Title: "启动延迟时间", Width: 20},
	{Key: "startInterval", SQL: "start_interval", Title: "启动间隔时间", Width: 20},
	{Key: "startTimeout", SQL: "start_timeout", Title: "启动超时时间", Width: 20},
	{Key: "testDelay", SQL: "test_delay", Title: "测试延迟时间", Width: 20},
	{Key: "testInterval", SQL: "test_interval", Title: "测试间隔时间", Width: 20},
	{Key: "testMaxtime", SQL: "test_maxtime", Title: "测试超时次数", Width: 20},
	{Key: "description", SQL: "description", Title: "描述", Width: 20},
	{Key: "createdBy", SQL: "created_by", Title: "创建人", Width: 10},
	{Key: "createdTime", SQL: "created_time", Title: "创建时间", Width: 20},
	{Key: "lastUpdatedBy", SQL: "last_updated_by", Title: "修改人", Width: 10},
	{Key: "lastUpdatedTime", SQL: "last_updated_time", Title: "修改时间", Width: 20},
}

var certReplaceCol = wire.Column{Key: "certReplaceTemplateId", SQL: "cert_replace_template_id", Title: "证书替换模板ID", Width: 28}
var deployTimeoutCol = wire.Column{Key: "deployTimeout", SQL: "deploy_timeout", Title: "部署超时时间", Width: 20}

func catalogChecksEnabled(ctx context.Context, tx *sql.Tx) bool {
	var ok bool
	if err := tx.QueryRowContext(ctx, `SELECT to_regclass('observe_checks') IS NOT NULL`).Scan(&ok); err != nil {
		return false
	}
	return ok
}

func catalogColumnEnabled(ctx context.Context, tx *sql.Tx, column string) bool {
	var ok bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM information_schema.columns
 WHERE table_schema=current_schema() AND table_name=$1 AND column_name=$2
)`, CatalogTable, column).Scan(&ok); err != nil {
		return false
	}
	return ok
}

func catalogCertReplaceEnabled(ctx context.Context, tx *sql.Tx) bool {
	return catalogColumnEnabled(ctx, tx, certReplaceCol.SQL)
}

func catalogDeployTimeoutEnabled(ctx context.Context, tx *sql.Tx) bool {
	return catalogColumnEnabled(ctx, tx, deployTimeoutCol.SQL)
}

const serviceSort = " ORDER BY service_level ASC,service_name ASC,template_match ASC"

var digits = regexp.MustCompile("^[0-9]*$")

func keyForService(v wire.Object) string {
	return strings.ToLower(wire.Str(v["serviceName"]) + "_" + wire.Str(v["appId"]) + "_" + wire.Str(v["templateMatch"]))
}

func RegisterCatalog(mux *http.ServeMux, base wire.Service, wrap func(http.Handler) http.Handler, opts wire.Options) {
	s := service{Service: base}
	wire.Mount(mux, wrap, CatalogPrefix, []wire.Route{
		{Method: "GET", Suffix: "", Body: false, Invoke: s.catalogList},
		{Method: "POST", Suffix: "", Body: true, Invoke: s.saveService},
		{Method: "PUT", Suffix: "", Body: true, Invoke: s.saveService},
		{Method: "DELETE", Suffix: "", Body: false, Invoke: s.deleteService},
	}, base, opts.Storage)
	s.registerSheets(mux, wrap, opts)
}

func serviceBody(in wire.Object, update bool) (string, bool) {
	if update && strings.TrimSpace(wire.Str(in["id"])) == "" {
		return "id不能为空", true
	}
	if len(utf16.Encode([]rune(wire.Str(in["id"])))) > 64 {
		return "id长度不能超过64个字符", true
	}
	for _, f := range []struct {
		k, label string
		max      int
		required bool
		re       *regexp.Regexp
		pattern  string
	}{
		{"serviceName", "服务名", 64, true, wire.CJKIdentifier, "名字只能由只能由中文、英文、数字和._-组成"},
		{"serviceLevel", "服务层级", 10, true, digits, "服务层级只能由数字组成"},
		{"appId", "所属应用", 64, true, wire.CJKIdentifier, "所属应用只能由只能由中文、英文、数字和._-组成"},
		{"templateMatch", "模板匹配", 64, false, wire.CJKIdentifier, "模板匹配只能由只能由中文、英文、数字和._-组成"},
		{"deployType", "部署类型", 64, false, nil, ""},
		{"testType", "拨测类型", 64, false, nil, ""},
		{"testScriptId", "测试脚本id", 64, false, wire.CJKIdentifier, "测试脚本id只能由只能由中文、英文、数字和._-组成"},
	} {
		v := wire.Str(in[f.k])
		if f.required && strings.TrimSpace(v) == "" {
			return f.label + "不能为空", true
		}
		if len(utf16.Encode([]rune(v))) > f.max {
			return fmt.Sprintf("%s不能超过%d个字符", f.label, f.max), true
		}
		if f.re != nil && !f.re.MatchString(v) {
			return f.pattern, true
		}
		if in[f.k] != nil {
			in[f.k] = v
		}
	}
	if val := wire.Str(in["deployType"]); val != "" && val != httpx.LegacyDeployTypeContainer && val != "ECS" {
		return "部署类型只能是" + httpx.LegacyDeployTypeContainer + "或者ECS", true
	}
	if val := wire.Str(in["testType"]); val != "" && val != "CHECK" && val != httpx.LegacyProbeType && val != "SCRIPT" && val != httpx.LegacyProbeType+",SCRIPT" {
		return "检查类型只能是CHECK、" + httpx.LegacyProbeType + "或者SCRIPT", true
	}
	for _, c := range serviceCols[7:13] {
		v := in[c.Key]
		if v == nil || wire.Str(v) == "" {
			in[c.Key] = nil
			continue
		}
		val, err := strconv.ParseInt(wire.Str(v), 10, 32)
		if err != nil {
			return "parseInt error, field : " + c.Key + "  请检查参数中的JSON类型参数", true
		}
		max := int64(3600)
		if c.Key == "testMaxtime" {
			max = 600
		}
		if val > max {
			return fmt.Sprintf("must be less than or equal to %d", max), true
		}
		in[c.Key] = val
	}
	if v := in[deployTimeoutCol.Key]; v != nil && strings.TrimSpace(wire.Str(v)) != "" {
		val, err := strconv.ParseInt(strings.TrimSpace(wire.Str(v)), 10, 32)
		if err != nil {
			return "parseInt error, field : deployTimeout  请检查参数中的JSON类型参数", true
		}
		if val < 1 || val > 604800 {
			return "部署超时时间须在 1 到 604800 秒之间", true
		}
		in[deployTimeoutCol.Key] = val
	} else {
		in[deployTimeoutCol.Key] = nil
	}
	if len(utf16.Encode([]rune(wire.Str(in["description"])))) > 255 {
		return "描述长度不能超过255个字符", true
	}
	if certID := wire.Str(in["certReplaceTemplateId"]); certID != "" {
		if len(utf16.Encode([]rune(certID))) > 64 {
			return "证书替换模板id不能超过64个字符", true
		}
		if !wire.CJKIdentifier.MatchString(certID) {
			return "证书替换模板id只能由中文、英文、数字和._-组成", true
		}
		in["certReplaceTemplateId"] = certID
	}
	return "", false
}

func serviceCriteria(in wire.Object) (string, []any) {
	where := " WHERE true"
	var args []any
	for _, f := range []struct{ k, sql string }{{"id", "id"}, {"serviceName", "service_name"}, {"appId", "app_id"}, {"templateMatch", "template_match"}} {
		if v := wire.Str(in[f.k]); v != "" {
			args = append(args, v)
			where += fmt.Sprintf(" AND %s=$%d", f.sql, len(args))
		}
	}
	if v := wire.Str(in["keyword"]); v != "" {
		args = append(args, v)
		where += fmt.Sprintf(" AND (service_name ~ $%[1]d OR app_id ~ $%[1]d OR template_match ~ $%[1]d OR test_script_id ~ $%[1]d)", len(args))
	}
	return where, args
}

func serviceRows(ctx context.Context, tx *sql.Tx, where, tail string, args []any) ([]wire.Object, error) {
	hasCert := catalogCertReplaceEnabled(ctx, tx)
	hasDeployTimeout := catalogDeployTimeoutEnabled(ctx, tx)
	activeCols := append([]wire.Column(nil), serviceCols...)
	if hasCert {
		activeCols = append(activeCols, certReplaceCol)
	}
	if hasDeployTimeout {
		activeCols = append(activeCols, deployTimeoutCol)
	}
	cols := make([]string, 0, len(activeCols)+1)
	cols = append(cols, "id")
	for _, c := range activeCols {
		cols = append(cols, c.SQL)
	}
	rows, err := tx.QueryContext(ctx, "SELECT "+strings.Join(cols, ",")+" FROM "+CatalogTable+where+serviceSort+tail, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []wire.Object{}
	for rows.Next() {
		var id string
		v := make([]any, len(activeCols))
		dest := []any{&id}
		for i := range v {
			dest = append(dest, &v[i])
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		row := wire.Object{"id": id}
		for i, c := range activeCols {
			if value, ok := v[i].(time.Time); ok {
				row[c.Key] = wire.Date(&value)
			} else if v[i] == nil && !(i >= 7 && i < 13) && c.Key != "createdTime" && c.Key != "lastUpdatedTime" && c.Key != deployTimeoutCol.Key {
				row[c.Key] = ""
			} else {
				row[c.Key] = v[i]
			}
		}
		row["serviceListKey"] = keyForService(row)
		out = append(out, row)
	}
	return out, rows.Err()
}

func (s service) catalogList(tx *sql.Tx, r *http.Request, _ wire.Object) (wire.Result, error) {
	query := r.URL.Query()
	page, e := strconv.ParseInt(query.Get("pageNum"), 10, 32)
	size, e2 := strconv.ParseInt(query.Get("pageSize"), 10, 32)
	if e != nil || e2 != nil {
		return wire.SystemError(), nil
	}
	if page <= 0 || size <= 0 {
		return wire.Bad("分页参数异常"), nil
	}
	filter := wire.Object{}
	for k, values := range query {
		filter[k] = strings.Join(values, ",")
	}
	where, args := serviceCriteria(filter)
	var total int64
	if err := tx.QueryRowContext(r.Context(), "SELECT count(*) FROM "+CatalogTable+where, args...).Scan(&total); err != nil {
		return wire.Result{}, err
	}
	pages := (total + size - 1) / size
	if pages > 0 && page > pages {
		page = pages
	}
	tail := fmt.Sprintf(" LIMIT $%d OFFSET $%d", len(args)+1, len(args)+2)
	data, err := serviceRows(r.Context(), tx, where, tail, append(args, size, (page-1)*size))
	if err == nil && len(data) > 0 && catalogChecksEnabled(r.Context(), tx) {
		for _, row := range data {
			checks, checkErr := observe.ListChecksTx(r.Context(), tx, s.ProjectID, observe.ScopeService, wire.Str(row["id"]), "")
			if checkErr != nil {
				return wire.Result{}, checkErr
			}
			row["checkItems"] = checks
		}
	}
	return wire.Success(wire.Object{"pageNum": page, "pageSize": size, "total": total, "totalPage": pages, "list": data}), err
}

func putService(ctx context.Context, tx *sql.Tx, id, user string, in wire.Object, existing bool) error {
	var names, bindings, sets []string
	args := []any{id, user}
	for i, c := range serviceCols[:14] {
		args = append(args, in[c.Key])
		p := fmt.Sprintf("$%d", len(args))
		names = append(names, c.SQL)
		bindings = append(bindings, p)
		setting := p
		switch {
		case i < 6:
			setting = fmt.Sprintf("coalesce(nullif(%s,''),%s)", p, c.SQL)
		case c.Key == "description":
			setting = fmt.Sprintf("coalesce(%s,%s)", p, c.SQL)
		}
		sets = append(sets, c.SQL+"="+setting)
	}
	if catalogCertReplaceEnabled(ctx, tx) {
		val := wire.Str(in[certReplaceCol.Key])
		args = append(args, val)
		p := fmt.Sprintf("$%d", len(args))
		names = append(names, certReplaceCol.SQL)
		bindings = append(bindings, p)
		sets = append(sets, fmt.Sprintf("%s=CASE WHEN $%d<>'' THEN $%d ELSE %s END", certReplaceCol.SQL, len(args), len(args), certReplaceCol.SQL))
	}
	if catalogDeployTimeoutEnabled(ctx, tx) {
		args = append(args, in[deployTimeoutCol.Key])
		p := fmt.Sprintf("$%d", len(args))
		names = append(names, deployTimeoutCol.SQL)
		bindings = append(bindings, p)
		sets = append(sets, deployTimeoutCol.SQL+"="+p)
	}
	var stmt string
	if existing {
		stmt = "UPDATE " + CatalogTable + " SET " + strings.Join(sets, ",") + ",last_updated_by=$2,last_updated_time=clock_timestamp() WHERE id=$1"
	} else {
		stmt = "INSERT INTO " + CatalogTable + "(id,created_by,last_updated_by,created_time,last_updated_time," + strings.Join(names, ",") + ") VALUES($1,$2,$2,clock_timestamp(),clock_timestamp()," + strings.Join(bindings, ",") + ")"
	}
	_, err := tx.ExecContext(ctx, stmt, args...)
	return err
}

func LockCatalog(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(785821901652)")
	return err
}

func (s service) saveService(tx *sql.Tx, r *http.Request, in wire.Object) (wire.Result, error) {
	ctx := r.Context()
	update := r.Method == "PUT"
	if msg, invalid := serviceBody(in, update); invalid {
		return wire.Bad(msg), nil
	}
	if err := LockCatalog(ctx, tx); err != nil {
		return wire.Result{}, err
	}
	where, args := serviceCriteria(wire.Object{"serviceName": in["serviceName"], "appId": in["appId"], "templateMatch": in["templateMatch"]})
	matches, err := serviceRows(ctx, tx, where, " LIMIT 2", args)
	if err != nil {
		return wire.Result{}, err
	}
	id := wire.Str(in["id"])
	switch {
	case len(matches) > 1:
		return wire.Bad("关键字（服务名称+APPID+模型匹配）重复"), nil
	case len(matches) == 1 && !update:
		return wire.Bad("新增关键字（服务名称+APPID+模型匹配）重复"), nil
	case len(matches) == 1 && !strings.EqualFold(id, wire.Str(matches[0]["id"])):
		return wire.Bad("修改关键字（服务名称+APPID+模型匹配）重复"), nil
	}
	if !update {
		id, err = wire.NewID()
		if err != nil {
			return wire.SystemError(), nil
		}
	}
	err = putService(ctx, tx, id, wire.Actor(r), in, update)
	if err == nil && catalogChecksEnabled(ctx, tx) {
		if rawItems, hasCheckItems := in["checkItems"]; hasCheckItems {
			var defs []observe.CheckDefinition
			if rawItems != nil {
				blob, mErr := json.Marshal(rawItems)
				if mErr != nil || json.Unmarshal(blob, &defs) != nil {
					return wire.Bad("检查项格式无效"), nil
				}
			}
			if _, err = observe.UpsertServiceChecksTx(ctx, tx, s.ProjectID, wire.Actor(r), id, defs); err != nil {
				var badCheck *observe.CheckValidationError
				if errors.As(err, &badCheck) {
					return wire.Bad(badCheck.Message), nil
				}
				return wire.Result{}, err
			}
		} else if wire.Str(in["testType"]) != "" {
			if _, err = observe.MigrateLegacyServiceChecksTx(ctx, tx, s.ProjectID, wire.Actor(r)); err != nil {
				return wire.Result{}, err
			}
		}
	}
	if update {
		return wire.Success(nil), err
	}
	return wire.Success(id), err
}

func (s service) deleteService(tx *sql.Tx, r *http.Request, _ wire.Object) (wire.Result, error) {
	id := wire.ProjectID(r)
	if id == "" {
		return wire.MissingID(), nil
	}
	if err := LockCatalog(r.Context(), tx); err != nil {
		return wire.Result{}, err
	}
	if catalogChecksEnabled(r.Context(), tx) {
		if err := observe.DeleteServiceChecksTx(r.Context(), tx, s.ProjectID, id); err != nil {
			return wire.Result{}, err
		}
	}
	_, err := tx.ExecContext(r.Context(), "DELETE FROM "+CatalogTable+" WHERE id=$1", id)
	return wire.Success(nil), err
}
