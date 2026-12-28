// Package host 管理主机资产：台账、接入状态、生命周期和使用登记。平台里的主机只认这一份。
package host

import (
	"net/http"

	"hiops/internal/envapi"
	"hiops/internal/iam/perm"
)

// API 提供主机资产接口。
type API struct{ envapi.API }

const missing = "主机不存在"

func init() {
	c := envapi.NewContract("cmdb_hosts", HostTarget{}, HostAssetView{}, HostList{}, CreateHostRequest{}, UpdateHostRequest{}, AssignHostsRequest{},
		HostsLifecycleRequest{}, HostsRequest{}, HostBatchResult{}, HostUse{}, HostUseList{}, StartHostUseRequest{}, ReturnHostUseRequest{}, HistoryList{})
	c.Sheets("/hosts", "主机资产")
	c.Register()
}

// Register 注册主机资产接口。
func (a API) Register(m *http.ServeMux) {
	const base, one = "/hosts", "/hosts/{id}"
	read, write, use := perm.PermCMDBAssetRead, perm.PermCMDBAssetWrite, perm.PermCMDBUseWrite
	a.Handle(m, http.MethodGet, base, read, "查询全部主机", a.list, nil, HostList{})
	a.Handle(m, http.MethodPost, base, write, "登记主机（没定区域时按区域规则归类）", a.create, CreateHostRequest{}, HostAssetView{})
	a.Handle(m, http.MethodGet, one, read, "查询主机详情", a.get, nil, HostAssetView{})
	a.Handle(m, http.MethodPut, one, write, "修改主机（没写的不动，写空串是清空）", a.update, UpdateHostRequest{}, HostAssetView{})
	a.Handle(m, http.MethodPost, base+"/batch-assign", write, "批量调整主机的业务节点、区域和安全域", a.assign, AssignHostsRequest{}, HostBatchResult{})
	a.Handle(m, http.MethodPost, base+"/batch-lifecycle", write, "批量变更主机生命周期（有一台不能变时整批都不变）", a.lifecycle, HostsLifecycleRequest{}, HostBatchResult{})
	a.Handle(m, http.MethodPost, base+"/batch-delete", write, "批量删除主机（标记删除，数据保留；有一台不能删时整批都不删）", a.remove, HostsRequest{}, HostBatchResult{})
	a.Exports(m, envapi.SheetRoutes{Path: base, Label: "主机资产", Read: read, Write: write, Export: a.export, Template: a.template, Import: a.importHosts})
	a.Handle(m, http.MethodGet, one+"/history", read, "查询主机变更历史", a.history, nil, HistoryList{})
	a.Handle(m, http.MethodGet, one+"/uses", read, "查询主机使用登记", a.listUses, nil, HostUseList{})
	a.Handle(m, http.MethodPost, one+"/uses", use, "登记使用主机", a.startUse, StartHostUseRequest{}, HostUse{})
	a.Handle(m, http.MethodPost, one+"/uses/{use}/return", use, "归还主机", a.returnUse, ReturnHostUseRequest{}, HostUse{})
}
