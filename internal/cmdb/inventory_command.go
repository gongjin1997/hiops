package cmdb

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"hiops/internal/audit"
	"hiops/internal/cmdb/catalog"
	"hiops/internal/httpx"
	"hiops/internal/release"
	"hiops/internal/store"
)

// CMDBInventoryCommandRequest is the request payload for POST
// /environments/{project}/inventory/commands (P5-24 G01).
// Keep exact JSON field tags without omitempty so the idempotency fingerprint stays unchanged.
type CMDBInventoryCommandRequest struct {
	Action      string               `json:"action" label:"资产操作动作" desc:"资产清单命令动作类型" required:"true" enum:"group.create,group.move,model.create,asset.create,asset.update,asset.retire,request.create,request.assign,request.reject,request.return,request.withdraw"`
	ID          string               `json:"id" label:"对象编号" desc:"更新、移动、退役或变更申请状态时的目标对象编号"`
	Name        string               `json:"name" label:"名称" desc:"分组、模型或资产名称"`
	Tree        string               `json:"tree" label:"拓扑树类型" desc:"新建分组时的拓扑树类型" enum:"business,resource"`
	Parent      string               `json:"parent" label:"父级分组编号" desc:"新建或移动分组时的父级分组编号"`
	Revision    int                  `json:"revision" label:"修订版本号" desc:"并发控制修订版本号"`
	Model       string               `json:"model" label:"资产模型编号" desc:"新建或更新资产时引用的模型编号"`
	Fields      []CMDBInventoryField `json:"fields" label:"模型字段定义" desc:"新建资产模型时的字段定义列表，最多 64 项"`
	Key         string               `json:"key" label:"外部资产标识" desc:"资产外部唯一标识" maxLength:"160"`
	Environment string               `json:"environment" label:"部署目标" desc:"资产所属部署目标"`
	Business    string               `json:"business" label:"业务分组编号" desc:"资产归属的业务分组编号"`
	Resource    string               `json:"resource" label:"资源分组编号" desc:"资产归属的资源分组编号"`
	Node        string               `json:"node" label:"关联节点编号" desc:"可选关联的已启用执行节点编号"`
	Attrs       map[string]any       `json:"attrs" label:"资产自定义属性" desc:"按资产模型字段定义填写的属性键值"`
	Asset       string               `json:"asset" label:"资产编号" desc:"发起主机使用登记时的目标资产编号"`
	Reason      string               `json:"reason,omitempty" label:"操作依据" desc:"操作原因与审计依据（选填）" maxLength:"2400"`
}

// CMDBInventoryField defines one custom attribute field of an inventory model (P5-24 G01).
type CMDBInventoryField struct {
	Key      string `json:"key" label:"字段键名" desc:"模型内唯一的字段键名" required:"true" minLength:"1" maxLength:"64" pattern:"^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$"`
	Type     string `json:"type" label:"字段类型" desc:"字段数据类型" required:"true" enum:"text,number,boolean"`
	Required bool   `json:"required" label:"是否必填" desc:"资产录入时该字段是否必填"`
}

func inventoryFields(fields []CMDBInventoryField) error {
	if len(fields) > 64 {
		return httpx.ChangeBad("模型最多 64 个字段")
	}
	seen := map[string]bool{}
	for _, f := range fields {
		if !release.ApplicationSlug.MatchString(f.Key) || seen[f.Key] || (f.Type != "text" && f.Type != "number" && f.Type != "boolean") {
			return httpx.ChangeBad("字段名必须唯一，类型可选 text、number 或 boolean")
		}
		seen[f.Key] = true
	}
	return nil
}
func inventoryValues(fields []CMDBInventoryField, v map[string]any) error {
	if len(v) > len(fields) {
		return httpx.ChangeBad("属性包含未声明字段")
	}
	known := map[string]bool{}
	for _, f := range fields {
		known[f.Key] = true
		a, ok := v[f.Key]
		if !ok {
			if f.Required {
				return httpx.ChangeBad("缺少必填属性 " + f.Key)
			}
			continue
		}
		valid := false
		switch t := a.(type) {
		case string:
			valid = f.Type == "text" && len(t) <= 8192
		case float64:
			valid = f.Type == "number"
		case bool:
			valid = f.Type == "boolean"
		}
		if !valid {
			return httpx.ChangeBad("属性类型错误 " + f.Key)
		}
	}
	for k := range v {
		if !known[k] {
			return httpx.ChangeBad("未声明属性 " + k)
		}
	}
	return nil
}

// command 是一次执行。id 是动到的对象，新建的已经发好编号；做完后 revision 是它的新修订。
type command struct {
	CMDBInventoryCommandRequest
	tx       *sql.Tx
	env      string
	actor    httpx.Actor
	id       string
	revision int
}

// commands 是每个动作要的角色和做法。
var commands = map[string]struct {
	role string
	run  func(*command, context.Context) error
}{
	"group.create":     {"admin", (*command).createGroup},
	"group.move":       {"admin", (*command).moveGroup},
	"model.create":     {"admin", (*command).createModel},
	"asset.create":     {"operator", (*command).saveAsset},
	"asset.update":     {"operator", (*command).saveAsset},
	"asset.retire":     {"admin", (*command).retireAsset},
	"request.create":   {"operator", (*command).startRequest},
	"request.assign":   {"admin", (*command).closeRequest},
	"request.reject":   {"admin", (*command).closeRequest},
	"request.return":   {"operator", (*command).closeRequest},
	"request.withdraw": {"operator", (*command).closeRequest},
}

func (s *NativeService) inventoryCommand(w http.ResponseWriter, r *http.Request) {
	c := command{env: r.PathValue("project"), revision: 1}
	if !httpx.Decode(w, r, &c.CMDBInventoryCommandRequest) {
		return
	}
	known, ok := commands[c.Action]
	if !ok {
		httpx.FailField(w, "action", "不支持此资产操作")
		return
	}
	if c.actor, ok = s.ProjectAuth(w, r, known.role); !ok {
		return
	}
	key, err := release.ChangeKey(r)
	if err != nil {
		catalog.InventoryError(w, err)
		return
	}
	if !httpx.ChangeReason(c.Reason) {
		httpx.FailField(w, "reason", "操作依据不能超过 2400 字节，也不能含空字符")
		return
	}
	raw, _ := json.Marshal(c.CMDBInventoryCommandRequest)
	replayed, err := s.execute(r.Context(), &c, known.role, key, release.ReleaseHash(raw), known.run)
	if fields, ok := httpx.AsFieldErrors(err); ok {
		httpx.FailFields(w, fields.List())
		return
	}
	switch {
	case err != nil:
		catalog.InventoryError(w, err)
	case replayed:
		httpx.WriteJSON(w, 200, map[string]string{"id": c.id})
	default:
		httpx.WriteJSON(w, 200, map[string]any{"id": c.id, "revision": c.revision})
	}
}

// execute 在一个事务里做一次命令。同一个请求键做过就直接给上次的结果。
func (s *NativeService) execute(ctx context.Context, c *command, role, key, fingerprint string, run func(*command, context.Context) error) (replayed bool, err error) {
	if c.tx, err = s.DB.BeginTx(ctx, nil); err != nil {
		return false, err
	}
	defer c.tx.Rollback()
	if err = store.LockReleaseProject(ctx, c.tx, c.env); err != nil {
		return false, err
	}
	if err = release.AuthorizeChange(ctx, c.tx, c.env, c.actor.ID, role); err != nil {
		return false, err
	}
	var prior string
	err = c.tx.QueryRowContext(ctx, "SELECT fingerprint,result FROM cmdb_command_keys WHERE project_id=$1 AND actor=$2 AND intent_key=$3", c.env, c.actor.ID, key).Scan(&prior, &c.id)
	if err == nil {
		if prior != fingerprint {
			return false, httpx.ReleaseConflict("同一请求键对应不同操作")
		}
		return true, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	if c.id = c.ID; c.id == "" || strings.HasSuffix(c.Action, ".create") {
		c.id = store.UID()
	}
	c.Name = strings.TrimSpace(c.Name)
	switch c.Action {
	case "group.create", "model.create", "asset.create", "asset.update":
		if !httpx.ValidLabel(c.Name) {
			return false, invalidField("name", "名称无效")
		}
	}
	if err = run(c, ctx); err != nil {
		return false, err
	}
	if _, err = c.tx.ExecContext(ctx, "INSERT INTO cmdb_command_keys VALUES($1,$2,$3,$4,$5)", c.env, c.actor.ID, key, fingerprint, c.id); err != nil {
		return false, err
	}
	if err = audit.RecordEnv(ctx, c.tx, audit.Event{
		ProjectID: c.env, ActorID: c.actor.ID, ActorName: c.actor.Name, Action: c.Action, ResourceType: audit.InferResourceType(c.Action), ResourceID: c.id,
		Outcome: "success", Detail: map[string]any{"reason": c.Reason, "revision": c.revision},
	}); err != nil {
		return false, err
	}
	return false, c.tx.Commit()
}

func invalidField(field, message string) error {
	var fields httpx.FieldErrors
	fields.Add(field, message)
	return &fields
}

// change 执行一条带修订检查的更新，对不上时用 conflict 说明原因。
func (c *command) change(ctx context.Context, conflict, statement string, args ...any) error {
	err := c.tx.QueryRowContext(ctx, statement+" RETURNING revision", args...).Scan(&c.revision)
	if errors.Is(err, sql.ErrNoRows) {
		return httpx.ReleaseConflict(conflict)
	}
	return err
}

func (c *command) createGroup(ctx context.Context) error {
	if c.Tree != "resource" && c.Tree != "business" {
		return invalidField("tree", "拓扑树类型无效")
	}
	_, err := c.tx.ExecContext(ctx, "INSERT INTO cmdb_inventory_groups(project_id,id,tree,parent_id,name) VALUES($1,$2,$3,NULLIF($4,''),$5)", c.env, c.id, c.Tree, c.Parent, c.Name)
	return err
}

func (c *command) moveGroup(ctx context.Context) error {
	var cycle bool
	if err := c.tx.QueryRowContext(ctx, `WITH RECURSIVE below(id) AS (
  SELECT id FROM cmdb_inventory_groups WHERE project_id=$1 AND id=$2
  UNION SELECT g.id FROM cmdb_inventory_groups g JOIN below b ON g.parent_id=b.id WHERE g.project_id=$1)
 SELECT EXISTS(SELECT 1 FROM below WHERE id=$3)`, c.env, c.id, c.Parent).Scan(&cycle); err != nil {
		return err
	}
	if cycle {
		return httpx.ReleaseConflict("移动会形成拓扑环")
	}
	return c.change(ctx, "分组不存在或修订已变化",
		"UPDATE cmdb_inventory_groups SET parent_id=NULLIF($3,''),revision=revision+1 WHERE project_id=$1 AND id=$2 AND revision=$4", c.env, c.id, c.Parent, c.Revision)
}

func (c *command) createModel(ctx context.Context) error {
	if err := inventoryFields(c.Fields); err != nil {
		return err
	}
	if c.Fields == nil {
		c.Fields = []CMDBInventoryField{}
	}
	raw, err := json.Marshal(c.Fields)
	if err == nil {
		_, err = c.tx.ExecContext(ctx, "INSERT INTO cmdb_inventory_models VALUES($1,$2,$3,$4)", c.env, c.id, c.Name, string(raw))
	}
	return err
}

func (c *command) saveAsset(ctx context.Context) error {
	var raw []byte
	if err := c.tx.QueryRowContext(ctx, "SELECT fields FROM cmdb_inventory_models WHERE project_id=$1 AND id=$2", c.env, c.Model).Scan(&raw); err != nil {
		return err
	}
	var fields []CMDBInventoryField
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	if err := inventoryValues(fields, c.Attrs); err != nil {
		return err
	}
	if !release.ValidReleaseEnvironment(c.Environment) || !release.ValidReleaseText(c.Key, 160) {
		return httpx.ChangeBad("环境或外部资产标识无效")
	}
	if c.Node != "" {
		var usable bool
		if err := c.tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM node_agents WHERE project_id=$1 AND id=$2 AND environment=$3 AND disabled_at IS NULL)", c.env, c.Node, c.Environment).Scan(&usable); err != nil {
			return err
		}
		if !usable {
			return httpx.ChangeBad("节点要已启用，并且和资产在同一个环境、同一个部署目标")
		}
	}
	if c.Attrs == nil {
		c.Attrs = map[string]any{}
	}
	attrs, err := json.Marshal(c.Attrs)
	if err != nil {
		return err
	}
	if c.Action == "asset.create" {
		_, err = c.tx.ExecContext(ctx, `INSERT INTO cmdb_inventory_assets(project_id,id,model_id,name,external_key,environment,business_group,resource_group,node_id,attrs)
 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,NULLIF($9,''),$10)`, c.env, c.id, c.Model, c.Name, c.Key, c.Environment, c.Business, c.Resource, c.Node, string(attrs))
		return err
	}
	return c.change(ctx, "资产修订或不可变标识不匹配", `UPDATE cmdb_inventory_assets SET name=$4,business_group=$5,resource_group=$6,attrs=$7,revision=revision+1
 WHERE project_id=$1 AND id=$2 AND revision=$3 AND retired_at IS NULL AND model_id=$8 AND external_key=$9 AND environment=$10 AND COALESCE(node_id,'')=$11`,
		c.env, c.id, c.Revision, c.Name, c.Business, c.Resource, string(attrs), c.Model, c.Key, c.Environment, c.Node)
}

func (c *command) retireAsset(ctx context.Context) error {
	var held bool
	const node = `(SELECT node_id FROM cmdb_inventory_assets WHERE project_id=$1 AND id=$2)`
	if err := c.tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM approval_resource_requests WHERE project_id=$1 AND asset_id=$2 AND state IN('requested','assigned'))
 OR EXISTS(SELECT 1 FROM release_tasks WHERE node_id=`+node+` AND status IN('queued','running'))
 OR EXISTS(SELECT 1 FROM node_service_operations WHERE node_id=`+node+` AND status IN('queued','leased'))
 OR EXISTS(SELECT 1 FROM node_agent_installs WHERE node_id=`+node+` AND status IN('queued','leased'))`, c.env, c.id).Scan(&held); err != nil {
		return err
	}
	if !held {
		// 运维作业的表在环境库里，这个环境没用过时没有。
		if err := store.WithEnvironmentTablesIfScoped(ctx, c.tx, c.env, func() error {
			if exists, err := catalog.TableExists(ctx, c.tx, "ops_basic_targets"); err != nil || !exists {
				return err
			}
			return c.tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM cmdb_inventory_assets a JOIN ops_basic_targets t ON t.node_id=a.node_id
 WHERE a.project_id=$1 AND a.id=$2 AND t.status IN('queued','running'))`, c.env, c.id).Scan(&held)
		}); err != nil {
			return err
		}
	}
	if held {
		return httpx.ReleaseConflict("资产仍有关联申请、分配或发布任务")
	}
	if err := c.change(ctx, "资产修订已变化或已退役",
		"UPDATE cmdb_inventory_assets SET retired_at=now(),revision=revision+1 WHERE project_id=$1 AND id=$2 AND revision=$3 AND retired_at IS NULL", c.env, c.id, c.Revision); err != nil {
		return err
	}
	_, err := c.tx.ExecContext(ctx, `UPDATE node_agents SET retired_at=COALESCE(retired_at,now()) WHERE project_id=$1 AND id=`+node, c.env, c.id)
	return err
}

func (c *command) startRequest(ctx context.Context) error {
	var exists bool
	if err := c.tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM cmdb_inventory_assets WHERE project_id=$1 AND id=$2 AND retired_at IS NULL)", c.env, c.Asset).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return httpx.ChangeBad("资产不可申请")
	}
	// 任务书 Z4 第 5.2 条：去掉申请—批准，直接登记为使用中（assigned）。
	_, err := c.tx.ExecContext(ctx, `INSERT INTO approval_resource_requests(project_id,id,asset_id,requester,purpose,state,actor,reason) VALUES($1,$2,$3,$4,$5,'assigned',$4,$5)`,
		c.env, c.id, c.Asset, c.actor.ID, c.Reason)
	return err
}

func (c *command) closeRequest(ctx context.Context) error {
	var state, requester string
	var revision int
	if err := c.tx.QueryRowContext(ctx, "SELECT state,requester,revision FROM approval_resource_requests WHERE project_id=$1 AND id=$2 FOR UPDATE", c.env, c.id).Scan(&state, &requester, &revision); err != nil {
		return err
	}
	if revision != c.Revision {
		return httpx.ReleaseConflict("表单已过期")
	}
	next := map[string]string{
		"requested request.assign": "assigned", "requested request.reject": "rejected",
		"requested request.withdraw": "withdrawn", "assigned request.return": "returned",
	}[state+" "+c.Action]
	if next == "" {
		return httpx.ReleaseConflict("资源申请状态不允许此操作")
	}
	if next == "withdrawn" && c.actor.ID != requester && c.actor.Role != "admin" {
		return &httpx.ReleaseError{Status: 403, Message: "仅申请人或管理员可以撤回申请"}
	}
	return c.change(ctx, "表单已过期", "UPDATE approval_resource_requests SET state=$3,actor=$4,reason=$5,revision=revision+1,updated_at=now() WHERE project_id=$1 AND id=$2",
		c.env, c.id, next, c.actor.ID, c.Reason)
}
