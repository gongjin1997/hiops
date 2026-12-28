package masterdata

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/lib/pq"

	"hiops/internal/envapi"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/store"
)

type API struct{ envapi.API }

const missing = "基础数据不存在"

// MasterDataItem 是一个节点和它被谁用着。
type MasterDataItem struct {
	ID          string    `json:"id" label:"编号"`
	ParentID    string    `json:"parentId" label:"上级编号" desc:"企业没有上级，返回空字符串。"`
	Level       string    `json:"level" label:"层级" enum:"enterprise,region,security_domain"`
	Name        string    `json:"name" label:"名称"`
	Code        string    `json:"code" label:"编码"`
	Description string    `json:"description" label:"说明"`
	HostCount   int       `json:"hostCount" label:"主机数" desc:"归在这里的主机"`
	RuleCount   int       `json:"ruleCount" label:"区域规则数" desc:"把主机归到这里的区域规则"`
	GroupCount  int       `json:"groupCount" label:"动态分组数" desc:"条件里用到它的动态分组"`
	UpdatedBy   string    `json:"updatedBy" label:"更新人编号"`
	UpdatedAt   time.Time `json:"updatedAt" label:"更新时间"`
}

type MasterDataList struct {
	Items []MasterDataItem `json:"items" label:"全部节点" required:"true"`
}

// MasterDataInput 是能改的内容。层级由上级决定，上级定下后不能换。
type MasterDataInput struct {
	Name        string `json:"name" label:"名称" required:"true" minLength:"1" maxLength:"64" desc:"同一个上级下不能重复。"`
	Code        string `json:"code" label:"编码" maxLength:"64" desc:"对接外部系统用，可以不填，同一个上级下不能重复。"`
	Description string `json:"description" label:"说明" maxLength:"500"`
}

type MasterDataCreateRequest struct {
	ParentID string `json:"parentId" label:"上级编号" desc:"不填是企业；填企业是区域，填区域是安全域。"`
	MasterDataInput
}

func (a API) Register(m *http.ServeMux) {
	const base = "/master-data"
	a.Handle(m, http.MethodGet, base, perm.PermConfigItemRead, "查询基础数据（企业、区域、安全域）", a.list, nil, MasterDataList{})
	a.Handle(m, http.MethodPost, base, perm.PermConfigMasterdataWrite, "新建基础数据", a.create, MasterDataCreateRequest{}, MasterDataItem{})
	a.Handle(m, http.MethodPut, base+"/{id}", perm.PermConfigMasterdataWrite, "修改基础数据", a.update, MasterDataInput{}, MasterDataItem{})
	a.Handle(m, http.MethodDelete, base+"/{id}", perm.PermConfigMasterdataWrite, "删除基础数据", a.remove, nil, nil)
}

// used 数出每个节点被多少台主机、多少条区域规则和多少个动态分组用着。
const used = `WITH hosts AS (
 SELECT ref,count(*) AS n FROM cmdb_hosts h CROSS JOIN LATERAL (VALUES (h.region_id),(h.zone_id)) v(ref)
 WHERE h.deleted_at IS NULL GROUP BY ref
), rules AS (
 SELECT ref,count(*) AS n FROM cmdb_region_rules r CROSS JOIN LATERAL (VALUES (r.region_id),(r.zone_id)) v(ref) GROUP BY ref
), groups AS (
 SELECT c->>'value' AS ref,count(DISTINCT g.id) AS n FROM cmdb_dynamic_groups g CROSS JOIN LATERAL jsonb_array_elements(g.conditions) c
 WHERE c->>'field' IN ('region','securityZone') GROUP BY 1
) SELECT m.id,coalesce(m.parent_id,''),m.level,m.name,m.code,m.description,
 CASE WHEN m.level='enterprise' THEN (SELECT count(*) FROM cmdb_hosts h JOIN config_master_data r ON r.id=h.region_id WHERE h.deleted_at IS NULL AND r.parent_id=m.id) ELSE coalesce(hosts.n,0) END,
 coalesce(rules.n,0),coalesce(groups.n,0),m.updated_by,m.updated_at
 FROM config_master_data m LEFT JOIN hosts ON hosts.ref=m.id LEFT JOIN rules ON rules.ref=m.id LEFT JOIN groups ON groups.ref=m.id`

func (n *MasterDataItem) scan(row interface{ Scan(...any) error }) error {
	return row.Scan(&n.ID, &n.ParentID, &n.Level, &n.Name, &n.Code, &n.Description, &n.HostCount, &n.RuleCount, &n.GroupCount, &n.UpdatedBy, &n.UpdatedAt)
}

func (a API) list(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Read(w, r)
	if !ok {
		return
	}
	items, err := store.Rows(r.Context(), scope.DB, func(row *sql.Rows, item *MasterDataItem) error { return item.scan(row) }, used+` ORDER BY m.name,m.id`)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, MasterDataList{Items: items})
}

func (in *MasterDataInput) check() error {
	var fields httpx.FieldErrors
	in.Name = fields.Name("name", "名称", in.Name, 64)
	in.Code = fields.Line("code", "编码", in.Code, 64)
	in.Description = fields.Note("description", "说明", in.Description, 500)
	return fields.Err()
}

// taken 把重名、重编码标到对应的输入框。
func taken(err error) error {
	var p *pq.Error
	if !errors.As(err, &p) {
		return err
	}
	switch p.Constraint {
	case "config_master_data_name":
		return httpx.OneField("name", "同一个上级下已有这个名称")
	case "config_master_data_code":
		return httpx.OneField("code", "同一个上级下已有这个编码")
	}
	return err
}

func (a API) create(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Edit(w, r)
	if !ok {
		return
	}
	var in MasterDataCreateRequest
	if !httpx.DecodeLimit(w, r, &in, envapi.MaxBodyBytes) {
		return
	}
	item := MasterDataItem{ID: store.UID()}
	if scope.Write(w, r, missing, func(tx *sql.Tx) error {
		if err := in.check(); err != nil {
			return err
		}
		level, err := levelUnder(r.Context(), tx, strings.TrimSpace(in.ParentID))
		if err != nil {
			return err
		}
		if _, err = tx.ExecContext(r.Context(), `INSERT INTO config_master_data(id,parent_id,level,name,code,description,updated_by) VALUES($1,nullif($2,''),$3,$4,$5,$6,$7)`,
			item.ID, strings.TrimSpace(in.ParentID), level, in.Name, in.Code, in.Description, scope.Actor.ID); err != nil {
			return taken(err)
		}
		return saved(r.Context(), tx, scope, &item, "cmdb.master_data.create")
	}) {
		httpx.WriteJSON(w, http.StatusCreated, item)
	}
}

// levelUnder 是挂在 parent 下面的节点属于哪一级。上级加锁，写完之前不会被删。
func levelUnder(ctx context.Context, tx *sql.Tx, parent string) (string, error) {
	if parent == "" {
		return Enterprise, nil
	}
	var level string
	err := tx.QueryRowContext(ctx, `SELECT level FROM config_master_data WHERE id=$1 FOR SHARE`, parent).Scan(&level)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "", httpx.OneField("parentId", "上级不存在，请刷新后重新选择")
	case err != nil:
		return "", err
	case level == Enterprise:
		return Region, nil
	case level == Region:
		return Zone, nil
	}
	return "", httpx.OneField("parentId", "安全域下面不能再建")
}

func (a API) update(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Edit(w, r)
	if !ok {
		return
	}
	var in MasterDataInput
	if !httpx.DecodeLimit(w, r, &in, envapi.MaxBodyBytes) {
		return
	}
	item := MasterDataItem{ID: r.PathValue("id")}
	if scope.Write(w, r, missing, func(tx *sql.Tx) error {
		if err := in.check(); err != nil {
			return err
		}
		if _, err := tx.ExecContext(r.Context(), `UPDATE config_master_data SET name=$2,code=$3,description=$4,updated_by=$5,updated_at=now() WHERE id=$1`,
			item.ID, in.Name, in.Code, in.Description, scope.Actor.ID); err != nil {
			return taken(err)
		}
		return saved(r.Context(), tx, scope, &item, "cmdb.master_data.update")
	}) {
		httpx.WriteJSON(w, http.StatusOK, item)
	}
}

// saved 读回刚写的节点并记审计。节点不存在时返回 sql.ErrNoRows。
func saved(ctx context.Context, tx *sql.Tx, scope envapi.Scope, item *MasterDataItem, action string) error {
	if err := item.scan(tx.QueryRowContext(ctx, used+` WHERE m.id=$1`, item.ID)); err != nil {
		return err
	}
	return scope.Audit(ctx, tx, action, item.ID, map[string]any{"name": item.Name, "level": item.Level})
}

func (a API) remove(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Edit(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	item := MasterDataItem{ID: r.PathValue("id")}
	if scope.Write(w, r, missing, func(tx *sql.Tx) error {
		// 先锁住再数：主机和规则引用它要等这把锁，数完以后不会再有新的引用。
		var id string
		if err := tx.QueryRowContext(ctx, `SELECT id FROM config_master_data WHERE id=$1 FOR UPDATE`, item.ID).Scan(&id); err != nil {
			return err
		}
		if err := item.scan(tx.QueryRowContext(ctx, used+` WHERE m.id=$1`, item.ID)); err != nil {
			return err
		}
		var children int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM config_master_data WHERE parent_id=$1`, item.ID).Scan(&children); err != nil {
			return err
		}
		if err := envapi.InUse("master_data", item.Name, envapi.Use{N: children, Text: "%d 个下级"}, envapi.Use{N: item.HostCount, Text: "%d 台主机"},
			envapi.Use{N: item.RuleCount, Text: "%d 条区域规则"}, envapi.Use{N: item.GroupCount, Text: "%d 个动态分组"}); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM config_master_data WHERE id=$1`, item.ID); err != nil {
			return err
		}
		return scope.Audit(ctx, tx, "cmdb.master_data.delete", item.ID, map[string]any{"name": item.Name, "level": item.Level})
	}) {
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": item.ID})
	}
}
