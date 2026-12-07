package legacycmdb

import (
	"net/http"
	"strings"
)

type auditRoute struct {
	class, method, description string
}

func cmdbLogRoute(r *http.Request) (auditRoute, bool) {
	route, found := cmdbLogRoutes[r.Method+" "+strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, Prefix), "/")]
	if !found && strings.HasPrefix(r.Pattern, Prefix+"/dynamicmenu/") {
		route, found = cmdbLogRoutes[r.Method+" "+strings.TrimSuffix(strings.TrimPrefix(r.Pattern, Prefix), "/{$}")]
	}
	return route, found
}

// The original aspect matches 62 verb-specific mappings with a JsonResult
// return in the controller and controller.authority packages. Local auditing
// also covers three dynamic menu mutations and the model table header change.
var cmdbLogRoutes = map[string]auditRoute{
	"DELETE /association":                 {"AssociationController", "delete", "删除关联类型"},
	"DELETE /authority/role":              {"authority.RoleController", "delete", "删除权限"},
	"DELETE /bizgroup":                    {"BizGroupController", "deleteGroup", ""},
	"DELETE /dynamicgroup":                {"DynamicGroupController", "delete", "删除动态分组"},
	"DELETE /dynamicmenu/del/{model}":     {"system.DynamicMenuController", "delete", ""},
	"DELETE /host":                        {"HostController", "delete", ""},
	"DELETE /log":                         {"LogController", "delete", ""},
	"DELETE /model":                       {"ModelController", "delete", "删除模型"},
	"DELETE /modelassociation":            {"ModelAssociationController", "delete", "删除模型关联"},
	"DELETE /modelcolumns":                {"ModelColumnsController", "delete", "删除模型关联"},
	"DELETE /modelgroup":                  {"ModelGroupController", "delete", "删除模型分组"},
	"DELETE /modelinstance":               {"ModelInstanceController", "delete", "删除模型实例"},
	"DELETE /process":                     {"ProcessController", "delete", "删除进程"},
	"DELETE /systemuser":                  {"SystemUserController", "delete", "删除用户"},
	"DELETE /systemuserhost":              {"SystemUserHostController", "delete", "删除用户主机关联"},
	"POST /association":                   {"AssociationController", "save", "新增关联类型"},
	"POST /authority/role":                {"authority.RoleController", "save", "新增权限"},
	"POST /bizgroup":                      {"BizGroupController", "save", ""},
	"POST /business/statistics/chartdata": {"BusinessStatisticsController", "chartData", "查询统计图表数据"},
	"POST /businessmodel/add":             {"BusinessModelController", "add", "新增业务模型"},
	"POST /dynamicgroup":                  {"DynamicGroupController", "save", "新增动态分组"},
	"POST /dynamicgroup/preview":          {"DynamicGroupController", "preview", "动态分组预览"},
	"POST /dynamicmenu/save/{model}":      {"system.DynamicMenuController", "save", ""},
	"POST /host":                          {"HostController", "save", ""},
	"POST /host/batchDelete":              {"HostController", "batchDelete", ""},
	"POST /host/batchUpdate":              {"HostController", "batchUpdate", ""},
	"POST /host/deleteByIpAndHostname":    {"HostController", "deleteByIpAndHostName", ""},
	"POST /host/list":                     {"HostController", "listHost", ""},
	"POST /host/report":                   {"HostController", "hostReport", ""},
	"POST /host/rescan":                   {"HostController", "rescan", ""},
	"POST /host/serviceBind":              {"HostController", "serviceBind", ""},
	"POST /migrationhost/push":            {"MigrationHostController", "pushHost", ""},
	"POST /migrationhost/receive":         {"MigrationHostController", "receive", ""},
	"POST /migrationhost/regionSync":      {"MigrationHostController", "regionSync", ""},
	"POST /model":                         {"ModelController", "save", "新增模型"},
	"POST /modelassociation":              {"ModelAssociationController", "save", "新增模型关联"},
	"POST /modelcolumns":                  {"ModelColumnsController", "save", "新增模型字段"},
	"POST /modelcolumns/update/order":     {"ModelColumnsController", "updateOrder", "批量修改字段排序"},
	"POST /modelgroup":                    {"ModelGroupController", "save", "新增模型分组"},
	"POST /modelinstance":                 {"ModelInstanceController", "save", "新增模型实例"},
	"POST /modelinstance/receiveMainData": {"ModelInstanceController", "receiveMainData", "接收基础主数据推送"},
	"POST /modeltableshow/apply":          {"model.ModelTableShowController", "apply", "主机表头字段修改"},
	"POST /process":                       {"ProcessController", "save", "新增进程"},
	"POST /process/bind":                  {"ProcessController", "bind", "进程绑定"},
	"POST /process/businessScan":          {"ProcessController", "businessScan", "业务进程扫描"},
	"POST /process/find":                  {"ProcessController", "find", "查询进程"},
	"POST /process/unbind":                {"ProcessController", "unbind", "进程解绑"},
	"POST /systemuser":                    {"SystemUserController", "save", "新增用户"},
	"POST /systemuserhost":                {"SystemUserHostController", "save", "新增用户主机关联"},
	"POST /transferhost":                  {"TransferHostController", "transfer", "转移主机"},
	"PUT /association":                    {"AssociationController", "update", "修改关联类型"},
	"PUT /authority/role":                 {"authority.RoleController", "update", "更新权限"},
	"PUT /authority/role/updatePerm":      {"authority.AuthorityController", "updatePerm", "更新权限"},
	"PUT /bizgroup":                       {"BizGroupController", "update", ""},
	"PUT /dynamicgroup":                   {"DynamicGroupController", "update", "更新动态分组"},
	"PUT /dynamicmenu/put/{model}":        {"system.DynamicMenuController", "update", ""},
	"PUT /host":                           {"HostController", "update", ""},
	"PUT /model":                          {"ModelController", "update", "修改模型"},
	"PUT /modelassociation":               {"ModelAssociationController", "update", "修改模型关联"},
	"PUT /modelcolumns":                   {"ModelColumnsController", "update", "修改模型字段"},
	"PUT /modelgroup":                     {"ModelGroupController", "update", "修改模型分组"},
	"PUT /modelinstance":                  {"ModelInstanceController", "update", "修改模型实例"},
	"PUT /modeltopology":                  {"ModelTopologyController", "update", "修改模型拓扑"},
	"PUT /process":                        {"ProcessController", "update", "修改进程"},
	"PUT /systemuser":                     {"SystemUserController", "update", "修改用户"},
	"PUT /systemuserhost":                 {"SystemUserHostController", "update", "修改用户主机关联"},
}
