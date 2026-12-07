// Package legacyagent serves the released node directory on both gateway prefixes.
package legacyagent

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"
)

//go:embed schema.sql
var Schema string

const Prefix = "/liveops/foundation/api/agent"
const BrowserPrefix = "/liveops/agent-platform/api/agent"

// RoleActionResult identifies a supervisor job and its observed outcome.
type RoleActionResult struct {
	ID      string
	Status  string
	Message string
}
type RoleScanLock func(context.Context, *sql.Tx, string) error

type NativeRoleAction func(r *http.Request, role, action string, directory int) (RoleActionResult, bool, error)

type NativeAction func(r *http.Request, action, hostname, address string) (string, bool, error)
type NativeRoleProvision func(r *http.Request, role, action, version, architecture string, directory int) (string, bool, error)

type NativeProvision func(r *http.Request, action, version, hostname, address string) (string, bool, error)

type AgentMaintenanceResult struct {
	ID         string `json:"requestId"`
	Status     string `json:"status"`
	Message    string `json:"message"`
	StatusURL  string `json:"statusUrl"`
	LogID      int    `json:"operateLogId"`
	LegacySite bool   `json:"-"`
}

type NativeAgentMaintenance func(r *http.Request, action, version string, directory int) (AgentMaintenanceResult, error)

type Service struct {
	db               *sql.DB
	provider         *lifecycleProvider
	heartbeats       *HeartbeatProvider
	nativeAction     NativeAction
	nativeProvision  NativeProvision
	agentMaintenance NativeAgentMaintenance
	nativeRole       NativeRoleProvision
	roleAction       NativeRoleAction
	scanLock         RoleScanLock
}
type doc = map[string]any
type field struct{ col, key string }

var fields = []field{{"id", "agentId"}, {"name", "name"}, {"app_id", "appId"}, {"host_ip", "hostIp"}, {"host_name", "hostName"}, {"host_arch_type", "hostArchType"}, {"state", "state"}, {"master_id", "masterId"}, {"router_id", "routerId"}, {"version", "version"}, {"enterprise_id", "enterpriseId"}, {"created_by", "createdBy"}, {"created_date", "createdDate"}, {"last_updated_by", "lastUpdatedBy"}, {"last_updated_date", "lastUpdatedDate"}, {"region", "region"}, {"network_partition", "networkPartition"}, {"tcp_port", "tcpPort"}, {"description", "description"}, {"has_proxy", "hasProxy"}}

func Register(mux *http.ServeMux, db *sql.DB, wrap func(http.Handler) http.Handler) {
	RegisterWithNativeAction(mux, db, wrap, nil)
}

func RegisterWithNativeAction(mux *http.ServeMux, db *sql.DB, wrap func(http.Handler) http.Handler, submit NativeAction) {
	RegisterWithNativeOperations(mux, db, wrap, submit, nil)
}

func RegisterWithNativeOperations(mux *http.ServeMux, db *sql.DB, wrap func(http.Handler) http.Handler, submit NativeAction, provision NativeProvision, role ...NativeRoleProvision) {
	RegisterWithHeartbeatProvider(mux, db, wrap, submit, provision, nil, role...)
}

func RegisterWithHeartbeatProvider(mux *http.ServeMux, db *sql.DB, wrap func(http.Handler) http.Handler, submit NativeAction, provision NativeProvision, provider *HeartbeatProvider, role ...NativeRoleProvision) {
	s := Service{db: db, provider: readProvider(), heartbeats: provider, nativeAction: submit, nativeProvision: provision}
	if len(role) != 0 {
		s.nativeRole = role[0]
	}
	s.register(mux, wrap)
}

// RegisterManagedRoles routes directory start/stop actions to their concrete
// role supervisors. Application service units are managed separately.
func RegisterManagedRoles(mux *http.ServeMux, db *sql.DB, wrap func(http.Handler) http.Handler, provision NativeProvision, provider *HeartbeatProvider, role NativeRoleProvision, action NativeRoleAction, scanLock RoleScanLock, maintenance ...NativeAgentMaintenance) {
	s := Service{db: db, provider: readProvider(), heartbeats: provider, nativeProvision: provision, nativeRole: role, roleAction: action, scanLock: scanLock}
	if len(maintenance) != 0 {
		s.agentMaintenance = maintenance[0]
	}
	s.register(mux, wrap)
}

func (s Service) register(mux *http.ServeMux, wrap func(http.Handler) http.Handler) {
	for _, op := range s.operations() {
		for _, gateway := range []string{"/liveops/foundation/api/", "/liveops/agent-platform/api/"} {
			var h http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				r.Body = http.MaxBytesReader(w, r.Body, 16<<20)
				var in doc
				var err error
				if op.path != "agent/upload" {
					in, err = read(r)
				}
				var out doc
				if err != nil {
					out = fail("初始化数据执行异常!" + err.Error())
				} else {
					out, err = op.call(r, in)
					if err != nil {
						out = fail("节点信息查询失败!")
					}
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(out)
			})
			if wrap != nil {
				h = wrap(h)
			}
			mux.Handle("POST "+gateway+op.path, h)
		}
	}
}
func read(r *http.Request) (doc, error) {
	if e := r.ParseForm(); e != nil {
		return nil, e
	}
	raw := r.Form.Get("body")
	if raw == "" {
		b, e := io.ReadAll(r.Body)
		if e != nil {
			return nil, e
		}
		raw = string(b)
	}
	out := doc{}
	if strings.TrimSpace(raw) != "" {
		d := json.NewDecoder(strings.NewReader(raw))
		d.UseNumber()
		if e := d.Decode(&out); e != nil {
			return nil, e
		}
	} else {
		for k, val := range r.Form {
			if len(val) > 0 {
				out[k] = val[0]
			}
		}
	}
	return out, nil
}
func fail(msg string) doc { return doc{"code": "201", "message": msg} }
func txt(v any) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}
func num(v any) int { n, _ := strconv.Atoi(txt(v)); return n }
func selectCols() string {
	out := make([]string, len(fields))
	for i, v := range fields {
		out[i] = v.col
	}
	return strings.Join(out, ",")
}
func scan(row interface{ Scan(...any) error }) (doc, error) {
	return scanFields(row, fields)
}
func pageObject(page, size, total int) doc {
	return doc{"pageNum": page, "pageSize": size, "total": total, "size": 0, "startRow": 0, "endRow": 0, "pages": 0, "prePage": 0, "nextPage": 0, "isFirstPage": false, "isLastPage": false, "hasPreviousPage": false, "hasNextPage": false, "navigatePages": 0, "navigateFirstPage": 0, "navigateLastPage": 0}
}
func (s Service) queryAgents(r *http.Request, in doc) (doc, error) {
	page, size := num(in["pageNum"]), num(in["pageSize"])
	if page < 1 {
		page = 1
	}
	if size < 1 {
		size = 15
	}
	if size > 2147483647 || page > 2147483647 {
		return fail("节点信息查询失败!"), nil
	}
	if !strings.HasSuffix(r.URL.Path, "/queryByAdmin") {
		in["appId"] = r.Header.Get("ops-appid")
	}
	var args []any
	where := " WHERE true"
	add := func(sql string, v any) {
		args = append(args, v)
		where += " AND " + strings.ReplaceAll(sql, "?", fmt.Sprintf("$%d", len(args)))
	}
	if id := num(in["agentId"]); id != 0 {
		add("id=?", id)
	}
	for _, f := range fields {
		v := in[f.key]
		if v == nil || txt(v) == "" {
			continue
		}
		switch f.key {
		case "agentId", "createdDate", "lastUpdatedDate", "tcpPort":
			continue
		case "masterId", "routerId":
			add("?=ANY(string_to_array("+f.col+",','))", txt(v))
		case "state":
			if num(v) != -1 {
				add("state=?", num(v))
			}
		default:
			add(f.col+"=?", v)
		}
	}
	if k := txt(in["keyword"]); k != "" {
		add("(host_ip ~ ? OR host_name ~ ?)", k)
	}
	if in["startTime"] != nil && in["endTime"] != nil {
		add("created_date>=?", in["startTime"])
		add("created_date<=?", in["endTime"])
	}
	var total int
	ctx := r.Context()
	if e := s.db.QueryRowContext(ctx, "SELECT count(*) FROM ap_agent_t"+where, args...).Scan(&total); e != nil {
		return nil, e
	}
	curr := page
	if total > 0 {
		curr = min(page, 1+(total-1)/size)
	}
	rows, err := s.db.QueryContext(ctx, "SELECT "+selectCols()+" FROM ap_agent_t"+where+fmt.Sprintf(" ORDER BY id DESC LIMIT $%d OFFSET $%d", len(args)+1, len(args)+2), append(args, size, int64(curr-1)*int64(size))...)
	if err != nil {
		return nil, err
	}
	nodes := []doc{}
	for rows.Next() {
		v, e := scan(rows)
		if e != nil {
			rows.Close()
			return nil, e
		}
		nodes = append(nodes, v)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	for _, node := range nodes {
		ips, names := []string{}, []string{}
		for _, raw := range strings.Split(txt(node["masterId"]), ",") {
			parent := strings.TrimSpace(raw)
			if parent == "" {
				continue
			}
			id, e := strconv.Atoi(parent)
			if e != nil {
				return fail("节点信息查询失败!"), nil
			}
			var ip, name string
			e = s.db.QueryRowContext(ctx, "SELECT coalesce(host_ip,'null'),coalesce(host_name,'null') FROM ap_master_t WHERE id=$1 AND app_id=$2", id, node["appId"]).Scan(&ip, &name)
			if errors.Is(e, sql.ErrNoRows) {
				continue
			}
			if e != nil {
				return nil, e
			}
			ips = append(ips, ip)
			names = append(names, name)
		}
		node["masterHostIp"], node["masterHostName"] = strings.Join(ips, ","), strings.Join(names, ",")
	}
	return doc{"code": "200", "data": nodes, "pageInfo": pageObject(page, size, total)}, nil
}
func (s Service) detail(r *http.Request, in doc) (doc, error) {
	if in["agentId"] == nil {
		return fail("节点id不能为空！"), nil
	}
	ctx := r.Context()
	node, err := scan(s.db.QueryRowContext(ctx, "SELECT "+selectCols()+" FROM ap_agent_t WHERE id=$1 AND app_id=$2", num(in["agentId"]), r.Header.Get("ops-appid")))
	if errors.Is(err, sql.ErrNoRows) {
		return fail("节点查询结果为空!"), nil
	}
	if err != nil {
		return nil, err
	}
	parent := strings.TrimSpace(txt(node["masterId"]))
	if parent == "" {
		return success(node), nil
	}
	id, e := strconv.Atoi(parent)
	if e != nil {
		return fail("节点信息查询失败!"), nil
	}
	var raw []byte
	err = s.db.QueryRowContext(ctx, `SELECT jsonb_strip_nulls(jsonb_build_object('masterId',id,'appId',app_id,'routerId',router_id,'name',name,'version',version,'hostName',host_name,'hostIp',host_ip,'hostArchType',host_arch_type,'state',state,'enterpriseId',enterprise_id,'pubPort',pub_port,'repPort',rep_port,'isProxy',is_proxy,'region',region,'networkPartition',network_partition,'description',description,'createdBy',created_by,'createdDate',to_char(created_date,'YYYY-MM-DD HH24:MI:SS'),'lastUpdatedBy',last_updated_by,'lastUpdatedDate',to_char(last_updated_date,'YYYY-MM-DD HH24:MI:SS'))) FROM ap_master_t WHERE id=$1 AND app_id=$2`, id, node["appId"]).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return fail("节点对应的主节点查询结果为空!"), nil
	}
	if err != nil {
		return nil, err
	}
	node["master"] = json.RawMessage(raw)
	return doc{"code": "200", "data": node}, nil
}

var hostNamePattern = regexp.MustCompile("^[a-zA-Z0-9._-]+$")

func (s Service) save(r *http.Request, in doc) (doc, error) {
	master := num(in["masterId"])
	if master == 0 {
		return fail("主节点id不能为空！"), nil
	}
	port := num(in["tcpPort"])
	if port < 1 || port > 32767 {
		return fail("TCP端口号不合法！"), nil
	}
	name, ip := txt(in["hostName"]), txt(in["hostIp"])
	if !hostNamePattern.MatchString(name) || len(name) > 64 {
		return fail("主机名称不合法！"), nil
	}
	if net.ParseIP(ip).To4() == nil {
		return fail("ip地址不合法！"), nil
	}
	ctx := r.Context()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(6071834537)"); err != nil {
		return nil, err
	}
	var duplicate bool
	for _, f := range []struct{ col, val, text string }{{"host_ip", ip, "已存在此主机ip的节点: "}, {"host_name", name, "已存在此主机名称的节点: "}} {
		if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM ap_agent_t WHERE "+f.col+"=$1)", f.val).Scan(&duplicate); err != nil {
			return nil, err
		}
		if duplicate {
			return fail(f.text + f.val), nil
		}
	}
	app := r.Header.Get("ops-appid")
	var owner string
	var router *int
	err = tx.QueryRowContext(ctx, "SELECT app_id,router_id FROM ap_master_t WHERE id=$1", master).Scan(&owner, &router)
	if errors.Is(err, sql.ErrNoRows) {
		return fail(fmt.Sprintf("未找到此主节点: id = %d", master)), nil
	}
	if err != nil {
		return nil, err
	}
	if app != owner {
		return fail(fmt.Sprintf("所选master既不属于liveops又不属于自身应用: id = %d", master)), nil
	}
	var routerID any
	if router != nil {
		routerID = strconv.Itoa(*router)
	}
	var id int
	err = tx.QueryRowContext(ctx, `INSERT INTO ap_agent_t(app_id,master_id,router_id,name,host_ip,host_name,created_by,created_date,region,network_partition,tcp_port,description,has_proxy,enterprise_id) VALUES($1,$2,$3,$4,$5,$6,$7,clock_timestamp(),$8,$9,$10,$11,$12,$13) RETURNING id`, app, strconv.Itoa(master), routerID, in["name"], ip, name, r.Header.Get("userid"), in["region"], in["networkPartition"], port, in["description"], in["hasProxy"], in["enterpriseId"]).Scan(&id)
	if err != nil {
		return nil, err
	}
	data, err := scan(tx.QueryRowContext(ctx, "SELECT "+selectCols()+" FROM ap_agent_t WHERE id=$1", id))
	if err != nil {
		return nil, err
	}
	return doc{"code": "200", "data": data}, tx.Commit()
}
func (s Service) update(r *http.Request, in doc) (doc, error) {
	id := num(in["agentId"])
	if id == 0 {
		return fail("节点id不能为空！"), nil
	}
	app := r.Header.Get("ops-appid")
	row := s.db.QueryRowContext(r.Context(), `UPDATE ap_agent_t SET network_partition=coalesce($3,network_partition),description=coalesce($4,description),region=coalesce($5,region),last_updated_date=clock_timestamp(),last_updated_by=$6 WHERE id=$1 AND app_id=$2 RETURNING `+selectCols(), id, app, in["networkPartition"], in["description"], in["region"], r.Header.Get("userid"))
	data, e := scan(row)
	if errors.Is(e, sql.ErrNoRows) {
		var other bool
		if e = s.db.QueryRowContext(r.Context(), "SELECT EXISTS(SELECT 1 FROM ap_agent_t WHERE id=$1)", id).Scan(&other); e != nil {
			return nil, e
		}
		msg := "未找到此节点"
		if other {
			msg = "无权限操作此节点"
		}
		return fail(fmt.Sprintf("%s: id = %d", msg, id)), nil
	}
	return doc{"code": "200", "data": data}, e
}
