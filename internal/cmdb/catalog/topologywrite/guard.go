// Package topologywrite enforces the V1 topology invariants in the scoped
// environment transaction. It never converts or rewrites a legacy tree.
package topologywrite

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"

	"github.com/lib/pq"

	"hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
)

type Scope struct {
	Env, App string
	Actor    httpx.Actor
}

// Run serializes both V1 mutations with the existing catalog writers. Use
// separate READ COMMITTED statements: after waiting for a creator's lock a
// deleter must see its newly committed child, and vice versa.
func (s Scope) Run(w http.ResponseWriter, r *http.Request, db *sql.DB, lock func(context.Context, *sql.Tx, string) error, change func(*sql.Tx) error) bool {
	ctx := r.Context()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		httpx.InternalError(w, err)
		return false
	}
	defer tx.Rollback()
	if err = lock(ctx, tx, s.App); err != nil {
		httpx.InternalError(w, err)
		return false
	}
	// The environment or member may have changed while the request queued.
	var bound bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM env_storages WHERE environment_id=$1 AND namespace=current_schema())`, s.Env).Scan(&bound)
	if err != nil {
		httpx.InternalError(w, err)
		return false
	}
	if !bound || s.App == "" || s.App == "cmdb_system" {
		httpx.Fail(w, 404, "环境不可用")
		return false
	}
	decision, err := iam.Evaluate(ctx, tx, iam.AuthzRequest{SubjectID: s.Actor.ID, EnvID: s.Env, ScopeType: perm.ScopeEnvironment, Permission: perm.PermCMDBAssetWrite})
	if err != nil {
		httpx.InternalError(w, err)
		return false
	}
	if !decision.Allowed {
		httpx.Fail(w, 403, "没有维护业务拓扑的权限")
		return false
	}
	if err = change(tx); err != nil {
		var blocked conflict
		switch {
		case errors.Is(err, errParent):
			httpx.FailField(w, "parentId", "请选择当前环境内有效的独立父节点")
		case errors.Is(err, sql.ErrNoRows):
			httpx.Fail(w, 404, "拓扑节点不存在")
		case errors.As(err, &blocked):
			httpx.FailGate(w, 409, blocked.message, []httpx.GateViolation{{Gate: "topology", Code: blocked.code, Message: blocked.message}})
		default:
			httpx.InternalError(w, err)
		}
		return false
	}
	if err = tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return false
	}
	return true
}

type conflict struct{ code, message string }

func (e conflict) Error() string { return e.message }

var errParent = errors.New("无效的拓扑父节点")

// Read visibility of system and ownerless rows is not authority to change
// them. Both application spellings and any explicit environment must agree.
const owned = `(payload->'appid'=to_jsonb($1::text) OR payload->'appId'=to_jsonb($1::text))
 AND coalesce(payload->'appid','null') IN ('null','""',to_jsonb($1::text))
 AND coalesce(payload->'appId','null') IN ('null','""',to_jsonb($1::text))
 AND coalesce(payload->'envId','null') IN ('null','""',to_jsonb($2::text))
 AND coalesce(payload->'environmentId','null') IN ('null','""',to_jsonb($2::text))
 AND coalesce(payload->'projectId','null') IN ('null','""',to_jsonb($2::text))`

// Only a real row ID can anchor a child. Stop on missing ancestors, bad
// links or cycles. Lock each ancestor without editing its JSON document.
func (s Scope) checkParent(ctx context.Context, tx *sql.Tx, parent string) error {
	seen := map[string]bool{}
	for parent != "" {
		if seen[parent] || strings.ContainsRune(parent, 0) {
			return errParent
		}
		seen[parent] = true
		var a, b string
		err := tx.QueryRowContext(ctx, `SELECT coalesce(payload->>'parentId',''),coalesce(payload->>'parent_id','')
 FROM cmdb_topology_nodes WHERE id=$3 AND `+owned+`
 AND coalesce(jsonb_typeof(payload->'parentId'),'null') IN ('string','null')
 AND coalesce(jsonb_typeof(payload->'parent_id'),'null') IN ('string','null')
 FOR SHARE`, s.App, s.Env, parent).Scan(&a, &b)
		if errors.Is(err, sql.ErrNoRows) {
			return errParent
		}
		if err != nil {
			return err
		}
		a, b = strings.TrimSpace(a), strings.TrimSpace(b)
		if a != "" && b != "" && a != b {
			return errParent
		}
		parent = a
		if parent == "" {
			parent = b
		}
	}
	return nil
}

func (s Scope) record(ctx context.Context, tx *sql.Tx, action, id string, detail map[string]any) error {
	return audit.RecordEnv(ctx, tx, audit.Event{
		ProjectID: s.Env, ActorType: s.Actor.SubjectType, ActorID: s.Actor.ID, ActorName: s.Actor.Username,
		Action: action, ResourceType: "cmdb", ResourceID: id, Outcome: "success", Detail: detail,
	})
}

func (s Scope) Create(ctx context.Context, tx *sql.Tx, id, parent, name string, raw []byte) error {
	if err := s.checkParent(ctx, tx, parent); err != nil {
		return err
	}
	if err := tx.QueryRowContext(ctx, `INSERT INTO cmdb_topology_nodes(id,payload) VALUES($1,$2::jsonb) RETURNING id`, id, raw).Scan(&id); err != nil {
		return err
	}
	return s.record(ctx, tx, "cmdb.topology.create", id, map[string]any{"name": name})
}

func (s Scope) Delete(ctx context.Context, tx *sql.Tx, id string) error {
	if err := s.DeleteInCatalog(ctx, tx, id); err != nil {
		return err
	}
	return s.record(ctx, tx, "cmdb.topology.delete", id, nil)
}

// DeleteInCatalog runs inside a catalog transaction after authorization and
// CatalogLock. Legacy and V1 handlers keep their own audit and response formats.
func (s Scope) DeleteInCatalog(ctx context.Context, tx *sql.Tx, id string) error {
	if s.App == "" || s.App == "cmdb_system" || s.Env == "" {
		return sql.ErrNoRows
	}
	var nested, hosts bool
	var instance, display string
	err := tx.QueryRowContext(ctx, `SELECT
 (coalesce(payload->'child','null') NOT IN ('null','[]') OR coalesce(payload->'children','null') NOT IN ('null','[]')),
 (coalesce(payload->'hostIds','null') NOT IN ('null','[]') OR coalesce(payload->'host_ids','null') NOT IN ('null','[]')),
 coalesce(nullif(payload->>'instId',''),payload->>'inst_id',''),
 coalesce(nullif(btrim(payload->>'name'),''),nullif(btrim(payload->>'objName'),''),nullif(btrim(payload->>'instName'),''),
          nullif(btrim(payload->>'obj_name'),''),nullif(btrim(payload->>'inst_name'),''),btrim(payload->>'objId'),'')
 FROM cmdb_topology_nodes WHERE id=$3 AND `+owned+` FOR UPDATE`, s.App, s.Env, id).Scan(&nested, &hosts, &instance, &display)
	if err != nil {
		return err
	}
	if nested {
		return conflict{"topology_nested", "节点含旧版嵌套数据，不能删除"}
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
		return conflict{"topology_children", "节点仍有子节点，不能删除"}
	}
	if !hosts {
		err = tx.QueryRowContext(ctx, referenceSQL, s.App, s.Env, pq.Array(ids), pq.Array(names)).Scan(&referenced)
		if err != nil {
			return err
		}
	}
	if hosts || referenced {
		return conflict{"topology_referenced", "节点仍有主机或业务引用，不能删除"}
	}
	if err := tx.QueryRowContext(ctx, `DELETE FROM cmdb_topology_nodes WHERE id=$3 AND `+owned+` RETURNING id`, s.App, s.Env, id).Scan(&id); err != nil {
		return err
	}
	return nil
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
 OR EXISTS(SELECT 1 FROM cmdb_processes WHERE ` + referenceScope + ` AND
   (payload->>'group_id'=ANY($3) OR payload->>'group_name'=ANY($4)))
 OR EXISTS(SELECT 1 FROM cmdb_dynamic_groups WHERE ` + referenceScope + ` AND
   (payload->>'businessId'=ANY($3) OR (payload->>'matchField' IN ('topologyNode','topology_node','businessGroup','business_group')
   AND lower(btrim(payload->>'matchPattern')) IN (SELECT lower(v) FROM unnest($4::text[]) v))))
 OR EXISTS(SELECT 1 FROM cmdb_topology_nodes WHERE ` + referenceScope + ` AND (payload ? 'child' OR payload ? 'children')
   AND EXISTS(SELECT 1 FROM jsonb_path_query(jsonb_build_array(payload->'child',payload->'children'),
    'strict $.** ? (@.type() == "object")') AS c(item)
    WHERE item->>'id'=ANY($3) OR item->>'instId'=ANY($3) OR item->>'inst_id'=ANY($3)
       OR item->>'parentId'=ANY($3) OR item->>'parent_id'=ANY($3)))
 OR EXISTS(SELECT 1 FROM cmdb_region_rules WHERE project_id=$2 AND btrim(target_topology_node)=ANY($4))
 OR EXISTS(SELECT 1 FROM cmdb_inventory_groups WHERE project_id=$2 AND tree='business' AND (id=ANY($3) OR parent_id=ANY($3)))
 OR EXISTS(SELECT 1 FROM cmdb_inventory_assets WHERE project_id=$2 AND business_group=ANY($3))`
