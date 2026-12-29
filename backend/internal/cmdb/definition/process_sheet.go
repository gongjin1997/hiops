package definition

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"hiops/internal/cmdb/host"
	"hiops/internal/envapi"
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

func hostNames(p CMDBProcess) string {
	names := make([]string, len(p.Hosts))
	for i, h := range p.Hosts {
		names[i] = h.HostName
	}
	return strings.Join(names, "、")
}

func processCells(p CMDBProcess) sheet.Values {
	out := sheet.Values{"id": p.ID, "name": p.Name, "processName": p.ProcessName, "workDir": p.WorkDir, "hostNames": hostNames(p)}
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
		book, err = processTable.Export(sheet.Pick(page.Items, ids, func(p CMDBProcess) string { return p.ID }, processCells))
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
	scope.Import(w, r, processTable, "cmdb.process.import", func(tx *sql.Tx, input []sheet.Row) (sheet.Writer, error) {
		// 没有编号时按名称认，两个人同时导入同一份表格会各建一条，所以排队。
		if _, err := tx.ExecContext(r.Context(), `LOCK TABLE cmdb_processes IN SHARE ROW EXCLUSIVE MODE`); err != nil {
			return sheet.Writer{}, err
		}
		in := processImporter{ctx: r.Context(), tx: tx, scope: scope, byID: map[string]CMDBProcess{}, byName: map[string][]string{}, rows: map[string]int{}}
		f := processQuery{ids: make([]string, 0, len(input))}
		var hosts []string
		for _, row := range input {
			if id := row.Values["id"]; id != "" {
				f.ids = append(f.ids, id)
			} else {
				f.names = append(f.names, row.Values["name"])
			}
			text, _ := row.Text("hostNames")
			hosts = append(hosts, processHostNames(text)...)
		}
		var err error
		in.hosts, _, err = host.SheetHosts(in.ctx, tx, hosts, nil)
		if err != nil {
			return sheet.Writer{}, err
		}
		page, err := f.read(in.ctx, tx, scope.Env)
		for _, p := range page.Items {
			in.byID[p.ID] = p
			in.byName[p.Name] = append(in.byName[p.Name], p.ID)
		}
		return sheet.Writer{Save: in.row}, err
	})
}

type processImporter struct {
	ctx    context.Context
	tx     *sql.Tx
	scope  envapi.Scope
	hosts  map[string]string // 在用主机的主机名到编号
	byID   map[string]CMDBProcess
	byName map[string][]string
	rows   map[string]int // 已经处理过的编号到行号
}

func (in *processImporter) row(row sheet.Row) (out sheet.Outcome, err error) {
	id, name := row.Values["id"], row.Values["name"]
	out.Name = cmp.Or(name, id)
	if named := in.byName[name]; id == "" && len(named) == 1 {
		id = named[0]
	} else if id == "" && len(named) > 1 {
		return out, httpx.OneField("id", fmt.Sprintf("有 %d 条进程叫这个名称，请填上进程编号", len(named)))
	}
	old, exists := in.byID[id]
	if id != "" && !exists {
		return out, httpx.OneField("id", "没有这条进程。新增时这一格要空着")
	}
	if earlier := in.rows[id]; earlier > 0 {
		return out, httpx.Reject(http.StatusConflict, fmt.Sprintf("和第 %d 行是同一条进程，请只留一行", earlier))
	}
	if exists {
		out.Before = processCells(old)
	}
	next, changed, err := in.read(row, old)
	if err != nil {
		return out, err
	}
	switch {
	case !exists:
		id = store.UID()
		old, err = next.save(in.ctx, in.tx, in.scope, id, insertProcess, "cmdb.process.create")
		in.byName[name] = append(in.byName[name], id)
		in.byID[id] = old
	case changed:
		old, err = next.save(in.ctx, in.tx, in.scope, id, updateProcess, "cmdb.process.update")
	}
	in.rows[id] = row.Number
	out.After = processCells(old)
	out.References = next.HostIDs
	return out, err
}

func processHostNames(text string) []string {
	return strings.FieldsFunc(text, func(r rune) bool { return strings.ContainsRune("、,，;；\n ", r) })
}

// read 用一行的内容盖住现在的值，空着的格子不动。
func (in *processImporter) read(row sheet.Row, old CMDBProcess) (next CMDBProcessInput, changed bool, err error) {
	next.CMDBProcessBase = old.CMDBProcessBase
	for _, h := range old.Hosts {
		next.HostIDs = append(next.HostIDs, h.ID)
	}
	var fields httpx.FieldErrors
	for key, to := range map[string]*string{"name": &next.Name, "processName": &next.ProcessName, "workDir": &next.WorkDir} {
		if text, written := row.Text(key); written {
			*to = text
		}
	}
	if text, written := row.Text("port"); written {
		if next.Port, err = strconv.Atoi(cmp.Or(text, "0")); err != nil {
			fields.Add("port", "端口须为整数")
		}
	}
	changed = next.CMDBProcessBase != old.CMDBProcessBase
	if text, written := row.Text("hostNames"); written && text != hostNames(old) {
		changed, next.HostIDs = true, nil
		var missing []string
		for _, name := range processHostNames(text) {
			if id := in.hosts[name]; id != "" {
				next.HostIDs = append(next.HostIDs, id)
			} else {
				missing = append(missing, name)
			}
		}
		if len(missing) > 0 {
			fields.Add("hostNames", "在用的主机里没有 "+strings.Join(missing, "、"))
		}
	}
	next.check(&fields)
	return next, changed, fields.Err()
}
