package cmdb

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"time"

	"hiops/internal/cmdb/catalog"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/store"
)

// NativeService 提供旧版资产清单接口、资产变更历史和运行异常汇总。主机台账在 host 包。
type NativeService struct {
	DB          *sql.DB
	Routes      *httpx.RouteRegistry
	ProjectAuth func(w http.ResponseWriter, r *http.Request, minRole string) (httpx.Actor, bool)
}

const InventorySchema = `
CREATE TABLE IF NOT EXISTS inventory_groups(
 project_id text NOT NULL REFERENCES projects(id),id text NOT NULL,tree text NOT NULL CHECK(tree IN('business','resource')),
 parent_id text,name text NOT NULL,revision integer NOT NULL DEFAULT 1,PRIMARY KEY(project_id,id),
 UNIQUE(project_id,id,tree),FOREIGN KEY(project_id,parent_id,tree) REFERENCES inventory_groups(project_id,id,tree),
 CHECK(parent_id IS NULL OR parent_id<>id)
);
CREATE UNIQUE INDEX IF NOT EXISTS inventory_sibling_name ON inventory_groups(project_id,tree,COALESCE(parent_id,''),lower(name));
CREATE TABLE IF NOT EXISTS inventory_models(project_id text NOT NULL REFERENCES projects(id),id text NOT NULL,name text NOT NULL,
 fields jsonb NOT NULL,PRIMARY KEY(project_id,id),UNIQUE(project_id,name));
CREATE TABLE IF NOT EXISTS inventory_assets(
 project_id text NOT NULL REFERENCES projects(id),id text NOT NULL,model_id text NOT NULL,name text NOT NULL,external_key text NOT NULL,
 environment text NOT NULL,business_group text NOT NULL,resource_group text NOT NULL,
 business_tree text GENERATED ALWAYS AS ('business'::text) STORED,resource_tree text GENERATED ALWAYS AS ('resource'::text) STORED,
 node_id text REFERENCES nodes(id),attrs jsonb NOT NULL,revision integer NOT NULL DEFAULT 1,retired_at timestamptz,
 PRIMARY KEY(project_id,id),UNIQUE(project_id,external_key),UNIQUE(project_id,node_id),
 FOREIGN KEY(project_id,model_id) REFERENCES inventory_models(project_id,id),
 FOREIGN KEY(project_id,business_group,business_tree) REFERENCES inventory_groups(project_id,id,tree),
 FOREIGN KEY(project_id,resource_group,resource_tree) REFERENCES inventory_groups(project_id,id,tree));
CREATE INDEX IF NOT EXISTS inventory_assets_project_model ON inventory_assets(project_id,model_id);
CREATE TABLE IF NOT EXISTS inventory_requests(
 project_id text NOT NULL REFERENCES projects(id),id text NOT NULL,asset_id text NOT NULL,requester text NOT NULL REFERENCES users(id),
 purpose text NOT NULL,state text NOT NULL CHECK(state IN('requested','assigned','rejected','returned','withdrawn')),
 revision integer NOT NULL DEFAULT 1,actor text NOT NULL,reason text NOT NULL,created_at timestamptz NOT NULL DEFAULT now(),
 updated_at timestamptz NOT NULL DEFAULT now(),PRIMARY KEY(project_id,id),
 FOREIGN KEY(project_id,asset_id) REFERENCES inventory_assets(project_id,id));
CREATE UNIQUE INDEX IF NOT EXISTS inventory_exclusive_assignment ON inventory_requests(project_id,asset_id) WHERE state='assigned';
CREATE UNIQUE INDEX IF NOT EXISTS inventory_one_pending ON inventory_requests(project_id,asset_id,requester) WHERE state='requested';
CREATE TABLE IF NOT EXISTS inventory_commands(project_id text NOT NULL,actor text NOT NULL,intent_key text NOT NULL, fingerprint text NOT NULL,result text NOT NULL,
 PRIMARY KEY(project_id,actor,intent_key),FOREIGN KEY(project_id) REFERENCES projects(id));
CREATE TABLE IF NOT EXISTS inventory_history(seq bigserial PRIMARY KEY,project_id text NOT NULL REFERENCES projects(id), object_id text NOT NULL, actor text NOT NULL,action text NOT NULL,reason text NOT NULL,revision integer NOT NULL,at timestamptz NOT NULL DEFAULT now());
CREATE INDEX IF NOT EXISTS inventory_history_object ON inventory_history(project_id,object_id,seq);
`

// RegisterNativeRoutes 注册资产清单接口。
func (s *NativeService) RegisterNativeRoutes(m *http.ServeMux) {
	const base = "/environments/{project}/inventory"
	handle := func(route httpx.RouteSpec, h http.HandlerFunc) {
		route.EnvParam = "project"
		httpx.RegisterAPI(m, s.Routes, route, h)
	}
	handle(httpx.RouteSpec{Method: "GET", Pattern: base, Permission: perm.PermCMDBAssetRead, Scope: httpx.ScopeResource, Tag: "cmdb",
		Summary: "查询环境资产清单"}, s.inventoryRead)
	handle(httpx.RouteSpec{Method: "POST", Pattern: base + "/commands", AnyOf: []string{perm.PermCMDBAssetWrite, perm.PermCMDBModelWrite, perm.PermCMDBRequestCreate},
		Scope: httpx.ScopeResource, Tag: "cmdb", Summary: "执行资产清单变更命令", Request: CMDBInventoryCommandRequest{}}, s.inventoryCommand)
	handle(httpx.RouteSpec{Method: "GET", Pattern: base + "/{object}/history", Response: []InventoryHistoryEntry{}, Permission: perm.PermCMDBAssetRead,
		Scope: httpx.ScopeResource, ScopeParam: "object", Tag: "cmdb", Summary: "查询资产对象变更历史"}, s.inventoryHistory)
	handle(httpx.RouteSpec{Method: "GET", Pattern: "/environments/{project}/operations", Response: struct {
		ObservedAt time.Time `json:"observedAt"`
		Items      []opsItem `json:"items"`
	}{}, Permission: perm.PermOpsRecordRead, Scope: httpx.ScopeEnvironment, Summary: "查询环境运行异常汇总"}, s.operationsRead)
}

func (s *NativeService) inventoryRead(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	ctx := r.Context()
	tx, e := s.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if e != nil {
		catalog.InventoryError(w, e)
		return
	}
	defer tx.Rollback()
	out := map[string][]json.RawMessage{}
	for _, v := range []struct{ k, q string }{
		{"groups", "SELECT id,tree,parent_id AS parent,name,revision FROM cmdb_inventory_groups WHERE project_id=$1 ORDER BY tree,name,id"},
		{"models", "SELECT id,name,fields FROM cmdb_inventory_models WHERE project_id=$1 ORDER BY name,id"},
		{"assets", `SELECT a.id,a.name,a.external_key AS key,a.model_id AS model,a.environment,a.business_group AS business,a.resource_group AS resource,a.node_id AS node,a.attrs,a.revision,(a.retired_at IS NOT NULL) AS retired,m.name AS "modelName" FROM cmdb_inventory_assets a JOIN cmdb_inventory_models m ON (m.project_id,m.id)=(a.project_id,a.model_id) WHERE a.project_id=$1 ORDER BY a.name,a.id`},
		{"requests", `SELECT q.id,q.asset_id AS asset,a.name AS "assetName",q.requester,u.name AS "requesterName",q.purpose,q.state,q.revision,q.reason,q.updated_at AS "updatedAt" FROM approval_resource_requests q JOIN cmdb_inventory_assets a ON (a.project_id,a.id)=(q.project_id,q.asset_id) JOIN iam_users u ON u.id=q.requester WHERE q.project_id=$1 ORDER BY q.updated_at DESC,q.id`}} {
		out[v.k], e = store.ProjectRows(ctx, tx, v.q, r.PathValue("project"))
		if e != nil {
			catalog.InventoryError(w, e)
			return
		}
	}
	if e = tx.Commit(); e != nil {
		catalog.InventoryError(w, e)
		return
	}
	httpx.WriteJSON(w, 200, out)
}
