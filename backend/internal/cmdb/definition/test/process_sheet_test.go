package definition_test

import (
	"net/http"
	"slices"
	"testing"

	"hiops/internal/cmdb/definition"
	"hiops/internal/sheet"
	"hiops/internal/testkit/assettest"
	"hiops/internal/testkit/sampleproduct"
)

func TestProcessSheetPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	env := "/api/v1/environments/" + h.EnvID
	send := func(file, previewID string, status int) sheet.SheetImportResult {
		t.Helper()
		return assettest.Import(t, h, env+"/cmdb/processes/import", file, previewID, status)
	}
	processes := func() []definition.CMDBProcessResult {
		t.Helper()
		var list definition.CMDBProcessList
		h.API(http.MethodGet, env+"/cmdb/processes", nil, http.StatusOK, &list)
		return list.Items
	}
	for i, name := range []string{"web-1", "web-2"} {
		h.API(http.MethodPost, env+"/hosts", map[string]any{"hostName": name, "address": "192.0.2." + string(rune('1'+i))}, http.StatusCreated, nil)
	}
	const first = "进程名称,进程名,端口,主机\n订单网关,nginx,8080,\"web-1、web-2\"\n对账任务,java,,web-1\n"
	preview := send(first, "", http.StatusOK)
	if preview.Created != 2 || len(processes()) != 0 {
		t.Fatalf("preview %+v", preview)
	}
	send(first, preview.PreviewID, http.StatusOK)
	if got := processes(); len(got) != 2 || got[1].Port != 8080 || len(got[1].Hosts) != 2 || got[1].Hosts[0].HostName != "web-1" || got[1].Hosts[1].HostName != "web-2" {
		t.Fatalf("processes %+v", got)
	}

	const edit = "进程名称,端口,主机,工作目录\n订单网关,9090,web-2,/srv\n对账任务,,,\n"
	preview = send(edit, "", http.StatusOK)
	if preview.Updated != 1 || preview.Unchanged != 1 || len(preview.Rows[0].Changes) != 3 {
		t.Fatalf("edit preview %+v", preview)
	}
	send(edit, preview.PreviewID, http.StatusOK)
	if got := processes(); got[1].Port != 9090 || got[1].ProcessName != "nginx" || len(got[1].Hosts) != 1 || got[1].Hosts[0].HostName != "web-2" || got[1].WorkDir != "/srv" {
		t.Fatalf("processes %+v", got)
	}

	const clear = "进程名称,主机\n订单网关,-\n对账任务,web-1、web-1\n"
	preview = send(clear, "", 200)
	if preview.Updated != 1 || preview.Unchanged != 1 {
		t.Fatal(preview)
	}
	send(clear, preview.PreviewID, 200)
	if got := processes(); len(got[1].Hosts) != 0 || len(got[0].Hosts) != 1 {
		t.Fatal(got)
	}
	bad := send("进程名称,端口,主机\n新进程,八零,web-9\n订单网关,99999,\n", "", http.StatusOK)
	want := []sheet.SheetImportProblem{{Column: "主机", Message: "主机资产里没有 web-9"}, {Column: "端口", Message: "端口应在 0 到 65535 之间"}}
	if bad.Failed != 2 || bad.PreviewID != "" || !slices.Equal(append(bad.Rows[0].Problems, bad.Rows[1].Problems...), want) {
		t.Fatalf("bad import %+v", bad)
	}
}
