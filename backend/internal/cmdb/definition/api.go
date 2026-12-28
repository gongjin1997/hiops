// Package definition 管理资产的三类定义：资产模型、进程和动态分组。
package definition

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/lib/pq"

	"hiops/internal/cmdb/catalog"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/openapi"
	"hiops/internal/store"
)

// API 提供资产模型、进程和动态分组接口。
type API struct{ catalog.API }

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
	a.Exports(m, catalog.SheetRoutes{Path: "/cmdb/processes", Label: "进程", Read: read, Write: asset, Export: a.exportProcesses, Template: a.processTemplate, Import: a.importProcesses})

	a.Handle(m, http.MethodGet, "/cmdb/dynamic-groups", read, "查询环境动态分组及匹配主机", a.listGroups, nil, CMDBDynamicGroupList{})
	a.Handle(m, http.MethodPost, "/cmdb/dynamic-groups", model, "新建环境动态分组", a.saveGroup, CMDBDynamicGroupRequest{}, CMDBDynamicGroupResult{})
	a.Handle(m, http.MethodPost, "/cmdb/dynamic-groups/preview", read, "预览动态分组条件会匹配哪些主机", a.previewGroup, CMDBDynamicGroupPreviewRequest{}, CMDBDynamicGroupPreview{})
	a.Handle(m, http.MethodPut, "/cmdb/dynamic-groups/{id}", model, "更新环境动态分组", a.saveGroup, CMDBDynamicGroupRequest{}, CMDBDynamicGroupResult{})
	a.Handle(m, http.MethodDelete, "/cmdb/dynamic-groups/{id}", model, "删除环境动态分组", a.deleteGroup, nil, nil)
}

func init() {
	c := catalog.NewContract("cmdb_definitions_v1", CMDBModelRequest{}, CMDBModelResult{}, CMDBModelList{},
		CMDBProcessRequest{}, CMDBProcessResult{}, CMDBProcessList{},
		CMDBDynamicGroupRequest{}, CMDBDynamicGroupResult{}, CMDBDynamicGroupList{}, CMDBDynamicGroupPreviewRequest{}, CMDBDynamicGroupPreview{})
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
			"在当前环境新建资产模型；code 与 name 去首尾空白后必填，groupName 与 description 省略或为 null 时默认为空字符串。",
			"按路径参数 {id} 更新当前环境资产模型（禁止覆盖系统内置或其他环境记录）；code 与 name 去首尾空白后必填。"},
		"processes": {"CMDBProcess",
			"登记一个进程和它应该跑在哪些主机上。主机用编号 hostIds 指定；兼容按主机名 hostNames 指定，对应不到主机的名称按文字保留。",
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
	c.Sheets("/cmdb/processes", "进程")
	c.Register()
}

// kind 是一类定义：存在哪张表、叫什么、审计怎么记。
const localDefinition = `payload->'appid'=to_jsonb($1::text)`

type kind struct {
	table, partition string // partition 是这张表里 kind 列的值，没有这一列的留空
	label, action    string
	guard            string // 额外的“允许改”条件
	usedBy           string // 查出谁在用它的语句，$1 环境，$2 编号；有人在用就不能删
}

var (
	modelKind = kind{table: "cmdb_models", label: "资产模型", action: "cmdb.model", guard: editableModel}
	processes = kind{table: "cmdb_processes", partition: "cmdb_process_t", label: "进程记录", action: "cmdb.process"}
	groups    = kind{table: "cmdb_dynamic_groups", label: "动态分组", action: "cmdb.dynamic_group",
		usedBy: `SELECT service_name FROM delivery_site_service_bindings WHERE environment_id=$1 AND dynamic_group_id=$2 ORDER BY service_name LIMIT 1`}
)

func (k kind) missing() string { return k.label + "不存在" }

func (k kind) where() string {
	if k.partition == "" {
		return "true"
	}
	return "kind='" + k.partition + "'"
}

// editable 是“这条记录归当前环境改”的条件，$1 应用，$2 环境。
func (k kind) editable() string {
	// 应用编号为空或者是系统应用时，谁的记录都分不清，一条也不给改。
	where := k.where() + " AND " + localDefinition + " AND $1 NOT IN ('','" + catalog.SystemApp + "') AND " + catalog.Owned("payload", "$1", "$2")
	if k.guard != "" {
		where += " AND " + k.guard
	}
	return where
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

// save 写入一条定义和它的审计。更新时整条替换，记录不在或者不归当前环境管时返回 sql.ErrNoRows。
func (k kind) save(ctx context.Context, tx *sql.Tx, scope catalog.Scope, id string, create bool, payload any, detail map[string]any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	if create {
		columns, values := "id,payload", "$1,$2::jsonb"
		if k.partition != "" {
			columns, values = "kind,"+columns, "'"+k.partition+"',"+values
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO `+k.table+`(`+columns+`) VALUES(`+values+`)`, id, raw)
	} else {
		err = one(tx.ExecContext(ctx, `UPDATE `+k.table+` SET payload=$4::jsonb WHERE id=$3 AND `+k.editable(), scope.App, scope.Env, id, raw))
	}
	if err != nil {
		return err
	}
	return scope.Audit(ctx, tx, k.action+".save", id, detail)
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
		if k.usedBy != "" {
			var user string
			err := tx.QueryRowContext(r.Context(), k.usedBy, scope.Env, id).Scan(&user)
			if err == nil {
				return catalog.NewRejected(http.StatusConflict, "部署规划里的服务“"+user+"”正在用这个"+k.label+"，请先在部署参数里换掉再删除")
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		if err := one(tx.ExecContext(r.Context(), `DELETE FROM `+k.table+` WHERE id=$3 AND `+k.editable(), scope.App, scope.Env, id)); err != nil {
			return err
		}
		return scope.Audit(r.Context(), tx, k.action+".delete", id, nil)
	}) {
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
	}
}

// readDefinitions 只读取当前应用的定义。整批读取时直接用行数，无需另外查询总数。
func readDefinitions[T any](ctx context.Context, q catalog.Reader, scope catalog.Scope, k kind, size, offset int, ids ...string) (docs []T, total int, err error) {
	visible := localDefinition
	if k.table == modelKind.table {
		visible = "(" + localDefinition + " OR payload->>'appid'='" + catalog.SystemApp + "')"
	}
	from := ` FROM ` + k.table + ` WHERE ` + k.where() + ` AND ` + visible + ` AND ($2::text[] IS NULL OR id=ANY($2))`
	if size > 0 {
		if err = q.QueryRowContext(ctx, `SELECT count(*)`+from, scope.App, pq.Array(ids)).Scan(&total); err != nil {
			return nil, 0, err
		}
	}
	rows, err := q.QueryContext(ctx, `SELECT payload`+from+` ORDER BY seq DESC LIMIT NULLIF($3,0) OFFSET $4`, scope.App, pq.Array(ids), size, offset)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var doc T
		var raw []byte
		if err = rows.Scan(&raw); err != nil {
			return nil, 0, err
		}
		if err = json.Unmarshal(raw, &doc); err != nil {
			return nil, 0, err
		}
		docs = append(docs, doc)
	}
	if size == 0 {
		total = len(docs)
	}
	return docs, total, rows.Err()
}
