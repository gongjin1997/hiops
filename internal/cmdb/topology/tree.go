package topology

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/lib/pq"

	"hiops/internal/cmdb/catalog"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
)

// tree 改动业务拓扑。改之前锁住目录，再查一遍环境和权限：排队期间环境可能停用，成员可能被移走。
// 旧版的嵌套节点只读，不转换也不改写。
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

// owned 是“这个节点归当前应用管”的条件。能看到系统节点和没写归属的节点，不等于能改：
// 除了各处归属不冲突，还至少要有一处写明是当前应用。
var owned = `(payload->'appid'=to_jsonb($1::text) OR payload->'appId'=to_jsonb($1::text))
 AND ` + catalog.Owned("payload", "$1", "$2")

// Only a real row ID can anchor a child. Stop on missing ancestors, bad
// links or cycles. Lock each ancestor without editing its JSON document.
// self 是正在移动的节点，新建时为空。
func (t tree) checkParent(ctx context.Context, tx *sql.Tx, parent, self string) error {
	const invalid = "请选择当前环境内有效的独立父节点"
	seen := map[string]bool{}
	for parent != "" {
		if parent == self {
			return badParent("不能移到自己或自己的下级节点下面")
		}
		if seen[parent] || strings.ContainsRune(parent, 0) {
			return badParent(invalid)
		}
		seen[parent] = true
		var a, b string
		err := tx.QueryRowContext(ctx, `SELECT coalesce(payload->>'parentId',''),coalesce(payload->>'parent_id','')
 FROM cmdb_topology_nodes WHERE id=$3 AND `+owned+`
 AND coalesce(jsonb_typeof(payload->'parentId'),'null') IN ('string','null')
 AND coalesce(jsonb_typeof(payload->'parent_id'),'null') IN ('string','null')
 FOR SHARE`, t.App, t.Env, parent).Scan(&a, &b)
		if errors.Is(err, sql.ErrNoRows) {
			return badParent(invalid)
		}
		if err != nil {
			return err
		}
		a, b = strings.TrimSpace(a), strings.TrimSpace(b)
		if a != "" && b != "" && a != b {
			return badParent(invalid)
		}
		parent = a
		if parent == "" {
			parent = b
		}
	}
	return nil
}

func (t tree) create(ctx context.Context, tx *sql.Tx, node CMDBTopologyNodeResult) error {
	if err := t.checkParent(ctx, tx, node.ParentID, ""); err != nil {
		return err
	}
	raw, err := json.Marshal(node)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO cmdb_topology_nodes(id,payload) VALUES($1,$2::jsonb)`, node.ID, raw); err != nil {
		return err
	}
	return t.Audit(ctx, tx, "cmdb.topology.create", node.ID, map[string]any{"name": node.Name})
}

func (t tree) remove(ctx context.Context, tx *sql.Tx, id string) error {
	var nested, hosts bool
	var instance, display string
	err := tx.QueryRowContext(ctx, `SELECT
 (coalesce(payload->'child','null') NOT IN ('null','[]') OR coalesce(payload->'children','null') NOT IN ('null','[]')),
 (coalesce(payload->'hostIds','null') NOT IN ('null','[]') OR coalesce(payload->'host_ids','null') NOT IN ('null','[]')),
 coalesce(nullif(payload->>'instId',''),payload->>'inst_id',''),
 coalesce(nullif(btrim(payload->>'name'),''),nullif(btrim(payload->>'objName'),''),nullif(btrim(payload->>'instName'),''),
          nullif(btrim(payload->>'obj_name'),''),nullif(btrim(payload->>'inst_name'),''),btrim(payload->>'objId'),'')
 FROM cmdb_topology_nodes WHERE id=$3 AND `+owned+` FOR UPDATE`, t.App, t.Env, id).Scan(&nested, &hosts, &instance, &display)
	if err != nil {
		return err
	}
	if nested {
		return conflict("topology_nested", "节点含旧版嵌套数据，不能删除")
	}
	ids := []string{id}
	if value := strings.TrimSpace(instance); value != "" {
		ids = append(ids, value)
	}
	names := ids
	if value := strings.TrimSpace(display); value != "" {
		names = append(names, value)
	}
	var children, referenced bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM cmdb_topology_nodes
 WHERE regexp_replace(payload->>'parentId','^\s+|\s+$','','g')=ANY($1)
    OR regexp_replace(payload->>'parent_id','^\s+|\s+$','','g')=ANY($1))`, pq.Array(ids)).Scan(&children)
	if err != nil {
		return err
	}
	if children {
		return conflict("topology_children", "节点仍有子节点，不能删除")
	}
	if !hosts {
		err = tx.QueryRowContext(ctx, referenceSQL, t.App, t.Env, pq.Array(ids), pq.Array(names)).Scan(&referenced)
		if err != nil {
			return err
		}
	}
	if hosts || referenced {
		return conflict("topology_referenced", "节点仍有主机或业务引用，不能删除")
	}
	if err := tx.QueryRowContext(ctx, `DELETE FROM cmdb_topology_nodes WHERE id=$3 AND `+owned+` RETURNING id`, t.App, t.Env, id).Scan(&id); err != nil {
		return err
	}
	return t.Audit(ctx, tx, "cmdb.topology.delete", id, nil)
}

// Reference checks use the full scoped tables, never a page from the read API.
// Only compare real reference fields. The UI also joins hosts by display name.
// Legacy app-less references in this environment can still refer to this row.
const referenceScope = `coalesce(nullif(payload->>'appid',''),$1) IN ($1,'cmdb_system')
 AND coalesce(nullif(payload->>'appId',''),$1) IN ($1,'cmdb_system')
 AND coalesce(nullif(payload->>'envId',''),$2)=$2
 AND coalesce(nullif(payload->>'environmentId',''),$2)=$2
 AND coalesce(nullif(payload->>'projectId',''),$2)=$2`

const referenceSQL = `SELECT
 EXISTS(SELECT 1 FROM cmdb_instances WHERE ` + referenceScope + ` AND (
  (kind='cmdb_host_t' AND (
      btrim(payload->>'topology_node')=ANY($4) OR btrim(payload->>'topologyNode')=ANY($4)
   OR btrim(payload->>'business_group')=ANY($4) OR btrim(payload->>'businessGroup')=ANY($4)
   OR btrim(payload->>'group_id')=ANY($3)
   OR EXISTS(SELECT 1 FROM jsonb_path_query(payload,'$.service_group[*]') AS g(item)
             WHERE btrim(item->>'group_id')=ANY($3) OR btrim(item->>'group_name')=ANY($4))))
  OR (kind IN ('cmdb_m_biz_t','cmdb_m_set_t','cmdb_m_module_t') AND (
      id=ANY($3) OR payload->>'inst_id'=ANY($3) OR payload->>'belong'=ANY($3) OR payload->>'native_group_id'=ANY($3)))))
 OR EXISTS(SELECT 1 FROM cmdb_dynamic_groups WHERE ` + referenceScope + ` AND
   (payload->>'businessId'=ANY($3) OR (payload->>'matchField' IN ('topologyNode','topology_node','businessGroup','business_group')
   AND lower(btrim(payload->>'matchPattern')) IN (SELECT lower(v) FROM unnest($4::text[]) v))
   OR EXISTS(SELECT 1 FROM jsonb_path_query(payload,'$.conditions[*]') AS q(c) WHERE c->>'field'='topologyNode'
    AND lower(btrim(c->>'value')) IN (SELECT lower(v) FROM unnest($4::text[]) v))))
 OR EXISTS(SELECT 1 FROM cmdb_topology_nodes WHERE ` + referenceScope + ` AND (payload ? 'child' OR payload ? 'children')
   AND EXISTS(SELECT 1 FROM jsonb_path_query(jsonb_build_array(payload->'child',payload->'children'),
    'strict $.** ? (@.type() == "object")') AS c(item)
    WHERE item->>'id'=ANY($3) OR item->>'instId'=ANY($3) OR item->>'inst_id'=ANY($3)
       OR item->>'parentId'=ANY($3) OR item->>'parent_id'=ANY($3)))
 OR EXISTS(SELECT 1 FROM cmdb_region_rules WHERE project_id=$2 AND btrim(target_topology_node)=ANY($4))
 OR EXISTS(SELECT 1 FROM cmdb_inventory_groups WHERE project_id=$2 AND tree='business' AND (id=ANY($3) OR parent_id=ANY($3)))
 OR EXISTS(SELECT 1 FROM cmdb_inventory_assets WHERE project_id=$2 AND business_group=ANY($3))`
