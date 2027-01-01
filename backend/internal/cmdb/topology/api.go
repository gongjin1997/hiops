// Package topology 管理业务拓扑：业务、集群、模块组成的树，主机挂在树上。
package topology

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/lib/pq"

	"hiops/internal/envapi"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/store"
)

// API 提供业务拓扑接口。
type API struct{ envapi.API }

var resource = envapi.NamedResource{Table: "cmdb_topology_nodes", Action: "cmdb.topology_node", Missing: missing}

const missing = "业务节点不存在"

// CMDBTopologyNode 是一个业务节点。
type CMDBTopologyNode struct {
	ID string `json:"id" label:"编号"`
	CMDBTopologyNodeInput
	UpdatedBy string    `json:"updatedBy" label:"更新人编号"`
	UpdatedAt time.Time `json:"updatedAt" label:"更新时间"`
}

type CMDBTopologyNodeList struct {
	Items []CMDBTopologyNode `json:"items" label:"全部节点" required:"true"`
}

// CMDBTopologyNodeInput 是节点能改的内容，修改时整条替换。
type CMDBTopologyNodeInput struct {
	ParentID    string `json:"parentId" label:"上级编号" desc:"空字符串是最上层。不能放到自己或自己的下级里。"`
	Level       string `json:"level" label:"层级" required:"true" enum:"business,cluster,module"`
	Name        string `json:"name" label:"名称" required:"true" minLength:"1" maxLength:"64" desc:"同一个上级下不能重复。"`
	Description string `json:"description" label:"说明" maxLength:"500"`
}

// CMDBTopologyNodeUpdate 要求提交编辑时看到的版本，覆盖名称之外的上级、层级和说明变化。
type CMDBTopologyNodeUpdate struct {
	CMDBTopologyNodeInput
	ExpectedUpdatedAt time.Time `json:"expectedUpdatedAt" label:"打开时的更新时间" required:"true"`
}

func init() {
	c := envapi.NewContract("cmdb_topology", CMDBTopologyNode{}, CMDBTopologyNodeList{}, CMDBTopologyNodeInput{}, CMDBTopologyNodeUpdate{})
	c.Register()
}

// Register 注册业务拓扑接口。
func (a API) Register(m *http.ServeMux) {
	const base = "/cmdb/topology"
	read, write := perm.PermCMDBAssetRead, perm.PermCMDBAssetWrite
	a.Handle(m, http.MethodGet, base, read, "查询业务拓扑的全部节点", a.list, nil, CMDBTopologyNodeList{})
	a.Handle(m, http.MethodPost, base, write, "新建业务节点", a.save, CMDBTopologyNodeInput{}, CMDBTopologyNode{})
	a.Handle(m, http.MethodPut, base+"/{id}", write, "修改业务节点的名称、上级、层级和说明", a.save, CMDBTopologyNodeUpdate{}, CMDBTopologyNode{})
	a.Handle(m, http.MethodDelete, base+"/{id}", write, "删除业务节点（还有下级、主机、区域规则或动态分组用着时不能删）",
		a.DeleteNamed(resource, checkDelete), nil, nil)
}

const columns = `id,coalesce(parent_id,''),level,name,description,updated_by,updated_at`

func (n *CMDBTopologyNode) scan(row interface{ Scan(...any) error }) error {
	return row.Scan(&n.ID, &n.ParentID, &n.Level, &n.Name, &n.Description, &n.UpdatedBy, &n.UpdatedAt)
}

func (a API) list(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Read(w, r)
	if !ok {
		return
	}
	items, err := store.Rows(r.Context(), scope.DB, func(row *sql.Rows, n *CMDBTopologyNode) error { return n.scan(row) },
		`SELECT `+columns+` FROM cmdb_topology_nodes WHERE environment_id=$1 ORDER BY name,id`, scope.Env)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, CMDBTopologyNodeList{Items: items})
}

func (a API) save(w http.ResponseWriter, r *http.Request) {
	var in CMDBTopologyNodeUpdate
	var body any = &in
	if r.Method == http.MethodPost {
		body = &in.CMDBTopologyNodeInput
	}
	var node CMDBTopologyNode
	a.SaveNamed(w, r, resource, body, &node, func(ctx context.Context, tx *sql.Tx, scope envapi.RecordEdit) error {
		if err := in.check(); err != nil {
			return err
		}
		if err := in.checkParent(ctx, tx, scope.Env, scope.ID); err != nil {
			return err
		}
		if !scope.Creating {
			var current time.Time
			if err := tx.QueryRowContext(ctx, `SELECT updated_at FROM cmdb_topology_nodes WHERE environment_id=$1 AND id=$2 FOR UPDATE`, scope.Env, scope.ID).Scan(&current); err != nil {
				return err
			}
			if in.ExpectedUpdatedAt.IsZero() {
				return httpx.OneField("expectedUpdatedAt", "请提交打开业务节点时的更新时间")
			}
			if !current.Equal(in.ExpectedUpdatedAt) {
				return httpx.ReleaseConflict("业务节点已被修改，请刷新后重新编辑")
			}
		}
		statement := `UPDATE cmdb_topology_nodes SET parent_id=nullif($3,''),level=$4,name=$5,description=$6,
 updated_by=$7,updated_at=greatest(clock_timestamp(),updated_at+interval '1 microsecond') WHERE environment_id=$1 AND id=$2 RETURNING ` + columns
		if scope.Creating {
			statement = `INSERT INTO cmdb_topology_nodes(environment_id,id,parent_id,level,name,description,updated_by)
 VALUES($1,$2,nullif($3,''),$4,$5,$6,$7) RETURNING ` + columns
		}
		err := node.scan(tx.QueryRowContext(ctx, statement, scope.Env, scope.ID, in.ParentID, in.Level, in.Name, in.Description, scope.Actor.ID))
		var p *pq.Error
		if errors.As(err, &p) && p.Constraint == "cmdb_topology_nodes_name" {
			return httpx.OneField("name", "同一个上级下已有这个名称")
		}
		if err != nil {
			return err
		}
		return scope.Audit(ctx, tx, scope.Action, scope.ID, map[string]any{"name": node.Name})
	})
}

func (in *CMDBTopologyNodeInput) check() error {
	var fields httpx.FieldErrors
	in.ParentID = strings.TrimSpace(in.ParentID)
	in.Name = fields.Name("name", "名称", in.Name, 64)
	in.Description = fields.Note("description", "说明", in.Description, 500)
	if !slices.Contains([]string{"business", "cluster", "module"}, in.Level) {
		fields.Add("level", "请选择层级")
	}
	return fields.Err()
}

// checkParent 检查上级存在，并且不是自己或自己的下级。
func (in *CMDBTopologyNodeInput) checkParent(ctx context.Context, tx *sql.Tx, env, id string) error {
	if in.ParentID == "" {
		return nil
	}
	// 移动节点要排队：两个人同时把 A 放到 B 下、B 放到 A 下，各看各的都没有错。
	if err := store.LockCatalog(ctx, tx, env, "topology"); err != nil {
		return err
	}
	tree, err := Load(ctx, tx, env)
	if err != nil {
		return err
	}
	if _, ok := tree[in.ParentID]; !ok {
		return httpx.OneField("parentId", "上级节点不存在，请刷新后重新选择")
	}
	if slices.ContainsFunc(tree.Path(in.ParentID), func(n Node) bool { return n.ID == id }) {
		return httpx.OneField("parentId", "不能放到自己或自己的下级里")
	}
	return nil
}

func checkDelete(ctx context.Context, tx *sql.Tx, env, id string, _ map[string]any) error {
	// 先锁住再数：主机和规则引用它要等这把锁，数完以后不会再有新的引用。
	var name string
	if err := tx.QueryRowContext(ctx, `SELECT name FROM cmdb_topology_nodes WHERE environment_id=$1 AND id=$2 FOR UPDATE`, env, id).Scan(&name); err != nil {
		return err
	}
	var children, hosts, rules, groups int
	if err := tx.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM cmdb_topology_nodes WHERE environment_id=$1 AND parent_id=$2),
 (SELECT count(*) FROM cmdb_hosts WHERE environment_id=$1 AND topology_node_id=$2 AND deleted_at IS NULL),
 (SELECT count(*) FROM cmdb_region_rules WHERE environment_id=$1 AND topology_node_id=$2),
 (SELECT count(*) FROM cmdb_dynamic_groups WHERE environment_id=$1 AND conditions @> jsonb_build_array(jsonb_build_object('field','topologyNode','value',$2::text)))`, env, id).
		Scan(&children, &hosts, &rules, &groups); err != nil {
		return err
	}
	if err := envapi.InUse("topology", name, envapi.Use{N: children, Text: "%d 个下级"}, envapi.Use{N: hosts, Text: "%d 台主机"},
		envapi.Use{N: rules, Text: "%d 条区域规则"}, envapi.Use{N: groups, Text: "%d 个动态分组"}); err != nil {
		return err
	}
	return nil
}
