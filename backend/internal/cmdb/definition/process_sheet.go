package definition

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"hiops/internal/cmdb/catalog"
	"hiops/internal/httpx"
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

func processCells(p CMDBProcessResult) sheet.Values {
	out := sheet.Values{
		"id": p.ID, "name": p.Name, "processName": p.ProcessName, "workDir": p.WorkDir, "hostNames": strings.Join(p.HostNames, "、"),
	}
	if p.Port > 0 {
		out["port"] = strconv.Itoa(p.Port)
	}
	states := map[string]int{}
	for _, h := range p.Hosts {
		states[h.State]++
	}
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
	ids, all, ok := sheet.ReadSelection(w, r)
	if !ok {
		return
	}
	page, err := processPage(r.Context(), scope, 0, 0)
	var book []byte
	if err == nil {
		book, err = processTable.Export(sheet.Pick(page.Items, ids, all, func(p CMDBProcessResult) string { return p.ID }, processCells))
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
		if err := catalog.CatalogLock(r.Context(), tx, scope.App); err != nil {
			return sheet.Writer{}, err
		}
		in := &processImporter{ctx: r.Context(), tx: tx, scope: scope, byID: map[string]storedProcess{}, byName: map[string][]string{}, rows: map[string]int{}}
		stored, _, err := readDefinitions[storedProcess](in.ctx, tx, scope, processes, 0, 0)
		if err != nil {
			return sheet.Writer{}, err
		}
		for _, p := range stored {
			in.byID[p.ID] = p
			in.byName[p.Name] = append(in.byName[p.Name], p.ID)
		}
		in.book, err = loadHosts(in.ctx, tx, scope)
		return sheet.Writer{Save: in.save}, err
	})
}

type processImporter struct {
	ctx    context.Context
	tx     *sql.Tx
	scope  catalog.Scope
	book   hostBook
	byID   map[string]storedProcess
	byName map[string][]string
	rows   map[string]int // 已经处理过的编号到行号
}

func (in *processImporter) cells(p storedProcess) (sheet.Values, error) {
	shown, err := describe(in.ctx, in.tx, in.book, []storedProcess{p})
	if err != nil {
		return nil, err
	}
	return processCells(shown[0]), nil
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
		return out, catalog.NewRejected(http.StatusConflict, fmt.Sprintf("和第 %d 行是同一条进程，请只留一行", earlier))
	}
	now := sheet.Values{}
	if exists {
		if now, err = in.cells(old); err != nil {
			return out, err
		}
		out.Before = now
	} else {
		id = store.UID()
	}
	body, names, err := in.read(row, now, old.HostNames)
	if err != nil {
		return out, err
	}
	next, _ := readProcess(body, in.scope.Stamp(id))
	if body.Errors.Any() {
		return out, &body.Errors
	}
	if names == nil { // 没改主机：编号和对不上的名称都照旧
		next.HostIDs, next.HostNames = append([]string{}, old.HostIDs...), append([]string{}, old.HostNames...)
	} else {
		next.place(in.book, names)
	}
	if out.After, err = in.cells(next); err != nil {
		return out, err
	}
	if !exists {
		out.After["id"] = "" // 编号是写入时发的，预览里没有意义
	}
	if !exists || !same(out.Before, out.After) {
		if err = processes.save(in.ctx, in.tx, in.scope, id, !exists, next, map[string]any{"name": next.Name}); err != nil {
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

func same(a, b sheet.Values) bool {
	return !slices.ContainsFunc(processTable.Columns, func(c sheet.Column) bool { return !c.View && a[c.Key] != b[c.Key] })
}

// read 用一行的内容盖住现在的值，换成接口的字段。names 为 nil 表示没改主机。
func (in *processImporter) read(row sheet.Row, now sheet.Values, held []string) (body *httpx.JSONObject, names []string, err error) {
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
	if text, written := row.Text("hostNames"); written && text != now["hostNames"] {
		names = []string{}
		for name := range strings.FieldsFuncSeq(text, func(r rune) bool { return strings.ContainsRune("、,，;；\n ", r) }) {
			if !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
		if err := in.known(names, held); err != nil {
			return nil, nil, err
		}
	}
	body, err = httpx.JSONObjectOf(values)
	return body, names, err
}

// known 检查主机名都在台账里。表格里写错一个字，不该悄悄记成一段文字；
// 原来就按文字记着的（held）照旧。
func (in *processImporter) known(names, held []string) error {
	var missing []string
	for _, name := range names {
		if _, ok := in.book.byName[name]; !ok && !slices.Contains(held, name) {
			missing = append(missing, name)
		}
	}
	var fields httpx.FieldErrors
	if len(missing) > 0 {
		fields.Add("hostNames", "主机资产里没有 "+strings.Join(missing, "、"))
	}
	return fields.Err()
}
