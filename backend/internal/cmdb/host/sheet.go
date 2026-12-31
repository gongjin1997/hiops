package host

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/lib/pq"

	"hiops/internal/cmdb/hostref"
	"hiops/internal/cmdb/masterdata"
	"hiops/internal/cmdb/topology"
	"hiops/internal/envapi"
	"hiops/internal/httpx"
	"hiops/internal/sheet"
	"hiops/internal/store"
)

// 表格里写中文，存的时候换成编码。
var lifecycleNames = map[string]string{Planned: "规划中", Active: "使用中", Maintenance: "维护中", Retired: "已退役"}

// hostTable 是主机表格的列。可选值取自当前环境的基础数据和业务拓扑。
func hostTable(master masterdata.Data, tree topology.Directory) sheet.Table {
	return sheet.Table{Name: "主机资产", Limit: 2000, Columns: []sheet.Column{
		{Key: "hostName", Title: "主机名", Width: 24, Must: true, Note: "字母、数字、点、下划线和短横线，不超过 32 个字符，在用的主机不能重名。"},
		{Key: "address", Title: "IP 地址", Width: 18, Must: true, Note: "一个地址只能登记一台在用的主机。"},
		{Key: "lifecycleStatus", Title: "生命周期", Width: 12, Options: []string{"规划中", "使用中", "维护中"}, Note: "不填按“使用中”登记。退役和恢复请在主机资产里操作。"},
		{Key: "regionId", Title: "区域", Width: 18, Options: master.Names(masterdata.Region), Note: "不填时按区域规则自动归类。"},
		{Key: "securityZoneId", Title: "安全域", Width: 18, Options: master.Names(masterdata.Zone), Note: "要在所填的区域里。"},
		{Key: "topologyNodeId", Title: "业务节点", Width: 32, Options: tree.Labels(), Note: "从最上层写起，用斜杠隔开，比如“电商 / 订单 / 网关”；没有重名时只写节点名称也行。"},
		{Key: "description", Title: "说明", Width: 32, Note: "不超过 500 个字符。"},
		{Key: "labels", Title: "标签", Width: 28, Note: "写成“名称=值”，几个标签用分号隔开，比如“用途=压测；机房=A2”。填了就整组替换。"},
		{Key: "id", Title: "主机编号", Width: 36, Note: "新增时空着。改已有主机的主机名时，靠它认出是哪一台；不改名可以不填。"},
		{Key: "channel", Title: "接入状态", Width: 14, View: true},
		{Key: "osInfo", Title: "系统版本", Width: 24, View: true},
		{Key: "arch", Title: "架构", Width: 12, View: true},
		{Key: "cpu", Title: "CPU（核）", Width: 12, View: true},
		{Key: "memory", Title: "内存（GiB）", Width: 14, View: true},
		{Key: "disk", Title: "磁盘（GiB）", Width: 14, View: true},
		{Key: "user", Title: "使用人", Width: 16, View: true},
	}}
}

// cells 是一台主机在表格里的样子。
func cells(v HostAssetView, tree topology.Directory) sheet.Values {
	out := sheet.Values{
		"id": v.ID, "hostName": v.HostName, "address": v.Address, "lifecycleStatus": lifecycleNames[v.LifecycleStatus],
		"regionId": v.RegionName, "securityZoneId": v.SecurityZoneName, "topologyNodeId": tree.Label(v.TopologyNodeID),
		"description": v.Description, "labels": labelText(v.Labels), "channel": "未接入", "osInfo": v.OSInfo, "arch": v.Arch,
		"cpu": count(v.CPU), "memory": gib(v.MemoryBytes), "disk": gib(v.DiskBytes),
	}
	if v.NodeID != "" {
		out["channel"] = "已接入"
	}
	if v.ActiveUse != nil {
		out["user"] = v.ActiveUse.UserName
	}
	return out
}

func count(n int64) string {
	if n <= 0 {
		return ""
	}
	return strconv.FormatInt(n, 10)
}

func gib(bytes int64) string {
	if bytes <= 0 {
		return ""
	}
	return strconv.FormatFloat(float64(bytes)/(1<<30), 'f', 1, 64)
}

func labelText(labels map[string]string) string {
	var out []string
	for key, value := range labels {
		out = append(out, key+"="+value)
	}
	slices.Sort(out)
	return strings.Join(out, "；")
}

// readLabelText 拆开“名称=值；名称=值”。
func readLabelText(text string) (map[string]string, string) {
	out := map[string]string{}
	for part := range strings.FieldsFuncSeq(text, func(r rune) bool { return r == ';' || r == '；' || r == '\n' }) {
		if part = strings.TrimSpace(part); part == "" {
			continue
		}
		key, value, ok := strings.Cut(strings.Replace(part, "＝", "=", 1), "=")
		if key = strings.TrimSpace(key); !ok || key == "" {
			return nil, "“" + part + "”要写成“名称=值”"
		}
		if _, taken := out[key]; taken {
			return nil, "标签“" + key + "”写了两次"
		}
		out[key] = strings.TrimSpace(value)
	}
	return out, ""
}

func (a API) export(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Read(w, r)
	if !ok {
		return
	}
	ids, ok := sheet.ReadSelection(w, r)
	if !ok {
		return
	}
	hosts, err := readHosts(r.Context(), scope.DB, scope.Env, ids, false)
	if err != nil {
		httpx.ReadError(w, r, err)
		return
	}
	a.send(w, r, scope, "", func(table sheet.Table, tree topology.Directory) ([]byte, error) {
		return table.Export(sheet.Pick(hosts, ids, func(v HostAssetView) string { return v.ID }, func(v HostAssetView) sheet.Values { return cells(v, tree) }))
	})
}

func (a API) template(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Read(w, r)
	if !ok {
		return
	}
	a.send(w, r, scope, "导入模板", func(table sheet.Table, _ topology.Directory) ([]byte, error) { return table.Template() })
}

// send 读出基础数据和业务拓扑，做好表格发出去。
func (a API) send(w http.ResponseWriter, r *http.Request, scope envapi.Scope, suffix string, build func(sheet.Table, topology.Directory) ([]byte, error)) {
	master, err := masterdata.Load(r.Context(), scope.DB, scope.Env)
	var tree topology.Directory
	if err == nil {
		tree, err = topology.Load(r.Context(), scope.DB, scope.Env)
	}
	var book []byte
	table := hostTable(master, tree)
	if err == nil {
		book, err = build(table, tree)
	}
	if err != nil {
		httpx.ReadError(w, r, err)
		return
	}
	table.Send(w, suffix, book)
}

func (a API) importHosts(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Edit(w, r)
	if !ok {
		return
	}
	scope.Import(w, r, hostTable(nil, nil), "cmdb.host.import", func(tx *sql.Tx, input []sheet.Row) (sheet.Writer, error) {
		e, err := begin(r, tx, scope)
		if err != nil {
			return sheet.Writer{}, err
		}
		in := importer{editor: e, rows: map[string]int{}}
		names, addresses := make([]string, len(input)), make([]string, len(input))
		batch := len(input) > 1
		for i, row := range input {
			names[i], _ = row.Text("hostName")
			address, _ := row.Text("address")
			addresses[i] = canonicalIP(address)
			batch = batch && row.Values["id"] == ""
		}
		in.byName, in.taken, err = SheetHosts(e.ctx, tx, scope.Env, names, addresses)
		if err != nil {
			return sheet.Writer{}, err
		}
		writer := sheet.Writer{Save: in.row}
		// 混合更新按行加锁；纯新增整批落库，省去每行的保存点和重复查询。
		if batch && !slices.ContainsFunc(names, func(name string) bool { return in.byName[name] != "" }) {
			in.pending = make([]HostAssetView, 0, len(input))
			writer.Flush = in.flush
		}
		return writer, nil
	})
}

// SheetHosts 只锁定表内引用的在用主机，主机表格和进程表格按同一规则解析名称。
func SheetHosts(ctx context.Context, tx *sql.Tx, env string, names, addresses []string) (map[string]string, map[string]bool, error) {
	byName, taken := make(map[string]string), make(map[string]bool)
	if len(names) == 0 && len(addresses) == 0 {
		return byName, taken, nil
	}
	err := store.EachRow(ctx, tx, func(row *sql.Rows) error {
		var id, name, address string
		if err := row.Scan(&id, &name, &address); err != nil {
			return err
		}
		byName[name], taken[address] = id, true
		return nil
	}, `SELECT id,name,address FROM cmdb_hosts h WHERE h.environment_id=$1 AND `+hostref.InUse("h")+`
 AND (name=ANY($2) OR address=ANY($3)) ORDER BY id FOR SHARE`, env, pq.Array(names), pq.Array(addresses))
	if err != nil {
		return nil, nil, err
	}
	return byName, taken, nil
}

// importer 处理一份主机表格。
type importer struct {
	*editor
	byName  map[string]string // 在用主机的主机名到编号
	rows    map[string]int    // 已经处理过的主机编号到行号
	taken   map[string]bool
	pending []HostAssetView
}

func (in *importer) flush(out []sheet.Outcome) error {
	hosts, err := in.insert(in.pending)
	if err != nil {
		return err
	}
	for i, host := range hosts {
		in.result(&out[i], host)
	}
	return nil
}

func (in *importer) result(out *sheet.Outcome, host HostAssetView) {
	out.After = cells(host, in.tree)
	// 同名的区域或业务节点也可能被删除后重建，确认时同时核对真实编号。
	out.References = []string{host.RegionID, host.SecurityZoneID, host.TopologyNodeID, host.NodeID}
}

func (in *importer) row(row sheet.Row) (out sheet.Outcome, err error) {
	name, _ := row.Text("hostName")
	out.Name = cmp.Or(name, row.Values["address"], row.Values["id"])
	id := cmp.Or(row.Values["id"], in.byName[name])
	if earlier := in.rows[id]; earlier > 0 {
		return out, httpx.Reject(http.StatusConflict, fmt.Sprintf("和第 %d 行是同一台主机，请只留一行", earlier))
	}
	var host HostAssetView
	if id == "" {
		p, lifecycle, err := in.read(row, HostAssetView{})
		if err != nil {
			return out, err
		}
		if in.pending == nil {
			host, err = in.create(p, cmp.Or(lifecycle, Active))
		} else {
			host, err = in.prepare(p, cmp.Or(lifecycle, Active))
			if err == nil {
				err = onChanged(false, in.taken[host.Address], "已有在用的主机用着它")
			}
			if err == nil {
				in.pending = append(in.pending, host)
				in.taken[host.Address] = true
			}
		}
		if err != nil {
			return out, err
		}
	} else {
		hosts, err := in.hosts(id)
		if errors.Is(err, sql.ErrNoRows) {
			return out, httpx.OneField("id", "没有这台主机。新增主机时这一格要空着")
		}
		if err != nil {
			return out, err
		}
		out.Before = cells(hosts[0], in.tree)
		if host, err = in.update(row, hosts[0]); err != nil {
			return out, err
		}
		if in.byName[hosts[0].HostName] == id {
			delete(in.byName, hosts[0].HostName)
		}
	}
	in.result(&out, host)
	in.byName[host.HostName], in.rows[host.ID] = host.ID, row.Number
	return out, nil
}

func (in *importer) update(row sheet.Row, host HostAssetView) (HostAssetView, error) {
	p, lifecycle, err := in.read(row, host)
	if err != nil {
		return host, err
	}
	if host.LifecycleStatus == Retired && (lifecycle != "" || !p.empty()) {
		return host, httpx.ReleaseConflict("已退役主机不能修改，请先恢复")
	}
	if lifecycle != "" {
		if _, err = in.move(host, lifecycle, "表格导入"); err != nil {
			return host, err
		}
		host.LifecycleStatus = lifecycle
	}
	if p.empty() {
		return host, nil
	}
	return in.apply(p, host)
}

// read 读出一行里和主机现在不一样的格子。没改的格子不算人工填写，归属之后规则还能更新。
func (in *importer) read(row sheet.Row, host HostAssetView) (p patch, lifecycle string, err error) {
	var fields httpx.FieldErrors
	now := cells(host, in.tree)
	changed := func(key string) *string {
		if text, written := row.Text(key); written && text != now[key] || host.ID == "" && (key == "hostName" || key == "address") {
			return &text
		}
		return nil
	}
	p.name, p.address, p.description = changed("hostName"), changed("address"), changed("description")
	region := host.RegionID
	if p.region = changed("regionId"); p.region != nil {
		region = in.named(&fields, "regionId", "区域", masterdata.Region, p.region, "")
	}
	// 换了区域时，安全域要重新对一遍：两个区域里可以有同名的安全域。
	if zone, written := row.Text("securityZoneId"); written && (p.region != nil || zone != now["securityZoneId"]) {
		p.zone = &zone
		in.named(&fields, "securityZoneId", "安全域", masterdata.Zone, p.zone, region)
	}
	if p.node = changed("topologyNodeId"); p.node != nil && *p.node != "" {
		id, wrong := in.tree.Locate(*p.node)
		fields.Add("topologyNodeId", wrong)
		p.node = &id
	}
	if text := changed("labels"); text != nil {
		var wrong string
		p.labels, wrong = readLabelText(*text)
		fields.Add("labels", wrong)
	}
	if text := changed("lifecycleStatus"); text != nil {
		for status, name := range lifecycleNames {
			if *text == name && status != Retired {
				lifecycle = status
			}
		}
		if lifecycle == "" {
			fields.Add("lifecycleStatus", "只能填“规划中”“使用中”或“维护中”。退役请在主机资产里操作")
		}
	}
	p.check(&fields)
	return p, lifecycle, fields.Err()
}

// named 把表格里写的名称换成编号，返回编号。
func (in *importer) named(fields *httpx.FieldErrors, field, label, level string, text *string, region string) string {
	if *text == "" {
		return ""
	}
	node := in.master.Named(level, *text, region)
	if node == nil {
		fields.Add(field, "基础数据里没有这个"+label+"，或者有重名的")
		return ""
	}
	*text = node.ID
	return node.ID
}
