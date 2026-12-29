package host

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"strings"

	"github.com/lib/pq"

	"hiops/internal/audit"
	"hiops/internal/cmdb/masterdata"
	"hiops/internal/cmdb/region"
	"hiops/internal/cmdb/topology"
	"hiops/internal/envapi"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/iam/token"
	"hiops/internal/store"
)

// editor 在一个事务里改主机。
type editor struct {
	ctx    context.Context
	tx     *sql.Tx
	scope  envapi.Scope
	master masterdata.Data
	tree   topology.Directory
}

// begin 让改主机的请求排队：发布、退役、删除、登记使用拿的是同一把锁。等到锁以后重新核对权限和登录状态，
// 不用排队之前看到的结果。
func begin(r *http.Request, tx *sql.Tx, scope envapi.Scope) (*editor, error) {
	ctx := r.Context()
	err := store.AuthorizeChange(ctx, tx, scope.Env, scope.Actor.ID, perm.LevelOperate, httpx.Reject(http.StatusForbidden, "当前成员无权修改主机"))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, httpx.Reject(http.StatusForbidden, "当前环境或账号不可用")
	}
	if err != nil {
		return nil, err
	}
	if err = token.Recheck(r, tx, scope.Actor.ID); err != nil {
		return nil, err
	}
	e := &editor{ctx: ctx, tx: tx, scope: scope}
	if e.master, err = masterdata.Load(ctx, tx); err != nil {
		return nil, err
	}
	e.tree, err = topology.Load(ctx, tx)
	return e, err
}

// edit 检查请求内容，再在事务里执行 do。返回 false 时响应已经写好。
func (a API) edit(w http.ResponseWriter, r *http.Request, body any, check func(*httpx.FieldErrors), do func(*editor) error) bool {
	scope, ok := a.Edit(w, r)
	if !ok || !httpx.DecodeLimit(w, r, body, envapi.MaxBodyBytes) {
		return false
	}
	var fields httpx.FieldErrors
	if check(&fields); fields.Any() {
		httpx.FailFields(w, fields.List())
		return false
	}
	return scope.Write(w, r, missing, func(tx *sql.Tx) error {
		e, err := begin(r, tx, scope)
		if err != nil {
			return err
		}
		return do(e)
	})
}

// hosts 锁住并读出这些主机，顺序和 ids 一样。有一台不存在就整批不做。
func (e *editor) hosts(ids ...string) ([]HostAssetView, error) {
	// 先锁再读：读的那条语句要连着别的表，等锁期间别人改的内容它看不全。
	if _, err := e.tx.ExecContext(e.ctx, `SELECT 1 FROM cmdb_hosts WHERE id=ANY($1) ORDER BY id FOR UPDATE`, pq.Array(ids)); err != nil {
		return nil, err
	}
	hosts, err := readHosts(e.ctx, e.tx, e.scope.Env, ids, true)
	if err != nil {
		return nil, err
	}
	if gone := len(ids) - len(hosts); gone > 0 && len(ids) > 1 {
		return nil, httpx.Reject(http.StatusNotFound, fmt.Sprintf("有 %d 台主机不存在或已删除，请刷新后重试", gone))
	} else if gone > 0 {
		return nil, sql.ErrNoRows
	}
	found := map[string]HostAssetView{}
	for _, host := range hosts {
		found[host.ID] = host
	}
	for i, id := range ids {
		hosts[i] = found[id]
	}
	return hosts, nil
}

// save 写回主机的登记内容，修订号加一。
func (e *editor) save(v HostAssetView) error {
	labels, err := json.Marshal(v.Labels)
	if err != nil {
		return err
	}
	_, err = e.tx.ExecContext(e.ctx, `UPDATE cmdb_hosts SET name=$2,address=$3,lifecycle=$4,retired_at=$5,retire_reason=$6,
 region_id=nullif($7,''),zone_id=nullif($8,''),location_manual=$9,topology_node_id=nullif($10,''),topology_manual=$11,
 description=$12,labels=$13,revision=revision+1,updated_at=now() WHERE id=$1`,
		v.ID, v.HostName, v.Address, v.LifecycleStatus, v.RetiredAt, v.RetireReason,
		v.RegionID, v.SecurityZoneID, v.LocationManual, v.TopologyNodeID, v.TopologyManual, v.Description, labels)
	return err
}

// put 把改动写到主机上，还没有保存。区域和安全域要对得上：只写了安全域时区域跟着走，换了区域时
// 原来的安全域不再算数。写了的归属算人工定的，清空后又归区域规则管。
func (e *editor) put(p patch, v *HostAssetView) error {
	for _, text := range [][2]*string{{p.name, &v.HostName}, {p.address, &v.Address}, {p.description, &v.Description}} {
		if text[0] != nil {
			*text[1] = *text[0]
		}
	}
	if p.labels != nil {
		v.Labels = p.labels
	}
	if p.region != nil || p.zone != nil {
		region, zone := v.RegionID, v.SecurityZoneID
		if p.region != nil && *p.region != region {
			region, zone = *p.region, ""
		}
		if p.zone != nil {
			if zone = *p.zone; zone != "" && p.region == nil {
				region = ""
			}
		}
		at, err := e.master.Locate(region, zone, "regionId", "securityZoneId")
		if err != nil {
			return err
		}
		v.RegionID, v.SecurityZoneID, v.LocationManual = at.RegionID, at.ZoneID, at.RegionID != ""
	}
	if p.node != nil {
		if _, ok := e.tree[*p.node]; *p.node != "" && !ok {
			return httpx.OneField("topologyNodeId", "业务节点不存在，请刷新后重新选择")
		}
		v.TopologyNodeID, v.TopologyManual = *p.node, *p.node != ""
	}
	return nil
}

func (e *editor) prepare(p patch, lifecycle string) (HostAssetView, error) {
	v := HostAssetView{HostTarget: HostTarget{ID: store.UID(), LifecycleStatus: lifecycle}, Labels: map[string]string{}}
	err := e.put(p, &v)
	return v, err
}

func (e *editor) create(p patch, lifecycle string) (HostAssetView, error) {
	v, err := e.prepare(p, lifecycle)
	if err != nil {
		return v, err
	}
	if err = e.free(v, true, true); err != nil {
		return v, err
	}
	hosts, err := e.insert([]HostAssetView{v})
	if err != nil {
		return v, err
	}
	return hosts[0], nil
}

// insert 单台登记和整批新增共用。先写完整记录，按同一批编号关联、归类、审计，按入参顺序读回。
func (e *editor) insert(hosts []HostAssetView) ([]HostAssetView, error) {
	if len(hosts) == 0 {
		return hosts, nil
	}
	rows, err := json.Marshal(hosts)
	if err != nil {
		return nil, err
	}
	result, err := e.tx.ExecContext(e.ctx, `INSERT INTO cmdb_hosts(id,name,address,lifecycle,region_id,zone_id,location_manual,topology_node_id,topology_manual,description,labels)
 SELECT id,"hostName",address,"lifecycleStatus","regionId","securityZoneId","locationManual","topologyNodeId","topologyManual",coalesce(description,''),labels
 FROM jsonb_to_recordset($1) AS h(id text,"hostName" text,address text,"lifecycleStatus" text,"regionId" text,"securityZoneId" text,
 "locationManual" boolean,"topologyNodeId" text,"topologyManual" boolean,description text,labels jsonb)
 ON CONFLICT DO NOTHING`, rows)
	if err != nil {
		return nil, err
	}
	if n, err := result.RowsAffected(); err != nil {
		return nil, err
	} else if n != int64(len(hosts)) {
		return nil, httpx.ReleaseConflict("主机名或 IP 地址已被占用，请刷新后重试")
	}
	ids := make([]string, len(hosts))
	events := make([]audit.Event, len(hosts))
	for i, v := range hosts {
		ids[i] = v.ID
		events[i] = e.scope.AuditEvent("cmdb.host.create", v.ID, map[string]any{"name": v.HostName, "address": v.Address})
	}
	if err = Link(e.ctx, e.tx, e.scope.Env, "", ids...); err != nil {
		return nil, err
	}
	if err = region.Apply(e.ctx, e.tx, e.scope.Env, ids...); err != nil {
		return nil, err
	}
	if err = audit.RecordEnvBatch(e.ctx, e.tx, events); err != nil {
		return nil, err
	}
	return e.hosts(ids...)
}

// apply 改一台主机，返回改完的样子。
func (e *editor) apply(p patch, before HostAssetView) (HostAssetView, error) {
	if before.LifecycleStatus == Retired {
		return before, httpx.ReleaseConflict("已退役主机不能修改，请先恢复")
	}
	v := before
	if err := e.put(p, &v); err != nil {
		return v, err
	}
	if err := e.rename(before, v); err != nil {
		return v, err
	}
	v, err := e.settle(v)
	if err != nil {
		return v, err
	}
	return v, e.audit("cmdb.host.update", v, e.changes(before, v))
}

// settle 保存主机，连上节点、按规则归类，再读出最新的样子。
func (e *editor) settle(v HostAssetView) (HostAssetView, error) {
	if err := e.save(v); err != nil {
		return v, err
	}
	if err := Link(e.ctx, e.tx, e.scope.Env, "", v.ID); err != nil {
		return v, err
	}
	if err := region.Apply(e.ctx, e.tx, e.scope.Env, v.ID); err != nil {
		return v, err
	}
	return one(e.ctx, e.tx, e.scope.Env, v.ID)
}

func (e *editor) audit(action string, v HostAssetView, detail map[string]any) error {
	return e.scope.Audit(e.ctx, e.tx, action, v.ID, detail)
}

// 同名节点可能属于不同路径，选中规则已匹配的区域也会改变以后是否自动归类。
func (e *editor) changes(before, after HostAssetView) map[string]any {
	out := map[string]HistoryChange{}
	add := func(field, from, to string) {
		if from != to {
			out[field] = HistoryChange{From: from, To: to}
		}
	}
	add("主机名", before.HostName, after.HostName)
	add("IP 地址", before.Address, after.Address)
	add("说明", before.Description, after.Description)
	if !maps.Equal(before.Labels, after.Labels) {
		add("标签", labelText(before.Labels), labelText(after.Labels))
	}
	if before.Placement != after.Placement {
		a, b := before.Names(e.master, e.tree), after.Names(e.master, e.tree)
		add("区域", a.Region, b.Region)
		add("安全域", a.SecurityZone, b.SecurityZone)
		add("业务节点", a.TopologyNode, b.TopologyNode)
		source := func(id string, manual bool) string {
			if id == "" {
				return "未指定"
			}
			if manual {
				return "人工指定"
			}
			return "规则匹配"
		}
		add("区域来源", source(before.RegionID, before.LocationManual), source(after.RegionID, after.LocationManual))
		add("业务节点来源", source(before.TopologyNodeID, before.TopologyManual), source(after.TopologyNodeID, after.TopologyManual))
	}
	return map[string]any{"name": after.HostName, "changes": out}
}

// rename 检查能不能改主机名和 IP。写进部署规划的主机不能改名，规划里记的是主机名。
func (e *editor) rename(before, after HostAssetView) error {
	name, address := before.HostName != after.HostName, before.Address != after.Address
	if !name && !address {
		return nil
	}
	if before.NodeID != "" {
		return onChanged(name, address, "主机已接入 hiops-agent，名称和 IP 不能改")
	}
	if name {
		var planned bool
		if err := e.tx.QueryRowContext(e.ctx, `SELECT EXISTS(SELECT 1 FROM delivery_site_service_bindings WHERE environment_id=$1 AND $2=ANY(hosts))`,
			e.scope.Env, before.HostName).Scan(&planned); err != nil {
			return err
		}
		if planned {
			return httpx.OneField("hostName", "主机写在部署规划里，请先在规划里换掉再改名")
		}
	}
	return e.free(after, name, address)
}

func onChanged(name, address bool, message string) error {
	var fields httpx.FieldErrors
	if name {
		fields.Add("hostName", message)
	}
	if address {
		fields.Add("address", message)
	}
	return fields.Err()
}

// free 检查主机名和地址没被别的在用主机占着。
func (e *editor) free(v HostAssetView, name, address bool) error {
	sameName, sameAddress, err := e.taken(v)
	if err != nil {
		return err
	}
	return onChanged(name && sameName, address && sameAddress, "已有在用的主机用着它")
}

func (e *editor) taken(v HostAssetView) (name, address bool, err error) {
	err = e.tx.QueryRowContext(e.ctx, `SELECT
 EXISTS(SELECT 1 FROM cmdb_hosts WHERE name=$2 AND lifecycle<>'retired' AND deleted_at IS NULL AND id<>$1),
 EXISTS(SELECT 1 FROM cmdb_hosts WHERE address=$3 AND lifecycle<>'retired' AND deleted_at IS NULL AND id<>$1)`, v.ID, v.HostName, v.Address).Scan(&name, &address)
	return name, address, err
}

// each 对一批主机做同一件事，返回变了几台。有主机现在不能做时收齐原因一起报，整批都不改；
// undone 是“都没有退役”这样的结尾。
func (e *editor) each(targets []HostRevision, undone string, do func(HostAssetView) (changed bool, err error)) (HostBatchResult, error) {
	var result HostBatchResult
	ids := make([]string, len(targets))
	for i, v := range targets {
		ids[i] = v.ID
	}
	hosts, err := e.hosts(ids...)
	if err != nil {
		return result, err
	}
	// hosts 已按输入顺序返回。先核对整批，再改动主机、节点或审计记录。
	for i, h := range hosts {
		if h.Revision != targets[i].Revision {
			return result, httpx.ReleaseConflict(h.HostName + "：主机修订已变化，请刷新后重试")
		}
	}
	var blocked []string
	for _, host := range hosts {
		changed, err := do(host)
		var refused *httpx.ReleaseError
		if errors.As(err, &refused) && refused.Status == http.StatusConflict {
			blocked = append(blocked, host.HostName+"："+refused.Message)
			continue
		}
		if err != nil {
			return result, err
		}
		if changed {
			result.Changed++
		}
	}
	switch total := len(blocked); {
	case total == 0:
		return result, nil
	case len(ids) == 1:
		return result, httpx.ReleaseConflict(blocked[0])
	case total > 5:
		blocked = append(blocked[:5], fmt.Sprintf("等 %d 台", total))
	}
	return result, httpx.ReleaseConflict(strings.Join(blocked, "；") + "。这一批" + undone)
}

func (a API) create(w http.ResponseWriter, r *http.Request) {
	var in CreateHostRequest
	var host HostAssetView
	var p patch
	if a.edit(w, r, &in, func(fields *httpx.FieldErrors) {
		p = in.patch()
		p.check(fields)
		if in.LifecycleStatus != Planned && in.LifecycleStatus != Active && in.LifecycleStatus != Maintenance {
			fields.Add("lifecycleStatus", "新主机的生命周期只能是规划中、使用中或维护中")
		}
	}, func(e *editor) (err error) {
		host, err = e.create(p, in.LifecycleStatus)
		return err
	}) {
		httpx.WriteJSON(w, http.StatusCreated, host)
	}
}

func (a API) update(w http.ResponseWriter, r *http.Request) {
	var in UpdateHostRequest
	var host HostAssetView
	var p patch
	if a.edit(w, r, &in, func(fields *httpx.FieldErrors) {
		p = in.patch()
		p.check(fields)
	}, func(e *editor) error {
		hosts, err := e.hosts(r.PathValue("id"))
		if err != nil {
			return err
		}
		if hosts[0].Revision != in.Revision {
			return httpx.ReleaseConflict("主机修订已变化，请刷新后重试")
		}
		host, err = e.apply(p, hosts[0])
		return err
	}) {
		httpx.WriteJSON(w, http.StatusOK, host)
	}
}

func (a API) assign(w http.ResponseWriter, r *http.Request) {
	var in AssignHostsRequest
	var result HostBatchResult
	var p patch
	if a.edit(w, r, &in, func(fields *httpx.FieldErrors) {
		p = in.patch()
		p.check(fields)
		in.check(fields, "调整")
		if p.empty() {
			fields.Add("body", "请至少选择一项要调整的归属")
		}
	}, func(e *editor) (err error) {
		result, err = e.assign(in.Hosts, p)
		return err
	}) {
		httpx.WriteJSON(w, http.StatusOK, result)
	}
}

// 批量调整只改归属。主机和节点已在同一批锁下读出，清空人工选择时先算出最终位置，
// 这样恢复成原规则的主机不会因为中间步骤写两次，也不会凭空增加修订和历史。
func (e *editor) assign(targets []HostRevision, p patch) (HostBatchResult, error) {
	rules, err := region.Rules(e.ctx, e.tx, true)
	if err != nil {
		return HostBatchResult{}, err
	}
	type assignment struct {
		region.Placement
		ID     string `json:"id"`
		RuleID string `json:"ruleId"`
	}
	var rows []assignment
	var events []audit.Event
	result, err := e.each(targets, "都没有调整", func(before HostAssetView) (bool, error) {
		if before.LifecycleStatus == Retired {
			return false, httpx.ReleaseConflict("已退役主机不能修改，请先恢复")
		}
		v := before
		if err := e.put(p, &v); err != nil {
			return false, err
		}
		addresses := []string{v.Address}
		for _, iface := range v.Interfaces {
			addresses = append(addresses, iface.Addresses...)
		}
		to, rule := v.Resolve(rules, v.HostName, addresses, v.Labels)
		if to == before.Placement {
			return false, nil
		}
		row := assignment{Placement: to, ID: v.ID}
		if rule != nil {
			row.RuleID = rule.ID
		}
		v.Placement = to
		rows = append(rows, row)
		events = append(events, e.scope.AuditEvent("cmdb.host.assign", v.ID, e.changes(before, v)))
		return true, nil
	})
	if err != nil || len(rows) == 0 {
		return result, err
	}
	data, err := json.Marshal(rows)
	if err != nil {
		return result, err
	}
	written, err := e.tx.ExecContext(e.ctx, `UPDATE cmdb_hosts h SET
 region_id=v."regionId", zone_id=v."securityZoneId", location_manual=v."locationManual",
 topology_node_id=v."topologyNodeId", topology_manual=v."topologyManual",rule_id=coalesce(nullif(v."ruleId",''),h.rule_id),
 revision=h.revision+1,updated_at=now()
 FROM jsonb_to_recordset($1) AS v(id text,"regionId" text,"securityZoneId" text,"locationManual" boolean,
 "topologyNodeId" text,"topologyManual" boolean,"ruleId" text)
 WHERE h.id=v.id`, data)
	if err != nil {
		return result, err
	}
	if n, err := written.RowsAffected(); err != nil {
		return result, err
	} else if n != int64(result.Changed) {
		return result, httpx.ReleaseConflict("主机归属未全部写入，请刷新后重试")
	}
	return result, audit.RecordEnvBatch(e.ctx, e.tx, events)
}
