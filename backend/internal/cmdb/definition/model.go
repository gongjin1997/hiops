package definition

import (
	"context"
	"database/sql"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"

	"hiops/internal/cmdb/catalog"
	"hiops/internal/cmdb/host"
	"hiops/internal/cmdb/topology"
	"hiops/internal/httpx"
	"hiops/internal/openapi"
)

// CMDBModelRequest 描述一个自定义资产模型。
type CMDBModelRequest struct {
	Code        string `json:"code" label:"模型编码" desc:"环境内唯一，不能和内置模型相同，不含空字符" required:"true" minLength:"1" pattern:"\\S"`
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
	Items []CMDBModelItem `json:"items" label:"资产模型"`
	Total int             `json:"total" label:"总数"`
}

// builtin 是系统自己维护的一类资产。
type builtin struct {
	name, group, description string
	fields                   []CMDBModelField
	relations                []CMDBModelRelation
	count                    func(tally) int
}

// tally 是数内置模型有多少实例要用的东西。
type tally struct {
	hosts, processes int
	nodes            topology.Directory
	master           catalog.MasterData
}

// 名称、分组、字段和关系由同一份内置定义维护。
var builtins = map[string]builtin{
	"m_host": {
		name: "主机", group: "主机管理",
		description: "登记在主机台账里的服务器。",
		fields: fieldsOf(host.HostAssetView{}, "hostName", "address", "lifecycleStatus", "channelType", "regionName", "securityZoneName",
			"topologyNodeName", "description", "labels", "osInfo", "arch", "cpu", "memoryBytes", "diskBytes"),
		relations: []CMDBModelRelation{{"m_region", "所在区域"}, {"m_security_area", "所在安全域"}, {"m_module", "挂在业务拓扑上，业务、集群和模块都可以"}, {"m_process", "运行进程"}},
		count:     func(t tally) int { return t.hosts },
	},
	"m_process": {
		name: "进程", group: "业务拓扑",
		description: "登记的进程，写明应该跑在哪些主机上。",
		fields:      fieldsOf(CMDBProcessResult{}, "name", "processName", "port", "workDir", "hosts"),
		relations:   []CMDBModelRelation{{"m_host", "运行在主机上"}},
		count:       func(t tally) int { return t.processes },
	},
	"m_biz":    layer("业务", "组织架构", "business", "业务拓扑的最上层。", CMDBModelRelation{"m_set", "包含集群"}),
	"m_set":    layer("集群", "业务拓扑", "cluster", "业务下面的一组模块。", CMDBModelRelation{"m_biz", "属于业务"}, CMDBModelRelation{"m_module", "包含模块"}),
	"m_module": layer("模块", "业务拓扑", "module", "业务拓扑的最下层。", CMDBModelRelation{"m_set", "属于集群"}),
	"m_tenant": place("企业", catalog.LevelTenant, "基础数据里的企业。", CMDBModelRelation{"m_region", "包含区域"}),
	"m_region": place("区域", catalog.LevelRegion, "基础数据里的区域，主机按它归类。", CMDBModelRelation{"m_tenant", "属于企业"}, CMDBModelRelation{"m_security_area", "包含安全域"}),
	"m_security_area": place("安全域", catalog.LevelZone, "基础数据里的安全域，主机按它归类。", CMDBModelRelation{"m_region", "属于区域"},
		CMDBModelRelation{"m_host", "包含主机"}),
}

// SeedModels runs once, in the transaction that creates this environment's tables.
func SeedModels(ctx context.Context, tx *sql.Tx) error {
	scope := catalog.Scope{App: catalog.SystemApp, Actor: httpx.Actor{ID: "system"}}
	models := make([]CMDBModelResult, 0, len(builtins))
	for _, code := range builtinCodes {
		model := builtins[code]
		models = append(models, CMDBModelResult{
			CMDBModelRequest: CMDBModelRequest{Code: code, Name: model.name, GroupName: model.group, Description: model.description},
			Meta:             scope.Stamp(catalog.NewID(true)),
		})
	}
	raw, err := json.Marshal(models)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO cmdb_models(id,payload)
 SELECT m->>'id',m FROM jsonb_array_elements($1::jsonb) m`, raw)
	return err
}

func layer(name, group, level, description string, relations ...CMDBModelRelation) builtin {
	return builtin{
		name: name, group: group,
		description: description, relations: append(relations, CMDBModelRelation{"m_host", "挂着主机"}),
		fields: fieldsOf(topology.CMDBTopologyNodeRequest{}, "name", "parentId", "level", "description"),
		count:  func(t tally) int { return t.nodes.Count(level) },
	}
}

func place(name, level, description string, relations ...CMDBModelRelation) builtin {
	return builtin{
		name: name, group: "组织架构",
		description: description, relations: relations,
		fields: []CMDBModelField{{"sourceName", "名称", "显示名称"}, {"code", "编码", "对接外部系统用的编码"}, {"parentId", "上级", "上一级的编号"}},
		count: func(t tally) int {
			n := 0
			for _, node := range t.master {
				if node.Level == level {
					n++
				}
			}
			return n
		},
	}
}

// fieldsOf 从接口结构的字段说明里取，字段改了名称这里跟着变。
func fieldsOf(model any, keys ...string) []CMDBModelField {
	schemas := map[string]any{}
	openapi.ReflectSchema(model, schemas)
	out := make([]CMDBModelField, 0, len(keys))
	for _, schema := range schemas {
		properties, _ := schema.(map[string]any)["properties"].(map[string]any)
		if properties[keys[0]] == nil {
			continue
		}
		for _, key := range keys {
			property := properties[key].(map[string]any)
			text, _ := property["description"].(string)
			out = append(out, CMDBModelField{Key: key, Name: property["title"].(string), Description: text})
		}
	}
	return out
}

var (
	builtinCodes  = slices.Sorted(maps.Keys(builtins))
	editableModel = `payload->>'appid'=$1 AND payload->>'code' NOT IN ('` + strings.Join(builtinCodes, `','`) + `')`
	visibleModel  = `payload->>'appid' IN ('` + catalog.SystemApp + `',$1)`
)

func (a API) saveModel(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Edit(w, r)
	if !ok {
		return
	}
	body, ok := httpx.ReadJSONObject(w, r, catalog.MaxBodyBytes, false)
	if !ok {
		return
	}
	id, status := target(r, body)
	in := CMDBModelRequest{
		Code: body.Label("code", "模型编码", true), Name: body.Label("name", "模型名称", true),
		GroupName: body.Label("groupName", "模型分组", false), Description: body.Label("description", "模型说明", false),
	}
	if _, taken := builtins[in.Code]; taken {
		body.Reject("code", "模型编码和内置模型重复")
	}
	body.Only("code", "name", "groupName", "description")
	if !body.OK(w) {
		return
	}
	result := CMDBModelResult{CMDBModelRequest: in, Meta: scope.Stamp(id)}
	if scope.Write(w, r, modelKind.missing(), func(tx *sql.Tx) error {
		ctx := r.Context()
		if err := catalog.CatalogLock(ctx, tx, scope.App); err != nil {
			return err
		}
		var taken bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM cmdb_models WHERE payload->>'appid'=$1 AND id<>$2 AND payload->>'code'=$3)`, scope.App, id, in.Code).Scan(&taken); err != nil {
			return err
		}
		if taken {
			var fields httpx.FieldErrors
			fields.Add("code", "模型编码已存在")
			return &fields
		}
		return modelKind.save(ctx, tx, scope, id, status == http.StatusCreated, result, map[string]any{"code": in.Code, "name": in.Name})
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
	page, ok := httpx.ReadPageParams(w, r, httpx.MaxPageSize, httpx.MaxPageSize)
	if !ok {
		return
	}
	out, err := modelPage(r.Context(), scope, page.PageSize, page.Offset())
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func modelPage(ctx context.Context, scope catalog.Scope, size, offset int) (out CMDBModelList, err error) {
	docs, total, err := modelKind.rows(ctx, scope.DB, scope, visibleModel, size, offset)
	if err != nil {
		return out, err
	}
	counted, err := count(ctx, scope)
	if err != nil {
		return out, err
	}
	out = CMDBModelList{Items: make([]CMDBModelItem, len(docs)), Total: total}
	for i, doc := range docs {
		d := catalog.Doc(doc.payload)
		item := CMDBModelItem{
			CMDBModelResult: CMDBModelResult{
				CMDBModelRequest: CMDBModelRequest{
					Code: d.Str("code"), Name: d.Str("name"), GroupName: d.Str("groupName"), Description: d.Str("description"),
				},
				Meta: doc.meta(),
			},
			Fields: []CMDBModelField{}, Relations: []CMDBModelRelation{},
		}
		if known, ok := builtins[item.Code]; ok && item.AppID == catalog.SystemApp {
			instances := known.count(counted)
			item.Builtin, item.Fields, item.Relations, item.Instances = true, known.fields, known.relations, &instances
		}
		out.Items[i] = item
	}
	return out, nil
}

func count(ctx context.Context, scope catalog.Scope) (t tally, err error) {
	if err = scope.DB.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM cmdb_instances WHERE kind=$2 AND payload->>'appid'=$1),
 (SELECT count(*) FROM `+processes.table+` WHERE `+processes.where()+` AND `+catalog.Visible("payload", "$1")+`)`, scope.App, catalog.HostKind).Scan(&t.hosts, &t.processes); err != nil {
		return t, err
	}
	if t.nodes, err = topology.Load(ctx, scope.DB, scope.Env, scope.App); err != nil {
		return t, err
	}
	t.master, err = catalog.LoadMasterData(ctx, scope.DB, scope.App)
	return t, err
}
