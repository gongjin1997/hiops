package definition

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/lib/pq"

	"hiops/internal/cmdb/catalog"
	"hiops/internal/cmdb/host"
	"hiops/internal/cmdb/topology"
	"hiops/internal/envapi"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/store"
)

const maxConditions = 10

// CMDBGroupCondition 是动态分组的一个条件。
type CMDBGroupCondition struct {
	Field string `json:"field" label:"主机字段" required:"true" enum:"hostName,address,region,securityZone,topologyNode,lifecycleStatus,channelType,label"`
	Key   string `json:"key" label:"标签键" desc:"字段是 label 时必填"`
	Op    string `json:"op" label:"比较方式" required:"true" enum:"contains,equals,notEquals" desc:"文本不区分大小写，业务节点只支持 equals 和 notEquals"`
	Value string `json:"value" label:"比较值" desc:"业务节点须填当前环境的节点编号，匹配含下级。区域和安全域可按编号比较"`
}

// CMDBDynamicGroupRequest 描述一个动态分组。成员每次按条件现算，不存名单。
type CMDBDynamicGroupRequest struct {
	Name        string               `json:"name" label:"分组名称" required:"true" minLength:"1" pattern:"\\S"`
	Conditions  []CMDBGroupCondition `json:"conditions" label:"条件" desc:"最多 10 个，要同时满足。空数组表示全部有效主机" required:"true"`
	Description string               `json:"description" label:"说明"`
}

// CMDBDynamicGroupResult 是一个动态分组和它现在匹配到的主机。
type CMDBDynamicGroupResult struct {
	Name           string               `json:"name" label:"分组名称"`
	Conditions     []CMDBGroupCondition `json:"conditions" label:"条件" desc:"要同时满足，空数组表示全部有效主机"`
	Description    string               `json:"description" label:"说明"`
	MatchedHostIDs []string             `json:"matchedHostIds" label:"匹配到的主机编号" desc:"不含已退役的，按主机名排序"`
	MatchedHosts   []string             `json:"matchedHosts" label:"匹配到的主机名" desc:"顺序和主机编号一致"`
	catalog.Meta
}

// CMDBDynamicGroupList 是全部动态分组。
type CMDBDynamicGroupList struct {
	Items []CMDBDynamicGroupResult `json:"items" label:"动态分组"`
	Total int                      `json:"total" label:"总数"`
}

// CMDBDynamicGroupPreviewRequest 是还没保存的条件。
type CMDBDynamicGroupPreviewRequest struct {
	Conditions []CMDBGroupCondition `json:"conditions" label:"条件" desc:"最多 10 个，要同时满足" required:"true"`
}

// CMDBDynamicGroupPreview 是这些条件现在会匹配到的主机。
type CMDBDynamicGroupPreview struct {
	Total   int      `json:"total" label:"台数"`
	HostIDs []string `json:"hostIds" label:"主机编号" desc:"不含已退役的，按主机名排序"`
}

type storedGroup struct {
	CMDBDynamicGroupRequest
	catalog.Meta
}

// field 取出主机上用来比较的内容。texts 参加全部比较，refs 是编号，只参加相等比较：
// 编号是随机的，按“包含”比会碰巧对上。
type field func(h host.HostAssetView, key string) (texts, refs []string)

var fields = map[string]field{
	"hostName": func(h host.HostAssetView, _ string) (texts, refs []string) {
		return []string{h.HostName}, []string{h.ID}
	},
	"address": func(h host.HostAssetView, _ string) (texts, refs []string) {
		return []string{h.Address}, nil
	},
	"region": func(h host.HostAssetView, _ string) (texts, refs []string) {
		return []string{h.RegionName, h.RegionCode}, []string{h.RegionID}
	},
	"securityZone": func(h host.HostAssetView, _ string) (texts, refs []string) {
		return []string{h.SecurityZoneName}, []string{h.SecurityZoneID}
	},
	"lifecycleStatus": func(h host.HostAssetView, _ string) (texts, refs []string) {
		return []string{h.LifecycleStatus}, nil
	},
	"channelType": func(h host.HostAssetView, _ string) (texts, refs []string) {
		return []string{h.ChannelType}, nil
	},
	"label": func(h host.HostAssetView, key string) (texts, refs []string) {
		if value, ok := h.Labels[key]; ok {
			return []string{value}, nil
		}
		return nil, nil
	},
}

func (c CMDBGroupCondition) holds(h host.HostAssetView, nodes topology.Directory) bool {
	if c.Field == "topologyNode" {
		in := nodes.InBranch(h.TopologyNodeID, c.Value)
		return c.Op == "equals" && in || c.Op == "notEquals" && !in
	}
	read := fields[c.Field]
	if read == nil {
		return false
	}
	texts, refs := read(h, c.Key)
	value := strings.ToLower(c.Value)
	if c.Op == "contains" {
		return slices.ContainsFunc(texts, func(text string) bool { return strings.Contains(strings.ToLower(text), value) })
	}
	equal := slices.Contains(refs, c.Value) && c.Value != "" || slices.ContainsFunc(texts, func(text string) bool { return strings.ToLower(text) == value })
	return c.Op == "equals" && equal || c.Op == "notEquals" && !equal
}

// members 是分组能从里面挑的主机：在用的，按主机名排好。
type members struct {
	hosts []host.HostAssetView
	nodes topology.Directory
}

func loadMembers(ctx context.Context, q catalog.Reader, scope envapi.Scope) (m members, err error) {
	m.hosts, m.nodes, err = host.ForDefinitions(ctx, q, scope)
	m.hosts = slices.DeleteFunc(m.hosts, func(h host.HostAssetView) bool {
		return h.HostName == "" || h.LifecycleStatus == catalog.HostLifecycleRetired
	})
	slices.SortFunc(m.hosts, func(a, b host.HostAssetView) int {
		return cmp.Or(strings.Compare(strings.ToLower(a.HostName), strings.ToLower(b.HostName)), strings.Compare(a.ID, b.ID))
	})
	return m, err
}

// 节点名称可以重复。不能让失效的“不是这个节点”条件意外圈中全部主机。
func (m members) checkNodes(conditions []CMDBGroupCondition) (invalid httpx.FieldErrors) {
	for i, c := range conditions {
		if c.Field != "topologyNode" {
			continue
		}
		if c.Op != "equals" && c.Op != "notEquals" {
			invalid.Add(fmt.Sprintf("conditions[%d].op", i), "业务节点只能选择“是”或“不是”")
		}
		if _, ok := m.nodes[c.Value]; !ok {
			invalid.Add(fmt.Sprintf("conditions[%d].value", i), "请选择当前环境的业务节点")
		}
	}
	return invalid
}

func (m members) match(conditions []CMDBGroupCondition) (ids, names []string) {
	ids, names = []string{}, []string{}
	for _, h := range m.hosts {
		if !slices.ContainsFunc(conditions, func(c CMDBGroupCondition) bool { return !c.holds(h, m.nodes) }) {
			ids, names = append(ids, h.ID), append(names, h.HostName)
		}
	}
	return ids, names
}

func (g storedGroup) describe(m members) CMDBDynamicGroupResult {
	ids, names := m.match(g.Conditions)
	return CMDBDynamicGroupResult{Name: g.Name, Conditions: g.Conditions, Description: g.Description, MatchedHostIDs: ids, MatchedHosts: names, Meta: g.Meta}
}

func readConditions(body *httpx.JSONObject) []CMDBGroupCondition {
	raw, present := body.Value("conditions")
	if body.Bad("conditions") {
		return nil
	}
	if !present {
		body.Reject("conditions", "请提供条件数组，选择全部有效主机时传空数组")
		return nil
	}
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) != nil {
		body.Reject("conditions", "条件须为数组")
		return nil
	}
	if len(items) > maxConditions {
		body.Reject("conditions", fmt.Sprintf("条件最多 %d 个", maxConditions))
		return nil
	}
	conditions := make([]CMDBGroupCondition, len(items))
	for i, item := range items {
		conditions[i] = readCondition(body, fmt.Sprintf("conditions[%d]", i), item)
	}
	return conditions
}

func readCondition(body *httpx.JSONObject, at string, raw json.RawMessage) (c CMDBGroupCondition) {
	reject := func(key, message string) { body.RejectAt("conditions", at+key, message) }
	members, duplicate, ok := httpx.JSONMembers(raw)
	if !ok {
		reject("", "条件须为对象")
		return c
	}
	targets := map[string]*string{"field": &c.Field, "key": &c.Key, "op": &c.Op, "value": &c.Value}
	for key, value := range members {
		text := targets[key]
		if text == nil || duplicate[key] {
			reject("", "条件只能有 field、key、op、value，并且不能重复")
		} else if !httpx.JSONNull(value) && json.Unmarshal(value, text) != nil || strings.ContainsRune(*text, 0) {
			reject("."+key, "须为不含空字符的字符串")
		} else {
			*text = strings.TrimSpace(*text)
		}
	}
	if fields[c.Field] == nil && c.Field != "topologyNode" {
		reject(".field", "请选择主机字段")
	}
	if c.Field == "label" && c.Key == "" {
		reject(".key", "请填写标签键")
	} else if c.Field != "label" && c.Key != "" {
		reject(".key", "只有标签条件能写标签键")
	}
	if !slices.Contains([]string{"contains", "equals", "notEquals"}, c.Op) {
		reject(".op", "请选择比较方式")
	}
	if c.Value == "" && c.Field != "label" {
		reject(".value", "请填写比较值")
	}
	return c
}

func (a API) saveGroup(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Edit(w, r)
	if !ok {
		return
	}
	body, ok := httpx.ReadJSONObject(w, r, envapi.MaxBodyBytes, false)
	if !ok {
		return
	}
	id, status := target(r, body)
	in := storedGroup{CMDBDynamicGroupRequest: CMDBDynamicGroupRequest{Name: body.Label("name", "动态分组名称", true), Description: body.Label("description", "说明", false), Conditions: readConditions(body)}, Meta: catalog.NewMeta(scope, id)}
	body.Only("name", "conditions", "description")
	if !body.OK(w) {
		return
	}
	var result CMDBDynamicGroupResult
	if scope.Write(w, r, groups.missing(), func(tx *sql.Tx) error {
		if err := catalog.LockCatalog(scope, r, tx, perm.PermCMDBModelWrite); err != nil {
			return err
		}
		m, err := loadMembers(r.Context(), tx, scope)
		if err != nil {
			return err
		}
		if fields := m.checkNodes(in.Conditions); fields.Any() {
			return &fields
		}
		raw, err := json.Marshal(in.Conditions)
		if err != nil {
			return err
		}
		stmt := `INSERT INTO cmdb_dynamic_groups(app_id,id,name,description,conditions,updated_by,updated_at)
 VALUES($1,$2,$3,$4,$5,$6,$7)`
		if status == http.StatusOK {
			stmt = `UPDATE cmdb_dynamic_groups SET name=$3,description=$4,conditions=$5,updated_by=$6,updated_at=$7
 WHERE id=$2 AND ` + localDefinition
		}
		if err = one(tx.ExecContext(r.Context(), stmt, scope.App, id, in.Name, in.Description, raw, in.UpdatedBy, in.UpdatedAt)); err != nil {
			return err
		}
		if err = scope.Audit(r.Context(), tx, groups.action+".save", id, map[string]any{"name": in.Name}); err != nil {
			return err
		}
		result = in.describe(m)
		return nil
	}) {
		httpx.WriteJSON(w, status, result)
	}
}

func (a API) deleteGroup(w http.ResponseWriter, r *http.Request) { a.remove(w, r, groups) }

func (a API) previewGroup(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Read(w, r)
	if !ok {
		return
	}
	body, ok := httpx.ReadJSONObject(w, r, envapi.MaxBodyBytes, false)
	if !ok {
		return
	}
	conditions := readConditions(body)
	body.Only("conditions")
	if !body.OK(w) {
		return
	}
	var m members
	err := store.ReadSnapshot(r.Context(), scope.DB, func(tx *sql.Tx) error {
		var err error
		m, err = loadMembers(r.Context(), tx, scope)
		return err
	})
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if fields := m.checkNodes(conditions); fields.Any() {
		httpx.FailFields(w, fields.List())
		return
	}
	ids, _ := m.match(conditions)
	httpx.WriteJSON(w, http.StatusOK, CMDBDynamicGroupPreview{Total: len(ids), HostIDs: ids})
}

// GroupHosts 只计算规划引用的分组。多处引用同一分组时也只读一行。
func GroupHosts(ctx context.Context, tx *sql.Tx, scope envapi.Scope, ids []string, protect bool) (map[string][]string, error) {
	if len(ids) == 0 {
		return map[string][]string{}, nil
	}
	docs, m, err := groupMembers(ctx, tx, scope, ids, protect)
	if err != nil {
		return nil, err
	}
	hosts := make(map[string][]string, len(docs))
	for _, doc := range docs {
		_, hosts[doc.ID] = m.match(doc.Conditions)
	}
	return hosts, nil
}

func groupMembers(ctx context.Context, q catalog.Reader, scope envapi.Scope, ids []string, protect bool) ([]storedGroup, members, error) {
	query := "SELECT " + metaColumns + "name,description,conditions FROM cmdb_dynamic_groups WHERE " + localDefinition +
		" AND ($2::text[] IS NULL OR id=ANY($2)) ORDER BY seq DESC"
	// 保存部署规划时，引用和分组必须同时存在到提交为止。只读规划不加锁。
	if protect {
		query += " FOR KEY SHARE"
	}
	docs, err := store.Rows(ctx, q, func(row *sql.Rows, g *storedGroup) error {
		var raw []byte
		if err := scanDefinition(row, &g.Meta, &g.Name, &g.Description, &raw); err != nil {
			return err
		}
		return json.Unmarshal(raw, &g.Conditions)
	}, query, scope.App, pq.Array(ids))
	if err != nil || len(docs) == 0 {
		return nil, members{}, err
	}
	m, err := loadMembers(ctx, q, scope)
	if err != nil {
		return nil, members{}, err
	}
	// 只有明确的空数组可以圈定全部有效主机。
	for _, doc := range docs {
		if fields := m.checkNodes(doc.Conditions); doc.Conditions == nil || len(doc.Conditions) > maxConditions || fields.Any() {
			return nil, members{}, fmt.Errorf("动态分组 %s 条件无效", doc.ID)
		}
	}
	return docs, m, nil
}

func (a API) listGroups(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Read(w, r)
	if !ok {
		return
	}
	var out CMDBDynamicGroupList
	err := store.ReadSnapshot(r.Context(), scope.DB, func(tx *sql.Tx) error {
		docs, m, err := groupMembers(r.Context(), tx, scope, nil, false)
		if err != nil {
			return err
		}
		out = CMDBDynamicGroupList{Items: make([]CMDBDynamicGroupResult, len(docs)), Total: len(docs)}
		for i, doc := range docs {
			out.Items[i] = doc.describe(m)
		}
		return nil
	})
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}
