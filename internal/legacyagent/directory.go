package legacyagent

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

//go:embed directory.sql
var DirectorySchema string

type table struct {
	name, label, idError, accessError string
	fields                            []field
}

var historyFields = []field{
	{"created_by", "createdBy"}, {"created_date", "createdDate"},
	{"last_updated_by", "lastUpdatedBy"}, {"last_updated_date", "lastUpdatedDate"},
}

func columns(spec string) []field {
	words := strings.Fields(spec)
	out := make([]field, 0, len(words)+len(historyFields))
	for _, key := range words {
		column := strings.Builder{}
		for _, c := range key {
			if c >= 'A' && c <= 'Z' {
				column.WriteByte('_')
				c += 'a' - 'A'
			}
			column.WriteRune(c)
		}
		out = append(out, field{column.String(), key})
	}
	return append(out, historyFields...)
}

var (
	groups   = table{"ap_host_group_t", "host group", "主机组id不能为空！", "未找到此主机组或无权限操作此主机组", columns("name label enterpriseId description")}
	business = table{"ap_business_t", "business model", "业务模型id不能为空！", "未找到此业务模型或无权限操作此业务模型", columns("name enterpriseId description")}
	plugins  = table{"ap_plugin_t", "plugin model", "插件模型id不能为空！", "未找到此插件模型或无权限操作此插件模型", columns("name processName port execInstall execUninstall execReinstall execRestart execStop fileName fileUrl fileSize monitorCpu monitorMemory monitorEffect autoPull enterpriseId description")}
	logs     = table{"ap_operate_log_t", "operateLog", "操作日志id不能为空！", "没有对应的操作信息数据，id:", columns("targetType targetId operateType operateResult operateLog enterpriseId hostIp hostName pluginName")}
	routers  = table{"ap_router_t", "router", "路由id不能为空！", "未找到此路由或无权限操作此路由", columns("parentId name version hostName hostIp hostArchType state enterpriseId tcpPort httpPort region networkPartition description")}
	masters  = table{"ap_master_t", "master", "主节点id不能为空！", "未找到此主节点或无权限操作此主节点", columns("routerId name version hostName hostIp hostArchType state enterpriseId pubPort repPort isProxy region networkPartition description")}
)

func (t table) idKey() string {
	switch t.name {
	case groups.name:
		return "hostGroupId"
	case business.name:
		return "businessId"
	case plugins.name:
		return "pluginId"
	case logs.name:
		return "operateLogId"
	case agentTable.name:
		return "agentId"
	case routers.name:
		return "routerId"
	default:
		return "masterId"
	}
}

type queryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func success(data any) doc { return doc{"code": "200", "data": data} }

func message(msg string) doc { return doc{"code": "200", "message": msg} }

func app(r *http.Request) string { return r.Header.Get("ops-appid") }

func actor(r *http.Request) string { return r.Header.Get("userid") }

func docColumns(list []field, alias string) string {
	out := make([]string, 0, len(list))
	for _, f := range list {
		out = append(out, alias+f.col)
	}
	return strings.Join(out, ",")
}

func (t table) allFields() []field {
	return append([]field{{"id", t.idKey()}, {"app_id", "appId"}}, t.fields...)
}

func scanFields(row interface{ Scan(...any) error }, list []field) (doc, error) {
	cols := make([]any, len(list))
	args := make([]any, len(list))
	for i := range args {
		args[i] = &cols[i]
	}
	if err := row.Scan(args...); err != nil {
		return nil, err
	}
	out := doc{}
	for i, f := range list {
		if v := cols[i]; v != nil {
			if date, ok := v.(time.Time); ok {
				v = date.Format("2006-01-02 15:04:05")
			}
			out[f.key] = v
		}
	}
	return out, nil
}

func readDocs(rows *sql.Rows, list []field) ([]doc, error) {
	defer rows.Close()
	out := []doc{}
	for rows.Next() {
		row, err := scanFields(rows, list)
		if err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

func (t table) row(r *http.Request, db queryer, id int) (doc, error) {
	list := t.allFields()
	row := db.QueryRowContext(r.Context(), "SELECT "+docColumns(list, "")+" FROM "+t.name+" WHERE app_id=$1 AND id=$2", app(r), id)
	return scanFields(row, list)
}

func dirPage(in doc) (int, int) {
	page, size := num(in["pageNum"]), num(in["pageSize"])
	if page < 1 {
		page = 1
	}
	if size < 1 {
		size = 15
	}
	return page, size
}

func (t table) list(r *http.Request, db queryer, in doc) ([]doc, doc, error) {
	page, size := dirPage(in)
	if page > 2147483647 || size > 2147483647 {
		return nil, nil, fmt.Errorf("invalid pagination")
	}
	list := t.allFields()
	args := []any{app(r)}
	where := []string{"app_id=$1"}
	add := func(column, op string, val any) {
		args = append(args, val)
		where = append(where, column+op+fmt.Sprintf("$%d", len(args)))
	}
	for _, f := range list {
		val := in[f.key]
		if f.key == "appId" || val == nil || (f.key == "state" && num(val) == -1) {
			continue
		}
		add(f.col, "=", val)
	}
	if term := txt(in["keyword"]); term != "" && (t.name == routers.name || t.name == masters.name || t.name == logs.name) {
		args = append(args, term)
		where = append(where, fmt.Sprintf("(host_ip ~ $%[1]d OR host_name ~ $%[1]d)", len(args)))
	}
	if in["startTime"] != nil && in["endTime"] != nil {
		add("created_date", ">=", in["startTime"])
		add("created_date", "<=", in["endTime"])
	}
	condition := " WHERE " + strings.Join(where, " AND ")
	ctx := r.Context()
	var total int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM "+t.name+condition, args...).Scan(&total); err != nil {
		return nil, nil, err
	}
	if total == 0 {
		return []doc{}, pageObject(page, size, 0), nil
	}
	curr := min(page, 1+(total-1)/size)
	rows, err := db.QueryContext(ctx, "SELECT "+docColumns(list, "")+" FROM "+t.name+condition+
		fmt.Sprintf(" ORDER BY id DESC LIMIT $%d OFFSET $%d", len(args)+1, len(args)+2), append(args, size, int64(curr-1)*int64(size))...)
	if err != nil {
		return nil, nil, err
	}
	data, err := readDocs(rows, list)
	return data, pageObject(page, size, total), err
}

const AgentMaintenanceLogPrefix = "agent-maintenance:"

func (t table) write(r *http.Request, db queryer, in doc, id int) (doc, error) {
	if marker := txt(in["operateLog"]); t.name == logs.name && (marker == heartbeatDiscovery || strings.HasPrefix(marker, AgentMaintenanceLogPrefix)) {
		return nil, errors.New("reserved node operation receipt")
	}
	args := []any{}
	values, names := []string{}, []string{}
	for _, f := range t.fields {
		value := in[f.key]
		switch f.key {
		case "createdBy":
			if id == 0 {
				value = actor(r)
			}
		case "createdDate":
			if id == 0 {
				value = time.Now().UTC()
			}
		case "lastUpdatedBy":
			if id != 0 {
				value = actor(r)
			}
		case "lastUpdatedDate":
			if id != 0 {
				value = time.Now().UTC()
			}
		}
		if value != nil {
			args = append(args, value)
			values = append(values, fmt.Sprintf("$%d", len(args)))
			names = append(names, f.col)
		}
	}
	ctx := r.Context()
	list := t.allFields()
	var row *sql.Row
	args = append(args, app(r))
	scope := fmt.Sprintf("$%d", len(args))
	if id == 0 {
		row = db.QueryRowContext(ctx, "INSERT INTO "+t.name+"("+strings.Join(names, ",")+",app_id) VALUES("+
			strings.Join(values, ",")+","+scope+") RETURNING "+docColumns(list, ""), args...)
	} else {
		for i := range names {
			names[i] += "=" + values[i]
		}
		args = append(args, id)
		protected := ""
		if t.name == logs.name {
			protected = " AND operate_log IS DISTINCT FROM 'heartbeat-discovery' AND coalesce(operate_log,'') NOT LIKE '" + AgentMaintenanceLogPrefix + "%'"
		}
		row = db.QueryRowContext(ctx, "UPDATE "+t.name+" SET "+strings.Join(names, ",")+
			" WHERE app_id="+scope+fmt.Sprintf(" AND id=$%d", len(args))+protected+" RETURNING "+docColumns(list, ""), args...)
	}
	return scanFields(row, list)
}

func tableDenied(t table, id int) doc {
	return fail(fmt.Sprintf("%s: id = %d", t.accessError, id))
}

func (s Service) directorySave(r *http.Request, t table, in doc) (doc, error) {
	out, err := t.write(r, s.db, in, 0)
	if err != nil {
		return fail("save " + t.label + " fail!"), nil
	}
	return success(out), nil
}

func (s Service) directoryUpdate(r *http.Request, t table, in doc) (doc, error) {
	id := num(in[t.idKey()])
	if id == 0 {
		return fail(t.idError), nil
	}
	out, err := t.write(r, s.db, in, id)
	if errors.Is(err, sql.ErrNoRows) {
		return tableDenied(t, id), nil
	}
	if err != nil {
		return fail("update " + t.label + " fail!"), nil
	}
	return success(out), nil
}

func (s Service) directoryDelete(r *http.Request, t table, in doc) (doc, error) {
	id := num(in[t.idKey()])
	if id == 0 {
		return fail(t.idError), nil
	}
	var actual int
	protected := ""
	if t.name == logs.name {
		protected = " AND operate_log IS DISTINCT FROM 'heartbeat-discovery' AND coalesce(operate_log,'') NOT LIKE '" + AgentMaintenanceLogPrefix + "%'"
	}
	err := s.db.QueryRowContext(r.Context(), "DELETE FROM "+t.name+" WHERE id=$1 AND app_id=$2"+protected+" RETURNING id", id, app(r)).Scan(&actual)
	if errors.Is(err, sql.ErrNoRows) {
		return tableDenied(t, id), nil
	}
	if err != nil {
		return fail("delete " + t.label + " fail!"), nil
	}
	return message("delete " + t.label + " success"), nil
}

func array(v any) []any {
	switch items := v.(type) {
	case []any:
		return items
	case string:
		var values []any
		if json.Unmarshal([]byte(items), &values) == nil {
			return values
		}
	}
	return nil
}
