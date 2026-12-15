package topologywrite

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/lib/pq"
)

// Rename runs under Run's catalog lock, permission recheck and transaction.
// The row lock precedes the comparison so a waiting writer sees the committed
// name. Only standalone records with an unambiguous owner can be addressed.
func (s Scope) Rename(ctx context.Context, tx *sql.Tx, id, expected, name, updatedAt string) error {
	if id == "" || strings.TrimSpace(id) != id || strings.ContainsRune(id, 0) ||
		id == "all" || id == "unassigned" || strings.HasPrefix(id, "biz:") || strings.HasPrefix(id, "res:") {
		return sql.ErrNoRows
	}
	var current string
	err := tx.QueryRowContext(ctx, `SELECT payload->>'name' FROM cmdb_topology_nodes
 WHERE id=$3 AND `+owned+`
 AND payload->'id'=to_jsonb($3::text)
 AND jsonb_typeof(payload->'name')='string'
 AND coalesce(payload->'child','null') IN ('null','[]')
 AND coalesce(payload->'children','null') IN ('null','[]')
 AND coalesce(payload->'scope','null') NOT IN ('"0"'::jsonb,'0'::jsonb)
 AND coalesce(payload->>'objId','') <> 'm_tenant'
 AND coalesce(payload->>'obj_id','') <> 'm_tenant'
 AND coalesce(payload->>'builtin','false') IN ('false','0','')
 AND coalesce(payload->>'builtIn','false') IN ('false','0','')
 AND coalesce(payload->>'isBuiltin','false') IN ('false','0','')
 AND coalesce(payload->>'isBuiltIn','false') IN ('false','0','')
 FOR UPDATE`, s.App, s.Env, id).Scan(&current)
	if err != nil {
		return err
	}
	current = strings.TrimSpace(current)
	if current == "" {
		return sql.ErrNoRows
	}

	// A legacy embedded identity can collide with an independent row ID.
	// Never rename a branch through its synthesized tree address.
	var nested bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM cmdb_topology_nodes
 WHERE `+referenceScope+` AND (payload ? 'child' OR payload ? 'children')
 AND EXISTS(SELECT 1 FROM jsonb_path_query(jsonb_build_array(payload->'child',payload->'children'),
 'strict $.** ? (@.type() == "object")') AS c(item)
 WHERE item->>'id'=$3 OR item->>'instId'=$3 OR item->>'inst_id'=$3))`, s.App, s.Env, id).Scan(&nested)
	if err != nil {
		return err
	}
	if nested {
		return sql.ErrNoRows
	}
	if current != expected {
		return conflict{"topology_name_changed", "节点名称已变更，请刷新后重试"}
	}
	if current != name {
		// Check both names. A rename can also capture an existing reference
		// to a different node. ID-based links and the tree remain untouched.
		var source string
		err = tx.QueryRowContext(ctx, renameReferences, s.App, s.Env, pq.Array([]string{current, name}), trimCharacters).Scan(&source)
		if err != nil {
			return err
		}
		if source != "" {
			return conflict{"topology_name_referenced", source + "存在名称引用，无法安全重命名"}
		}
	}
	var stored string
	err = tx.QueryRowContext(ctx, `UPDATE cmdb_topology_nodes
 SET payload=payload||jsonb_build_object('name',$4::text,'updatedBy',$5::text,'updatedAt',$6::text)
 WHERE id=$3 AND `+owned+` RETURNING payload->>'name'`, s.App, s.Env, id, name, s.Actor.ID, updatedAt).Scan(&stored)
	if err != nil {
		return err
	}
	if stored != name {
		return errors.New("topology name update mismatch")
	}
	return s.record(ctx, tx, "cmdb.topology.rename", id, map[string]any{"oldName": current, "name": name})
}

// Include Unicode whitespace used by strings.TrimSpace and the asset tree.
const trimCharacters = " \t\r\n\v\f\u0085\u00a0\u1680\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200a\u2028\u2029\u202f\u205f\u3000\ufeff"

// Return only the category, never the matching host, rule or another row's contents.
const renameReferences = `SELECT CASE
 WHEN EXISTS(SELECT 1 FROM cmdb_instances WHERE kind='cmdb_host_t' AND ` + referenceScope + ` AND (
    btrim(payload->>'topology_node',$4)=ANY($3::text[]) OR btrim(payload->>'topologyNode',$4)=ANY($3)
 OR btrim(payload->>'business_group',$4)=ANY($3) OR btrim(payload->>'businessGroup',$4)=ANY($3)
 OR EXISTS(SELECT 1 FROM jsonb_path_query(payload,'$.service_group[*]') AS g(item)
     WHERE btrim(item->>'group_name',$4)=ANY($3) OR btrim(item->>'groupName',$4)=ANY($3))))
 THEN '主机或服务分组'
 WHEN EXISTS(SELECT 1 FROM cmdb_processes WHERE ` + referenceScope + ` AND
    (btrim(payload->>'group_name',$4)=ANY($3) OR btrim(payload->>'groupName',$4)=ANY($3)))
 THEN '进程分组'
 WHEN EXISTS(SELECT 1 FROM cmdb_dynamic_groups WHERE ` + referenceScope + `
 AND payload->>'matchField' IN ('topologyNode','topology_node','businessGroup','business_group')
 AND lower(btrim(payload->>'matchPattern',$4)) IN (SELECT lower(v) FROM unnest($3::text[]) v))
 THEN '动态分组'
 WHEN EXISTS(SELECT 1 FROM cmdb_region_rules WHERE project_id=$2 AND btrim(target_topology_node,$4)=ANY($3))
 THEN '区域规则'
 WHEN EXISTS(SELECT 1 FROM cmdb_inventory_assets WHERE project_id=$2 AND btrim(business_group,$4)=ANY($3))
 THEN '资产台账'
 ELSE '' END`
