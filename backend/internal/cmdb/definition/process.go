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
	"hiops/internal/iam/perm"
	"hiops/internal/store"
)

// CMDBProcessRequest 登记一个进程和它应该跑在哪些主机上。
type CMDBProcessRequest struct {
	Name        string   `json:"name" label:"进程名称" required:"true" minLength:"1" pattern:"\\S"`
	ProcessName string   `json:"processName" label:"进程名" desc:"系统里看到的进程名，用来核对主机上有没有在跑"`
	Port        int      `json:"port" label:"端口" minimum:"0" maximum:"65535" desc:"未指定时为 0"`
	WorkDir     string   `json:"workDir" label:"工作目录"`
	HostIDs     []string `json:"hostIds" label:"主机编号列表" desc:"可省略或传空数组，重复的只留一个"`
}

// CMDBProcessResult 是一条进程登记，主机带上现在的名称、地址和有没有在跑。
type CMDBProcessResult struct {
	Name        string            `json:"name" label:"进程名称"`
	ProcessName string            `json:"processName" label:"进程名"`
	Port        int               `json:"port" label:"端口"`
	WorkDir     string            `json:"workDir" label:"工作目录"`
	Hosts       []CMDBProcessHost `json:"hosts" label:"主机" desc:"台账里找得到的主机"`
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

type storedProcess struct {
	CMDBProcessRequest
	catalog.Meta
}

// readHostIDs keeps the order of the first occurrence.
func readHostIDs(body *httpx.JSONObject) []string {
	const field = "hostIds"
	if !body.Has(field) {
		return []string{}
	}
	raw, ok := body.Value(field)
	var items []json.RawMessage
	if !ok || json.Unmarshal(raw, &items) != nil {
		body.Reject(field, "主机编号列表须为字符串数组")
		return nil
	}
	seen := make(map[string]bool, len(items))
	out := make([]string, 0, len(items))
	for i, item := range items {
		var id string
		if json.Unmarshal(item, &id) != nil || strings.TrimSpace(id) == "" || strings.ContainsRune(id, 0) {
			body.RejectAt(field, fmt.Sprintf("hostIds[%d]", i), "请填写有效的主机编号")
			continue
		}
		id = strings.TrimSpace(id)
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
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

func readProcess(body *httpx.JSONObject, meta catalog.Meta) storedProcess {
	return storedProcess{CMDBProcessRequest: CMDBProcessRequest{
		Name: body.Label("name", "进程名称", true), ProcessName: body.Label("processName", "进程名", false),
		Port: readPort(body), WorkDir: body.Label("workDir", "工作目录", false), HostIDs: readHostIDs(body),
	}, Meta: meta}
}

func (p storedProcess) save(ctx context.Context, tx *sql.Tx, scope envapi.Scope, create bool) error {
	args := []any{scope.App, p.ID, p.Name, p.ProcessName, p.Port, p.WorkDir, pq.Array(p.HostIDs), p.UpdatedBy, p.UpdatedAt}
	stmt := `INSERT INTO cmdb_processes(app_id,id,name,process_name,port,work_dir,host_ids,updated_by,updated_at)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)`
	if !create {
		stmt = `UPDATE cmdb_processes SET name=$3,process_name=$4,port=$5,work_dir=$6,host_ids=$7,updated_by=$8,updated_at=$9
 WHERE id=$2 AND ` + localDefinition
	}
	if err := one(tx.ExecContext(ctx, stmt, args...)); err != nil {
		return err
	}
	return scope.Audit(ctx, tx, processes.action+".save", p.ID, map[string]any{"name": p.Name})
}

type processQuery struct {
	text, host, state string
	ids               []string
	size, offset      int
}

func processFilters(w http.ResponseWriter, r *http.Request) (processQuery, bool) {
	page, ok := httpx.ReadPageParams(w, r, httpx.DefaultPageSize, httpx.MaxPageSize)
	if !ok {
		return processQuery{}, false
	}
	f := processQuery{text: page.Query, host: page.Filters["hostId"], state: page.Filters["state"], size: page.PageSize, offset: page.Offset()}
	if strings.ContainsRune(f.text+f.host, 0) || !slices.Contains([]string{"", "running", "missing", "unknown"}, f.state) {
		httpx.FailCode(w, http.StatusBadRequest, httpx.ErrCodeBadRequest, "进程筛选条件无效", nil)
		return processQuery{}, false
	}
	return f, true
}

func (f processQuery) read(ctx context.Context, q catalog.Reader, app string) ([]storedProcess, int, error) {
	const from = " FROM cmdb_processes WHERE " + localDefinition + `
 AND ($2::text[] IS NULL OR id=ANY($2))
 AND ($3='' OR (host_ids @> ARRAY[$3::text] AND EXISTS(
 SELECT 1 FROM cmdb_instances WHERE kind='` + catalog.HostKind + `' AND payload->>'appid'=$1 AND id=$3)))
 AND ($4='' OR strpos(lower(name),lower($4))>0 OR strpos(lower(process_name),lower($4))>0
 OR host_ids && ARRAY(SELECT id FROM cmdb_instances WHERE kind='` + catalog.HostKind + `'
 AND payload->>'appid'=$1 AND strpos(lower(payload->>'host_name'),lower($4))>0))`
	args := []any{app, pq.Array(f.ids), f.host, f.text}
	var total int
	// 运行情况需要用同一份采集结果核对，再按命中的进程分页。
	if f.state != "" {
		f.size, f.offset = 0, 0
	}
	if f.size > 0 {
		if err := q.QueryRowContext(ctx, "SELECT count(*)"+from, args...).Scan(&total); err != nil {
			return nil, 0, err
		}
		if f.offset >= total {
			return nil, total, nil
		}
	}
	docs, err := store.Rows(ctx, q, func(row *sql.Rows, p *storedProcess) error {
		return scanDefinition(row, &p.Meta, &p.Name, &p.ProcessName, &p.Port, &p.WorkDir, pq.Array(&p.HostIDs))
	}, "SELECT "+metaColumns+"name,process_name,port,work_dir,host_ids"+from+" ORDER BY seq DESC LIMIT NULLIF($5,0) OFFSET $6", append(args, f.size, f.offset)...)
	return docs, total, err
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
	in := readProcess(body, catalog.NewMeta(scope, id))
	body.Only("name", "processName", "port", "workDir", "hostIds")
	if !body.OK(w) {
		return
	}
	var result CMDBProcessList
	if scope.Write(w, r, processes.missing(), func(tx *sql.Tx) error {
		ctx := r.Context()
		if err := catalog.LockCatalog(scope, r, tx, perm.PermCMDBAssetWrite); err != nil {
			return err
		}
		book, err := host.ProcessHosts(ctx, tx, scope, in.HostIDs)
		if err != nil {
			return err
		}
		for i, ref := range in.HostIDs {
			if _, ok := book[ref]; !ok {
				body.RejectAt("hostIds", fmt.Sprintf("hostIds[%d]", i), "主机不存在")
			}
		}
		if body.Errors.Any() {
			return &body.Errors
		}
		if err = in.save(ctx, tx, scope, status == http.StatusCreated); err != nil {
			return err
		}
		result, err = processQuery{}.describe(ctx, tx, book, []storedProcess{in})
		return err
	}) {
		httpx.WriteJSON(w, status, result.Items[0])
	}
}

func (a API) deleteProcess(w http.ResponseWriter, r *http.Request) { a.remove(w, r, processes) }

func (a API) listProcesses(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Read(w, r)
	if !ok {
		return
	}
	filter, ok := processFilters(w, r)
	if !ok {
		return
	}
	out, err := filter.page(r.Context(), scope)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (f processQuery) page(ctx context.Context, scope envapi.Scope) (out CMDBProcessList, err error) {
	err = store.ReadSnapshot(ctx, scope.DB, func(tx *sql.Tx) error {
		stored, total, err := f.read(ctx, tx, scope.App)
		if err != nil {
			return err
		}
		unique := map[string]bool{}
		ids := []string{}
		for _, p := range stored {
			for _, id := range p.HostIDs {
				if !unique[id] {
					unique[id] = true
					ids = append(ids, id)
				}
			}
		}
		book, err := host.ProcessHosts(ctx, tx, scope, ids)
		if err != nil {
			return err
		}
		out, err = f.describe(ctx, tx, book, stored)
		if f.state == "" && f.size > 0 {
			out.Total = total
		}
		return err
	})
	return out, err
}

// describe 把登记对到现在的主机上，并核对主机上有没有这个进程在跑。
func (f processQuery) describe(ctx context.Context, q catalog.Reader, book map[string]host.HostAssetView, stored []storedProcess) (CMDBProcessList, error) {
	nodes := make([]string, 0, len(book))
	for _, h := range book {
		if h.GoNodeID != "" {
			nodes = append(nodes, h.GoNodeID)
		}
	}
	seen, err := observe(ctx, q, nodes)
	if err != nil {
		return CMDBProcessList{}, err
	}
	out := CMDBProcessList{Items: []CMDBProcessResult{}}
	for _, in := range stored {
		name := commandName(in.ProcessName)
		// 只为命中当前页的进程展开主机明细。按状态统计时，任一主机命中只计一次。
		if f.state != "" && !slices.ContainsFunc(in.HostIDs, func(id string) bool {
			h, ok := book[id]
			return ok && (f.host == "" || f.host == id) && seen[h.GoNodeID].state(name) == f.state
		}) {
			continue
		}
		out.Total++
		if f.state != "" && f.size > 0 && (out.Total <= f.offset || len(out.Items) >= f.size) {
			continue
		}
		item := CMDBProcessResult{Name: in.Name, ProcessName: in.ProcessName, Port: in.Port, WorkDir: in.WorkDir, Meta: in.Meta,
			Hosts: make([]CMDBProcessHost, 0, len(in.HostIDs))}
		for _, id := range in.HostIDs {
			if h, ok := book[id]; ok {
				o := seen[h.GoNodeID]
				item.Hosts = append(item.Hosts, CMDBProcessHost{ID: id, HostName: h.HostName, Address: h.Address, LifecycleStatus: h.LifecycleStatus, State: o.state(name), ObservedAt: o.at})
			}
		}
		out.Items = append(out.Items, item)
	}
	return out, nil
}

// observation 是一个节点最近一次采集到的进程名。
type observation struct {
	at       string
	names    map[string]bool
	complete bool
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
	now := time.Now()
	for rows.Next() {
		var node string
		var raw []byte
		var seen observation
		if err = rows.Scan(&node, &seen.at, &raw); err != nil {
			return nil, err
		}
		observed, err := time.Parse(time.RFC3339Nano, seen.at)
		if err == nil && now.Sub(observed).Abs() <= staleReport {
			var names []string
			if err = json.Unmarshal(raw, &names); err != nil {
				return nil, err
			}
			seen.names = make(map[string]bool, len(names))
			for _, name := range names {
				seen.names[name] = true
			}
			seen.complete = len(names) > 0 && len(names) < agentproto.MaxInventoryEntries
		}
		out[node] = seen
	}
	return out, rows.Err()
}

const (
	commLength  = 15               // 内核只留进程名的前 15 个字节
	staleReport = 10 * time.Minute // 比这更早的采集说明不了现在
)

func commandName(process string) string {
	fields := strings.Fields(process)
	if len(fields) == 0 {
		return ""
	}
	name := path.Base(fields[0])
	if len(name) > commLength {
		name = name[:commLength]
	}
	return name
}

func (o observation) state(name string) string {
	if name == "" {
		return "unknown"
	}
	if o.names[name] {
		return "running"
	}
	if !o.complete {
		return "unknown"
	}
	return "missing"
}
