// Package definition 管理资产的三类定义：资产模型、进程和动态分组。
package definition

import (
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"hiops/internal/cmdb/catalog"
	"hiops/internal/envapi"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/openapi"
	"hiops/internal/store"
)

// API 提供资产模型、进程和动态分组接口。
type API struct{ envapi.API }

// Register 注册资产模型、进程和动态分组接口。
func (a API) Register(m *http.ServeMux) {
	read, asset, model := perm.PermCMDBAssetRead, perm.PermCMDBAssetWrite, perm.PermCMDBModelWrite
	a.Handle(m, http.MethodGet, "/cmdb/models", read, "查询环境资产模型列表", a.listModels, nil, CMDBModelList{})
	a.Handle(m, http.MethodPost, "/cmdb/models", model, "新建环境资产模型", a.saveModel, CMDBModelRequest{}, CMDBModelResult{})
	a.Handle(m, http.MethodPut, "/cmdb/models/{id}", model, "更新环境资产模型", a.saveModel, CMDBModelRequest{}, CMDBModelResult{})
	a.Handle(m, http.MethodDelete, "/cmdb/models/{id}", model, "删除环境资产模型", a.deleteModel, nil, nil)

	a.Handle(m, http.MethodGet, "/cmdb/processes", read, "查询环境进程管理列表", a.listProcesses, nil, CMDBProcessList{})
	a.Handle(m, http.MethodPost, "/cmdb/processes", asset, "新建进程定义", a.saveProcess, CMDBProcessRequest{}, CMDBProcessResult{})
	a.Handle(m, http.MethodPut, "/cmdb/processes/{id}", asset, "更新进程定义", a.saveProcess, CMDBProcessRequest{}, CMDBProcessResult{})
	a.Handle(m, http.MethodDelete, "/cmdb/processes/{id}", asset, "删除进程定义", a.deleteProcess, nil, nil)
	a.Exports(m, envapi.SheetRoutes{Path: "/cmdb/processes", Label: "进程", Read: read, Write: asset, Export: a.exportProcesses, Template: a.processTemplate, Import: a.importProcesses})

	a.Handle(m, http.MethodGet, "/cmdb/dynamic-groups", read, "查询环境动态分组及命中台数", a.listGroups, nil, CMDBDynamicGroupList{})
	a.Handle(m, http.MethodGet, "/cmdb/dynamic-groups/{id}/members", read, "查询指定动态分组当前命中的主机", a.groupTargets, nil, CMDBGroupMembers{})
	a.Handle(m, http.MethodPost, "/cmdb/dynamic-groups", model, "新建环境动态分组", a.saveGroup, CMDBDynamicGroupRequest{}, CMDBDynamicGroupResult{})
	a.Handle(m, http.MethodPost, "/cmdb/dynamic-groups/preview", read, "预览动态分组命中总数和前 20 台主机", a.groupTargets, CMDBDynamicGroupPreviewRequest{}, CMDBGroupMembers{})
	a.Handle(m, http.MethodPut, "/cmdb/dynamic-groups/{id}", model, "更新环境动态分组", a.saveGroup, CMDBDynamicGroupRequest{}, CMDBDynamicGroupResult{})
	a.Handle(m, http.MethodDelete, "/cmdb/dynamic-groups/{id}", model, "删除环境动态分组", a.deleteGroup, nil, nil)
}

func init() {
	c := envapi.NewContract("cmdb_definitions_v1", CMDBModelRequest{}, CMDBModelResult{}, CMDBModelList{},
		CMDBProcessRequest{}, CMDBProcessResult{}, CMDBProcessList{},
		CMDBDynamicGroupRequest{}, CMDBDynamicGroupResult{}, CMDBDynamicGroupList{}, CMDBDynamicGroupPreviewRequest{}, CMDBGroupMembers{})
	for _, name := range []string{"CMDBModel", "CMDBProcess", "CMDBDynamicGroup"} {
		request, _ := c.Schema(name + "Request")
		request["additionalProperties"] = false
		result, props := c.Schema(name + "Result")
		result["required"] = slices.Sorted(maps.Keys(props))
		props["updatedAt"].(map[string]any)["format"] = "date-time"
	}
	_, model := c.Schema("CMDBModelRequest")
	for _, key := range []string{"groupName", "description"} {
		field := model[key].(map[string]any)
		field["type"], field["default"] = []string{"string", "null"}, ""
	}
	_, process := c.Schema("CMDBProcessRequest")
	process["port"].(map[string]any)["default"] = 0

	for path, text := range map[string][3]string{
		"models": {"CMDBModel",
			"在当前环境新建资产模型。编码以英文字母开头，只允许英文字母、数字和下划线。groupName 与 description 留空时默认为空字符串。",
			"按路径参数 {id} 更新当前环境资产模型。code 需与原编码相同，内置模型只读。"},
		"processes": {"CMDBProcess",
			"登记进程，使用资产台账的 hostIds 指定主机。",
			"按路径参数 {id} 更新进程，整条替换。记录不存在时返回 404，不会新建。"},
		"dynamic-groups": {"CMDBDynamicGroup",
			"新建动态分组。必须提供 conditions，所有条件同时满足才算匹配。空数组表示全部有效主机。",
			"按路径参数 {id} 更新动态分组，整条替换。记录不存在时返回 404，不会新建。"},
	} {
		base := "/environments/{environment}/cmdb/" + path
		op := openapi.OperationOverride{RequestSchema: text[0] + "Request", ResponseSchema: text[0] + "Result", Description: text[2]}
		c.Ops["PUT "+base+"/{id}"] = op
		op.SuccessStatus, op.Description = "201", text[1]
		c.Ops["POST "+base] = op
	}
	c.Ops["GET /environments/{environment}/cmdb/models"] = openapi.OperationOverride{
		Description: "按名称或编码搜索，按分组和来源筛选后分页。自定义模型按新增顺序倒排，内置模型按编码排列。",
		QueryParameters: []map[string]any{
			openapi.StringParameter("query", "q", "名称或编码包含的文字", false),
			openapi.StringParameter("query", "filter[group]", "分组全名", false),
			openapi.StringParameter("query", "filter[builtin]", "只看内置模型传 true，只看自定义模型传 false", false),
			openapi.StringParameter("query", "page", "页码，从 1 开始", false),
			openapi.StringParameter("query", "pageSize", "每页条数，最多 200 条", false),
		},
	}
	c.Sheets("/cmdb/processes", "进程")
	const base = "/environments/{environment}/cmdb/processes"
	filters := []map[string]any{
		openapi.StringParameter("query", "q", "进程名称、进程名或当前主机名包含的文字", false),
		openapi.StringParameter("query", "filter[hostId]", "只看绑定到这台主机的进程", false),
		openapi.StringParameter("query", "filter[state]", "运行情况，running、missing 或 unknown", false),
	}
	c.Ops["GET "+base] = openapi.OperationOverride{Description: "按绑定主机和运行情况筛选，再按登记顺序倒排分页。", QueryParameters: append(filters,
		openapi.StringParameter("query", "page", "页码，从 1 开始", false),
		openapi.StringParameter("query", "pageSize", "每页条数，最多 200 条", false),
	)}
	export := c.Ops["POST "+base+"/export"]
	export.QueryParameters = filters
	export.Description = "导出所有符合条件的进程。传 ids 时只按给定编号及顺序导出。"
	c.Ops["POST "+base+"/export"] = export
	c.Register()
}

const (
	localDefinition = `app_id=$1 AND $1 NOT IN ('','` + catalog.SystemApp + `')`
	metaColumns     = "id,app_id,updated_by,updated_at,"
)

// 三类定义都使用相同的归属和时间格式。
func scanDefinition(row *sql.Rows, m *catalog.Meta, fields ...any) error {
	var updated time.Time
	if err := row.Scan(append([]any{&m.ID, &m.AppID, &m.UpdatedBy, &updated}, fields...)...); err != nil {
		return err
	}
	m.UpdatedAt = updated.UTC().Format(time.RFC3339)
	return nil
}

type kind struct {
	table         string
	label, action string
	guard         string // 额外的保护条件
}

var (
	modelKind = kind{table: "cmdb_models", label: "资产模型", action: "cmdb.model", guard: editableModel}
	processes = kind{table: "cmdb_processes", label: "进程记录", action: "cmdb.process"}
	groups    = kind{table: "cmdb_dynamic_groups", label: "动态分组", action: "cmdb.dynamic_group"}
)

func (k kind) missing() string { return k.label + "不存在" }

// editable 是“这条记录归当前环境改”的条件，$1 为应用编号。
func (k kind) editable() string {
	return localDefinition + k.guard
}

// target 取出要写的记录编号：新建时发一个新的，更新时用路径上的。
func target(r *http.Request, body *httpx.JSONObject) (id string, status int) {
	if r.Method == http.MethodPost {
		return store.UID(), http.StatusCreated
	}
	id = strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		body.Reject("id", "记录编号必填")
	} else if strings.ContainsRune(id, 0) {
		body.Reject("id", "记录编号不能包含空字符")
	}
	return id, http.StatusOK
}

func one(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	switch n, err := result.RowsAffected(); {
	case err != nil:
		return err
	case n == 0:
		return sql.ErrNoRows
	case n > 1:
		return fmt.Errorf("改动影响的行数异常：%d", n)
	}
	return nil
}

func (a API) remove(w http.ResponseWriter, r *http.Request, k kind) {
	scope, ok := a.Edit(w, r)
	if !ok {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if scope.Write(w, r, k.missing(), func(tx *sql.Tx) error {
		if k != modelKind {
			permission := perm.PermCMDBAssetWrite
			if k == groups {
				permission = perm.PermCMDBModelWrite
			}
			if err := catalog.LockCatalog(scope, r, tx, permission); err != nil {
				return err
			}
		}
		// 删除先取得行锁。若正在保存引用，等它提交后再查；已被使用则回滚整个事务。
		if err := one(tx.ExecContext(r.Context(), `DELETE FROM `+k.table+` WHERE id=$2 AND `+k.editable(), scope.Env, id)); err != nil {
			return err
		}
		if k == groups {
			var user string
			err := tx.QueryRowContext(r.Context(), `SELECT service_name FROM delivery_site_service_bindings
 WHERE environment_id=$1 AND dynamic_group_id=$2 ORDER BY service_name LIMIT 1`, scope.Env, id).Scan(&user)
			if err == nil {
				return httpx.Reject(http.StatusConflict, "部署规划里的服务“"+user+"”正在用这个"+k.label+"，请先在部署参数里换掉再删除")
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		return scope.Audit(r.Context(), tx, k.action+".delete", id, nil)
	}) {
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
	}
}
