package definition

import (
	"database/sql"
	"net/http"

	"hiops/internal/cmdb/host"
	"hiops/internal/cmdb/masterdata"
	"hiops/internal/cmdb/topology"
	"hiops/internal/httpx"
	"hiops/internal/openapi"
	"hiops/internal/store"
)

// CMDBModel 是系统记录的一类资产。
type CMDBModel struct {
	Code        string              `json:"code" label:"编码"`
	Name        string              `json:"name" label:"名称"`
	Description string              `json:"description" label:"说明"`
	Fields      []CMDBModelField    `json:"fields" label:"主要字段" required:"true"`
	Relations   []CMDBModelRelation `json:"relations" label:"和别的资产的关系" required:"true"`
	Count       int                 `json:"count" label:"数量" desc:"当前环境有多少"`
}

type CMDBModelField struct {
	Key         string `json:"key" label:"字段名" desc:"接口里的字段名"`
	Name        string `json:"name" label:"名称"`
	Description string `json:"description" label:"说明"`
}

type CMDBModelRelation struct {
	Model string `json:"model" label:"对方的编码"`
	Name  string `json:"name" label:"关系" desc:"从这一类资产看过去的说法"`
}

type CMDBModelList struct {
	Items []CMDBModel `json:"items" label:"全部资产模型" required:"true"`
}

// models 按系统实际记录的写，数量在查询时填。
var models = []CMDBModel{
	{Code: "host", Name: "主机", Description: "登记在主机台账里的服务器。",
		Fields: fieldsOf(host.HostAssetView{}, "hostName", "address", "lifecycleStatus", "regionName", "securityZoneName", "topologyNodeName",
			"description", "labels", "osInfo", "arch", "cpu", "memoryBytes", "diskBytes"),
		Relations: []CMDBModelRelation{{"region", "所在区域"}, {"zone", "所在安全域"}, {"module", "挂在业务拓扑上，业务、集群和模块都可以"}, {"process", "运行进程"}}},
	{Code: "process", Name: "进程", Description: "登记的进程，写明应该跑在哪些主机上。",
		Fields:    fieldsOf(CMDBProcess{}, "name", "processName", "port", "workDir", "hosts"),
		Relations: []CMDBModelRelation{{"host", "运行在主机上"}}},
	{Code: "business", Name: "业务", Description: "业务拓扑的最上层。", Fields: nodeFields,
		Relations: []CMDBModelRelation{{"cluster", "包含集群"}, {"host", "挂着主机"}}},
	{Code: "cluster", Name: "集群", Description: "业务下面的一组模块。", Fields: nodeFields,
		Relations: []CMDBModelRelation{{"business", "属于业务"}, {"module", "包含模块"}, {"host", "挂着主机"}}},
	{Code: "module", Name: "模块", Description: "业务拓扑的最下层。", Fields: nodeFields,
		Relations: []CMDBModelRelation{{"cluster", "属于集群"}, {"host", "挂着主机"}}},
	{Code: "enterprise", Name: "企业", Description: "基础数据里的企业。", Fields: placeFields,
		Relations: []CMDBModelRelation{{"region", "包含区域"}}},
	{Code: "region", Name: "区域", Description: "基础数据里的区域，主机按它归类。", Fields: placeFields,
		Relations: []CMDBModelRelation{{"enterprise", "属于企业"}, {"zone", "包含安全域"}, {"host", "包含主机"}}},
	{Code: "zone", Name: "安全域", Description: "基础数据里的安全域，主机按它归类。", Fields: placeFields,
		Relations: []CMDBModelRelation{{"region", "属于区域"}, {"host", "包含主机"}}},
}

var (
	nodeFields  = fieldsOf(topology.CMDBTopologyNodeInput{}, "name", "parentId", "level", "description")
	placeFields = fieldsOf(masterdata.MasterDataCreateRequest{}, "name", "code", "parentId", "description")
)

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

const countModels = `SELECT 'host',count(*) FROM cmdb_hosts WHERE environment_id=$1 AND deleted_at IS NULL
 UNION ALL SELECT 'process',count(*) FROM cmdb_processes WHERE environment_id=$1
 UNION ALL SELECT level,count(*) FROM cmdb_topology_nodes WHERE environment_id=$1 GROUP BY level
 UNION ALL SELECT CASE level WHEN 'security_domain' THEN 'zone' ELSE level END,count(*) FROM config_master_data WHERE environment_id=$1 GROUP BY level`

func (a API) listModels(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Read(w, r)
	if !ok {
		return
	}
	counts := make(map[string]int, len(models))
	err := store.EachRow(r.Context(), scope.DB, func(row *sql.Rows) error {
		var code string
		var n int
		if err := row.Scan(&code, &n); err != nil {
			return err
		}
		counts[code] = n
		return nil
	}, countModels, scope.Env)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	out := CMDBModelList{Items: make([]CMDBModel, len(models))}
	for i, model := range models {
		model.Count = counts[model.Code]
		out.Items[i] = model
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}
