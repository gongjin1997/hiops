package definition

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/lib/pq"

	"hiops/internal/agentproto"
	"hiops/internal/cmdb/catalog"
	"hiops/internal/cmdb/collect"
	"hiops/internal/cmdb/host"
	"hiops/internal/envapi"
	"hiops/internal/httpx"
)

// CMDBProcessRequest 登记一个进程和它应该跑在哪些主机上。
type CMDBProcessRequest struct {
	Name        string   `json:"name" label:"进程名称" required:"true" minLength:"1" pattern:"\\S"`
	ProcessName string   `json:"processName" label:"进程名" desc:"系统里看到的进程名，用来核对主机上有没有在跑"`
	Port        int      `json:"port" label:"端口" minimum:"0" maximum:"65535" desc:"未指定时为 0"`
	WorkDir     string   `json:"workDir" label:"工作目录"`
	HostIDs     []string `json:"hostIds" label:"主机编号列表" desc:"可省略或传空数组，重复的只留一个"`
	HostNames   []string `json:"hostNames" label:"主机名列表" desc:"兼容按主机名指定；对应不到主机的名称按文字保留"`
}

// CMDBProcessResult 是一条进程登记，主机带上现在的名称、地址和有没有在跑。
type CMDBProcessResult struct {
	Name        string            `json:"name" label:"进程名称"`
	ProcessName string            `json:"processName" label:"进程名"`
	Port        int               `json:"port" label:"端口"`
	WorkDir     string            `json:"workDir" label:"工作目录"`
	Hosts       []CMDBProcessHost `json:"hosts" label:"主机" desc:"台账里找得到的主机"`
	HostNames   []string          `json:"hostNames" label:"主机名列表" desc:"全部主机名，台账里找不到的也在内"`
	catalog.Meta
}

// CMDBProcessHost 是进程所在的一台主机。
type CMDBProcessHost struct {
	ID              string `json:"id" label:"主机编号"`
	HostName        string `json:"hostName" label:"主机名"`
	Address         string `json:"address" label:"IP 地址"`
	LifecycleStatus string `json:"lifecycleStatus" label:"生命周期"`
	State           string `json:"state" label:"运行情况" enum:"running,missing,unknown" desc:"running 最近一次采集看到了这个进程，missing 没看到，unknown 没法判断：没填进程名、主机没接入 hiops-agent 或采集已过期"`
	ObservedAt      string `json:"observedAt" label:"采集时间" desc:"判断依据的采集时间，没有时为空"`
}

// CMDBProcessList 是一页进程登记。
type CMDBProcessList struct {
	Items []CMDBProcessResult `json:"items" label:"进程"`
	Total int                 `json:"total" label:"总数"`
}

// storedProcess 是写进库里的样子。hostIds 是台账主机，hostNames 只留对应不到主机的名称。
type storedProcess struct {
	Name        string   `json:"name"`
	ProcessName string   `json:"processName"`
	Port        int      `json:"port"`
	WorkDir     string   `json:"workDir"`
	HostIDs     []string `json:"hostIds"`
	HostNames   []string `json:"hostNames"`
	catalog.Meta
}

// hostBook 是当前环境全部主机的索引。
type hostBook struct {
	byID   map[string]host.HostAssetView
	byName map[string]host.HostAssetView // 同名时在用的优先
}

func loadHosts(ctx context.Context, q catalog.Reader, scope envapi.Scope) (hostBook, error) {
	book := hostBook{byID: map[string]host.HostAssetView{}, byName: map[string]host.HostAssetView{}}
	all, err := host.All(ctx, q, scope.Env, scope.App)
	for _, h := range all {
		book.byID[h.ID] = h
		if held, taken := book.byName[h.HostName]; !taken || held.LifecycleStatus == catalog.HostLifecycleRetired {
			book.byName[h.HostName] = h
		}
	}
	return book, err
}

// readTexts 读一个字符串数组，去掉重复的。
func readTexts(body *httpx.JSONObject, field, listLabel, label string) []string {
	raw, ok := body.Value(field)
	if !ok {
		return []string{}
	}
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) != nil {
		body.Reject(field, listLabel+"须为字符串数组")
		return nil
	}
	out := []string{}
	for i, item := range items {
		var text string
		at := fmt.Sprintf("%s[%d]", field, i)
		switch {
		case httpx.JSONNull(item) || json.Unmarshal(item, &text) != nil:
			body.RejectAt(field, at, label+"须为字符串")
		case strings.TrimSpace(text) == "":
			body.RejectAt(field, at, label+"必填")
		case strings.ContainsRune(text, 0):
			body.RejectAt(field, at, label+"不能包含空字符")
		case !slices.Contains(out, strings.TrimSpace(text)):
			out = append(out, strings.TrimSpace(text))
		}
	}
	return out
}

func readPort(body *httpx.JSONObject) (port int) {
	raw, ok := body.Value("port")
	if ok && json.Unmarshal(raw, &port) != nil {
		body.Reject("port", "端口须为整数")
	} else if port < 0 || port > 65535 {
		body.Reject("port", "端口应在 0 到 65535 之间")
	}
	return port
}

// readProcess 读出一条进程登记。names 是按主机名指定的主机。
func readProcess(body *httpx.JSONObject, meta catalog.Meta) (in storedProcess, names []string) {
	in = storedProcess{
		Name: body.Label("name", "进程名称", true), ProcessName: body.Label("processName", "进程名", false),
		Port: readPort(body), WorkDir: body.Label("workDir", "工作目录", false),
		HostIDs: readTexts(body, "hostIds", "主机编号列表", "主机编号"), HostNames: []string{}, Meta: meta,
	}
	return in, readTexts(body, "hostNames", "主机名列表", "主机名")
}

// place 把主机名对到台账主机上，对不上的按文字留着。
func (in *storedProcess) place(book hostBook, names []string) {
	for _, name := range names {
		if found, ok := book.byName[name]; !ok {
			in.HostNames = append(in.HostNames, name)
		} else if !slices.Contains(in.HostIDs, found.ID) {
			in.HostIDs = append(in.HostIDs, found.ID)
		}
	}
}

func (a API) saveProcess(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Edit(w, r)
	if !ok {
		return
	}
	body, ok := httpx.ReadJSONObject(w, r, envapi.MaxBodyBytes, false)
	if !ok {
		return
	}
	id, status := target(r, body)
	in, names := readProcess(body, catalog.NewMeta(scope, id))
	body.Only("name", "processName", "port", "workDir", "hostIds", "hostNames")
	if !body.OK(w) {
		return
	}
	var result []CMDBProcessResult
	if scope.Write(w, r, processes.missing(), func(tx *sql.Tx) error {
		ctx := r.Context()
		book, err := loadHosts(ctx, tx, scope)
		if err != nil {
			return err
		}
		for i, ref := range in.HostIDs {
			if _, ok := book.byID[ref]; !ok {
				body.RejectAt("hostIds", fmt.Sprintf("hostIds[%d]", i), "主机不存在")
			}
		}
		if body.Errors.Any() {
			return &body.Errors
		}
		in.place(book, names)
		if err = processes.save(ctx, tx, scope, id, status == http.StatusCreated, in, map[string]any{"name": in.Name}); err != nil {
			return err
		}
		result, err = describe(ctx, tx, book, []storedProcess{in})
		return err
	}) {
		httpx.WriteJSON(w, status, result[0])
	}
}

func (a API) deleteProcess(w http.ResponseWriter, r *http.Request) { a.remove(w, r, processes) }

func (a API) listProcesses(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Read(w, r)
	if !ok {
		return
	}
	page, ok := httpx.ReadPageParams(w, r, httpx.MaxPageSize, httpx.MaxPageSize)
	if !ok {
		return
	}
	out, err := processPage(r.Context(), scope, page.PageSize, page.Offset())
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func processPage(ctx context.Context, scope envapi.Scope, size, offset int) (out CMDBProcessList, err error) {
	stored, total, err := readProcesses(ctx, scope.DB, scope, size, offset)
	if err != nil {
		return out, err
	}
	book, err := loadHosts(ctx, scope.DB, scope)
	if err != nil {
		return out, err
	}
	out.Total = total
	out.Items, err = describe(ctx, scope.DB, book, stored)
	return out, err
}

func readProcesses(ctx context.Context, q catalog.Reader, scope envapi.Scope, size, offset int) ([]storedProcess, int, error) {
	docs, total, err := processes.rows(ctx, q, scope, catalog.Visible("payload", "$1"), size, offset)
	stored := make([]storedProcess, len(docs))
	for i, doc := range docs {
		stored[i] = storedProcess{
			Name: catalog.FirstText(doc.payload, "name"), ProcessName: catalog.FirstText(doc.payload, "processName"),
			Port: int(catalog.HostInt64(doc.payload["port"])), WorkDir: catalog.FirstText(doc.payload, "workDir"),
			HostIDs: doc.texts("hostIds"), HostNames: doc.texts("hostNames"), Meta: doc.meta(),
		}
	}
	return stored, total, err
}

// describe 把登记对到现在的主机上，并核对主机上有没有这个进程在跑。
func describe(ctx context.Context, q catalog.Reader, book hostBook, stored []storedProcess) ([]CMDBProcessResult, error) {
	items := make([]CMDBProcessResult, len(stored))
	nodes := []string{}
	for i, in := range stored {
		item := CMDBProcessResult{Name: in.Name, ProcessName: in.ProcessName, Port: in.Port, WorkDir: in.WorkDir, Meta: in.Meta,
			Hosts: []CMDBProcessHost{}, HostNames: []string{}}
		seen := map[string]bool{}
		add := func(h host.HostAssetView) {
			if !seen[h.ID] {
				seen[h.ID] = true
				item.Hosts = append(item.Hosts, CMDBProcessHost{ID: h.ID, HostName: h.HostName, Address: h.Address, LifecycleStatus: h.LifecycleStatus, State: "unknown"})
				item.HostNames = append(item.HostNames, h.HostName)
				if h.GoNodeID != "" {
					nodes = append(nodes, h.GoNodeID)
				}
			}
		}
		for _, id := range in.HostIDs {
			if h, ok := book.byID[id]; ok {
				add(h)
			}
		}
		for _, name := range in.HostNames {
			if h, ok := book.byName[name]; ok {
				add(h)
			} else {
				item.HostNames = append(item.HostNames, name)
			}
		}
		items[i] = item
	}
	seen, err := observe(ctx, q, nodes)
	if err != nil {
		return nil, err
	}
	for i := range items {
		for j := range items[i].Hosts {
			h := &items[i].Hosts[j]
			h.State, h.ObservedAt = seen[book.byID[h.ID].GoNodeID].state(items[i].ProcessName, time.Now())
		}
	}
	return items, nil
}

// observation 是一个节点最近一次采集到的进程名。
type observation struct {
	at    string
	names []string
}

func observe(ctx context.Context, q catalog.Reader, nodes []string) (map[string]observation, error) {
	out := map[string]observation{}
	if len(nodes) == 0 {
		return out, nil
	}
	rows, err := q.QueryContext(ctx, `SELECT id,coalesce(payload->>'observedAt',''),coalesce(payload->'snapshot'->'processes','[]')
 FROM cmdb_instances WHERE kind=$1 AND id=ANY($2)`, collect.NodeInventoryKind, pq.Array(nodes))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var node string
		var raw []byte
		var seen observation
		if err = rows.Scan(&node, &seen.at, &raw); err != nil {
			return nil, err
		}
		if err = json.Unmarshal(raw, &seen.names); err != nil {
			return nil, err
		}
		out[node] = seen
	}
	return out, rows.Err()
}

const (
	commLength  = 15               // 内核只留进程名的前 15 个字节
	staleReport = 10 * time.Minute // 比这更早的采集说明不了现在
)

func (o observation) state(process string, now time.Time) (state, at string) {
	fields := strings.Fields(process)
	observed, err := time.Parse(time.RFC3339Nano, o.at)
	if err != nil || len(fields) == 0 || now.Sub(observed) > staleReport {
		return "unknown", o.at
	}
	name := path.Base(fields[0])
	if len(name) > commLength {
		name = name[:commLength]
	}
	switch {
	case slices.Contains(o.names, name):
		return "running", o.at
	case len(o.names) == 0 || len(o.names) >= agentproto.MaxInventoryEntries: // 没采到，或者太多没报全
		return "unknown", o.at
	}
	return "missing", o.at
}
