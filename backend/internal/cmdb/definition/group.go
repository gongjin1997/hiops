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

	"hiops/internal/cmdb/catalog"
	"hiops/internal/cmdb/host"
	"hiops/internal/cmdb/topology"
	"hiops/internal/envapi"
	"hiops/internal/httpx"
)

const maxConditions = 10

// CMDBGroupCondition 是动态分组的一个条件。
type CMDBGroupCondition struct {
	Field string `json:"field" label:"主机字段" required:"true" enum:"hostName,address,region,securityZone,topologyNode,lifecycleStatus,channelType,label"`
	Key   string `json:"key" label:"标签键" desc:"字段是 label 时必填"`
	Op    string `json:"op" label:"比较方式" required:"true" enum:"contains,equals,notEquals" desc:"都不区分大小写"`
	Value string `json:"value" label:"比较值" desc:"区域、安全域和业务节点用 equals 时可以填编号，改名不受影响；业务节点含下级节点"`
}

// CMDBDynamicGroupRequest 描述一个动态分组。成员每次按条件现算，不存名单。
type CMDBDynamicGroupRequest struct {
	Name         string               `json:"name" label:"分组名称" required:"true" minLength:"1" pattern:"\\S"`
	Conditions   []CMDBGroupCondition `json:"conditions" label:"条件" desc:"最多 10 个，要同时满足；省略时用 matchField 和 matchPattern"`
	MatchField   string               `json:"matchField" label:"匹配字段" desc:"兼容只有一个条件的旧调用；留空按主机名匹配"`
	MatchPattern string               `json:"matchPattern" label:"匹配值" desc:"兼容只有一个条件的旧调用；忽略大小写的包含匹配，留空匹配全部有效主机"`
	Description  string               `json:"description" label:"说明"`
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
	Name        string               `json:"name"`
	Conditions  []CMDBGroupCondition `json:"conditions"`
	Description string               `json:"description"`
	catalog.Meta
}

// field 取出主机上用来比较的内容。texts 参加全部比较，refs 是编号，只参加相等比较：
// 编号是随机的，按“包含”比会碰巧对上。
type field func(h host.HostAssetView, nodes topology.Directory, key string) (texts, refs []string)

var fields = map[string]field{
	"hostName": func(h host.HostAssetView, _ topology.Directory, _ string) (texts, refs []string) {
		return []string{h.HostName}, []string{h.ID}
	},
	"address": func(h host.HostAssetView, _ topology.Directory, _ string) (texts, refs []string) {
		return []string{h.Address}, nil
	},
	"region": func(h host.HostAssetView, _ topology.Directory, _ string) (texts, refs []string) {
		return []string{h.RegionName, h.RegionCode}, []string{h.RegionID}
	},
	"securityZone": func(h host.HostAssetView, _ topology.Directory, _ string) (texts, refs []string) {
		return []string{h.SecurityZoneName}, []string{h.SecurityZoneID}
	},
	"topologyNode": func(h host.HostAssetView, nodes topology.Directory, _ string) (texts, refs []string) {
		texts = []string{h.BusinessGroup}
		for _, node := range nodes.Path(h.TopologyNodeID) {
			texts, refs = append(texts, node.Name), append(refs, node.ID)
		}
		return texts, refs
	},
	"lifecycleStatus": func(h host.HostAssetView, _ topology.Directory, _ string) (texts, refs []string) {
		return []string{h.LifecycleStatus}, nil
	},
	"channelType": func(h host.HostAssetView, _ topology.Directory, _ string) (texts, refs []string) {
		return []string{h.ChannelType}, nil
	},
	"label": func(h host.HostAssetView, _ topology.Directory, key string) (texts, refs []string) {
		if value, ok := h.Labels[key]; ok {
			return []string{value}, nil
		}
		return nil, nil
	},
}

// legacyFields 是旧调用和旧记录里的字段名。
var legacyFields = map[string]string{
	"hostName": "hostName", "host_name": "hostName", "address": "address", "host_innerip": "address",
	"regionCode": "region", "region_code": "region", "regionName": "region", "region_name": "region",
	"securityZoneName": "securityZone", "group_name": "securityZone",
	"businessGroup": "topologyNode", "business_group": "topologyNode", "topologyNode": "topologyNode", "topology_node": "topologyNode",
	"lifecycleStatus": "lifecycleStatus", "lifecycle_status": "lifecycleStatus",
}

func legacyFieldNames() []string {
	return []string{
		"hostName", "host_name", "address", "host_innerip", "regionCode", "region_code", "regionName", "region_name",
		"securityZoneName", "group_name", "businessGroup", "business_group", "topologyNode", "topology_node", "lifecycleStatus", "lifecycle_status",
	}
}

func (c CMDBGroupCondition) holds(h host.HostAssetView, nodes topology.Directory) bool {
	read := fields[c.Field]
	if read == nil {
		return false
	}
	texts, refs := read(h, nodes, c.Key)
	value := strings.ToLower(c.Value)
	if c.Op == "contains" {
		return slices.ContainsFunc(texts, func(text string) bool { return strings.Contains(strings.ToLower(text), value) })
	}
	equal := slices.Contains(refs, c.Value) && c.Value != "" || slices.ContainsFunc(texts, func(text string) bool { return strings.ToLower(text) == value })
	return equal == (c.Op == "equals")
}

// members 是分组能从里面挑的主机：在用的，按主机名排好。
type members struct {
	hosts []host.HostAssetView
	nodes topology.Directory
}

func loadMembers(ctx context.Context, q catalog.Reader, scope envapi.Scope) (m members, err error) {
	if m.nodes, err = topology.Load(ctx, q, scope.Env, scope.App); err != nil {
		return m, err
	}
	all, err := host.All(ctx, q, scope.Env, scope.App)
	for _, h := range all {
		if h.HostName != "" && h.LifecycleStatus != catalog.HostLifecycleRetired {
			m.hosts = append(m.hosts, h)
		}
	}
	slices.SortFunc(m.hosts, func(a, b host.HostAssetView) int {
		return cmp.Or(strings.Compare(strings.ToLower(a.HostName), strings.ToLower(b.HostName)), strings.Compare(a.ID, b.ID))
	})
	return m, err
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
	raw, _ := body.Value("conditions")
	conditions := []CMDBGroupCondition{}
	if body.Bad("conditions") || httpx.JSONNull(raw) {
		return conditions
	}
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) != nil {
		body.Reject("conditions", "条件须为数组")
		return conditions
	}
	if len(items) > maxConditions {
		body.Reject("conditions", fmt.Sprintf("条件最多 %d 个", maxConditions))
		return conditions
	}
	for i, item := range items {
		conditions = append(conditions, readCondition(body, fmt.Sprintf("conditions[%d]", i), item))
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
	if fields[c.Field] == nil {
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

// legacyCondition 把旧的单条件写法换成条件列表。值为空匹配全部主机，所以没有条件。
// 旧记录里不认识的字段名匹配不到任何主机，不能当成“没有条件”放宽到全部。
func legacyCondition(name, pattern string) []CMDBGroupCondition {
	if pattern == "" {
		return []CMDBGroupCondition{}
	}
	return []CMDBGroupCondition{{Field: legacyFields[cmp.Or(name, "hostName")], Op: "contains", Value: pattern}}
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
	in := storedGroup{Name: body.Label("name", "动态分组名称", true), Conditions: readConditions(body), Meta: catalog.NewMeta(scope, id)}
	name := body.Label("matchField", "匹配字段", false)
	if legacyFields[cmp.Or(name, "hostName")] == "" {
		body.Reject("matchField", "请选择支持的主机台账字段")
	}
	pattern := body.Label("matchPattern", "匹配值", false)
	in.Description = body.Label("description", "说明", false)
	if raw, written := body.Value("conditions"); !written || httpx.JSONNull(raw) {
		in.Conditions = legacyCondition(name, pattern)
	} else if name != "" || pattern != "" {
		body.Reject("conditions", "conditions 和 matchField、matchPattern 只能写一种")
	}
	body.Only("name", "conditions", "matchField", "matchPattern", "description")
	if !body.OK(w) {
		return
	}
	var result CMDBDynamicGroupResult
	if scope.Write(w, r, groups.missing(), func(tx *sql.Tx) error {
		if err := groups.save(r.Context(), tx, scope, id, status == http.StatusCreated, in, map[string]any{"name": in.Name}); err != nil {
			return err
		}
		m, err := loadMembers(r.Context(), tx, scope)
		result = in.describe(m)
		return err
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
	m, err := loadMembers(r.Context(), scope.DB, scope)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	ids, _ := m.match(conditions)
	httpx.WriteJSON(w, http.StatusOK, CMDBDynamicGroupPreview{Total: len(ids), HostIDs: ids})
}

// GroupHosts 查出环境里每个动态分组现在匹配到的主机名，键是分组编号。部署规划按它决定装到哪些主机。
func GroupHosts(ctx context.Context, scope envapi.Scope) (map[string][]string, error) {
	docs, _, err := groups.rows(ctx, scope.DB, scope, catalog.Visible("payload", "$1"), 0, 0)
	if err != nil {
		return nil, err
	}
	m, err := loadMembers(ctx, scope.DB, scope)
	if err != nil {
		return nil, err
	}
	hosts := make(map[string][]string, len(docs))
	for _, doc := range docs {
		_, hosts[doc.id] = m.match(readGroup(doc).Conditions)
	}
	return hosts, nil
}

func readGroup(doc document) storedGroup {
	g := storedGroup{Name: catalog.FirstText(doc.payload, "name", "groupName"), Description: catalog.FirstText(doc.payload, "description"), Meta: doc.meta()}
	if entries, ok := doc.payload["conditions"].([]any); ok {
		raw, _ := json.Marshal(entries)
		if json.Unmarshal(raw, &g.Conditions) != nil {
			g.Conditions = []CMDBGroupCondition{{}} // 读不懂的条件匹配不到主机
		}
		return g
	}
	g.Conditions = legacyCondition(catalog.FirstText(doc.payload, "matchField"), catalog.FirstText(doc.payload, "matchPattern"))
	return g
}

func (a API) listGroups(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Read(w, r)
	if !ok {
		return
	}
	docs, total, err := groups.rows(r.Context(), scope.DB, scope, catalog.Visible("payload", "$1"), 0, 0)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	m, err := loadMembers(r.Context(), scope.DB, scope)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	out := CMDBDynamicGroupList{Items: make([]CMDBDynamicGroupResult, len(docs)), Total: total}
	for i, doc := range docs {
		out.Items[i] = readGroup(doc).describe(m)
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}
