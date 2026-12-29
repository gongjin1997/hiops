package definition

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/lib/pq"

	"hiops/internal/agentproto"
	"hiops/internal/envapi"
	"hiops/internal/httpx"
	"hiops/internal/store"
)

const processMissing = "进程不存在"

// CMDBProcessBase 是进程登记的基本内容。
type CMDBProcessBase struct {
	Name        string `json:"name" label:"进程名称" required:"true" minLength:"1" maxLength:"128"`
	ProcessName string `json:"processName" label:"进程名" maxLength:"255" desc:"系统里看到的进程名，用来核对主机上有没有在跑"`
	Port        int    `json:"port" label:"端口" minimum:"0" maximum:"65535" desc:"没有固定端口时为 0"`
	WorkDir     string `json:"workDir" label:"工作目录" maxLength:"500"`
}

// CMDBProcessInput 登记一个进程和它应该跑在哪些主机上，修改时整条替换。
type CMDBProcessInput struct {
	CMDBProcessBase
	HostIDs []string `json:"hostIds" label:"主机编号" desc:"重复的只留一个"`
}

// CMDBProcess 是一条进程登记，主机带上现在的名称、地址和有没有在跑。
type CMDBProcess struct {
	ID string `json:"id" label:"编号"`
	CMDBProcessBase
	Hosts     []CMDBProcessHost `json:"hosts" label:"主机" required:"true" desc:"按主机名排序，已删除的不在内"`
	UpdatedBy string            `json:"updatedBy" label:"更新人编号"`
	UpdatedAt time.Time         `json:"updatedAt" label:"更新时间"`
}

// CMDBProcessHost 是进程所在的一台主机。
type CMDBProcessHost struct {
	process         string
	ID              string     `json:"id" label:"主机编号"`
	HostName        string     `json:"hostName" label:"主机名"`
	Address         string     `json:"address" label:"IP 地址"`
	LifecycleStatus string     `json:"lifecycleStatus" label:"生命周期" enum:"planned,active,maintenance,retired"`
	State           string     `json:"state" label:"运行情况" enum:"running,missing,unknown" desc:"running 最近一次采集看到了这个进程，missing 没看到，unknown 没法判断：没填进程名、主机没接入 hiops-agent 或采集已过期"`
	ObservedAt      *time.Time `json:"observedAt,omitempty" label:"采集时间" desc:"判断依据的采集时间，没有采集过时没有"`
}

type CMDBProcessList struct {
	Items []CMDBProcess `json:"items" label:"本页进程" required:"true"`
	Total int           `json:"total" label:"筛选后的进程总数"`
}

// 采集到的进程名是内核里的短名：不带路径和参数，只有前 15 个字符。超过 10 分钟的采集说明不了现在；
// 一个也没采到，或者多得没报全时，没看到也不能算没在跑。
var selectProcessHosts = `SELECT x.process_id,h.id,h.name,h.address,h.lifecycle,CASE
 WHEN c.name='' OR r.observed_at IS NULL OR r.observed_at<now()-interval '10 minutes' THEN 'unknown'
 WHEN r.processes ? c.name THEN 'running'
 WHEN jsonb_array_length(r.processes) IN (0,` + strconv.Itoa(agentproto.MaxInventoryEntries) + `) THEN 'unknown' ELSE 'missing' END AS state,r.observed_at
 FROM cmdb_process_hosts x JOIN cmdb_processes p ON p.id=x.process_id JOIN cmdb_hosts h ON h.id=x.host_id AND h.deleted_at IS NULL
 CROSS JOIN LATERAL (SELECT left(substring(split_part(p.process_name,' ',1) FROM '[^/]*$'),15) AS name) c
 LEFT JOIN node_agents n ON n.environment_id=$1 AND n.host_asset_id=h.id AND n.retired_at IS NULL LEFT JOIN node_reports r ON r.node_id=n.id
`

type processQuery struct {
	text, host, state string
	ids, names        []string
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

func (f processQuery) page(ctx context.Context, scope envapi.Scope) (out CMDBProcessList, err error) {
	err = store.ReadSnapshot(ctx, scope.DB, func(tx *sql.Tx) error {
		var readErr error
		out, readErr = f.read(ctx, tx, scope.Env)
		return readErr
	})
	return out, err
}

// 主机和运行状态必须在同一台主机上命中。列表按进程计数，展开当前页的全部关联主机。
func (f processQuery) read(ctx context.Context, tx *sql.Tx, env string) (out CMDBProcessList, err error) {
	from := ` FROM cmdb_processes p
 WHERE ($2::text[] IS NULL OR p.id=ANY($2) OR p.name=ANY($6))
 AND ($3='' OR strpos(lower(p.name),lower($3))>0 OR strpos(lower(p.process_name),lower($3))>0
 OR EXISTS(SELECT 1 FROM cmdb_process_hosts x JOIN cmdb_hosts h ON h.id=x.host_id
 WHERE x.process_id=p.id AND h.deleted_at IS NULL AND strpos(lower(h.name),lower($3))>0))
 AND (($4='' AND $5='') OR EXISTS(SELECT 1 FROM (` + selectProcessHosts + `) s
 WHERE s.process_id=p.id AND ($4='' OR s.id=$4) AND ($5='' OR s.state=$5)))`
	args := []any{env, pq.Array(f.ids), f.text, f.host, f.state, pq.Array(f.names)}
	if f.size > 0 {
		if err = tx.QueryRowContext(ctx, "SELECT count(*)"+from, args...).Scan(&out.Total); err != nil {
			return out, err
		}
		if f.offset >= out.Total {
			out.Items = []CMDBProcess{}
			return out, nil
		}
	}
	out.Items, err = store.Rows(ctx, tx, func(row *sql.Rows, p *CMDBProcess) error {
		p.Hosts = []CMDBProcessHost{}
		return row.Scan(&p.ID, &p.Name, &p.ProcessName, &p.Port, &p.WorkDir, &p.UpdatedBy, &p.UpdatedAt)
	}, `SELECT p.id,p.name,p.process_name,p.port,p.work_dir,p.updated_by,p.updated_at`+from+` ORDER BY p.name,p.id LIMIT nullif($7::integer,0) OFFSET $8`, append(args, f.size, f.offset)...)
	if err != nil || len(out.Items) == 0 {
		return out, err
	}
	if f.size == 0 {
		out.Total = len(out.Items)
	}
	ids := make([]string, len(out.Items))
	index := make(map[string]*CMDBProcess, len(ids))
	for i := range out.Items {
		p := &out.Items[i]
		ids[i], index[p.ID] = p.ID, p
	}
	hosts, err := store.Rows(ctx, tx, func(row *sql.Rows, h *CMDBProcessHost) error {
		return row.Scan(&h.process, &h.ID, &h.HostName, &h.Address, &h.LifecycleStatus, &h.State, &h.ObservedAt)
	}, selectProcessHosts+` WHERE x.process_id=ANY($2) ORDER BY h.name,h.id`, env, pq.Array(ids))
	for _, h := range hosts {
		p := index[h.process]
		p.Hosts = append(p.Hosts, h)
	}
	return out, err
}

func (in *CMDBProcessInput) check(fields *httpx.FieldErrors) {
	in.Name = fields.Name("name", "进程名称", in.Name, 128)
	in.ProcessName = fields.Line("processName", "进程名", in.ProcessName, 255)
	in.WorkDir = fields.Line("workDir", "工作目录", in.WorkDir, 500)
	if in.Port < 0 || in.Port > 65535 {
		fields.Add("port", "端口应在 0 到 65535 之间")
	}
	in.HostIDs = append([]string{}, in.HostIDs...) // 没写时也要是空数组，才会清空
	slices.Sort(in.HostIDs)
	in.HostIDs = slices.Compact(in.HostIDs)
}

// save 写入一条进程登记和它的主机，返回写完的样子。
func (in CMDBProcessInput) save(ctx context.Context, tx *sql.Tx, scope envapi.Scope, id, statement, action string) (CMDBProcess, error) {
	var saved string
	if err := tx.QueryRowContext(ctx, statement, id, in.Name, in.ProcessName, in.Port, in.WorkDir, scope.Actor.ID).Scan(&saved); err != nil {
		return CMDBProcess{}, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM cmdb_process_hosts WHERE process_id=$1 AND host_id<>ALL($2)`, id, pq.Array(in.HostIDs)); err != nil {
		return CMDBProcess{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO cmdb_process_hosts(process_id,host_id) SELECT $1,id FROM cmdb_hosts WHERE id=ANY($2) AND deleted_at IS NULL
 ON CONFLICT DO NOTHING`, id, pq.Array(in.HostIDs)); err != nil {
		return CMDBProcess{}, err
	}
	page, err := (processQuery{ids: []string{id}}).read(ctx, tx, scope.Env)
	items := page.Items
	if err != nil {
		return CMDBProcess{}, err
	}
	if len(items) == 0 {
		return CMDBProcess{}, sql.ErrNoRows
	}
	if missing := len(in.HostIDs) - len(items[0].Hosts); missing > 0 {
		return items[0], httpx.OneField("hostIds", fmt.Sprintf("有 %d 台主机不存在或已删除，请刷新后重新选择", missing))
	}
	return items[0], scope.Audit(ctx, tx, action, id, map[string]any{"name": in.Name})
}

const (
	insertProcess = `INSERT INTO cmdb_processes(id,name,process_name,port,work_dir,updated_by) VALUES($1,$2,$3,$4,$5,$6) RETURNING id`
	updateProcess = `UPDATE cmdb_processes SET name=$2,process_name=$3,port=$4,work_dir=$5,updated_by=$6,updated_at=now() WHERE id=$1 RETURNING id`
)

func (a API) createProcess(w http.ResponseWriter, r *http.Request) {
	a.saveProcess(w, r, http.StatusCreated, store.UID(), insertProcess, "cmdb.process.create")
}

func (a API) updateProcess(w http.ResponseWriter, r *http.Request) {
	a.saveProcess(w, r, http.StatusOK, r.PathValue("id"), updateProcess, "cmdb.process.update")
}

func (a API) saveProcess(w http.ResponseWriter, r *http.Request, status int, id, statement, action string) {
	scope, ok := a.Edit(w, r)
	if !ok {
		return
	}
	var in CMDBProcessInput
	if !httpx.DecodeLimit(w, r, &in, envapi.MaxBodyBytes) {
		return
	}
	var process CMDBProcess
	if scope.Write(w, r, processMissing, func(tx *sql.Tx) (err error) {
		var fields httpx.FieldErrors
		if in.check(&fields); fields.Any() {
			return &fields
		}
		process, err = in.save(r.Context(), tx, scope, id, statement, action)
		return err
	}) {
		httpx.WriteJSON(w, status, process)
	}
}

func (a API) listProcesses(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Read(w, r)
	if !ok {
		return
	}
	filter, ok := processFilters(w, r)
	if !ok {
		return
	}
	page, err := filter.page(r.Context(), scope)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, page)
}

func (a API) removeProcess(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Edit(w, r)
	if !ok {
		return
	}
	id, ctx := r.PathValue("id"), r.Context()
	if scope.Write(w, r, processMissing, func(tx *sql.Tx) error {
		var name string
		if err := tx.QueryRowContext(ctx, `DELETE FROM cmdb_processes WHERE id=$1 RETURNING name`, id).Scan(&name); err != nil {
			return err
		}
		return scope.Audit(ctx, tx, "cmdb.process.delete", id, map[string]any{"name": name})
	}) {
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": id})
	}
}
