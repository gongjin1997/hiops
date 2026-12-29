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

var fromGroupHosts = ` FROM cmdb_hosts h LEFT JOIN node_agents n ON n.environment_id=$1
 AND n.host_asset_id=h.id AND n.retired_at IS NULL AND n.token_hash<>''
 WHERE ` + hostref.InUse("h")

// 分组列表、规划和成员预览共用条件。字段只取固定表达式，标签名、比较值都用参数。
type groupArgs struct {
	values  []any
	columns []string
}

func groupSlot[T comparable](slots *[]T, v T) int {
	if i := slices.Index(*slots, v); i >= 0 {
		return i
	}
	*slots = append(*slots, v)
	return len(*slots) - 1
}

func (a *groupArgs) bind(value string) string {
	return fmt.Sprintf("$%d", groupSlot(&a.values, any(value))+1)
}

// 同一批的相同标签、拓扑分支只算一次。预览单个分组时直接过滤。
func (a *groupArgs) project(field string) string {
	if a.columns == nil {
		return field
	}
	return fmt.Sprintf("f%d", groupSlot(&a.columns, field))
}

var hostColumns = map[string]string{
	"hostName": "h.name", "address": "h.address", "region": "h.region_id",
	"securityZone": "h.zone_id", "lifecycleStatus": "h.lifecycle",
	"access": `(CASE WHEN n.id IS NULL THEN 'none' ELSE 'connected' END)`,
}

func (a *groupArgs) match(conditions []CMDBGroupCondition) string {
	if len(conditions) == 0 {
		return "true"
	}
	clauses := make([]string, len(conditions))
	for i, c := range conditions {
		value := a.bind(c.Value)
		field := hostColumns[c.Field]
		switch c.Field {
		case "label":
			field = "(h.labels->>" + a.bind(c.Key) + "::text)"
		case "topologyNode":
			clauses[i] = a.project(`h.topology_node_id IN (WITH RECURSIVE branch(id) AS (
    SELECT id FROM cmdb_topology_nodes WHERE id=` + value + ` UNION
    SELECT t.id FROM cmdb_topology_nodes t JOIN branch b ON t.parent_id=b.id)
    SELECT id FROM branch)`)
		}
		if field != "" {
			field = a.project("lower(" + field + ")")
			clauses[i] = field + "=lower(" + value + ")"
			if c.Op == "contains" {
				clauses[i] = "strpos(" + field + ",lower(" + value + "))>0"
			}
		}
		if c.Op == "notEquals" {
			// 缺少标签或未分配归属时，“不等于”也成立。
			clauses[i] = "(" + clauses[i] + ") IS NOT TRUE"
		}
	}
	return strings.Join(clauses, " AND ")
}

func selectedMembers(ctx context.Context, tx *sql.Tx, env string, conditions []CMDBGroupCondition) (CMDBGroupMembers, error) {
	args := groupArgs{values: []any{env}}
	query := `SELECT h.id,h.name,h.address,h.lifecycle,coalesce(n.id,''),` + hostref.NodeOnline("n") + `,n.disabled_at IS NOT NULL` +
		fromGroupHosts + " AND " + args.match(conditions) + " ORDER BY lower(h.name),h.id"
	items, err := store.Rows(ctx, tx, func(row *sql.Rows, h *host.HostTarget) error {
		return row.Scan(&h.ID, &h.HostName, &h.Address, &h.LifecycleStatus, &h.NodeID, &h.NodeOnline, &h.NodeDisabled)
	}, query, args.values...)
	return CMDBGroupMembers{Items: items}, err
}

// 每批只扫一次主机。列表返回计数，部署规划只返回主机名，分批限制结果列和参数的数量。
func summarizeGroups(ctx context.Context, tx *sql.Tx, env string, groups []CMDBDynamicGroup, hosts map[string][]string) error {
	for batch := range slices.Chunk(groups, 128) {
		args := groupArgs{values: []any{env}, columns: []string{}}
		cols, dest := make([]string, len(batch)), make([]any, len(batch))
		names := make([]pq.StringArray, len(batch))
		for i, g := range batch {
			filter := " FILTER (WHERE " + args.match(g.Conditions) + ")"
			if hosts == nil {
				cols[i], dest[i] = "count(*)"+filter, &batch[i].HostCount
			} else {
				cols[i], dest[i] = "coalesce(array_agg(h.name ORDER BY lower(h.name),h.id)"+filter+",'{}')", &names[i]
			}
		}
		for i, f := range args.columns {
			args.columns[i] = fmt.Sprintf(",%s AS f%d", f, i)
		}
		query := "WITH candidates AS MATERIALIZED (SELECT h.id,h.name" + strings.Join(args.columns, "") + fromGroupHosts +
			") SELECT " + strings.Join(cols, ",") + " FROM candidates h"
		if err := tx.QueryRowContext(ctx, query, args.values...).Scan(dest...); err != nil {
			return err
		}
		if hosts != nil {
			for i, g := range batch {
				hosts[g.ID] = names[i]
			}
		}
	}
	return nil
}

// GroupHosts 只展开部署规划引用的分组。写入规划时持有共享锁，删除方等写完再核对引用。
func GroupHosts(ctx context.Context, tx *sql.Tx, env string, ids []string, protect bool) (map[string][]string, error) {
	hosts := make(map[string][]string, len(ids))
	if len(ids) == 0 {
		return hosts, nil
	}
	groups, err := loadGroups(ctx, tx, ids, protect)
	if err == nil {
		err = summarizeGroups(ctx, tx, env, groups, hosts)
	}
	return hosts, err
}

// checkConditions 检查并整理条件。填编号的，编号要真有；锁住它们，保存完之前删不掉。
func checkConditions(ctx context.Context, tx *sql.Tx, fields *httpx.FieldErrors, conditions []CMDBGroupCondition) error {
	if conditions == nil {
		fields.Add("conditions", "请写明条件，匹配全部在用主机时传空数组")
		return fields
	}
	if len(conditions) > maxConditions {
		fields.Add("conditions", fmt.Sprintf("条件最多 %d 个", maxConditions))
		return fields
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
	return fields.Err()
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
		if err != nil {
			return err
		}
		return summarizeGroups(ctx, tx, scope.Env, groups, nil)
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
		var data []byte
		if err := tx.QueryRowContext(ctx, `SELECT conditions FROM cmdb_dynamic_groups WHERE id=$1`, r.PathValue("id")).Scan(&data); err != nil {
			return err
		}
		var conditions []CMDBGroupCondition
		if err := json.Unmarshal(data, &conditions); err != nil {
			return err
		}
		var err error
		out, err = selectedMembers(ctx, tx, scope.Env, conditions)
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
		var err error
		out, err = selectedMembers(r.Context(), tx, scope.Env, in.Conditions)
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
	ctx, saved := r.Context(), make([]CMDBDynamicGroup, 1)
	group := &saved[0]
	if scope.Write(w, r, groupMissing, func(tx *sql.Tx) error {
		var fields httpx.FieldErrors
		in.Name = fields.Name("name", "分组名称", in.Name, 128)
		in.Description = fields.Note("description", "说明", in.Description, 500)
		if err := checkConditions(ctx, tx, &fields, in.Conditions); err != nil {
			return err
		}
		conditions, err := json.Marshal(in.Conditions)
		if err != nil {
			return err
		}
		if err = group.scan(tx.QueryRowContext(ctx, statement, id, in.Name, conditions, in.Description, scope.Actor.ID)); err != nil {
			return err
		}
		if err = summarizeGroups(ctx, tx, scope.Env, saved, nil); err != nil {
			return err
		}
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
