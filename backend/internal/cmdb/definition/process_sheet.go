package definition

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"hiops/internal/cmdb/catalog"
	"hiops/internal/cmdb/host"
	"hiops/internal/envapi"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/sheet"
	"hiops/internal/store"
)

var processTable = sheet.Table{Name: "进程", Limit: 2000, Columns: []sheet.Column{
	{Key: "name", Title: "进程名称", Width: 24, Must: true, Note: "给人看的名称，比如“订单网关”。"},
	{Key: "processName", Title: "进程名", Width: 20, Note: "系统里看到的进程名，比如 nginx、java。填了才能核对主机上有没有在跑。"},
	{Key: "port", Title: "端口", Width: 10, Note: "0 到 65535，没有固定端口时空着。"},
	{Key: "workDir", Title: "工作目录", Width: 32},
	{Key: "hostNames", Title: "主机", Width: 40, Note: "应该跑在哪些主机上，几台用顿号或逗号隔开。填了就整组替换。"},
	{Key: "id", Title: "进程编号", Width: 36, Note: "新增时空着。改已有进程的名称时，靠它认出是哪一条；不改名可以不填。"},
	{Key: "running", Title: "运行情况", Width: 28, View: true},
}}

func processValues(id, name, process, dir string, port int, hosts []string) sheet.Values {
	out := sheet.Values{"id": id, "name": name, "processName": process, "workDir": dir, "hostNames": strings.Join(hosts, "、")}
	if port > 0 {
		out["port"] = strconv.Itoa(port)
	}
	return out
}

func processCells(p CMDBProcessResult) sheet.Values {
	states := map[string]int{}
	names := make([]string, 0, len(p.Hosts))
	for _, h := range p.Hosts {
		states[h.State]++
		names = append(names, h.HostName)
	}
	out := processValues(p.ID, p.Name, p.ProcessName, p.WorkDir, p.Port, names)
	var parts []string
	for _, state := range [][2]string{{"running", "在跑"}, {"missing", "没看到"}, {"unknown", "没法判断"}} {
		if n := states[state[0]]; n > 0 {
			parts = append(parts, fmt.Sprintf("%d 台%s", n, state[1]))
		}
	}
	out["running"] = strings.Join(parts, "，")
	return out
}

func (a API) exportProcesses(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Read(w, r)
	if !ok {
		return
	}
	ids, ok := sheet.ReadSelection(w, r)
	if !ok {
		return
	}
	f := processQuery{ids: ids}
	if ids == nil {
		f, ok = processFilters(w, r)
		if !ok {
			return
		}
		f.size, f.offset = 0, 0
	}
	page, err := f.page(r.Context(), scope)
	var book []byte
	if err == nil {
		book, err = processTable.Export(sheet.Pick(page.Items, ids, func(p CMDBProcessResult) string { return p.ID }, processCells))
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	processTable.Send(w, "", book)
}

func (a API) processTemplate(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.Read(w, r); !ok {
		return
	}
	book, err := processTable.Template()
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	processTable.Send(w, "导入模板", book)
}

func (a API) importProcesses(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Edit(w, r)
	if !ok {
		return
	}
	scope.Import(w, r, processTable, "cmdb.process.import", func(tx *sql.Tx, _ []sheet.Row) (sheet.Writer, error) {
		// 没有编号时按名称认，两个人同时导入同一份表格会各建一条，所以排队。
		if err := catalog.LockCatalog(scope, r, tx, perm.PermCMDBAssetWrite); err != nil {
			return sheet.Writer{}, err
		}
		in := &processImporter{ctx: r.Context(), tx: tx, scope: scope, byID: map[string]storedProcess{}, byName: map[string][]string{}, rows: map[string]int{}}
		stored, _, err := (processQuery{}).read(in.ctx, tx, scope.App)
		if err != nil {
			return sheet.Writer{}, err
		}
		for _, p := range stored {
			in.byID[p.ID] = p
			in.byName[p.Name] = append(in.byName[p.Name], p.ID)
		}
		in.book, err = host.ProcessHosts(in.ctx, tx, scope, nil)
		if err != nil {
			return sheet.Writer{}, err
		}
		in.hostIDs = make(map[string]string, len(in.book))
		for _, h := range in.book {
			if h.LifecycleStatus == catalog.HostLifecycleRetired {
				continue
			}
			if _, exists := in.hostIDs[h.HostName]; exists {
				in.hostIDs[h.HostName] = "" // 同名主机无法唯一确定
			} else {
				in.hostIDs[h.HostName] = h.ID
			}
		}
		return sheet.Writer{Save: in.save}, nil
	})
}

type processImporter struct {
	ctx     context.Context
	tx      *sql.Tx
	scope   envapi.Scope
	book    map[string]host.HostAssetView
	hostIDs map[string]string
	byID    map[string]storedProcess
	byName  map[string][]string
	rows    map[string]int // 已经处理过的编号到行号
}

// 导入只比较可编辑列，不为每一行查询进程采集结果。
func (in *processImporter) cells(p storedProcess) sheet.Values {
	names := make([]string, 0, len(p.HostIDs))
	for _, id := range p.HostIDs {
		if h, ok := in.book[id]; ok {
			names = append(names, h.HostName)
		}
	}
	return processValues(p.ID, p.Name, p.ProcessName, p.WorkDir, p.Port, names)
}

func (in *processImporter) save(row sheet.Row) (out sheet.Outcome, err error) {
	var fields httpx.FieldErrors
	id, name := row.Values["id"], row.Values["name"]
	out.Name = cmp.Or(name, id)
	if named := in.byName[name]; id == "" && len(named) == 1 {
		id = named[0]
	} else if id == "" && len(named) > 1 {
		fields.Add("id", fmt.Sprintf("有 %d 条进程叫这个名称，请填上进程编号", len(named)))
		return out, &fields
	}
	old, exists := in.byID[id]
	if id != "" && !exists {
		fields.Add("id", "没有这条进程。新增时这一格要空着")
		return out, &fields
	}
	if earlier := in.rows[id]; earlier > 0 {
		return out, httpx.Reject(http.StatusConflict, fmt.Sprintf("和第 %d 行是同一条进程，请只留一行", earlier))
	}
	now := sheet.Values{}
	if exists {
		now = in.cells(old)
		out.Before = now
	} else {
		id = store.UID()
	}
	body, err := in.read(row, now, old.HostIDs)
	if err != nil {
		return out, err
	}
	next := readProcess(body, catalog.NewMeta(in.scope, id))
	if body.Errors.Any() {
		return out, &body.Errors
	}
	// 同名主机、进程可能在预览后被替换。空串分开修改前后的主机编号。
	out.References = slices.Concat([]string{in.scope.Env, old.ID}, old.HostIDs, []string{""}, next.HostIDs)
	out.After = in.cells(next)
	if !exists {
		out.After["id"] = "" // 编号是写入时发的，预览里没有意义
	}
	if !maps.Equal(out.Before, out.After) || !slices.Equal(old.HostIDs, next.HostIDs) {
		if err = next.save(in.ctx, in.tx, in.scope, !exists); err != nil {
			return out, err
		}
	}
	in.rows[id], in.byID[id] = row.Number, next
	if !exists || old.Name != next.Name {
		in.byName[old.Name] = slices.DeleteFunc(slices.Clone(in.byName[old.Name]), func(held string) bool { return held == id })
		in.byName[next.Name] = append(in.byName[next.Name], id)
	}
	return out, nil
}

// 表格用名称录入主机，保存时和接口共用一套编号校验。
func (in *processImporter) read(row sheet.Row, now sheet.Values, held []string) (*httpx.JSONObject, error) {
	values := map[string]any{}
	for _, key := range []string{"name", "processName", "workDir", "port"} {
		text, written := row.Text(key)
		if !written {
			text = now[key]
		}
		if key != "port" {
			values[key] = text
		} else if port, err := strconv.Atoi(cmp.Or(text, "0")); err == nil {
			values[key] = port
		} else {
			values[key] = text // 不是数字，由校验报错
		}
	}
	ids := []string{}
	if text, written := row.Text("hostNames"); !written || text != "" && text == now["hostNames"] {
		ids = append(ids, held...)
	} else {
		var fields httpx.FieldErrors
		for name := range strings.FieldsFuncSeq(text, func(r rune) bool { return strings.ContainsRune("、,，;；\n ", r) }) {
			id, ok := in.hostIDs[name]
			switch {
			case !ok:
				fields.Add("hostNames", "主机资产里没有 "+name)
			case id == "":
				fields.Add("hostNames", "存在同名主机，无法确定 "+name)
			default:
				ids = append(ids, id)
			}
		}
		if fields.Any() {
			return nil, &fields
		}
	}
	values["hostIds"] = ids
	return httpx.JSONObjectOf(values)
}
