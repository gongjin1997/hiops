package definition

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/lib/pq"

	"hiops/internal/cmdb/host"
	"hiops/internal/cmdb/hostref"
	"hiops/internal/cmdb/masterdata"
	"hiops/internal/cmdb/topology"
	"hiops/internal/envapi"
	"hiops/internal/httpx"
	"hiops/internal/store"
)

const (
	maxConditions = 10
	groupMissing  = "动态分组不存在"
)

// CMDBGroupCondition 是动态分组的一个条件。
type CMDBGroupCondition struct {
	Field string `json:"field" label:"主机字段" required:"true" enum:"hostName,address,label,region,securityZone,topologyNode,lifecycleStatus,access"`
	Key   string `json:"key" label:"标签名" desc:"字段是 label 时必填"`
	Op    string `json:"op" label:"比较方式" required:"true" enum:"contains,equals,notEquals" desc:"contains 只用在主机名、IP 地址和标签上，不区分大小写"`
	Value string `json:"value" label:"比较值" desc:"区域、安全域和业务节点填编号，业务节点含下级节点；access 填 connected（已接入 hiops-agent）或 none（未接入）"`
}

// CMDBDynamicGroupInput 是分组能改的内容，修改时整条替换。成员每次按条件现算，不存名单。
type CMDBDynamicGroupInput struct {
	Name        string               `json:"name" label:"分组名称" required:"true" minLength:"1" maxLength:"128"`
	Conditions  []CMDBGroupCondition `json:"conditions" label:"条件" required:"true" desc:"最多 10 个，要同时满足；空数组表示全部在用主机"`
	Description string               `json:"description" label:"说明" maxLength:"500"`
}

// CMDBDynamicGroup 仅返回匹配数，展开时再读取指定分组的成员。
type CMDBDynamicGroup struct {
	ID string `json:"id" label:"编号"`
	CMDBDynamicGroupInput
	HostCount int       `json:"hostCount" label:"匹配主机数" desc:"不含已退役或已删除主机"`
	UpdatedBy string    `json:"updatedBy" label:"更新人编号"`
	UpdatedAt time.Time `json:"updatedAt" label:"更新时间"`
}

type CMDBDynamicGroupList struct {
	Items []CMDBDynamicGroup `json:"items" label:"全部动态分组" required:"true"`
}

// CMDBDynamicGroupPreviewRequest 是还没保存的条件。
type CMDBDynamicGroupPreviewRequest struct {
	Conditions []CMDBGroupCondition `json:"conditions" label:"条件" required:"true" desc:"最多 10 个，要同时满足"`
}

type CMDBGroupMembers struct {
	Items []host.HostTarget `json:"items" label:"匹配的在用主机" required:"true" desc:"按主机名、编号排序"`
}

const groupColumns = `id,name,conditions,description,updated_by,updated_at`

func (g *CMDBDynamicGroup) scan(row interface{ Scan(...any) error }) error {
	var conditions []byte
	if err := row.Scan(&g.ID, &g.Name, &conditions, &g.Description, &g.UpdatedBy, &g.UpdatedAt); err != nil {
		return err
	}
	return json.Unmarshal(conditions, &g.Conditions)
}

func loadGroups(ctx context.Context, q store.Queryer, ids []string, protect bool) ([]CMDBDynamicGroup, error) {
	query := "SELECT " + groupColumns + " FROM cmdb_dynamic_groups WHERE $1::text[] IS NULL OR id=ANY($1) ORDER BY name,id"
	if protect {
		query += " FOR SHARE"
	}
	return store.Rows(ctx, q, func(row *sql.Rows, g *CMDBDynamicGroup) error { return g.scan(row) }, query, pq.Array(ids))
}

// holds 判断一台主机满不满足条件。
func (c CMDBGroupCondition) holds(h *candidate, tree topology.Directory) bool {
	value := strings.ToLower(c.Value)
	text, equal := "", false
	switch c.Field {
	case "hostName":
		text = h.HostName
	case "address":
		text = h.Address
	case "label":
		label, ok := h.Labels[c.Key]
		if !ok {
			return c.Op == "notEquals"
		}
		text = label
	case "region":
		text = h.RegionID
	case "securityZone":
		text = h.SecurityZoneID
	case "topologyNode":
		equal = slices.ContainsFunc(tree.Path(h.TopologyNodeID), func(n topology.Node) bool { return n.ID == c.Value })
	case "lifecycleStatus":
		text = h.LifecycleStatus
	case "access":
		if text = "none"; h.NodeID != "" {
			text = "connected"
		}
	}
	text = strings.ToLower(text)
	if c.Op == "contains" {
		return strings.Contains(text, value)
	}
	return (equal || c.Field != "topologyNode" && text == value) == (c.Op == "equals")
}

// 只读条件和目标所需的列，不加载主机配置、使用登记、采集结果和规则详情。
type candidate struct {
	host.HostTarget
	RegionID, SecurityZoneID, TopologyNodeID string
	Labels                                   map[string]string
}

type members struct {
	hosts []candidate
	tree  topology.Directory
}

func loadMembers(ctx context.Context, q store.Queryer, env string) (m members, err error) {
	if m.tree, err = topology.Load(ctx, q); err != nil {
		return m, err
	}
	m.hosts, err = store.Rows(ctx, q, func(row *sql.Rows, h *candidate) error {
		var labels []byte
		if err := row.Scan(&h.ID, &h.HostName, &h.Address, &h.LifecycleStatus, &h.NodeID, &h.NodeOnline, &h.NodeDisabled, &h.RegionID, &h.SecurityZoneID, &h.TopologyNodeID, &labels); err != nil {
			return err
		}
		return json.Unmarshal(labels, &h.Labels)
	}, `SELECT h.id,h.name,h.address,h.lifecycle,coalesce(n.id,''),`+hostref.NodeOnline("n")+`,n.disabled_at IS NOT NULL,
 coalesce(h.region_id,''),coalesce(h.zone_id,''),coalesce(h.topology_node_id,''),h.labels
 FROM cmdb_hosts h LEFT JOIN node_agents n ON n.environment_id=$1 AND n.host_asset_id=h.id AND n.retired_at IS NULL AND n.token_hash<>''
 WHERE `+hostref.InUse("h")+` ORDER BY lower(h.name),h.id`, env)
	return m, err
}

func (m members) match(conditions []CMDBGroupCondition, visit func(host.HostTarget)) int {
	if len(conditions) == 0 && visit == nil {
		return len(m.hosts)
	}
	count := 0
	for i := range m.hosts {
		h := &m.hosts[i]
		if slices.ContainsFunc(conditions, func(c CMDBGroupCondition) bool { return !c.holds(h, m.tree) }) {
			continue
		}
		count++
		if visit != nil {
			visit(h.HostTarget)
		}
	}
	return count
}

func (m members) selected(conditions []CMDBGroupCondition) CMDBGroupMembers {
	out := CMDBGroupMembers{Items: []host.HostTarget{}}
	m.match(conditions, func(h host.HostTarget) { out.Items = append(out.Items, h) })
	return out
}

// GroupHosts 只展开部署规划引用的分组。写入规划时持有共享锁，删除方等写完再核对引用。
func GroupHosts(ctx context.Context, q store.Queryer, env string, ids []string, protect bool) (map[string][]string, error) {
	hosts := make(map[string][]string, len(ids))
	if len(ids) == 0 {
		return hosts, nil
	}
	groups, err := loadGroups(ctx, q, ids, protect)
	if err != nil || len(groups) == 0 {
		return hosts, err
	}
	m, err := loadMembers(ctx, q, env)
	if err != nil {
		return nil, err
	}
	for _, g := range groups {
		names := []string{}
		m.match(g.Conditions, func(h host.HostTarget) { names = append(names, h.HostName) })
		hosts[g.ID] = names
	}
	return hosts, err
}

// checkConditions 检查并整理条件。填编号的，编号要真有；锁住它们，保存完之前删不掉。
func checkConditions(ctx context.Context, tx *sql.Tx, fields *httpx.FieldErrors, conditions []CMDBGroupCondition) error {
	if len(conditions) > maxConditions {
		fields.Add("conditions", fmt.Sprintf("条件最多 %d 个", maxConditions))
		return nil
	}
	refs := map[string][2]string{
		"region":       {`SELECT true FROM config_master_data WHERE id=$1 AND level='` + masterdata.Region + `' FOR KEY SHARE`, "区域不存在"},
		"securityZone": {`SELECT true FROM config_master_data WHERE id=$1 AND level='` + masterdata.Zone + `' FOR KEY SHARE`, "安全域不存在"},
		"topologyNode": {`SELECT true FROM cmdb_topology_nodes WHERE id=$1 FOR KEY SHARE`, "业务节点不存在"},
	}
	choices := map[string][]string{
		"lifecycleStatus": {host.Planned, host.Active, host.Maintenance}, "access": {"connected", "none"},
	}
	for i := range conditions {
		c := &conditions[i]
		at := func(key string) string { return fmt.Sprintf("conditions[%d].%s", i, key) }
		c.Key = fields.Line(at("key"), "标签名", c.Key, 64)
		c.Value = fields.Line(at("value"), "比较值", c.Value, 256)
		text := c.Field == "hostName" || c.Field == "address" || c.Field == "label"
		ref, choice := refs[c.Field], choices[c.Field]
		if !text && ref[0] == "" && choice == nil {
			fields.Add(at("field"), "请选择主机字段")
			continue
		}
		if c.Field == "label" && c.Key == "" {
			fields.Add(at("key"), "请填写标签名")
		} else if c.Field != "label" && c.Key != "" {
			fields.Add(at("key"), "只有标签条件能写标签名")
		}
		if c.Op != "equals" && c.Op != "notEquals" && !(text && c.Op == "contains") {
			fields.Add(at("op"), "请选择比较方式")
		}
		switch {
		case c.Field == "label": // 标签的值可以是空的
		case c.Value == "":
			fields.Add(at("value"), "请填写比较值")
		case choice != nil && !slices.Contains(choice, c.Value):
			fields.Add(at("value"), "请从可选值里选")
		case ref[0] != "":
			var found bool
			err := tx.QueryRowContext(ctx, ref[0], c.Value).Scan(&found)
			if errors.Is(err, sql.ErrNoRows) {
				fields.Add(at("value"), ref[1]+"，请刷新后重新选择")
			} else if err != nil {
				return err
			}
		}
	}
	return nil
}

func (a API) listGroups(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Read(w, r)
	if !ok {
		return
	}
	var groups []CMDBDynamicGroup
	ctx := r.Context()
	err := store.ReadSnapshot(ctx, scope.DB, func(tx *sql.Tx) error {
		var err error
		groups, err = loadGroups(ctx, tx, nil, false)
		if err != nil || len(groups) == 0 {
			return err
		}
		m, err := loadMembers(ctx, tx, scope.Env)
		if err != nil {
			return err
		}
		for i := range groups {
			groups[i].HostCount = m.match(groups[i].Conditions, nil)
		}
		return nil
	})
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, CMDBDynamicGroupList{Items: groups})
}

func (a API) groupMembers(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Read(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	var out CMDBGroupMembers
	err := store.ReadSnapshot(ctx, scope.DB, func(tx *sql.Tx) error {
		groups, err := loadGroups(ctx, tx, []string{r.PathValue("id")}, false)
		if err != nil {
			return err
		}
		if len(groups) == 0 {
			return sql.ErrNoRows
		}
		m, err := loadMembers(ctx, tx, scope.Env)
		if err == nil {
			out = m.selected(groups[0].Conditions)
		}
		return err
	})
	if err != nil {
		envapi.Fail(w, err, groupMissing)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (a API) previewGroup(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Read(w, r)
	if !ok {
		return
	}
	var in CMDBDynamicGroupPreviewRequest
	if !httpx.DecodeLimit(w, r, &in, envapi.MaxBodyBytes) {
		return
	}
	var out CMDBGroupMembers
	if scope.Write(w, r, groupMissing, func(tx *sql.Tx) error {
		var fields httpx.FieldErrors
		if err := checkConditions(r.Context(), tx, &fields, in.Conditions); err != nil {
			return err
		}
		if fields.Any() {
			return &fields
		}
		m, err := loadMembers(r.Context(), tx, scope.Env)
		if err == nil {
			out = m.selected(in.Conditions)
		}
		return err
	}) {
		httpx.WriteJSON(w, http.StatusOK, out)
	}
}

func (a API) createGroup(w http.ResponseWriter, r *http.Request) {
	a.saveGroup(w, r, http.StatusCreated, store.UID(), `INSERT INTO cmdb_dynamic_groups(id,name,conditions,description,updated_by)
 VALUES($1,$2,$3,$4,$5) RETURNING `+groupColumns, "cmdb.dynamic_group.create")
}

func (a API) updateGroup(w http.ResponseWriter, r *http.Request) {
	a.saveGroup(w, r, http.StatusOK, r.PathValue("id"), `UPDATE cmdb_dynamic_groups SET name=$2,conditions=$3,description=$4,
 updated_by=$5,updated_at=now() WHERE id=$1 RETURNING `+groupColumns, "cmdb.dynamic_group.update")
}

func (a API) saveGroup(w http.ResponseWriter, r *http.Request, status int, id, statement, action string) {
	scope, ok := a.Edit(w, r)
	if !ok {
		return
	}
	var in CMDBDynamicGroupInput
	if !httpx.DecodeLimit(w, r, &in, envapi.MaxBodyBytes) {
		return
	}
	ctx, group := r.Context(), CMDBDynamicGroup{}
	if scope.Write(w, r, groupMissing, func(tx *sql.Tx) error {
		var fields httpx.FieldErrors
		in.Name = fields.Name("name", "分组名称", in.Name, 128)
		in.Description = fields.Note("description", "说明", in.Description, 500)
		if in.Conditions == nil {
			fields.Add("conditions", "请写明条件，匹配全部在用主机时传空数组")
		}
		if err := checkConditions(ctx, tx, &fields, in.Conditions); err != nil {
			return err
		}
		if fields.Any() {
			return &fields
		}
		conditions, err := json.Marshal(in.Conditions)
		if err != nil {
			return err
		}
		if err = group.scan(tx.QueryRowContext(ctx, statement, id, in.Name, conditions, in.Description, scope.Actor.ID)); err != nil {
			return err
		}
		m, err := loadMembers(ctx, tx, scope.Env)
		if err != nil {
			return err
		}
		group.HostCount = m.match(group.Conditions, nil)
		return scope.Audit(ctx, tx, action, id, map[string]any{"name": group.Name})
	}) {
		httpx.WriteJSON(w, status, group)
	}
}

func (a API) removeGroup(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Edit(w, r)
	if !ok {
		return
	}
	id, ctx := r.PathValue("id"), r.Context()
	if scope.Write(w, r, groupMissing, func(tx *sql.Tx) error {
		var name, service string
		if err := tx.QueryRowContext(ctx, `SELECT name FROM cmdb_dynamic_groups WHERE id=$1 FOR UPDATE`, id).Scan(&name); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `SELECT coalesce(min(service_name),'') FROM delivery_site_service_bindings WHERE environment_id=$1 AND dynamic_group_id=$2`,
			scope.Env, id).Scan(&service); err != nil {
			return err
		}
		if service != "" {
			return envapi.Blocked{Gate: "dynamic_group", Code: "in_use", Message: "部署规划里的服务“" + service + "”正在用这个动态分组，请先在部署参数里换掉再删除"}
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM cmdb_dynamic_groups WHERE id=$1`, id); err != nil {
			return err
		}
		return scope.Audit(ctx, tx, "cmdb.dynamic_group.delete", id, map[string]any{"name": name})
	}) {
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": id})
	}
}
