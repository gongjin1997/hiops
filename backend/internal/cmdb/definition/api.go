// Package definition 管理进程和动态分组，并说明系统记录了哪几类资产。
package definition

import (
	"net/http"

	"hiops/internal/envapi"
	"hiops/internal/iam/perm"
)

// API 提供资产模型、进程和动态分组接口。
type API struct{ envapi.API }

var processResource = envapi.NamedResource{Table: "cmdb_processes", Action: "cmdb.process", Missing: processMissing}
var groupResource = envapi.NamedResource{Table: "cmdb_dynamic_groups", Action: "cmdb.dynamic_group", Missing: groupMissing}

func init() {
	c := envapi.NewContract("cmdb_definitions", CMDBModelList{}, CMDBProcess{}, CMDBProcessList{}, CMDBProcessInput{},
		CMDBDynamicGroup{}, CMDBDynamicGroupList{}, CMDBDynamicGroupInput{}, CMDBDynamicGroupPreviewRequest{}, CMDBGroupMembers{})
	c.Sheets("/cmdb/processes", "进程")
	c.Register()
}

// Register 注册资产模型、进程和动态分组接口。
func (a API) Register(m *http.ServeMux) {
	read, asset, group := perm.PermCMDBAssetRead, perm.PermCMDBAssetWrite, perm.PermCMDBGroupWrite
	a.Handle(m, http.MethodGet, "/cmdb/models", read, "查询系统记录的各类资产、它们的字段和数量", a.listModels, nil, CMDBModelList{})

	const processes, groups = "/cmdb/processes", "/cmdb/dynamic-groups"
	a.Handle(m, http.MethodGet, processes, read, "查询登记的进程和它们有没有在跑", a.listProcesses, nil, CMDBProcessList{})
	a.Handle(m, http.MethodPost, processes, asset, "登记进程", a.saveProcess, CMDBProcessInput{}, CMDBProcess{})
	a.Handle(m, http.MethodPut, processes+"/{id}", asset, "修改进程，整条替换", a.saveProcess, CMDBProcessInput{}, CMDBProcess{})
	a.Handle(m, http.MethodDelete, processes+"/{id}", asset, "删除进程",
		a.DeleteNamed(processResource, nil), nil, nil)
	a.Exports(m, envapi.SheetRoutes{Path: processes, Label: "进程", Read: read, Write: asset, Export: a.exportProcesses, Template: a.processTemplate, Import: a.importProcesses})

	a.Handle(m, http.MethodGet, groups, read, "查询动态分组和现在匹配到的主机数量", a.listGroups, nil, CMDBDynamicGroupList{})
	a.Handle(m, http.MethodGet, groups+"/{id}/members", read, "展开指定动态分组的在用主机", a.groupMembers, nil, CMDBGroupMembers{})
	a.Handle(m, http.MethodPost, groups, group, "新建动态分组", a.saveGroup, CMDBDynamicGroupInput{}, CMDBDynamicGroup{})
	a.Handle(m, http.MethodPost, groups+"/preview", read, "预览动态分组的条件会匹配哪些主机", a.previewGroup, CMDBDynamicGroupPreviewRequest{}, CMDBGroupMembers{})
	a.Handle(m, http.MethodPut, groups+"/{id}", group, "修改动态分组，整条替换", a.saveGroup, CMDBDynamicGroupInput{}, CMDBDynamicGroup{})
	a.Handle(m, http.MethodDelete, groups+"/{id}", group, "删除动态分组（部署规划用着时不能删）",
		a.DeleteNamed(groupResource, checkGroupDelete), nil, nil)
}
