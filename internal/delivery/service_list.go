package delivery

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
	"hiops/internal/objectstore"
	"hiops/internal/observe"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
)

//go:embed service_list.sql
var CatalogSchema string

const CatalogPrefix = httpx.LegacyPrefix + "/model/api/deploy/service/list"

type Options struct {
	ProjectID                        string
	ImportPathKeyword                string
	ImportDayCount                   int
	CredentialKey                    string
	Storage                          objectstore.ObjectStore
	Models                           ModelGateway
	CatalogModels                    CatalogModels
	OpenLibraryRead                  func(http.ResponseWriter, *http.Request, bool) (*sql.Tx, bool)
	VersionSourceDir                 string
	VersionSourceBucket              string
	ParameterImport                  ParameterImportScope
	ParameterImportSourceID          string // Optional deployment-provided source identity or revision.
	AuthorizeKittingPublish          func(*http.Request, *sql.Tx) (bool, error)
	KittingRegistryURL               string
	KittingRegistryNamespace         string
	KittingRegistryAuth              string
	KittingRegistryCACertPEM         string
	KittingRegistryAllowInsecureHTTP bool
	ResolveRegistry                  func(context.Context, *sql.Tx) (EnvironmentRegistry, error)
	TemplateTargetDir                string
	TemplateTargetBucket             string
	QueryIACPrevSpecs                func(ctx context.Context, mappings []string, projectID string) (map[string]any, error)
}
type column struct {
	key, sql, title string
	width           float64
}

var serviceCols = []column{
	{"serviceName", "service_name", "服务名称", 20}, {"serviceLevel", "service_level", "服务层级", 15}, {"appId", "app_id", "APPID", 35},
	{"templateMatch", "template_match", "模型匹配", 20}, {"deployType", "deploy_type", "模型类型", 15}, {"testType", "test_type", "拨测类型", 15},
	{"testScriptId", "test_script_id", "拨测脚本ID", 30}, {"startDelay", "start_delay", "启动延迟时间", 20}, {"startInterval", "start_interval", "启动间隔时间", 20},
	{"startTimeout", "start_timeout", "启动超时时间", 20}, {"testDelay", "test_delay", "测试延迟时间", 20}, {"testInterval", "test_interval", "测试间隔时间", 20},
	{"testMaxtime", "test_maxtime", "测试超时次数", 20}, {"description", "description", "描述", 20}, {"createdBy", "created_by", "创建人", 10},
	{"createdTime", "created_time", "创建时间", 20}, {"lastUpdatedBy", "last_updated_by", "修改人", 10}, {"lastUpdatedTime", "last_updated_time", "修改时间", 20},
}

var certReplaceCol = column{"certReplaceTemplateId", "cert_replace_template_id", "证书替换模板ID", 28}

func catalogChecksEnabled(ctx context.Context, tx *sql.Tx) bool {
	var ok bool
	if err := tx.QueryRowContext(ctx, `SELECT to_regclass('observe_checks') IS NOT NULL`).Scan(&ok); err != nil {
		return false
	}
	return ok
}

func catalogCertReplaceEnabled(ctx context.Context, tx *sql.Tx) bool {
	var ok bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM information_schema.columns
 WHERE table_schema=current_schema() AND table_name=$1 AND column_name='cert_replace_template_id'
)`, catalogTable).Scan(&ok); err != nil {
		return false
	}
	return ok
}

const serviceSort = " ORDER BY service_level ASC,service_name ASC,template_match ASC"
const catalogTable = "legacy_deploy_service_list"

var digits = regexp.MustCompile("^[0-9]*$")

func keyForService(v object) string {
	return strings.ToLower(str(v["serviceName"]) + "_" + str(v["appId"]) + "_" + str(v["templateMatch"]))
}
func (s service) registerCatalog(mux *http.ServeMux, wrap func(http.Handler) http.Handler, opts Options) {
	mount(mux, wrap, CatalogPrefix, []route{{"GET", "", false, s.catalogList}, {"POST", "", true, s.saveService}, {"PUT", "", true, s.saveService}, {"DELETE", "", false, s.deleteService}}, s, opts.Storage)
	s.registerSheets(mux, wrap, opts)
	registerModels(mux, wrap, opts)
}
func serviceBody(in object, update bool) (string, bool) {
	if update && strings.TrimSpace(str(in["id"])) == "" {
		return "id不能为空", true
	}
	if len(utf16.Encode([]rune(str(in["id"])))) > 64 {
		return "id长度不能超过64个字符", true
	}
	for _, f := range []struct {
		k, label string
		max      int
		required bool
		re       *regexp.Regexp
		pattern  string
	}{
		{"serviceName", "服务名", 64, true, cjkIdentifier, "名字只能由只能由中文、英文、数字和._-组成"}, {"serviceLevel", "服务层级", 10, true, digits, "服务层级只能由数字组成"},
		{"appId", "所属应用", 64, true, cjkIdentifier, "所属应用只能由只能由中文、英文、数字和._-组成"}, {"templateMatch", "模板匹配", 64, false, cjkIdentifier, "模板匹配只能由只能由中文、英文、数字和._-组成"},
		{"deployType", "部署类型", 64, false, nil, ""}, {"testType", "拨测类型", 64, false, nil, ""}, {"testScriptId", "测试脚本id", 64, false, cjkIdentifier, "测试脚本id只能由只能由中文、英文、数字和._-组成"},
	} {
		v := str(in[f.k])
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
	if val := str(in["deployType"]); val != "" && val != httpx.LegacyDeployTypeContainer && val != "ECS" {
		return "部署类型只能是" + httpx.LegacyDeployTypeContainer + "或者ECS", true
	}
	if val := str(in["testType"]); val != "" && val != "CHECK" && val != httpx.LegacyProbeType && val != "SCRIPT" && val != httpx.LegacyProbeType+",SCRIPT" {
		return "检查类型只能是CHECK、" + httpx.LegacyProbeType + "或者SCRIPT", true
	}
	for _, c := range serviceCols[7:13] {
		v := in[c.key]
		if v == nil || str(v) == "" {
			in[c.key] = nil
			continue
		}
		val, err := strconv.ParseInt(str(v), 10, 32)
		if err != nil {
			return "parseInt error, field : " + c.key + "  请检查参数中的JSON类型参数", true
		}
		max := int64(3600)
		if c.key == "testMaxtime" {
			max = 600
		}
		if val > max {
			return fmt.Sprintf("must be less than or equal to %d", max), true
		}
		in[c.key] = val
	}
	if len(utf16.Encode([]rune(str(in["description"])))) > 255 {
		return "描述长度不能超过255个字符", true
	}
	if certID := str(in["certReplaceTemplateId"]); certID != "" {
		if len(utf16.Encode([]rune(certID))) > 64 {
			return "证书替换模板id不能超过64个字符", true
		}
		if !cjkIdentifier.MatchString(certID) {
			return "证书替换模板id只能由中文、英文、数字和._-组成", true
		}
		in["certReplaceTemplateId"] = certID
	}
	return "", false
}
func serviceCriteria(in object) (string, []any) {
	where := " WHERE true"
	var args []any
	for _, f := range []struct{ k, sql string }{{"id", "id"}, {"serviceName", "service_name"}, {"appId", "app_id"}, {"templateMatch", "template_match"}} {
		if v := str(in[f.k]); v != "" {
			args = append(args, v)
			where += fmt.Sprintf(" AND %s=$%d", f.sql, len(args))
		}
	}
	if v := str(in["keyword"]); v != "" {
		args = append(args, v)
		where += fmt.Sprintf(" AND (service_name ~ $%[1]d OR app_id ~ $%[1]d OR template_match ~ $%[1]d OR test_script_id ~ $%[1]d)", len(args))
	}
	return where, args
}
func serviceRows(ctx context.Context, tx *sql.Tx, where, tail string, args []any) ([]object, error) {
	hasCert := catalogCertReplaceEnabled(ctx, tx)
	activeCols := serviceCols
	if hasCert {
		activeCols = append(append([]column(nil), serviceCols...), certReplaceCol)
	}
	cols := make([]string, 0, len(activeCols)+1)
	cols = append(cols, "id")
	for _, c := range activeCols {
		cols = append(cols, c.sql)
	}
	rows, err := tx.QueryContext(ctx, "SELECT "+strings.Join(cols, ",")+" FROM "+catalogTable+where+serviceSort+tail, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []object{}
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
		row := object{"id": id}
		for i, c := range activeCols {
			if value, ok := v[i].(time.Time); ok {
				row[c.key] = date(&value)
			} else if v[i] == nil && !(i >= 7 && i < 13) && c.key != "createdTime" && c.key != "lastUpdatedTime" {
				row[c.key] = ""
			} else {
				row[c.key] = v[i]
			}
		}
		row["serviceListKey"] = keyForService(row)
		out = append(out, row)
	}
	return out, rows.Err()
}
func (s service) catalogList(tx *sql.Tx, r *http.Request, _ object) (result, error) {
	query := r.URL.Query()
	page, e := strconv.ParseInt(query.Get("pageNum"), 10, 32)
	size, e2 := strconv.ParseInt(query.Get("pageSize"), 10, 32)
	if e != nil || e2 != nil {
		return systemError(), nil
	}
	if page <= 0 || size <= 0 {
		return bad("分页参数异常"), nil
	}
	filter := object{}
	for k, values := range query {
		filter[k] = strings.Join(values, ",")
	}
	where, args := serviceCriteria(filter)
	var total int64
	if err := tx.QueryRowContext(r.Context(), "SELECT count(*) FROM "+catalogTable+where, args...).Scan(&total); err != nil {
		return result{}, err
	}
	pages := (total + size - 1) / size
	if pages > 0 && page > pages {
		page = pages
	}
	tail := fmt.Sprintf(" LIMIT $%d OFFSET $%d", len(args)+1, len(args)+2)
	data, err := serviceRows(r.Context(), tx, where, tail, append(args, size, (page-1)*size))
	if err == nil && len(data) > 0 && catalogChecksEnabled(r.Context(), tx) {
		for _, row := range data {
			checks, checkErr := observe.ListChecksTx(r.Context(), tx, s.projectID, observe.ScopeService, str(row["id"]), "")
			if checkErr != nil {
				return result{}, checkErr
			}
			row["checkItems"] = checks
		}
	}
	return success(object{"pageNum": page, "pageSize": size, "total": total, "totalPage": pages, "list": data}), err
}
func putService(ctx context.Context, tx *sql.Tx, id, user string, in object, existing bool) error {
	var names, bindings, sets []string
	args := []any{id, user}
	for i, c := range serviceCols[:14] {
		args = append(args, in[c.key])
		p := fmt.Sprintf("$%d", len(args))
		names = append(names, c.sql)
		bindings = append(bindings, p)
		setting := p
		switch {
		case i < 6:
			setting = fmt.Sprintf("coalesce(nullif(%s,''),%s)", p, c.sql)
		case c.key == "description":
			setting = fmt.Sprintf("coalesce(%s,%s)", p, c.sql)
		}
		sets = append(sets, c.sql+"="+setting)
	}
	if catalogCertReplaceEnabled(ctx, tx) {
		val := str(in[certReplaceCol.key])
		args = append(args, val)
		p := fmt.Sprintf("$%d", len(args))
		names = append(names, certReplaceCol.sql)
		bindings = append(bindings, p)
		sets = append(sets, fmt.Sprintf("%s=CASE WHEN $%d<>'' THEN $%d ELSE %s END", certReplaceCol.sql, len(args), len(args), certReplaceCol.sql))
	}
	var stmt string
	if existing {
		stmt = "UPDATE " + catalogTable + " SET " + strings.Join(sets, ",") + ",last_updated_by=$2,last_updated_time=clock_timestamp() WHERE id=$1"
	} else {
		stmt = "INSERT INTO " + catalogTable + "(id,created_by,last_updated_by,created_time,last_updated_time," + strings.Join(names, ",") + ") VALUES($1,$2,$2,clock_timestamp(),clock_timestamp()," + strings.Join(bindings, ",") + ")"
	}
	_, err := tx.ExecContext(ctx, stmt, args...)
	return err
}
func lockCatalog(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(785821901652)")
	return err
}
func (s service) saveService(tx *sql.Tx, r *http.Request, in object) (result, error) {
	ctx := r.Context()
	update := r.Method == "PUT"
	if msg, invalid := serviceBody(in, update); invalid {
		return bad(msg), nil
	}
	if err := lockCatalog(ctx, tx); err != nil {
		return result{}, err
	}
	where, args := serviceCriteria(object{"serviceName": in["serviceName"], "appId": in["appId"], "templateMatch": in["templateMatch"]})
	matches, err := serviceRows(ctx, tx, where, " LIMIT 2", args)
	if err != nil {
		return result{}, err
	}
	id := str(in["id"])
	switch {
	case len(matches) > 1:
		return bad("关键字（服务名称+APPID+模型匹配）重复"), nil
	case len(matches) == 1 && !update:
		return bad("新增关键字（服务名称+APPID+模型匹配）重复"), nil
	case len(matches) == 1 && !strings.EqualFold(id, str(matches[0]["id"])):
		return bad("修改关键字（服务名称+APPID+模型匹配）重复"), nil
	}
	if !update {
		id, err = wire.NewID()
		if err != nil {
			return systemError(), nil
		}
	}
	err = putService(ctx, tx, id, actor(r), in, update)
	if err == nil && catalogChecksEnabled(ctx, tx) {
		if rawItems, hasCheckItems := in["checkItems"]; hasCheckItems {
			var defs []observe.CheckDefinition
			if rawItems != nil {
				blob, mErr := json.Marshal(rawItems)
				if mErr != nil || json.Unmarshal(blob, &defs) != nil {
					return bad("检查项格式无效"), nil
				}
			}
			if _, err = observe.UpsertServiceChecksTx(ctx, tx, s.projectID, actor(r), id, defs); err != nil {
				var badCheck *observe.CheckValidationError
				if errors.As(err, &badCheck) {
					return bad(badCheck.Message), nil
				}
				return result{}, err
			}
		} else if str(in["testType"]) != "" {
			if _, err = observe.MigrateLegacyServiceChecksTx(ctx, tx, s.projectID, actor(r)); err != nil {
				return result{}, err
			}
		}
	}
	if update {
		return success(nil), err
	}
	return success(id), err
}
func (s service) deleteService(tx *sql.Tx, r *http.Request, _ object) (result, error) {
	id := projectID(r)
	if id == "" {
		return missingID(), nil
	}
	if err := lockCatalog(r.Context(), tx); err != nil {
		return result{}, err
	}
	if catalogChecksEnabled(r.Context(), tx) {
		if err := observe.DeleteServiceChecksTx(r.Context(), tx, s.projectID, id); err != nil {
			return result{}, err
		}
	}
	_, err := tx.ExecContext(r.Context(), "DELETE FROM "+catalogTable+" WHERE id=$1", id)
	return success(nil), err
}
