package cmdb

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strings"
	"time"

	"hiops/internal/audit"
	"hiops/internal/cmdb/catalog"
	"hiops/internal/cmdb/host"
	"hiops/internal/httpx"

	"hiops/internal/iam/perm"
	"hiops/internal/release"
	"hiops/internal/store"
)

type NativeService struct {
	DB                *sql.DB
	Routes            *httpx.RouteRegistry
	LegacyAPIV1Prefix string
	ProjectAuth       func(w http.ResponseWriter, r *http.Request, minRole string) (httpx.Actor, bool)
	LegacyAppID       func() string
	OpenScopedAppDB   func(ctx context.Context, project string) (*sql.DB, string, error)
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

// CMDBInventoryCommandRequest is the request payload for POST
// /environments/{project}/inventory/commands (P5-24 G01).
// Keep exact JSON field tags without omitempty so the idempotency fingerprint stays unchanged.
type CMDBInventoryCommandRequest struct {
	Action      string             `json:"action" label:"资产操作动作" desc:"资产清单命令动作类型" required:"true" enum:"group.create,group.move,model.create,asset.create,asset.update,asset.retire,request.create,request.assign,request.reject,request.return,request.withdraw"`
	ID          string             `json:"id" label:"对象编号" desc:"更新、移动、退役或变更申请状态时的目标对象编号"`
	Name        string             `json:"name" label:"名称" desc:"分组、模型或资产名称"`
	Tree        string             `json:"tree" label:"拓扑树类型" desc:"新建分组时的拓扑树类型" enum:"business,resource"`
	Parent      string             `json:"parent" label:"父级分组编号" desc:"新建或移动分组时的父级分组编号"`
	Revision    int                `json:"revision" label:"修订版本号" desc:"并发控制修订版本号"`
	Model       string             `json:"model" label:"资产模型编号" desc:"新建或更新资产时引用的模型编号"`
	Fields      []catalog.InvField `json:"fields" label:"模型字段定义" desc:"新建资产模型时的字段定义列表，最多 64 项"`
	Key         string             `json:"key" label:"外部资产标识" desc:"资产外部唯一标识" maxLength:"160"`
	Environment string             `json:"environment" label:"部署目标" desc:"资产所属部署目标"`
	Business    string             `json:"business" label:"业务分组编号" desc:"资产归属的业务分组编号"`
	Resource    string             `json:"resource" label:"资源分组编号" desc:"资产归属的资源分组编号"`
	Node        string             `json:"node" label:"关联节点编号" desc:"可选关联的已启用执行节点编号"`
	Attrs       map[string]any     `json:"attrs" label:"资产自定义属性" desc:"按资产模型字段定义填写的属性键值"`
	Asset       string             `json:"asset" label:"资产编号" desc:"发起主机使用登记时的目标资产编号"`
	Reason      string             `json:"reason,omitempty" label:"操作依据" desc:"操作原因与审计依据（选填）" maxLength:"2400"`
}

type invCommand = CMDBInventoryCommandRequest

func inventoryFields(fields []catalog.InvField) error {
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
func inventoryValues(fields []catalog.InvField, v map[string]any) error {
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
func (s *NativeService) RegisterNativeRoutes(m *http.ServeMux) {
	const p = "/environments/{project}/inventory"
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "GET", Pattern: p, Permission: perm.PermCMDBAssetRead, Scope: httpx.ScopeResource, EnvParam: "project", Tag: "cmdb", Summary: "查询环境资产清单"}, s.inventoryRead)
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "POST", Pattern: p + "/commands", AnyOf: []string{perm.PermCMDBAssetWrite, perm.PermCMDBModelWrite, perm.PermCMDBRequestCreate}, Scope: httpx.ScopeResource, EnvParam: "project", Tag: "cmdb", Summary: "执行资产清单变更命令", Request: CMDBInventoryCommandRequest{}}, s.inventoryCommand)
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "GET", Pattern: p + "/{object}/history", Permission: perm.PermCMDBAssetRead, Scope: httpx.ScopeResource, EnvParam: "project", ScopeParam: "object", Tag: "cmdb", Summary: "查询资产对象变更历史"}, s.inventoryHistory)
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "GET", Pattern: "/environments/{project}/operations", Permission: perm.PermOpsRecordRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Summary: "查询环境运行异常汇总"}, s.operationsRead)
	cfg := &catalog.NativeConfig{
		DB:                s.DB,
		Routes:            s.Routes,
		LegacyAPIV1Prefix: s.LegacyAPIV1Prefix,
		ProjectAuth:       s.ProjectAuth,
		LegacyAppID:       s.LegacyAppID,
		OpenScopedAppDB:   s.OpenScopedAppDB,
	}
	cfg.RegisterRegionRuleRoutes(m)
	host.RegisterHostAssetRoutes(cfg, m)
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

// InventoryHistoryEntry describes one asset object history entry returned by
// GET /api/v1/environments/{project}/inventory/{object}/history with batch-resolved
// operator name and username (P5-24 E07, DESIGN.md 4.7).
type InventoryHistoryEntry struct {
	Seq              int64     `json:"seq"`
	Action           string    `json:"action"`
	Reason           string    `json:"reason"`
	Revision         int       `json:"revision"`
	At               time.Time `json:"at"`
	Actor            string    `json:"actor"`
	ActorID          string    `json:"actorId"`
	ActorName        string    `json:"actorName"`
	ActorUsername    string    `json:"actorUsername"`
	ActorDisplayName string    `json:"actorDisplayName"`
}

func (s *NativeService) inventoryHistory(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	ctx := r.Context()
	tx, e := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if e != nil {
		catalog.InventoryError(w, e)
		return
	}
	defer tx.Rollback()
	sqlRows, e := tx.QueryContext(ctx, `SELECT e.id, e.action, COALESCE(e.detail->>'reason',''),
 CASE WHEN COALESCE(e.detail->>'revision','') ~ '^-?[0-9]+$' THEN (e.detail->>'revision')::int ELSE 1 END,
 e.occurred_at, COALESCE(e.actor_type,''), COALESCE(e.actor_id,''), COALESCE(e.actor_name,''), COALESCE(e.legacy_ref,''), COALESCE(e.detail,'{}'::jsonb)
 FROM audit_env_events e
 WHERE e.project_id=$1 AND e.resource_id=$2
 ORDER BY e.id`, r.PathValue("project"), r.PathValue("object"))
	if e != nil {
		catalog.InventoryError(w, e)
		return
	}
	entries := make([]InventoryHistoryEntry, 0)
	hints := make([]auditActorHint, 0)
	actorIDs := make([]string, 0)
	for sqlRows.Next() {
		var entry InventoryHistoryEntry
		var actorType, actorID, actorName, legacyRef string
		var detailRaw []byte
		if e = sqlRows.Scan(&entry.Seq, &entry.Action, &entry.Reason, &entry.Revision, &entry.At,
			&actorType, &actorID, &actorName, &legacyRef, &detailRaw); e != nil {
			_ = sqlRows.Close()
			catalog.InventoryError(w, e)
			return
		}
		detailDoc, parseErr := scanAuditDetailBytes(detailRaw)
		if parseErr != nil {
			detailDoc = catalog.Doc{}
		}
		var rawID string
		if strings.HasPrefix(legacyRef, "cmdb_log:") {
			rawID = extractCMDBActorID(detailDoc, actorID)
		} else {
			rawID = strings.TrimSpace(actorID)
			if rawID == "" {
				rawID = extractCMDBActorID(detailDoc, "")
			}
		}
		hint := auditActorHint{
			RawID:        rawID,
			RowActorID:   strings.TrimSpace(actorID),
			RowActorType: strings.ToLower(strings.TrimSpace(actorType)),
			RowActorName: strings.TrimSpace(actorName),
		}
		entries = append(entries, entry)
		hints = append(hints, hint)
		if hint.RawID != "" {
			actorIDs = append(actorIDs, hint.RawID)
		}
	}
	if e = sqlRows.Err(); e != nil {
		_ = sqlRows.Close()
		catalog.InventoryError(w, e)
		return
	}
	_ = sqlRows.Close()
	if len(entries) == 0 {
		httpx.Fail(w, 404, "环境中没有此对象的历史")
		return
	}
	users, e := lookupAuditActorsBatchTx(ctx, tx, actorIDs)
	if e != nil {
		catalog.InventoryError(w, e)
		return
	}
	for i := range entries {
		actor := resolveAuditActor(hints[i], users)
		entries[i].Actor = actor.ActorDisplayName
		entries[i].ActorID = actor.ActorID
		entries[i].ActorName = actor.ActorName
		entries[i].ActorUsername = actor.ActorUsername
		entries[i].ActorDisplayName = actor.ActorDisplayName
	}
	httpx.WriteJSON(w, 200, entries)
}
func (s *NativeService) inventoryCommand(w http.ResponseWriter, r *http.Request) {
	var c invCommand
	if !httpx.Decode(w, r, &c) {
		return
	}
	role := "operator"
	switch c.Action {
	case "group.create", "group.move", "model.create", "asset.retire", "request.assign", "request.reject":
		role = "admin"
	case "asset.create", "asset.update", "request.create", "request.return", "request.withdraw":
	default:
		httpx.FailField(w, "action", "不支持此资产操作")
		return
	}
	a, ok := s.ProjectAuth(w, r, role)
	if !ok {
		return
	}
	key, e := release.ChangeKey(r)
	if e != nil {
		catalog.InventoryError(w, e)
		return
	}
	if !httpx.ChangeReason(c.Reason) {
		httpx.FailField(w, "reason", "操作依据不能超过 2400 字节，也不能含空字符")
		return
	}
	ctx, p := r.Context(), r.PathValue("project")
	tx, e := s.DB.BeginTx(ctx, nil)
	if e != nil {
		catalog.InventoryError(w, e)
		return
	}
	defer tx.Rollback()
	if e = store.LockReleaseProject(ctx, tx, p); e == nil {
		e = release.AuthorizeChange(ctx, tx, p, a.ID, role)
	}
	if e != nil {
		catalog.InventoryError(w, e)
		return
	}
	raw, _ := json.Marshal(c)
	fp := release.ReleaseHash(raw)
	var prior, id string
	e = tx.QueryRowContext(ctx, "SELECT fingerprint,result FROM cmdb_command_keys WHERE project_id=$1 AND actor=$2 AND intent_key=$3", p, a.ID, key).Scan(&prior, &id)
	if e == nil {
		if prior != fp {
			httpx.Fail(w, 409, "同一请求键对应不同操作")
			return
		}
		httpx.WriteJSON(w, 200, map[string]string{"id": id})
		return
	}
	if !errors.Is(e, sql.ErrNoRows) {
		catalog.InventoryError(w, e)
		return
	}
	id = store.UID()
	rev := 1
	c.Name = strings.TrimSpace(c.Name)
	if c.Action == "group.create" || c.Action == "model.create" || c.Action == "asset.create" || c.Action == "asset.update" {
		if !httpx.ValidLabel(c.Name) {
			httpx.FailField(w, "name", "名称无效")
			return
		}
	}
	switch c.Action {
	case "group.create":
		if c.Tree != "resource" && c.Tree != "business" {
			httpx.FailField(w, "tree", "拓扑树类型无效")
			return
		}
		_, e = tx.ExecContext(ctx, "INSERT INTO cmdb_inventory_groups(project_id,id,tree,parent_id,name) VALUES($1,$2,$3,NULLIF($4,''),$5)", p, id, c.Tree, c.Parent, c.Name)
	case "group.move":
		id = c.ID
		var cycle bool
		e = tx.QueryRowContext(ctx, `WITH RECURSIVE below(id) AS (SELECT id FROM cmdb_inventory_groups WHERE project_id=$1 AND id=$2 UNION SELECT g.id FROM cmdb_inventory_groups g JOIN below b ON g.parent_id=b.id WHERE g.project_id=$1) SELECT EXISTS(SELECT 1 FROM below WHERE id=$3)`, p, id, c.Parent).Scan(&cycle)
		if e != nil {
			break
		}
		if cycle {
			httpx.Fail(w, 409, "移动会形成拓扑环")
			return
		}
		e = tx.QueryRowContext(ctx, "UPDATE cmdb_inventory_groups SET parent_id=NULLIF($3,''),revision=revision+1 WHERE project_id=$1 AND id=$2 AND revision=$4 RETURNING revision", p, id, c.Parent, c.Revision).Scan(&rev)
		if errors.Is(e, sql.ErrNoRows) {
			e = httpx.ReleaseConflict("分组不存在或修订已变化")
		}
	case "model.create":
		if e = inventoryFields(c.Fields); e != nil {
			break
		}
		if c.Fields == nil {
			c.Fields = []catalog.InvField{}
		}
		b, _ := json.Marshal(c.Fields)
		_, e = tx.ExecContext(ctx, "INSERT INTO cmdb_inventory_models VALUES($1,$2,$3,$4)", p, id, c.Name, string(b))
	case "asset.create", "asset.update":
		var fields []byte
		e = tx.QueryRowContext(ctx, "SELECT fields FROM cmdb_inventory_models WHERE project_id=$1 AND id=$2", p, c.Model).Scan(&fields)
		if e != nil {
			break
		}
		var f []catalog.InvField
		if e = json.Unmarshal(fields, &f); e != nil {
			break
		}
		if e = inventoryValues(f, c.Attrs); e != nil {
			break
		}
		if !release.ValidReleaseEnvironment(c.Environment) || !release.ValidReleaseText(c.Key, 160) {
			e = httpx.ChangeBad("环境或外部资产标识无效")
			break
		}
		if c.Node != "" {
			var b bool
			e = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM node_agents WHERE project_id=$1 AND id=$2 AND environment=$3 AND disabled_at IS NULL)", p, c.Node, c.Environment).Scan(&b)
			if e != nil {
				break
			}
			if !b {
				e = httpx.ChangeBad("节点必须属于相同环境和环境且已启用")
				break
			}
		}
		if c.Attrs == nil {
			c.Attrs = map[string]any{}
		}
		b, _ := json.Marshal(c.Attrs)
		if c.Action == "asset.create" {
			_, e = tx.ExecContext(ctx, `INSERT INTO cmdb_inventory_assets(project_id,id,model_id,name,external_key,environment,business_group,resource_group,node_id,attrs) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,NULLIF($9,''),$10)`, p, id, c.Model, c.Name, c.Key, c.Environment, c.Business, c.Resource, c.Node, string(b))
		} else {
			id = c.ID
			e = tx.QueryRowContext(ctx, `UPDATE cmdb_inventory_assets SET name=$4,business_group=$5,resource_group=$6,attrs=$7,revision=revision+1 WHERE project_id=$1 AND id=$2 AND revision=$3 AND retired_at IS NULL AND model_id=$8 AND external_key=$9 AND environment=$10 AND COALESCE(node_id,'')=$11 RETURNING revision`, p, id, c.Revision, c.Name, c.Business, c.Resource, string(b), c.Model, c.Key, c.Environment, c.Node).Scan(&rev)
			if errors.Is(e, sql.ErrNoRows) {
				e = httpx.ReleaseConflict("资产修订或不可变标识不匹配")
			}
		}
	case "asset.retire":
		id = c.ID
		var held bool
		e = tx.QueryRowContext(ctx, `SELECT
			EXISTS(SELECT 1 FROM approval_resource_requests WHERE project_id=$1 AND asset_id=$2 AND state IN('requested','assigned'))
			OR EXISTS(SELECT 1 FROM cmdb_inventory_assets a JOIN release_tasks t ON t.node_id=a.node_id WHERE a.project_id=$1 AND a.id=$2 AND t.status IN('queued','running'))
			OR EXISTS(SELECT 1 FROM cmdb_inventory_assets a JOIN node_service_operations l ON l.node_id=a.node_id WHERE a.project_id=$1 AND a.id=$2 AND l.status IN('queued','leased'))
			OR EXISTS(SELECT 1 FROM cmdb_inventory_assets a JOIN node_agent_installs i ON i.node_id=a.node_id WHERE a.project_id=$1 AND a.id=$2 AND i.status IN('queued','leased'))`, p, id).Scan(&held)
		if e != nil {
			break
		}
		if !held {
			e = store.WithEnvironmentTablesIfScoped(ctx, tx, p, func() error {
				basicTable := "ops_basic_targets"
				if !catalog.TableExistsIn(ctx, tx, basicTable) {
					return nil
				}
				return tx.QueryRowContext(ctx, `SELECT EXISTS(
					SELECT 1 FROM cmdb_inventory_assets a JOIN `+basicTable+` t ON t.node_id=a.node_id
					WHERE a.project_id=$1 AND a.id=$2 AND t.status IN('queued','running')
				)`, p, id).Scan(&held)
			})
			if e != nil {
				break
			}
		}
		if held {
			e = httpx.ReleaseConflict("资产仍有关联申请、分配或发布任务")
			break
		}
		e = tx.QueryRowContext(ctx, "UPDATE cmdb_inventory_assets SET retired_at=now(),revision=revision+1 WHERE project_id=$1 AND id=$2 AND revision=$3 AND retired_at IS NULL RETURNING revision", p, id, c.Revision).Scan(&rev)
		if errors.Is(e, sql.ErrNoRows) {
			e = httpx.ReleaseConflict("资产修订已变化或已退役")
			break
		}
		if e == nil {
			_, e = tx.ExecContext(ctx, `UPDATE node_agents SET retired_at=COALESCE(retired_at,now())
				WHERE project_id=$1 AND id=(SELECT node_id FROM cmdb_inventory_assets WHERE project_id=$1 AND id=$2 AND node_id IS NOT NULL)`, p, id)
		}
	case "request.create":
		var exists bool
		e = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM cmdb_inventory_assets WHERE project_id=$1 AND id=$2 AND retired_at IS NULL)", p, c.Asset).Scan(&exists)
		if e != nil {
			break
		}
		if !exists {
			e = httpx.ChangeBad("资产不可申请")
			break
		}
		// 任务书 Z4 第 5.2 条：去掉申请—批准，直接登记为使用中（assigned）。
		_, e = tx.ExecContext(ctx, `INSERT INTO approval_resource_requests(project_id,id,asset_id,requester,purpose,state,actor,reason) VALUES($1,$2,$3,$4,$5,'assigned',$4,$5)`, p, id, c.Asset, a.ID, c.Reason)
	default:
		id = c.ID
		var old, requester string
		var revision int
		e = tx.QueryRowContext(ctx, "SELECT state,requester,revision FROM approval_resource_requests WHERE project_id=$1 AND id=$2 FOR UPDATE", p, id).Scan(&old, &requester, &revision)
		if e != nil {
			break
		}
		if revision != c.Revision {
			e = httpx.ReleaseConflict("表单已过期")
			break
		}
		next := ""
		switch c.Action {
		case "request.assign", "request.reject":
			if old == "requested" {
				next = "assigned"
				if c.Action == "request.reject" {
					next = "rejected"
				}
			}
		case "request.withdraw", "request.return":
			if old == "requested" && c.Action == "request.withdraw" {
				if a.ID != requester && a.Role != "admin" {
					e = &httpx.ReleaseError{Status: 403, Message: "仅申请人或管理员可以撤回申请"}
					break
				}
				next = "withdrawn"
			}
			if old == "assigned" && c.Action == "request.return" {
				next = "returned"
			}
		}
		if e != nil {
			break
		}
		if next == "" {
			e = httpx.ReleaseConflict("资源申请状态不允许此操作")
			break
		}
		e = tx.QueryRowContext(ctx, "UPDATE approval_resource_requests SET state=$3,actor=$4,reason=$5,revision=revision+1,updated_at=now() WHERE project_id=$1 AND id=$2 RETURNING revision", p, id, next, a.ID, c.Reason).Scan(&rev)
	}
	if e == nil {
		_, e = tx.ExecContext(ctx, "INSERT INTO cmdb_command_keys VALUES($1,$2,$3,$4,$5)", p, a.ID, key, fp, id)
	}
	if e == nil {
		e = audit.RecordEnv(ctx, tx, audit.Event{
			ProjectID:    p,
			ActorID:      a.ID,
			ActorName:    a.Name,
			Action:       c.Action,
			ResourceType: audit.InferResourceType(c.Action),
			ResourceID:   id,
			Outcome:      "success",
			Detail:       map[string]any{"reason": c.Reason, "revision": rev},
		})
	}
	if e == nil {
		e = tx.Commit()
	}
	if e != nil {
		catalog.InventoryError(w, e)
		return
	}
	httpx.WriteJSON(w, 200, map[string]any{"id": id, "revision": rev})
}

type opsItem struct {
	Kind  string    `json:"kind"`
	ID    string    `json:"id"`
	Name  string    `json:"name"`
	State string    `json:"state"`
	At    time.Time `json:"at"`
}

func (s *NativeService) operationsRead(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	ctx := r.Context()
	rows, e := s.DB.QueryContext(ctx, `
SELECT 'node',id,name,'stale',last_seen FROM node_agents WHERE project_id=$1 AND disabled_at IS NULL AND last_seen<now()-interval '2 minutes'
UNION ALL SELECT 'release',id,name,status,updated_at FROM release_records WHERE project_id=$1 AND status='failed' AND updated_at>=now()-interval '7 days'
UNION ALL SELECT 'task',t.id,n.name,'uncertain',t.updated_at FROM release_tasks t JOIN release_records r ON r.id=t.release_id JOIN node_agents n ON n.id=t.node_id WHERE r.project_id=$1 AND t.result_uncertain
UNION ALL SELECT 'change',id,spec->>'name',state,updated_at FROM release_change_plans WHERE project_id=$1 AND state IN('failed','review','paused') ORDER BY 5 DESC LIMIT 300`, r.PathValue("project"))
	if e != nil {
		catalog.InventoryError(w, e)
		return
	}
	defer rows.Close()
	out := []opsItem{}
	for rows.Next() {
		var i opsItem
		if e = rows.Scan(&i.Kind, &i.ID, &i.Name, &i.State, &i.At); e != nil {
			catalog.InventoryError(w, e)
			return
		}
		out = append(out, i)
	}
	if e = rows.Err(); e != nil {
		catalog.InventoryError(w, e)
		return
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].At.Equal(out[j].At) {
			return out[i].ID < out[j].ID
		}
		return out[i].At.After(out[j].At)
	})
	httpx.WriteJSON(w, 200, map[string]any{"observedAt": time.Now().UTC(), "items": out})
}
