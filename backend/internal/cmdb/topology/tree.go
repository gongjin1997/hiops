package topology

import (
	"context"
	"database/sql"
	"net/http"
	"strings"

	"hiops/internal/cmdb/catalog"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
)

// tree 改动业务拓扑。改之前锁住目录，再查一遍环境和权限：排队期间环境可能停用，成员可能被移走。
type tree struct{ catalog.Scope }

func (t tree) write(w http.ResponseWriter, r *http.Request, change func(*sql.Tx) error) bool {
	return t.Write(w, r, "拓扑节点不存在", func(tx *sql.Tx) error {
		ctx := r.Context()
		if err := catalog.CatalogLock(ctx, tx, t.App); err != nil {
			return err
		}
		var bound bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM env_storages WHERE environment_id=$1 AND namespace=current_schema())`, t.Env).Scan(&bound); err != nil {
			return err
		}
		if !bound || t.App == "" || t.App == catalog.SystemApp {
			return catalog.NewRejected(http.StatusNotFound, "环境不可用")
		}
		decision, err := iam.Evaluate(ctx, tx, iam.AuthzRequest{SubjectID: t.Actor.ID, EnvID: t.Env, ScopeType: perm.ScopeEnvironment, Permission: perm.PermCMDBAssetWrite})
		if err != nil {
			return err
		}
		if !decision.Allowed {
			return catalog.NewRejected(http.StatusForbidden, "没有维护业务拓扑的权限")
		}
		return change(tx)
	})
}

func conflict(code, message string) error {
	return catalog.Blocked{Gate: "topology", Code: code, Message: message}
}

func badParent(message string) error {
	var fields httpx.FieldErrors
	fields.Add("parentId", message)
	return &fields
}

// 目录锁内校验整条父链。UNION 去重也能在错误的环上停止。
func (t tree) checkParent(ctx context.Context, tx *sql.Tx, parent, self string) error {
	if parent == "" {
		return nil
	}
	var valid, cycle bool
	err := tx.QueryRowContext(ctx, `WITH RECURSIVE chain(id,parent_id) AS (
 SELECT id,parent_id FROM cmdb_topology_nodes WHERE app_id=$1 AND id=$2
 UNION
 SELECT n.id,n.parent_id FROM cmdb_topology_nodes n JOIN chain c ON n.id=c.parent_id WHERE n.app_id=$1
)
SELECT EXISTS(SELECT FROM chain WHERE parent_id IS NULL), EXISTS(SELECT FROM chain WHERE id=$3)`, t.App, parent, self).Scan(&valid, &cycle)
	if err != nil {
		return err
	}
	if cycle {
		return badParent("不能移到自己或自己的下级节点下面")
	}
	if !valid {
		return badParent("请选择当前环境内有效的上级节点")
	}
	return nil
}

func (t tree) create(ctx context.Context, tx *sql.Tx, node CMDBTopologyNodeResult) error {
	if err := t.checkParent(ctx, tx, node.ParentID, node.ID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO cmdb_topology_nodes(app_id,id,parent_id,name,level,description,updated_by,updated_at)
 VALUES($1,$2,nullif($3,''),$4,$5,$6,$7,$8)`, t.App, node.ID, node.ParentID, node.Name, node.Level, node.Description, t.Actor.ID, node.UpdatedAt); err != nil {
		return err
	}
	return t.Audit(ctx, tx, "cmdb.topology.create", node.ID, map[string]any{"name": node.Name})
}

// update 只覆盖提交的字段。先在锁内核对调用方看到的名称。
func (t tree) update(ctx context.Context, tx *sql.Tx, id string, in CMDBTopologyUpdateRequest) (node CMDBTopologyNodeResult, err error) {
	if strings.ContainsRune(id, 0) {
		return node, sql.ErrNoRows
	}
	node.Meta = t.Stamp(id)
	err = tx.QueryRowContext(ctx, `SELECT name,coalesce(parent_id,''),level,description FROM cmdb_topology_nodes
 WHERE app_id=$1 AND id=$2 FOR UPDATE`, t.App, id).Scan(&node.Name, &node.ParentID, &node.Level, &node.Description)
	if err != nil {
		return node, err
	}
	if node.Name != in.ExpectedName {
		return node, conflict("topology_name_changed", "节点名称已变更，请刷新后重试")
	}
	changes := map[string]any{}
	set := func(label string, current, next *string) {
		if next != nil && *next != *current {
			changes[label] = map[string]string{"from": *current, "to": *next}
			*current = *next
		}
	}
	set("名称", &node.Name, &in.Name)
	set("层级", &node.Level, in.Level)
	set("说明", &node.Description, in.Description)
	if in.ParentID != nil && *in.ParentID != node.ParentID {
		if err := t.checkParent(ctx, tx, *in.ParentID, id); err != nil {
			return node, err
		}
		nodes, err := Load(ctx, tx, t.App)
		if err != nil {
			return node, err
		}
		changes["上级"] = map[string]string{"from": nodes.Label(node.ParentID), "to": nodes.Label(*in.ParentID)}
		node.ParentID = *in.ParentID
	}
	_, err = tx.ExecContext(ctx, `UPDATE cmdb_topology_nodes SET parent_id=nullif($3,''),name=$4,level=$5,description=$6,updated_by=$7,updated_at=$8
 WHERE app_id=$1 AND id=$2`, t.App, id, node.ParentID, node.Name, node.Level, node.Description, t.Actor.ID, node.UpdatedAt)
	if err != nil {
		return node, err
	}
	return node, t.Audit(ctx, tx, "cmdb.topology.update", id, map[string]any{"name": node.Name, "changes": changes})
}

func (t tree) remove(ctx context.Context, tx *sql.Tx, id string) error {
	if strings.ContainsRune(id, 0) {
		return sql.ErrNoRows
	}
	var source string
	err := tx.QueryRowContext(ctx, `SELECT CASE
 WHEN EXISTS (SELECT FROM cmdb_topology_nodes WHERE app_id=$1 AND parent_id=$2) THEN '子节点'
 WHEN EXISTS (SELECT FROM cmdb_instances WHERE kind='cmdb_host_t' AND payload->>'appid'=$1 AND payload->>'topology_node'=$2) THEN '主机'
 WHEN EXISTS (SELECT FROM cmdb_dynamic_groups WHERE payload->>'appid'=$1
  AND payload->'conditions' @> jsonb_build_array(jsonb_build_object('field','topologyNode','value',$2::text))) THEN '动态分组'
 WHEN EXISTS (SELECT FROM cmdb_region_rules WHERE environment_id=$3 AND target_topology_node=$2) THEN '区域规则'
 ELSE '' END FROM cmdb_topology_nodes WHERE app_id=$1 AND id=$2 FOR UPDATE`, t.App, id, t.Env).Scan(&source)
	if err != nil {
		return err
	}
	if source == "子节点" {
		return conflict("topology_children", "节点仍有子节点，不能删除")
	}
	if source != "" {
		return conflict("topology_referenced", source+"仍在使用这个业务节点，不能删除")
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM cmdb_topology_nodes WHERE app_id=$1 AND id=$2`, t.App, id); err != nil {
		return err
	}
	return t.Audit(ctx, tx, "cmdb.topology.delete", id, nil)
}
