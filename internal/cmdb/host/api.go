// Package host 管理主机资产：台账、接入状态、生命周期和使用登记。平台里的主机只认这一份。
package host

import (
	"net/http"

	"hiops/internal/cmdb/catalog"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
)

// API 提供主机资产接口。
type API struct{ catalog.API }

const missingHost = "主机资产不存在"

// Register 注册主机资产接口。
func (a API) Register(m *http.ServeMux) {
	const base = "/hosts"
	read, write, use := perm.PermCMDBAssetRead, perm.PermCMDBAssetWrite, perm.PermCMDBRequestCreate
	a.Handle(m, http.MethodGet, base, read, "查询环境主机资产列表", a.list, nil, HostListResult{})
	a.Handle(m, http.MethodPost, base, write, "登记环境主机资产", a.create, CreateHostRequest{}, HostAssetView{})
	a.Handle(m, http.MethodPost, base+"/batch-assign", write, "批量调整主机的业务节点、区域和安全域", a.batchAssign, AssignHostsRequest{}, HostBatchResult{})
	a.Handle(m, http.MethodPost, base+"/batch-lifecycle", write, "批量变更主机生命周期（有一台不能变时整批都不变）", a.batchLifecycle, HostsLifecycleRequest{}, HostBatchResult{})
	a.Handle(m, http.MethodPost, base+"/batch-delete", write, "批量删除主机资产（标记删除，数据保留；有一台不能删时整批都不删）", a.batchDelete, DeleteHostsRequest{}, DeleteHostsResult{})
	a.Exports(m, catalog.SheetRoutes{Path: base, Label: "主机资产", Read: read, Write: write, Export: a.export, Template: a.template, Import: a.importHosts})

	one := func(method, sub, permission, summary string, h http.HandlerFunc, request, response any) {
		httpx.RegisterAPI(m, a.Routes, httpx.RouteSpec{
			Method: method, Pattern: "/environments/{project}/hosts/{hostId}" + sub, Permission: permission,
			Scope: httpx.ScopeResource, EnvParam: "project", Tag: "cmdb", Summary: summary,
			Request: request, Response: response,
		}, h)
	}
	one(http.MethodGet, "", read, "查询环境主机资产详情", a.get, nil, HostAssetView{})
	one(http.MethodPut, "", write, "修改主机资产", a.update, UpdateHostRequest{}, HostAssetView{})
	one(http.MethodPut, "/lifecycle", write, "变更主机生命周期状态", a.lifecycle, UpdateHostLifecycleRequest{}, HostAssetView{})
	one(http.MethodGet, "/history", read, "查询主机资产变更历史", a.history, nil, HistoryList{})
	one(http.MethodGet, "/requests", read, "查询主机使用登记记录", a.listUsage, nil, HostUsageList{})
	one(http.MethodPost, "/requests", use, "登记主机使用", a.startUsage, CreateHostUsageRequest{}, HostReqView{})
	one(http.MethodPost, "/requests/{requestId}/return", use, "归还主机使用登记", a.endUsage, ReturnHostUsageRequest{}, HostReqView{})
}
