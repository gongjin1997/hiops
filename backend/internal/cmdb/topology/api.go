// Package topology 管理业务拓扑：业务、集群、模块组成的树，主机挂在树上。
package topology

import (
	"database/sql"
	"hiops/internal/envapi"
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
type API struct{ envapi.API }

// Register 注册业务拓扑接口。
func (a API) Register(m *http.ServeMux) {
	const base = "/cmdb/topology"
	a.Handle(m, http.MethodGet, base, perm.PermCMDBAssetRead, "查询环境业务拓扑节点树", a.list, nil, CMDBTopologyPage{})
	a.Handle(m, http.MethodPost, base, perm.PermCMDBAssetWrite, "新建环境业务拓扑节点", a.create, CMDBTopologyNodeRequest{}, CMDBTopologyNodeResult{})
	a.Handle(m, http.MethodPut, base+"/{id}", perm.PermCMDBAssetWrite, "修改环境业务拓扑节点", a.update, CMDBTopologyUpdateRequest{}, CMDBTopologyNodeResult{})
	a.Handle(m, http.MethodDelete, base+"/{id}", perm.PermCMDBAssetWrite, "删除环境业务拓扑节点", a.remove, nil, nil)
}

// CMDBTopologyNodeRequest 是业务节点的可编辑字段。
type CMDBTopologyNodeRequest struct {
	Name        string `json:"name" label:"拓扑节点名称" required:"true" minLength:"1" pattern:"\\S" desc:"去除首尾空白后必填"`
	ParentID    string `json:"parentId" label:"父节点编号" desc:"当前环境和应用的父节点编号，去除首尾空白后为空表示根节点"`
	Level       string `json:"level" label:"节点层级" desc:"去除首尾空白，保留自定义层级"`
	Description string `json:"description" label:"节点说明" desc:"去除首尾空白的节点说明"`
}

// CMDBTopologyNodeResult 供查询、创建和编辑共用。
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

func init() {
	c := envapi.NewContract("cmdb_topology_v1", CMDBTopologyNodeRequest{}, CMDBTopologyNodeResult{}, CMDBTopologyUpdateRequest{}, CMDBTopologyPage{})
	for name := range c.Schemas {
		schema, props := c.Schema(name)
		schema["additionalProperties"] = false
		if name == "CMDBTopologyUpdateRequest" {
			schema["required"] = []string{"expectedName", "name"}
		} else if name == "CMDBTopologyNodeResult" {
			schema["required"] = slices.Sorted(maps.Keys(props))
		}
		if at, ok := props["updatedAt"].(map[string]any); ok {
			at["format"] = "date-time"
		}

	}
	_, props := c.Schema("CMDBTopologyNodeRequest")
	for _, key := range []string{"parentId", "level", "description"} {
		field := props[key].(map[string]any)
		field["type"], field["default"] = []string{"string", "null"}, ""
	}
	const base = "/environments/{environment}/cmdb/topology"
	c.Ops["GET "+base] = openapi.OperationOverride{
		ResponseSchema: "CMDBTopologyPage", Description: "按创建顺序翻页，q 在节点编号、名称、层级和说明里查找。limit 默认 200。下一页带回 nextCursor 作为 cursor。",
	}
	c.Ops["POST "+base] = openapi.OperationOverride{
		RequestSchema: "CMDBTopologyNodeRequest", ResponseSchema: "CMDBTopologyNodeResult", SuccessStatus: "201",
		Description: "新建当前环境的业务拓扑节点。请求体最多 64 KiB，字符串不能含空字符。可选文本省略或为 null 时按空串处理。创建不保证幂等，结果未确认时请先查询。",
	}
	c.Ops["PUT "+base+"/{id}"] = openapi.OperationOverride{
		RequestSchema: "CMDBTopologyUpdateRequest", ResponseSchema: "CMDBTopologyNodeResult", SuccessStatus: "200",
		Description: "修改当前环境节点的名称、上级、层级和说明，请求体最多 64 KiB。原名已变时返回 409，请先重新读取。按业务节点圈定主机的动态分组包含下级节点，移动节点会改变它们的成员。",
	}
	c.Register()
}

func (a API) create(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Edit(w, r)
	if !ok {
		return
	}
	body, ok := httpx.ReadJSONObject(w, r, envapi.MaxBodyBytes, false)
	if !ok {
		return
	}
	in := CMDBTopologyNodeRequest{
		Name:        body.Label("name", "拓扑节点名称", true),
		ParentID:    body.Label("parentId", "父节点编号", false),
		Level:       body.Label("level", "节点层级", false),
		Description: body.Label("description", "节点说明", false),
	}
	body.Only("name", "parentId", "level", "description")
	if !body.OK(w) {
		return
	}
	node := CMDBTopologyNodeResult{CMDBTopologyNodeRequest: in, Meta: catalog.NewMeta(scope, store.UID())}
	if (tree{scope}).write(w, r, func(tx *sql.Tx) error { return tree{scope}.create(r.Context(), tx, node) }) {
		httpx.WriteJSON(w, http.StatusCreated, node)
	}
}

func (a API) update(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Edit(w, r)
	if !ok {
		return
	}
	body, ok := httpx.ReadJSONObject(w, r, envapi.MaxBodyBytes, false)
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
	var result CMDBTopologyNodeResult
	if (tree{scope}).write(w, r, func(tx *sql.Tx) error {
		var err error
		result, err = tree{scope}.update(r.Context(), tx, r.PathValue("id"), in)
		return err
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
