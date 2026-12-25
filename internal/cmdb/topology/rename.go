package topology

import (
	"context"
	"database/sql"
	"encoding/json"
	"maps"
	"strings"

	"github.com/lib/pq"

	"hiops/internal/cmdb/catalog"
)

// standalone 是“这个节点能单独改”的条件：归当前应用，自己占一行，不是旧版内嵌的，也不是内置的。
var standalone = owned + `
 AND payload->'id'=to_jsonb(id)
 AND jsonb_typeof(payload->'name')='string' AND btrim(payload->>'name')<>''
 AND coalesce(payload->'child','null') IN ('null','[]')
 AND coalesce(payload->'children','null') IN ('null','[]')
 AND coalesce(payload->'scope','null') NOT IN ('"0"'::jsonb,'0'::jsonb)
 AND coalesce(payload->>'objId','') <> 'm_tenant'
 AND coalesce(payload->>'obj_id','') <> 'm_tenant'
 AND coalesce(payload->>'builtin','false') IN ('false','0','')
 AND coalesce(payload->>'builtIn','false') IN ('false','0','')
 AND coalesce(payload->>'isBuiltin','false') IN ('false','0','')
 AND coalesce(payload->>'isBuiltIn','false') IN ('false','0','')`

// lock 锁住一个能单独改的节点再核对原名，排队等锁的人读到的是别人改完以后的内容。
func (t tree) lock(ctx context.Context, tx *sql.Tx, id, expected string) (map[string]any, error) {
	if id == "" || strings.TrimSpace(id) != id || strings.ContainsRune(id, 0) ||
		id == "all" || id == "unassigned" || strings.HasPrefix(id, "biz:") || strings.HasPrefix(id, "res:") {
		return nil, sql.ErrNoRows
	}
	var raw []byte
	err := tx.QueryRowContext(ctx, `SELECT payload FROM cmdb_topology_nodes WHERE id=$3 AND `+standalone+` FOR UPDATE`, t.App, t.Env, id).Scan(&raw)
	if err != nil {
		return nil, err
	}
	node := readNode(id, raw)
	if nodeName(node) == "" {
		return nil, sql.ErrNoRows
	}
	// 旧版内嵌节点的编号可能和这一行撞上，说不清要改的是谁，不改。
	var nested bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM cmdb_topology_nodes
 WHERE `+referenceScope+` AND (payload ? 'child' OR payload ? 'children')
 AND EXISTS(SELECT 1 FROM jsonb_path_query(jsonb_build_array(payload->'child',payload->'children'),
 'strict $.** ? (@.type() == "object")') AS c(item)
 WHERE item->>'id'=$3 OR item->>'instId'=$3 OR item->>'inst_id'=$3))`, t.App, t.Env, id).Scan(&nested)
	if err != nil {
		return nil, err
	}
	if nested {
		return nil, sql.ErrNoRows
	}
	if nodeName(node) != expected {
		return nil, conflict("topology_name_changed", "节点名称已变更，请刷新后重试")
	}
	return node, nil
}

func nodeName(node map[string]any) string {
	name, _ := node["name"].(string)
	return strings.TrimSpace(name)
}

// takeName 让节点能从 current 改成 name：按名称指向它的引用改成按编号指，返回改了几处。
func (t tree) takeName(ctx context.Context, tx *sql.Tx, id, current, name string) (relinked int64, err error) {
	if current == name {
		return 0, nil
	}
	if relinked, err = t.relink(ctx, tx, id, current); err != nil {
		return 0, err
	}
	// 剩下的按名称引用换不了编号，改名会让它们对不上；新名称也可能被原来对不上的引用认成这个节点。
	var source string
	err = tx.QueryRowContext(ctx, renameReferences, t.App, t.Env, pq.Array([]string{current, name}), trimCharacters).Scan(&source)
	if err == nil && source != "" {
		err = conflict("topology_name_referenced", source+"按名称引用了这个节点，请先改掉再重命名")
	}
	return relinked, err
}

// set 改一个已经锁住的节点，没写到的字段原样保留。
func (t tree) set(ctx context.Context, tx *sql.Tx, id, updatedAt string, fields map[string]any) error {
	fields["updatedBy"], fields["updatedAt"] = t.Actor.ID, updatedAt
	raw, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	drop := []string{}
	if _, moved := fields["parentId"]; moved {
		drop = append(drop, "parent_id")
	}
	return tx.QueryRowContext(ctx, `UPDATE cmdb_topology_nodes SET payload=(payload-$5::text[])||$4::jsonb
 WHERE id=$3 AND `+owned+` RETURNING id`, t.App, t.Env, id, raw, pq.Array(drop)).Scan(&id)
}

func (t tree) rename(ctx context.Context, tx *sql.Tx, id, expected, name, updatedAt string) error {
	node, err := t.lock(ctx, tx, id, expected)
	if err != nil {
		return err
	}
	current := nodeName(node)
	relinked, err := t.takeName(ctx, tx, id, current, name)
	if err != nil {
		return err
	}
	if err = t.set(ctx, tx, id, updatedAt, map[string]any{"name": name}); err != nil {
		return err
	}
	detail := map[string]any{"oldName": current, "name": name}
	if current != name {
		detail["relinked"] = relinked
	}
	return t.Audit(ctx, tx, "cmdb.topology.rename", id, detail)
}

// update 一次改名称、上级、层级和说明，返回改完的节点。
func (t tree) update(ctx context.Context, tx *sql.Tx, id string, in CMDBTopologyUpdateRequest, updatedAt string) (map[string]any, error) {
	node, err := t.lock(ctx, tx, id, in.ExpectedName)
	if err != nil {
		return nil, err
	}
	nodes, err := Load(ctx, tx, t.Env, t.App)
	if err != nil {
		return nil, err
	}
	current, above := nodeName(node), catalog.FirstText(node, "parentId", "parent_id")
	changes, fields := map[string]any{}, map[string]any{}
	note := func(key, label, from, to string) {
		if from != to {
			fields[key], changes[label] = to, map[string]string{"from": from, "to": to}
		}
	}
	note("name", "名称", current, in.Name)
	if in.Level != nil {
		note("level", "层级", catalog.FirstText(node, "level"), *in.Level)
	}
	if in.Description != nil {
		note("description", "说明", catalog.FirstText(node, "description"), *in.Description)
	}
	if in.ParentID != nil && *in.ParentID != above {
		if err = t.checkParent(ctx, tx, *in.ParentID, id); err != nil {
			return nil, err
		}
		fields["parentId"] = *in.ParentID
		changes["上级"] = map[string]string{"from": nodes.Label(above), "to": nodes.Label(*in.ParentID)}
	}
	relinked, err := t.takeName(ctx, tx, id, current, in.Name)
	if err != nil {
		return nil, err
	}
	maps.Copy(node, fields)
	if err = t.set(ctx, tx, id, updatedAt, fields); err != nil {
		return nil, err
	}
	detail := map[string]any{"name": in.Name, "changes": changes}
	if relinked > 0 {
		detail["relinked"] = relinked
	}
	return node, t.Audit(ctx, tx, "cmdb.topology.update", id, detail)
}

// relink 把按名称指向这个节点的主机、动态分组和区域规则改成按编号指，返回改了几处。
// 有重名节点时说不清指的是谁，不改。
func (t tree) relink(ctx context.Context, tx *sql.Tx, id, name string) (int64, error) {
	nodes, err := Load(ctx, tx, t.Env, t.App)
	if err != nil {
		return 0, err
	}
	if same := nodes.byName[name]; len(same) != 1 || same[0].ID != id {
		return 0, nil
	}
	links, err := t.hostsNaming(ctx, tx, nodes, name)
	if err != nil {
		return 0, err
	}
	var changed int64
	run := func(query string, args ...any) error {
		result, err := tx.ExecContext(ctx, query, args...)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		changed += n
		return err
	}
	for node, hosts := range links {
		if err = run(`UPDATE cmdb_instances SET payload=(payload-$3::text[])||jsonb_build_object('topology_node',$2::text)
 WHERE kind='cmdb_host_t' AND id=ANY($1)`, pq.Array(hosts), node, pq.Array(hostKeys)); err != nil {
			return changed, err
		}
	}
	if err = run(`UPDATE cmdb_dynamic_groups SET payload=jsonb_set(payload,'{conditions}',(SELECT jsonb_agg(
  CASE WHEN `+namedCondition+` AND c->>'op' IN ('equals','notEquals') THEN c||jsonb_build_object('value',$5::text) ELSE c END ORDER BY n)
  FROM jsonb_array_elements(payload->'conditions') WITH ORDINALITY e(c,n)))
 WHERE `+owned+` AND jsonb_typeof(payload->'conditions')='array'
 AND EXISTS(SELECT 1 FROM jsonb_array_elements(payload->'conditions') c WHERE `+namedCondition+` AND c->>'op' IN ('equals','notEquals'))`,
		t.App, t.Env, pq.Array([]string{name}), trimCharacters, id); err != nil {
		return changed, err
	}
	return changed, run(`UPDATE cmdb_region_rules SET target_topology_node=$3 WHERE project_id=$1 AND btrim(target_topology_node,$4)=$2`, t.Env, name, id, trimCharacters)
}

// hostsNaming 找出写着这个名称的主机，按它们现在挂的节点分好。
func (t tree) hostsNaming(ctx context.Context, tx *sql.Tx, nodes Directory, name string) (map[string][]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id,payload FROM cmdb_instances WHERE kind='cmdb_host_t' AND `+owned+`
 AND EXISTS(SELECT 1 FROM unnest($3::text[]) k WHERE btrim(payload->>k,$5)=$4) ORDER BY id FOR UPDATE`, t.App, t.Env, pq.Array(hostKeys), name, trimCharacters)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	links := map[string][]string{}
	for rows.Next() {
		var id string
		var raw []byte
		var host catalog.Doc
		if err = rows.Scan(&id, &raw); err != nil {
			return nil, err
		}
		if err = json.Unmarshal(raw, &host); err != nil {
			return nil, err
		}
		if node, ok := nodes.Of(host); ok {
			links[node.ID] = append(links[node.ID], id)
		}
	}
	return links, rows.Err()
}

// Include Unicode whitespace used by strings.TrimSpace and the asset tree.
const trimCharacters = " \t\r\n\v\f\u0085\u00a0\u1680\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200a\u2028\u2029\u202f\u205f\u3000\ufeff"

// namedCondition 是“动态分组的这个条件 c 写的是节点名称”，namedGroup 是“这个动态分组按名称指着节点”，
// $3 是名称，$4 是要去掉的空白。
const (
	namedCondition = `c->>'field'='topologyNode' AND lower(btrim(c->>'value',$4)) IN (SELECT lower(v) FROM unnest($3::text[]) v)`
	namedGroup     = `payload->>'matchField' IN ('topologyNode','topology_node','businessGroup','business_group')
  AND lower(btrim(payload->>'matchPattern',$4)) IN (SELECT lower(v) FROM unnest($3::text[]) v)
  OR EXISTS(SELECT 1 FROM jsonb_path_query(payload,'$.conditions[*]') AS q(c) WHERE ` + namedCondition + `)`
)

// Return only the category, never the matching host, rule or another row's contents.
const renameReferences = `SELECT CASE
 WHEN EXISTS(SELECT 1 FROM cmdb_instances WHERE kind='cmdb_host_t' AND ` + referenceScope + ` AND (
    btrim(payload->>'topology_node',$4)=ANY($3::text[]) OR btrim(payload->>'topologyNode',$4)=ANY($3)
 OR btrim(payload->>'business_group',$4)=ANY($3) OR btrim(payload->>'businessGroup',$4)=ANY($3)
 OR EXISTS(SELECT 1 FROM jsonb_path_query(payload,'$.service_group[*]') AS g(item)
     WHERE btrim(item->>'group_name',$4)=ANY($3) OR btrim(item->>'groupName',$4)=ANY($3))))
 THEN '主机或服务分组'
 WHEN EXISTS(SELECT 1 FROM cmdb_dynamic_groups WHERE ` + referenceScope + `
 AND (` + namedGroup + `))
 THEN '动态分组'
 WHEN EXISTS(SELECT 1 FROM cmdb_region_rules WHERE project_id=$2 AND btrim(target_topology_node,$4)=ANY($3))
 THEN '区域规则'
 WHEN EXISTS(SELECT 1 FROM cmdb_inventory_assets WHERE project_id=$2 AND btrim(business_group,$4)=ANY($3))
 THEN '资产台账'
 ELSE '' END`
