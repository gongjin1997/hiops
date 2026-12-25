// Package topology 管理业务拓扑：业务、集群、模块组成的树，主机挂在树上。
package topology

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"hiops/internal/cmdb/catalog"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/openapi"
	"hiops/internal/store"
)

// API 提供业务拓扑接口。
type API struct{ catalog.API }

// Register 注册业务拓扑接口。
func (a API) Register(m *http.ServeMux) {
	const base = "/cmdb/topology"
	a.Handle(m, http.MethodGet, base, perm.PermCMDBAssetRead, "查询环境业务拓扑节点树", a.list, nil, nil)
	a.Handle(m, http.MethodPost, base, perm.PermCMDBAssetWrite, "新建环境业务拓扑节点", a.create, CMDBTopologyNodeRequest{}, CMDBTopologyNodeResult{})
	a.Handle(m, http.MethodPut, base+"/{id}", perm.PermCMDBAssetWrite, "修改环境业务拓扑节点", a.update, CMDBTopologyUpdateRequest{}, CMDBTopologyUpdateResult{})
	a.Handle(m, http.MethodPut, base+"/{id}/name", perm.PermCMDBAssetWrite, "重命名环境业务拓扑节点", a.rename, CMDBTopologyRenameRequest{}, CMDBTopologyRenameResult{})
	a.Handle(m, http.MethodDelete, base+"/{id}", perm.PermCMDBAssetWrite, "删除环境业务拓扑节点", a.remove, nil, nil)
}

// CMDBTopologyNodeRequest describes the five inputs for a V1 topology node.
type CMDBTopologyNodeRequest struct {
	Name        string   `json:"name" label:"拓扑节点名称" required:"true" minLength:"1" pattern:"\\S" desc:"去除首尾空白后必填"`
	ParentID    string   `json:"parentId" label:"父节点编号" desc:"当前环境和应用的独立父节点编号，去除首尾空白后为空表示根节点"`
	Level       string   `json:"level" label:"节点层级" desc:"去除首尾空白，保留自定义层级"`
	HostIDs     []string `json:"hostIds" label:"主机编号列表" desc:"保留编号原文、顺序和重复项，省略或 null 返回 null，空数组返回空数组"`
	Description string   `json:"description" label:"节点说明" desc:"去除首尾空白的节点说明"`
}

// CMDBTopologyNodeResult is stored and returned without omitting empty fields.
type CMDBTopologyNodeResult struct {
	CMDBTopologyNodeRequest
	catalog.Meta
}

// CMDBTopologyUpdateRequest 一次改一个节点的名称、上级、层级和说明，没给的字段不改。
type CMDBTopologyUpdateRequest struct {
	ExpectedName string  `json:"expectedName" label:"原名称" required:"true" minLength:"1" pattern:"\\S" desc:"上次读到的节点名称，和现在的不一致时返回 409"`
	Name         string  `json:"name" label:"节点名称" required:"true" minLength:"1" pattern:"\\S" desc:"不改名时和原名称相同"`
	ParentID     *string `json:"parentId,omitempty" label:"父节点编号" desc:"空字符串表示移到最上层，不能是自己或自己的下级"`
	Level        *string `json:"level,omitempty" label:"节点层级"`
	Description  *string `json:"description,omitempty" label:"节点说明"`
}

// CMDBTopologyUpdateResult 是改完以后的节点。
type CMDBTopologyUpdateResult struct {
	catalog.Meta
	Name        string `json:"name" label:"节点名称"`
	ParentID    string `json:"parentId" label:"父节点编号" desc:"空字符串表示最上层"`
	Level       string `json:"level" label:"节点层级"`
	Description string `json:"description" label:"节点说明"`
}

type CMDBTopologyRenameRequest struct {
	Name         string `json:"name" label:"新名称" required:"true" minLength:"1" pattern:"\\S" desc:"去除首尾空白后必填"`
	ExpectedName string `json:"expectedName" label:"原名称" required:"true" minLength:"1" pattern:"\\S" desc:"上次读到的节点名称，去除首尾空白后与锁内原名比较"`
}

type CMDBTopologyRenameResult struct {
	catalog.Meta
	Name string `json:"name" label:"节点名称" required:"true" minLength:"1" pattern:"\\S"`
}

func init() {
	c := catalog.NewContract("cmdb_topology_v1", CMDBTopologyNodeRequest{}, CMDBTopologyNodeResult{}, CMDBTopologyRenameRequest{}, CMDBTopologyRenameResult{}, CMDBTopologyUpdateRequest{}, CMDBTopologyUpdateResult{})
	for name := range c.Schemas {
		schema, props := c.Schema(name)
		schema["additionalProperties"] = false
		if name == "CMDBTopologyUpdateRequest" {
			schema["required"] = []string{"expectedName", "name"}
		} else if name != "CMDBTopologyNodeRequest" {
			schema["required"] = slices.Sorted(maps.Keys(props))
		}
		if at, ok := props["updatedAt"].(map[string]any); ok {
			at["format"] = "date-time"
		}
		if hosts, ok := props["hostIds"].(map[string]any); ok {
			hosts["type"] = []string{"array", "null"}
			item := hosts["items"].(map[string]any)
			item["minLength"], item["pattern"] = 1, `\S`
		}
	}
	_, props := c.Schema("CMDBTopologyNodeRequest")
	for _, key := range []string{"parentId", "level", "description"} {
		field := props[key].(map[string]any)
		field["type"], field["default"] = []string{"string", "null"}, ""
	}
	const base = "/environments/{project}/cmdb/topology"
	c.Ops["POST "+base] = openapi.OperationOverride{
		RequestSchema: "CMDBTopologyNodeRequest", ResponseSchema: "CMDBTopologyNodeResult", SuccessStatus: "201",
		Description: "新建当前环境的业务拓扑节点。请求体最多 64 KiB，字符串不能含空字符。可选文本省略或为 null 时按空串处理。每个主机编号须为非空白字符串。创建不保证幂等，结果未确认时请先查询。",
	}
	c.Ops["PUT "+base+"/{id}"] = openapi.OperationOverride{
		RequestSchema: "CMDBTopologyUpdateRequest", ResponseSchema: "CMDBTopologyUpdateResult", SuccessStatus: "200",
		Description: "修改当前环境独立节点的名称、上级、层级和说明，请求体最多 64 KiB。原名已变或名称引用可能受影响时返回 409，请先重新读取。按业务节点圈定主机的动态分组包含下级节点，移动节点会改变它们的成员。",
	}
	c.Ops["PUT "+base+"/{id}/name"] = openapi.OperationOverride{
		RequestSchema: "CMDBTopologyRenameRequest", ResponseSchema: "CMDBTopologyRenameResult", SuccessStatus: "200",
		Description: "重命名当前环境独立节点，正文最多 64 KiB。原名已变或名称引用可能受影响时返回 409，请先重新读取。结果未确认时不要自动重发。",
	}
	c.Register()
}

func readHostIDs(body *httpx.JSONObject) []string {
	value, ok := body.Value("hostIds")
	if !ok {
		return nil
	}
	var items []json.RawMessage
	if json.Unmarshal(value, &items) != nil {
		body.Reject("hostIds", "主机编号列表须为字符串数组")
		return nil
	}
	ids := make([]string, len(items))
	for i, item := range items {
		field := fmt.Sprintf("hostIds[%d]", i)
		switch {
		case httpx.JSONNull(item) || json.Unmarshal(item, &ids[i]) != nil:
			body.Reject(field, "主机编号须为字符串")
		case strings.TrimSpace(ids[i]) == "":
			body.Reject(field, "主机编号必填")
		case strings.ContainsRune(ids[i], 0):
			body.Reject(field, "主机编号不能包含空字符")
		}
	}
	return ids
}

func (a API) create(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Edit(w, r)
	if !ok {
		return
	}
	body, ok := httpx.ReadJSONObject(w, r, catalog.MaxBodyBytes, false)
	if !ok {
		return
	}
	in := CMDBTopologyNodeRequest{
		Name:        body.Label("name", "拓扑节点名称", true),
		ParentID:    body.Label("parentId", "父节点编号", false),
		Level:       body.Label("level", "节点层级", false),
		HostIDs:     readHostIDs(body),
		Description: body.Label("description", "节点说明", false),
	}
	body.Only("name", "parentId", "level", "hostIds", "description")
	if !body.OK(w) {
		return
	}
	node := CMDBTopologyNodeResult{CMDBTopologyNodeRequest: in, Meta: scope.Stamp(store.UID())}
	if (tree{scope}).write(w, r, func(tx *sql.Tx) error { return tree{scope}.create(r.Context(), tx, node) }) {
		httpx.WriteJSON(w, http.StatusCreated, node)
	}
}

func (a API) update(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Edit(w, r)
	if !ok {
		return
	}
	body, ok := httpx.ReadJSONObject(w, r, catalog.MaxBodyBytes, false)
	if !ok {
		return
	}
	optional := func(field, label string) *string {
		if !body.Has(field) {
			return nil
		}
		value := body.Label(field, label, false)
		return &value
	}
	in := CMDBTopologyUpdateRequest{
		ExpectedName: body.Label("expectedName", "原名称", true),
		Name:         body.Label("name", "拓扑节点名称", true),
		ParentID:     optional("parentId", "父节点编号"),
		Level:        optional("level", "节点层级"),
		Description:  optional("description", "节点说明"),
	}
	body.Only("expectedName", "name", "parentId", "level", "description")
	if !body.OK(w) {
		return
	}
	var result CMDBTopologyUpdateResult
	if (tree{scope}).write(w, r, func(tx *sql.Tx) error {
		result.Meta = scope.Stamp(r.PathValue("id"))
		node, err := tree{scope}.update(r.Context(), tx, r.PathValue("id"), in, result.UpdatedAt)
		result.Name, result.ParentID = in.Name, catalog.FirstText(node, "parentId", "parent_id")
		result.Level, result.Description = catalog.FirstText(node, "level"), catalog.FirstText(node, "description")
		return err
	}) {
		httpx.WriteJSON(w, http.StatusOK, result)
	}
}

func (a API) rename(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Edit(w, r)
	if !ok {
		return
	}
	body, ok := httpx.ReadJSONObject(w, r, catalog.MaxBodyBytes, false)
	if !ok {
		return
	}
	in := CMDBTopologyRenameRequest{
		Name:         body.Label("name", "新名称", true),
		ExpectedName: body.Label("expectedName", "原名称", true),
	}
	body.Only("name", "expectedName")
	if !body.OK(w) {
		return
	}
	id := r.PathValue("id")
	result := CMDBTopologyRenameResult{Name: in.Name}
	if (tree{scope}).write(w, r, func(tx *sql.Tx) error {
		result.Meta = scope.Stamp(id)
		return tree{scope}.rename(r.Context(), tx, id, in.ExpectedName, in.Name, result.UpdatedAt)
	}) {
		httpx.WriteJSON(w, http.StatusOK, result)
	}
}

func (a API) remove(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Edit(w, r)
	if !ok {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if (tree{scope}).write(w, r, func(tx *sql.Tx) error { return tree{scope}.remove(r.Context(), tx, id) }) {
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
	}
}
