package host_test

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"hiops/internal/cmdb/host"
	"hiops/internal/sheet"
	"hiops/internal/testkit/assettest"
	"hiops/internal/testkit/sampleproduct"
)

func problems(r sheet.SheetImportResult) string {
	var out []string
	for _, line := range r.Rows {
		for _, p := range line.Problems {
			out = append(out, fmt.Sprintf("%d|%s|%s", line.Number, p.Column, p.Message))
		}
	}
	return strings.Join(out, "\n")
}

func TestHostSheetPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	env := "/api/v1/environments/" + h.EnvID
	hosts := func() map[string]host.HostAssetView {
		t.Helper()
		var list host.HostList
		h.API(http.MethodGet, env+"/hosts", nil, http.StatusOK, &list)
		out := map[string]host.HostAssetView{}
		for _, v := range list.Items {
			out[v.HostName] = v
		}
		return out
	}
	var shop, order struct{ ID string }
	h.API(http.MethodPost, env+"/cmdb/topology", map[string]any{"level": "business", "name": "电商"}, http.StatusCreated, &shop)
	h.API(http.MethodPost, env+"/cmdb/topology", map[string]any{"level": "cluster", "name": "订单", "parentId": shop.ID}, http.StatusCreated, &order)

	// 新增：先预览，数据不变；带着凭据再传一次才写入。
	const first = "主机名,IP 地址,生命周期,业务节点,标签,说明\n" +
		"web-01,192.0.2.1,,电商/订单,用途=压测；机房=A2,第一台\n" +
		"web-02,192.0.2.2,规划中,订单,,\n"
	preview := assettest.Import(t, h, env+"/hosts/import", first, "", http.StatusOK)
	if preview.Applied || preview.Created != 2 || preview.PreviewID == "" || len(hosts()) != 0 {
		t.Fatalf("preview wrote data or is wrong: %+v", preview)
	}
	assettest.Import(t, h, env+"/hosts/import", first, "stale", http.StatusConflict)
	done := assettest.Import(t, h, env+"/hosts/import", first, preview.PreviewID, http.StatusOK)
	now := hosts()
	if !done.Applied || len(now) != 2 || now["web-01"].TopologyNodeID != order.ID || now["web-01"].Labels["机房"] != "A2" ||
		now["web-01"].LifecycleStatus != "active" || now["web-02"].LifecycleStatus != "planned" {
		t.Fatalf("import %+v left %+v", done, now)
	}
	assettest.Import(t, h, env+"/hosts/import", first, preview.PreviewID, http.StatusConflict)

	// 导出的文件原样再导入，没有任何变化。
	resp := h.DoRaw(http.MethodPost, env+"/hosts/export", map[string]any{}, nil)
	book, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(resp.Header.Get("Content-Disposition"), "filename*=UTF-8''%E4%B8%BB%E6%9C%BA") {
		t.Fatalf("export returned %d %v", resp.StatusCode, resp.Header)
	}
	if again := assettest.Import(t, h, env+"/hosts/import", string(book), "", http.StatusOK); again.Unchanged != 2 || again.Updated+again.Created+again.Failed != 0 {
		t.Fatalf("round trip changed something: %+v", again)
	}

	// 修改：空着不动，减号清空，靠编号改名。
	edit := "主机编号,主机名,IP 地址,说明,业务节点,生命周期\n" +
		now["web-01"].ID + ",web-01a,192.0.2.1,-,,维护中\n" +
		",web-02,192.0.2.2,,电商,\n"
	preview = assettest.Import(t, h, env+"/hosts/import", edit, "", http.StatusOK)
	if preview.Updated != 2 || len(preview.Rows[0].Changes) != 3 || len(preview.Rows[1].Changes) != 1 ||
		preview.Rows[1].Changes[0] != (sheet.SheetImportChange{Column: "业务节点", From: "电商 / 订单", To: "电商"}) {
		t.Fatalf("edit preview %+v", preview)
	}
	assettest.Import(t, h, env+"/hosts/import", edit, preview.PreviewID, http.StatusOK)
	now = hosts()
	if v := now["web-01a"]; v.Description != "" || v.LifecycleStatus != "maintenance" || v.TopologyNodeID != order.ID || v.Labels["用途"] != "压测" {
		t.Fatalf("edited host %+v", v)
	}

	// 有一行填错，整份不导入，每一处都报出来。
	const wrong = "主机名,IP 地址,业务节点,标签,生命周期\n" +
		"new-01,192.0.2.9,,,\n" +
		"new 02,999.1.1.1,,,\n" +
		"new-03,192.0.2.2,,,\n" +
		"new-04,192.0.2.4,没有这个,压测,已退役\n" +
		"new-01,192.0.2.10,,,\n"
	bad := assettest.Import(t, h, env+"/hosts/import", wrong, "", http.StatusOK)
	if bad.PreviewID != "" || bad.Created != 1 || bad.Failed != 4 || len(hosts()) != 2 {
		t.Fatalf("bad import %+v", bad)
	}
	text := problems(bad)
	for _, want := range []string{"3|主机名|主机名只能由", "3|IP 地址|请输入有效的 IP 地址", "4|IP 地址|已有在用的主机用着它", "5|业务节点|业务拓扑里没有这个节点",
		"5|标签|“压测”要写成“名称=值”", "5|生命周期|只能填“规划中”", "6||和第 2 行是同一台主机"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing problem %q in\n%s", want, text)
		}
	}
	assettest.Import(t, h, env+"/hosts/import", "名称\na\n", "", http.StatusUnprocessableEntity)

	// 一次能导入的上限也要在能等的时间里做完。
	var many strings.Builder
	many.WriteString("主机名,IP 地址,业务节点\n")
	for i := range 2000 {
		fmt.Fprintf(&many, "bulk-%d,198.51.%d.%d,电商 / 订单\n", i, i/250, i%250+1)
	}
	start := time.Now()
	preview = assettest.Import(t, h, env+"/hosts/import", many.String(), "", http.StatusOK)
	t.Logf("2000 rows previewed in %s", time.Since(start).Round(time.Millisecond))
	if preview.Created != 2000 || time.Since(start) > 40*time.Second {
		t.Fatalf("created %d in %s", preview.Created, time.Since(start))
	}
	if len(hosts()) != 2 || assettest.Audits(t, h, "cmdb.host.create") != 2 {
		t.Fatal("批量预览不应写入主机或审计")
	}
	start = time.Now()
	done = assettest.Import(t, h, env+"/hosts/import", many.String(), preview.PreviewID, http.StatusOK)
	t.Logf("2000 rows applied in %s", time.Since(start).Round(time.Millisecond))
	now = hosts()
	if !done.Applied || done.Created != 2000 || len(now) != 2002 || now["bulk-1999"].TopologyNodeID != order.ID || assettest.Audits(t, h, "cmdb.host.create") != 2002 || assettest.Audits(t, h, "cmdb.host.import") != 3 {
		t.Fatal("批量确认后的主机、拓扑或审计不一致")
	}
}

func TestHostSheetBatchIdentityPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	env := "/api/v1/environments/" + h.EnvID
	path := env + "/hosts/import"
	addNode := func() string {
		var node struct{ ID string }
		h.API(http.MethodPost, env+"/cmdb/topology", map[string]any{"level": "business", "name": "订单"}, http.StatusCreated, &node)
		return node.ID
	}
	node := addNode()
	const csv = "主机名,IP 地址,业务节点\napi-01,192.0.2.11,订单\napi-02,192.0.2.12,\n"
	p := assettest.Import(t, h, path, csv, "", 200)
	if p.PreviewID == "" || p.Created != 2 {
		t.Fatalf("首次预览 %+v", p)
	}
	// 同名重建后，预览文字完全一致也不能写到另一业务节点。
	h.API(http.MethodDelete, env+"/cmdb/topology/"+node, nil, http.StatusOK, nil)
	node = addNode()
	assettest.Import(t, h, path, csv, p.PreviewID, 409)
	h.API(http.MethodPost, env+"/region-rules", map[string]any{"name": "接口主机", "priority": 1, "enabled": true, "hostnamePatterns": []string{"api-*"}, "topologyNodeId": node}, http.StatusCreated, nil)
	p = assettest.Import(t, h, path, csv, "", 200)
	var matched bool
	for _, change := range p.Rows[1].Changes {
		if change.Column == "业务节点" && change.To == "订单" {
			matched = true
		}
	}
	if !matched || p.PreviewID == "" || assettest.Audits(t, h, "cmdb.host.create") != 0 {
		t.Fatalf("未按匹配规则预览，或已经落库 %+v", p)
	}
	assettest.Import(t, h, path, csv, p.PreviewID, 200)
	var list host.HostList
	h.API(http.MethodGet, env+"/hosts", nil, 200, &list)
	if len(list.Items) != 2 || assettest.Audits(t, h, "cmdb.host.create") != 2 {
		t.Fatal("批量写入或审计行数错误")
	}
	for _, v := range list.Items {
		if v.TopologyNodeID != node || v.TopologyManual != (v.HostName == "api-01") {
			t.Fatal("手工和自动归类不一致", v.HostName)
		}
	}
}

func TestHostSheetSelectedRowsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	path := "/api/v1/environments/" + h.EnvID + "/hosts"
	if _, err := h.DB.Exec(`INSERT INTO cmdb_hosts(environment_id,id,name,address,lifecycle,labels) VALUES
 ($1,'first','first','192.0.2.4','active','{}'),
 ($1,'other','other','192.0.2.5','active','{"bad":7}'),
 ($1,'last','last','192.0.2.6','active','{}')`, h.EnvID); err != nil {
		t.Fatal(err)
	}
	// 未选中的主机标签损坏，不应影响表头或其他主机。
	for _, ids := range [][]string{{}, {"last", "gone", "first"}} {
		status, book := assettest.JSON(t, h, "POST", path+"/export", map[string]any{"ids": ids})
		if status != 200 {
			t.Errorf("selected %v status %d", ids, status)
			continue
		}
		if len(ids) > 0 {
			result := assettest.Import(t, h, path+"/import", string(book), "", 200)
			if result.Unchanged != 2 || len(result.Rows) != 2 || result.Rows[0].Name != "last" || result.Rows[1].Name != "first" {
				t.Errorf("selection order changed: %+v", result)
			}
		}
	}
}

func TestHostSheetReplacedHostPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	path := "/api/v1/environments/" + h.EnvID + "/hosts/import"
	seed := func(id string) {
		t.Helper()
		if _, err := h.DB.Exec(`INSERT INTO cmdb_hosts(environment_id,id,name,address,lifecycle) VALUES($1,$2,'orders','192.0.2.9','active')`, h.EnvID, id); err != nil {
			t.Fatal(err)
		}
	}
	seed("before")
	const file = "主机名,IP 地址,说明\norders,192.0.2.9,压测\n"
	p := assettest.Import(t, h, path, file, "", 200)
	if p.Updated != 1 {
		t.Fatalf("preview: %+v", p)
	}
	if _, err := h.DB.Exec(`UPDATE cmdb_hosts SET lifecycle='retired',retired_at=now() WHERE environment_id=$1 AND id='before'`, h.EnvID); err != nil {
		t.Fatal(err)
	}
	seed("after")
	assettest.Import(t, h, path, file, p.PreviewID, 409)
}
