package definition

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/lib/pq"

	"hiops/internal/cmdb/catalog"
	"hiops/internal/cmdb/host"
	"hiops/internal/cmdb/masterdata"
	"hiops/internal/cmdb/topology"
	"hiops/internal/envapi"
	"hiops/internal/httpx"
	"hiops/internal/openapi"
	"hiops/internal/store"
)

// CMDBModelRequest 描述一个自定义资产模型。
type CMDBModelRequest struct {
	Code        string `json:"code" label:"模型编码" desc:"环境内唯一，保存后不可更改。以英文字母开头，只允许英文字母、数字和下划线。" required:"true" minLength:"1" pattern:"^[A-Za-z][A-Za-z0-9_]*$"`
	Name        string `json:"name" label:"模型名称" desc:"显示名称，去首尾空白后不能为空，不含空字符" required:"true" minLength:"1" pattern:"\\S"`
	GroupName   string `json:"groupName" label:"模型分组" desc:"模型分组名称，没有时为空字符串"`
	Description string `json:"description" label:"模型说明" desc:"模型说明，没有时为空字符串"`
}

// CMDBModelResult 是保存后的资产模型。
type CMDBModelResult struct {
	CMDBModelRequest
	catalog.Meta
}

// CMDBModelItem 是列表里的一个资产模型。
type CMDBModelItem struct {
	CMDBModelResult
	Builtin   bool                `json:"builtin" label:"内置模型" desc:"内置模型由系统维护，不能改也不能删"`
	Fields    []CMDBModelField    `json:"fields" label:"字段" desc:"系统为这类资产记录的主要字段，自定义模型为空"`
	Relations []CMDBModelRelation `json:"relations" label:"关系" desc:"这类资产和别的资产怎么连，自定义模型为空"`
	Instances *int                `json:"instances" label:"实例数" desc:"当前环境这类资产有多少；自定义模型没有实例，为 null"`
}

// CMDBModelField 是模型的一个字段。
type CMDBModelField struct {
	Key         string `json:"key" label:"字段名" desc:"接口里的字段名"`
	Name        string `json:"name" label:"名称" desc:"字段的中文名称"`
	Description string `json:"description" label:"说明" desc:"字段的含义"`
}

// CMDBModelRelation 是模型的一条关系。
type CMDBModelRelation struct {
	Model string `json:"model" label:"对方模型" desc:"关系另一头的模型编码"`
	Name  string `json:"name" label:"关系" desc:"从本模型看过去的说法"`
}

// CMDBModelList 是一页资产模型。
type CMDBModelList struct {
	Items  []CMDBModelItem `json:"items" label:"资产模型"`
	Total  int             `json:"total" label:"总数"`
	Groups []string        `json:"groups" label:"可选分组" desc:"包含其他页的模型分组，按名称排序"`
}

// builtin 是系统自己维护的一类资产。
type builtin struct {
	name, group, description string
	fields                   []CMDBModelField
	relations                []CMDBModelRelation
	countSource              string
}

// 名称、分组、字段和关系由同一份内置定义维护。
var builtins = map[string]builtin{
	"m_host": {
		name: "主机", group: "主机管理",
		description: "登记在主机台账里的服务器。",
		fields: fieldsOf(host.HostAssetView{}, "hostName", "address", "lifecycleStatus", "channelType", "regionName", "securityZoneName",
			"topologyNodeName", "description", "labels", "osInfo", "arch", "cpu", "memoryBytes", "diskBytes"),
		relations:   []CMDBModelRelation{{"m_region", "所在区域"}, {"m_security_area", "所在安全域"}, {"m_module", "挂在业务拓扑上，业务、集群和模块都可以"}, {"m_process", "运行进程"}},
		countSource: "host",
	},
	"m_process": {
		name: "进程", group: "业务拓扑",
		description: "登记的进程，写明应该跑在哪些主机上。",
		fields:      fieldsOf(CMDBProcessResult{}, "name", "processName", "port", "workDir", "hosts"),
		relations:   []CMDBModelRelation{{"m_host", "运行在主机上"}},
		countSource: "process",
	},
	"m_biz":    layer("业务", "组织架构", "business", "业务拓扑的最上层。", CMDBModelRelation{"m_set", "包含集群"}),
	"m_set":    layer("集群", "业务拓扑", "cluster", "业务下面的一组模块。", CMDBModelRelation{"m_biz", "属于业务"}, CMDBModelRelation{"m_module", "包含模块"}),
	"m_module": layer("模块", "业务拓扑", "module", "业务拓扑的最下层。", CMDBModelRelation{"m_set", "属于集群"}),
	"m_tenant": place("企业", masterdata.Enterprise, "基础数据里的企业。", CMDBModelRelation{"m_region", "包含区域"}),
	"m_region": place("区域", masterdata.Region, "基础数据里的区域，主机按它归类。", CMDBModelRelation{"m_tenant", "属于企业"}, CMDBModelRelation{"m_security_area", "包含安全域"}),
	"m_security_area": place("安全域", masterdata.Zone, "基础数据里的安全域，主机按它归类。", CMDBModelRelation{"m_region", "属于区域"},
		CMDBModelRelation{"m_host", "包含主机"}),
}

func layer(name, group, level, description string, relations ...CMDBModelRelation) builtin {
	return builtin{
		name: name, group: group,
		description: description, relations: append(relations, CMDBModelRelation{"m_host", "挂着主机"}),
		fields:      fieldsOf(topology.CMDBTopologyNodeRequest{}, "name", "parentId", "level", "description"),
		countSource: level,
	}
}

func place(name, level, description string, relations ...CMDBModelRelation) builtin {
	return builtin{
		name: name, group: "组织架构",
		description: description, relations: relations,
		fields:      []CMDBModelField{{"sourceName", "名称", "显示名称"}, {"code", "编码", "对接外部系统用的编码"}, {"parentId", "上级", "上一级的编号"}},
		countSource: level,
	}
}

// fieldsOf 从接口结构的字段说明里取，字段改了名称这里跟着变。
func fieldsOf(model any, keys ...string) []CMDBModelField {
	schemas := map[string]any{}
	root := openapi.ResolveSchemaRef(openapi.ReflectSchema(model, schemas), schemas)
	properties := root["properties"].(map[string]any)
	out := make([]CMDBModelField, 0, len(keys))
	for _, key := range keys {
		property := properties[key].(map[string]any)
		text, _ := property["description"].(string)
		out = append(out, CMDBModelField{Key: key, Name: property["title"].(string), Description: text})
	}
	return out
}

var (
	modelCode      = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*$`)
	builtinCodes   = slices.Sorted(maps.Keys(builtins))
	reservedModels = "('" + strings.Join(builtinCodes, "','") + "')"
	editableModel  = "app_id=$1 AND id NOT IN " + reservedModels + " AND code NOT IN " + reservedModels
)

func (a API) saveModel(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Edit(w, r)
	if !ok {
		return
	}
	body, ok := httpx.ReadJSONObject(w, r, envapi.MaxBodyBytes, false)
	if !ok {
		return
	}
	id, status := target(r, body)
	in := CMDBModelRequest{
		Code: body.Label("code", "模型编码", true), Name: body.Label("name", "模型名称", true),
		GroupName: body.Label("groupName", "模型分组", false), Description: body.Label("description", "模型说明", false),
	}
	if in.Code != "" && !modelCode.MatchString(in.Code) {
		body.Reject("code", "模型编码须以英文字母开头，只允许英文字母、数字和下划线")
	} else if _, taken := builtins[in.Code]; taken {
		body.Reject("code", "模型编码和内置模型重复")
	}
	body.Only("code", "name", "groupName", "description")
	if !body.OK(w) {
		return
	}
	result := CMDBModelResult{CMDBModelRequest: in, Meta: catalog.NewMeta(scope, id)}
	if scope.Write(w, r, modelKind.missing(), func(tx *sql.Tx) error {
		ctx := r.Context()
		// 由同一条唯一约束裁决并发保存，无需锁住主机和业务拓扑。
		args := []any{scope.App, id, in.Name, in.GroupName, in.Description, result.UpdatedBy, result.UpdatedAt}
		var err error
		var fields httpx.FieldErrors
		if status == http.StatusCreated {
			err = tx.QueryRowContext(ctx, `INSERT INTO cmdb_models(app_id,id,name,group_name,description,updated_by,updated_at,code)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8) ON CONFLICT (app_id,code) DO NOTHING RETURNING code`, append(args, in.Code)...).Scan(&result.Code)
			if errors.Is(err, sql.ErrNoRows) {
				fields.Add("code", "模型编码已存在")
				return &fields
			}
		} else {
			// 编码不参与更新。若请求与锁定的记录不符，整个事务回滚。
			err = tx.QueryRowContext(ctx, `UPDATE cmdb_models SET name=$3,group_name=$4,description=$5,updated_by=$6,updated_at=$7
 WHERE id=$2 AND `+modelKind.editable()+" RETURNING code", args...).Scan(&result.Code)
			if err == nil && result.Code != in.Code {
				fields.Add("code", "保存后不能修改模型编码")
				return &fields
			}
		}
		if err != nil {
			return err
		}
		return scope.Audit(ctx, tx, modelKind.action+".save", id, map[string]any{"code": in.Code, "name": in.Name})
	}) {
		httpx.WriteJSON(w, status, result)
	}
}

func (a API) deleteModel(w http.ResponseWriter, r *http.Request) { a.remove(w, r, modelKind) }

func (a API) listModels(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Read(w, r)
	if !ok {
		return
	}
	page, ok := httpx.ReadPageParams(w, r, httpx.DefaultPageSize, httpx.MaxPageSize)
	if !ok {
		return
	}
	if v := page.Filters["builtin"]; v != "" && v != "true" && v != "false" || strings.ContainsRune(page.Query+page.Filters["group"], 0) {
		httpx.FailCode(w, http.StatusBadRequest, httpx.ErrCodeBadRequest, "资产模型筛选条件无效", nil)
		return
	}
	out := CMDBModelList{Items: []CMDBModelItem{}}
	ctx := r.Context()
	err := store.ReadSnapshot(ctx, scope.DB, func(tx *sql.Tx) error {
		return out.fill(ctx, tx, scope.App, page)
	})
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

// 模型分组不随当前页或搜索词收窄。总数、当前页和实例数共用一次快照。
func (out *CMDBModelList) fill(ctx context.Context, tx *sql.Tx, app string, page httpx.PageParams) error {
	size, offset := page.PageSize, page.Offset()
	group, origin := page.Filters["group"], page.Filters["builtin"]
	if origin != "true" {
		if err := out.custom(ctx, tx, app, page); err != nil {
			return err
		}
	}
	var codes []string
	if origin != "false" {
		q := strings.ToLower(page.Query)
		for _, code := range builtinCodes {
			m := builtins[code]
			out.Groups = append(out.Groups, m.group)
			if (group == "" || group == m.group) && (strings.Contains(strings.ToLower(m.name), q) || strings.Contains(strings.ToLower(code), q)) {
				codes = append(codes, code)
			}
		}
	}
	slices.Sort(out.Groups)
	out.Groups = slices.Compact(out.Groups)
	first := max(0, offset-out.Total)
	out.Total += len(codes)
	if len(out.Items) == size || first >= len(codes) {
		return nil
	}
	codes = codes[first:min(len(codes), first+size-len(out.Items))]
	counted, err := modelCounts(ctx, tx, app, codes)
	if err != nil {
		return err
	}
	for _, code := range codes {
		m := builtins[code]
		n := counted[m.countSource]
		out.Items = append(out.Items, CMDBModelItem{
			CMDBModelResult: CMDBModelResult{
				CMDBModelRequest: CMDBModelRequest{Code: code, Name: m.name, GroupName: m.group, Description: m.description},
				Meta:             catalog.Meta{ID: code, AppID: catalog.SystemApp, UpdatedBy: "system"},
			},
			Builtin: true, Fields: m.fields, Relations: m.relations, Instances: &n,
		})
	}
	return nil
}

func (out *CMDBModelList) custom(ctx context.Context, tx *sql.Tx, app string, page httpx.PageParams) error {
	const match = `($2='' OR strpos(lower(name),lower($2))>0 OR strpos(lower(code),lower($2))>0)
 AND ($3='' OR group_name=$3)`
	from := " FROM cmdb_models WHERE " + modelKind.editable()
	group := page.Filters["group"]
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE `+match+`),
 coalesce(array_agg(DISTINCT group_name) FILTER (WHERE group_name<>''),'{}')`+from, app, page.Query, group).Scan(&out.Total, pq.Array(&out.Groups)); err != nil {
		return err
	}
	if page.Offset() >= out.Total {
		return nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,code,name,group_name,description,updated_by,updated_at`+from+" AND "+match+
		" ORDER BY seq DESC LIMIT $4 OFFSET $5", app, page.Query, group, page.PageSize, page.Offset())
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		item := CMDBModelItem{Fields: []CMDBModelField{}, Relations: []CMDBModelRelation{}}
		var updated time.Time
		if err := rows.Scan(&item.ID, &item.Code, &item.Name, &item.GroupName, &item.Description, &item.UpdatedBy, &updated); err != nil {
			return err
		}
		item.AppID = app
		item.UpdatedAt = updated.UTC().Format(time.RFC3339)
		out.Items = append(out.Items, item)
	}
	return rows.Err()
}

// 一次聚合当前页的实例数，不把全部业务拓扑和区域节点加载到内存。
func modelCounts(ctx context.Context, tx *sql.Tx, app string, codes []string) (map[string]int, error) {
	sources := make([]string, len(codes))
	for i, code := range codes {
		sources[i] = builtins[code].countSource
	}
	rows, err := tx.QueryContext(ctx, `SELECT 'host',count(*) FROM cmdb_instances
 WHERE kind=$2 AND payload->>'appid'=$1 AND 'host'=ANY($3::text[])
 UNION ALL SELECT 'process',count(*) FROM cmdb_processes WHERE `+localDefinition+` AND 'process'=ANY($3)
 UNION ALL SELECT level,count(*) FROM cmdb_topology_nodes
 WHERE app_id=$1 AND level IN ('business','cluster','module') AND level=ANY($3) GROUP BY level
 UNION ALL SELECT level,count(*) FROM config_master_data
 WHERE level=ANY($3) GROUP BY level`, app, catalog.HostKind, pq.Array(sources))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	counts := make(map[string]int, len(codes))
	for rows.Next() {
		var key string
		var n int
		if err := rows.Scan(&key, &n); err != nil {
			return nil, err
		}
		counts[key] = n
	}
	return counts, rows.Err()
}
