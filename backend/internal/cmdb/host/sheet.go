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

	"hiops/internal/cmdb/catalog"
	"hiops/internal/cmdb/hostref"
	"hiops/internal/cmdb/region"
	"hiops/internal/cmdb/topology"
	"hiops/internal/httpx"
	"hiops/internal/sheet"
)

const retiredName = "已退役"

// 表格里写中文，存的时候换成编码。
var (
	lifecycleNames = map[string]string{
		"planned": "规划中", "active": "使用中", "maintenance": "维护中", catalog.HostLifecycleRetired: retiredName,
	}
	channelNames = map[string]string{
		catalog.HostChannelAgent: "已接入", catalog.HostChannelNone: "未接入",
	}
)

// hostTable 是主机表格的列。可选值取自当前环境的基础数据和业务拓扑。
func hostTable(at places) sheet.Table {
	return sheet.Table{Name: "主机资产", Limit: 2000, Columns: []sheet.Column{
		{Key: "hostName", Title: "主机名", Width: 24, Must: true, Note: "字母、数字、点、下划线和短横线，不超过 32 个字符，在用的主机不能重名。"},
		{Key: "address", Title: "IP 地址", Width: 18, Must: true, Note: "一个地址只能登记一台在用的主机。"},
		{Key: "lifecycleStatus", Title: "生命周期", Width: 12, Options: []string{"规划中", "使用中", "维护中"}, Note: "不填按“使用中”登记。退役和恢复请在主机资产里操作。"},
		{Key: "regionId", Title: "区域", Width: 18, Options: at.master.Names(catalog.LevelRegion), Note: "不填时按区域规则自动归类。"},
		{Key: "securityZoneId", Title: "安全域", Width: 18, Options: at.master.Names(catalog.LevelZone), Note: "要在所填的区域里。"},
		{Key: "topologyNodeId", Title: "业务节点", Width: 32, Options: at.topology.Labels(), Note: "从最上层写起，用斜杠隔开，比如“电商 / 订单 / 网关”；没有重名时只写节点名称也行，也可以填业务节点编号。"},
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
func cells(v HostAssetView, at places) sheet.Values {
	out := sheet.Values{
		"id": v.ID, "hostName": v.HostName, "address": v.Address, "lifecycleStatus": cmp.Or(lifecycleNames[v.LifecycleStatus], v.LifecycleStatus),
		"regionId": cmp.Or(v.RegionName, v.RegionCode, v.RegionID), "securityZoneId": cmp.Or(v.SecurityZoneName, v.SecurityZoneID),
		"topologyNodeId": at.topology.Label(v.TopologyNodeID), "description": v.Description, "labels": labelText(v.Labels),
		"channel": cmp.Or(channelNames[v.ChannelType], v.ChannelType), "osInfo": v.OSInfo, "arch": v.Arch,
		"cpu": count(v.CPU), "memory": gib(v.MemoryBytes), "disk": gib(v.DiskBytes),
	}
	if v.ActiveRequest != nil {
		out["user"] = v.ActiveRequest.RequesterName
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
	ids, all, ok := sheet.ReadSelection(w, r)
	if !ok {
		return
	}
	views, _, err := All(r.Context(), scope.DB, scope.Env, scope.App, true)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	at, err := loadPlaces(r.Context(), scope.DB, scope)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	table := hostTable(at)
	book, err := table.Export(sheet.Pick(views, ids, all, func(v HostAssetView) string { return v.ID }, func(v HostAssetView) sheet.Values { return cells(v, at) }))
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	table.Send(w, "", book)
}

func (a API) template(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Read(w, r)
	if !ok {
		return
	}
	at, err := loadPlaces(r.Context(), scope.DB, scope)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	table := hostTable(at)
	book, err := table.Template()
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	table.Send(w, "导入模板", book)
}

func (a API) importHosts(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Edit(w, r)
	if !ok {
		return
	}
	scope.Import(w, r, hostTable(places{}), "cmdb.host.import", func(tx *sql.Tx, rows []sheet.Row) (sheet.Writer, error) {
		if err := admit(r, tx, scope); err != nil {
			return sheet.Writer{}, err
		}
		in, err := newImporter(r.Context(), tx, scope)
		if err != nil {
			return sheet.Writer{}, err
		}
		return in.writer(rows), nil
	})
}

// importer 处理一份主机表格。
type importer struct {
	pending   []catalog.Doc // 只有整份都是新增时才暂存，修改仍按行处理
	ctx       context.Context
	tx        *sql.Tx
	scope     catalog.Scope
	facts     facts
	nodes     topology.Names
	at        places
	byName    map[string]string // 在用主机的主机名到编号
	byAddress map[string]int    // 在用主机占用的地址，改地址后释放原地址
	rows      map[string]int    // 已经处理过的主机编号到行号
}

func newImporter(ctx context.Context, tx *sql.Tx, scope catalog.Scope) (*importer, error) {
	in := &importer{ctx: ctx, tx: tx, scope: scope, byName: map[string]string{}, byAddress: map[string]int{}, rows: map[string]int{}}
	// admit 已持有资产目录锁。只读一次查重字段，不为每一行重新扫描增长中的主机表。
	rows, err := tx.QueryContext(ctx, `SELECT h.id,coalesce(h.payload->>'host_name',''),coalesce(h.payload->>'host_innerip','')
 FROM cmdb_instances h WHERE h.payload->>'appid'=$1 AND `+hostref.InUse("h"), scope.App)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, name, address string
		if err = rows.Scan(&id, &name, &address); err != nil {
			return nil, err
		}
		if _, exists := in.byName[name]; exists {
			id = "" // 台账里已有重名，不能代选其中一台。
		}
		in.byName[name] = id
		in.byAddress[address]++
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	if in.facts, err = loadFacts(ctx, tx, scope.Env, scope.App, true); err != nil {
		return nil, err
	}
	in.nodes = in.facts.topology.Names()
	in.at = places{master: in.facts.master, topology: in.facts.topology}
	in.at.rules, err = region.Rules(ctx, tx, scope.Env, true)
	return in, err
}

func (in *importer) writer(rows []sheet.Row) sheet.Writer {
	writer := sheet.Writer{Save: in.save}
	if len(rows) < 2 {
		return writer
	}
	for _, row := range rows {
		name, _ := row.Text("hostName")
		if row.Values["id"] != "" || in.byName[name] != "" {
			return writer
		}
	}
	in.pending = make([]catalog.Doc, 0, len(rows))
	writer.Flush = func() error { return insertHosts(in.ctx, in.tx, in.scope, in.pending) }
	return writer
}

func (in *importer) cells(host catalog.Doc, out *sheet.Outcome) sheet.Values {
	v := in.facts.view(host)
	out.References = append(out.References, v.RegionID, v.SecurityZoneID, v.TopologyNodeID)
	return cells(v, in.at)
}

func (in *importer) save(row sheet.Row) (out sheet.Outcome, err error) {
	name, _ := row.Text("hostName")
	out.References = []string{in.scope.Env}
	out.Name = cmp.Or(name, row.Values["address"], row.Values["id"])
	id := cmp.Or(row.Values["id"], in.byName[name])
	if id == "" {
		host, err := in.create(row)
		if err != nil {
			return out, err
		}
		in.byName[host.Str("host_name")], in.rows[host.Str("id")] = host.Str("id"), row.Number
		in.byAddress[host.Str("host_innerip")]++
		out.After = in.cells(host, &out)
		out.After["id"] = "" // 编号是写入时发的，预览里没有意义
		return out, nil
	}
	if earlier := in.rows[id]; earlier > 0 {
		return out, catalog.NewRejected(http.StatusConflict, fmt.Sprintf("和第 %d 行是同一台主机，请只留一行", earlier))
	}
	in.rows[id] = row.Number
	hosts, err := lockHosts(in.ctx, in.tx, in.scope.App, []string{id})
	if errors.Is(err, sql.ErrNoRows) {
		var fields httpx.FieldErrors
		fields.Add("id", "没有这台主机。新增主机时这一格要空着")
		return out, &fields
	}
	if err != nil {
		return out, err
	}
	host := hosts[0]
	out.References = append(out.References, id, strconv.Itoa(hostRevision(host)))
	out.Before = in.cells(host, &out)
	if err = in.update(row, host, out.Before); err != nil {
		return out, err
	}
	out.After = in.cells(host, &out)
	if renamed := host.Str("host_name"); renamed != out.Before["hostName"] {
		if in.byName[out.Before["hostName"]] == id {
			delete(in.byName, out.Before["hostName"])
		}
		in.byName[renamed] = id
	}
	if address := host.Str("host_innerip"); address != out.Before["address"] {
		in.byAddress[out.Before["address"]]--
		in.byAddress[address]++
	}
	return out, nil
}

func (in *importer) create(row sheet.Row) (catalog.Doc, error) {
	body, lifecycle, err := in.read(row, sheet.Values{"lifecycleStatus": lifecycleNames[catalog.HostLifecycleActive]})
	if err != nil {
		return nil, err
	}
	change := readEdit(body, true)
	if lifecycle == "" {
		lifecycle = catalog.HostLifecycleActive
	}
	if body.Errors.Any() {
		return nil, &body.Errors
	}
	host, err := change.newHost(in.scope, in.at, lifecycle)
	if err != nil {
		return nil, err
	}
	if _, exists := in.byName[*change.name]; exists || in.byAddress[*change.address] > 0 {
		return nil, catalog.NewRejected(http.StatusConflict, hostTaken)
	}
	if in.pending != nil {
		in.pending = append(in.pending, host)
		return host, nil
	}
	return host, insertHost(in.ctx, in.tx, in.scope, host)
}

// update 只动和现在不一样的格子：没改的格子不算人工填写，之后采集和规则还能更新它。
func (in *importer) update(row sheet.Row, host catalog.Doc, now sheet.Values) error {
	body, lifecycle, err := in.read(row, now)
	if err != nil {
		return err
	}
	change := readEdit(body, false)
	if body.Errors.Any() {
		return &body.Errors
	}
	if lifecycle != "" {
		if catalog.IsHostDocRetired(host) {
			return httpx.ReleaseConflict("已退役主机不能修改，请先恢复")
		}
		if _, err = move(in.ctx, in.tx, in.scope, host, lifecycle, "表格导入"); err != nil {
			return err
		}
	}
	if change.empty() {
		return nil
	}
	return change.apply(in.ctx, in.tx, in.scope, in.at, host)
}

func (e edit) empty() bool {
	return e.name == nil && e.address == nil && e.description == nil && e.labels == nil && e.to.empty()
}

// read 把一行里和 now 不一样的格子换成接口的字段。
func (in *importer) read(row sheet.Row, now sheet.Values) (body *httpx.JSONObject, lifecycle string, err error) {
	var fields httpx.FieldErrors
	values := map[string]any{}
	for _, key := range []string{"hostName", "address", "regionId", "securityZoneId", "description"} {
		if text, written := row.Text(key); written && text != now[key] {
			values[key] = text
		}
	}
	// 换了区域时，安全域要重新对一遍：两个区域里可以有同名的安全域。
	if zone, written := row.Text("securityZoneId"); written && values["regionId"] != nil {
		values["securityZoneId"] = zone
	}
	if text, written := row.Text("topologyNodeId"); written && text != now["topologyNodeId"] {
		values["topologyNodeId"] = ""
		if text != "" {
			id, missing := in.nodes.Locate(text)
			fields.Add("topologyNodeId", missing)
			values["topologyNodeId"] = id
		}
	}
	if text, written := row.Text("labels"); written && text != now["labels"] {
		labels, wrong := readLabelText(text)
		fields.Add("labels", wrong)
		values["labels"] = labels
	}
	if text := row.Values["lifecycleStatus"]; text != "" && text != now["lifecycleStatus"] {
		for status, name := range lifecycleNames {
			if text == name || text == status {
				lifecycle = status
			}
		}
		switch lifecycle {
		case "":
			fields.Add("lifecycleStatus", "只能填“规划中”“使用中”或“维护中”")
		case catalog.HostLifecycleRetired:
			fields.Add("lifecycleStatus", "退役请在主机资产里操作，这里不能填“已退役”")
		}
	}
	if fields.Any() {
		return nil, "", &fields
	}
	body, err = httpx.JSONObjectOf(values)
	return body, lifecycle, err
}
