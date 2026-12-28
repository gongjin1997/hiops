package definition_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"hiops/internal/cmdb/definition"
	"hiops/internal/testkit/assettest"

	"hiops/internal/testkit/sampleproduct"
)

func TestCMDBListModelsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	envID := h.EnvID

	var stored int
	if err := h.EnvDB().QueryRow("SELECT count(*) FROM cmdb_models").Scan(&stored); err != nil || stored != 0 {
		t.Errorf("built-in models must not be copied into the environment: rows=%d err=%v", stored, err)
	}
	// Each fresh environment exposes the same built-in definitions.
	var list struct {
		Items []map[string]any `json:"items"`
		Total int              `json:"total"`
	}
	h.API(http.MethodGet, fmt.Sprintf("/api/v1/environments/%s/cmdb/models?pageSize=200", envID), nil, http.StatusOK, &list)

	wantBuiltins := map[string]struct {
		name      string
		groupName string
	}{
		"m_module":        {name: "模块", groupName: "业务拓扑"},
		"m_set":           {name: "集群", groupName: "业务拓扑"},
		"m_biz":           {name: "业务", groupName: "组织架构"},
		"m_process":       {name: "进程", groupName: "业务拓扑"},
		"m_tenant":        {name: "企业", groupName: "组织架构"},
		"m_region":        {name: "区域", groupName: "组织架构"},
		"m_security_area": {name: "安全域", groupName: "组织架构"},
		"m_host":          {name: "主机", groupName: "主机管理"},
	}

	byCode := map[string]map[string]any{}
	for _, item := range list.Items {
		code, ok := item["code"].(string)
		if !ok {
			t.Fatalf("model item missing string code: %#v", item)
		}
		if _, ok := item["name"].(string); !ok {
			t.Fatalf("model item missing string name: %#v", item)
		}
		byCode[code] = item
	}
	for code, want := range wantBuiltins {
		got, ok := byCode[code]
		if !ok {
			t.Fatalf("missing built-in model %s in GET /cmdb/models; got codes=%v", code, byCode)
		}
		if got["name"] != want.name {
			t.Fatalf("model %s: name=%v, want %q", code, got["name"], want.name)
		}
		if got["groupName"] != want.groupName {
			t.Fatalf("model %s: groupName=%v, want %q", code, got["groupName"], want.groupName)
		}
		if _, duplicate := got["uniqueId"]; duplicate || got["builtin"] != true || got["instances"] == nil || len(got["fields"].([]any)) == 0 {
			t.Fatalf("model %s: unexpected fields: %#v", code, got)
		}
		if got["id"] != code || got["appid"] != "cmdb_system" || got["updatedAt"] != "" {
			t.Fatalf("unstable builtin: %s id=%v app=%v updated=%v", code, got["id"], got["appid"], got["updatedAt"])
		}
	}

	// A custom model has no instances and belongs only to its environment.
	h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/cmdb/models", envID), map[string]any{
		"code":        "Ledger_82",
		"name":        "样例账务库",
		"groupName":   "数据库资源",
		"description": "核对模型分组",
	}, http.StatusCreated, nil)

	envDB := h.EnvDB()
	seedModel(t, envDB, "foreign-model-82", "other-env-appid", "m_foreign")

	list.Items = nil
	h.API(http.MethodGet, fmt.Sprintf("/api/v1/environments/%s/cmdb/models?pageSize=200", envID), nil, http.StatusOK, &list)
	byID := map[string]map[string]any{}
	foundLedger := false
	for _, item := range list.Items {
		id, _ := item["id"].(string)
		byID[id] = item
		if _, ok := item["name"].(string); !ok {
			t.Fatalf("item %s has non-string name: %#v", id, item["name"])
		}
		if _, ok := item["code"].(string); !ok {
			t.Fatalf("item %s has non-string code: %#v", id, item["code"])
		}
		if item["code"] == "Ledger_82" {
			foundLedger = true
			if item["name"] != "样例账务库" || item["groupName"] != "数据库资源" || item["builtin"] != false || item["instances"] != nil {
				t.Fatalf("unexpected custom model payload: %#v", item)
			}
		}
	}
	if !foundLedger {
		t.Fatal("expected custom model Ledger_82 in list")
	}
	if _, leaked := byID["foreign-model-82"]; leaked {
		t.Fatal("foreign appid model leaked into current environment models list")
	}
	if list.Total != len(wantBuiltins)+1 || len(list.Items) != list.Total || list.Items[0]["code"] != "Ledger_82" {
		t.Fatalf("custom and builtin count %d, total %d", len(list.Items), list.Total)
	}
	// Cross the custom/builtin boundary, include a short last page and request an empty page.
	for page := 1; page <= 4; page++ {
		var part struct {
			Items []map[string]any
			Total int
		}
		h.API(http.MethodGet, fmt.Sprintf("/api/v1/environments/%s/cmdb/models?pageSize=4&page=%d", envID, page), nil, 200, &part)
		start := min(len(list.Items), (page-1)*4)
		end := min(len(list.Items), page*4)
		if part.Total != list.Total || part.Items == nil || len(part.Items) != end-start {
			t.Fatalf("page %d: items=%d total=%d", page, len(part.Items), part.Total)
		}
		for i, item := range part.Items {
			if item["id"] != list.Items[start+i]["id"] {
				t.Fatalf("page %d row %d changed", page, i)
			}
		}
	}
}

func TestModelSearchAndOwnershipPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	db := h.EnvDB()
	db.SetMaxOpenConns(1)
	app := h.EnvServer().LegacyAppID()
	if _, err := db.Exec(`INSERT INTO cmdb_models(id,app_id,code,name,group_name,updated_by)
 SELECT 'm-'||n,$1,'node_'||n,'设备'||n,'设备','op' FROM generate_series(1,213)n;
 `, app); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", "  "} {
		if _, err := db.Exec(`INSERT INTO cmdb_models(id,app_id,code,name,updated_by) VALUES('bad',$1,'invalid','越界','op')`, bad); err == nil {
			t.Fatal("accepted empty owner")
		}
	}
	seedModel(t, db, "m_host", app, "alias")
	if _, err := db.Exec(`INSERT INTO cmdb_models(id,app_id,code,name,group_name,updated_by) VALUES
 ('literal',$1,'Box_1','交换机Box_%','网络','op'),('other','other','Box_1','主机','别的环境','op')`, app); err != nil {
		t.Fatal(err)
	}
	base := "/api/v1/environments/" + h.EnvID + "/cmdb/models?"
	for _, tc := range []struct {
		query string
		count int
		first string
	}{
		{"q=NODE_&page=22&pageSize=10", 213, "node_3"},
		{"q=设备&filter[group]=设备&page=3&pageSize=100", 213, "node_13"},
		{"q=bOx_%25", 1, "Box_1"},
		{"q=设备&filter[group]=网络", 0, ""},
		{"filter[builtin]=true&q=M_HOST", 1, "m_host"},
		{"filter[builtin]=false", 214, "Box_1"},
		{"filter[builtin]=false&page=12", 214, ""},
		{"filter[group]=主机管理", 1, "m_host"},
		{"page=22&pageSize=10", 222, "node_4"},
	} {
		var page definition.CMDBModelList
		h.API("GET", base+tc.query, nil, 200, &page)
		if page.Total != tc.count || page.Items == nil || (tc.first == "") != (len(page.Items) == 0) || tc.first != "" && page.Items[0].Code != tc.first ||
			!slices.IsSorted(page.Groups) || slices.Contains(page.Groups, "别的环境") || tc.count == 213 && !slices.Contains(page.Groups, "网络") {
			t.Errorf("%s: total=%d items=%d groups=%v", tc.query, page.Total, len(page.Items), page.Groups)
		}
	}
	for _, query := range []string{"filter[builtin]=1", "q=%00", "filter[group]=%00"} {
		h.API("GET", base+query, nil, 400, nil)
	}
}

func TestConcurrentModelCodePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	path := "/api/v1/environments/" + h.EnvID + "/cmdb/models"
	input := map[string]any{"name": "边缘主机", "code": "edge"}
	results := make(chan int, 2)
	for range 2 {
		go func() {
			status, _ := assettest.JSON(t, h, "POST", path, input)
			results <- status
		}()
	}
	got := []int{<-results, <-results}
	slices.Sort(got)
	if !slices.Equal(got, []int{201, 422}) {
		t.Fatalf("concurrent save: %v", got)
	}
	var existing definition.CMDBModelResult
	h.API("POST", path, map[string]any{"code": "cache", "name": "缓存"}, 201, &existing)
	h.API("PUT", path+"/"+existing.ID, input, 422, nil)
	h.API("PUT", path+"/"+existing.ID, map[string]any{"code": "cache2", "name": "变更缓存"}, 422, nil)
	assertModelPersistedAndAudited(t, h, existing, 1)
}

func TestCMDBV1DynamicGroupsHostLedgerPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	envA := h.EnvID
	envB := assettest.Environment(t, h, "p609-cross-env")

	envADB := h.EnvDB()
	envBDB, err := h.Server.OpenEnvironmentDB(context.Background(), envB)
	if err != nil {
		t.Fatalf("OpenEnvironmentDB(%s): %v", envB, err)
	}

	createHost := func(env, hostName, address, lifecycle string) string {
		t.Helper()
		var out struct {
			ID string `json:"id"`
		}
		body := map[string]any{
			"hostName": hostName,
			"address":  address,
		}
		if lifecycle != "" {
			body["lifecycleStatus"] = lifecycle
		}
		h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/hosts", env), body, http.StatusCreated, &out)
		if out.ID == "" {
			t.Fatalf("empty host id for %s/%s", env, hostName)
		}
		return out.ID
	}

	// 1. Unenrolled host ledger entries (channelType="none", NO node_agents rows).
	_ = createHost(envA, "web82-one", "192.0.2.101", "active")
	_ = createHost(envA, "web82-auto", "192.0.2.102", "planned")
	_ = createHost(envA, "web82-maint", "192.0.2.103", "maintenance")

	// 2. Offline & disabled hiops-agent linked to active host ledger entries, plus an orphan online node_agents-only row.
	offlineHostID := createHost(envA, "pool82-offline", "192.0.2.110", "active")
	disabledHostID := createHost(envA, "pool82-disabled", "192.0.2.111", "active")
	if _, err := h.DB.Exec(`INSERT INTO node_agents(id, environment_id, name, address, token_hash, host_asset_id, last_seen, disabled_at, retired_at) VALUES
		('na-offline-82', $1, 'pool82-offline', '192.0.2.110', '', $2, now() - interval '2 hours', NULL, NULL),
		('na-disabled-82', $1, 'pool82-disabled', '192.0.2.111', '', $3, now(), now(), NULL),
		('na-orphan-82', $1, 'pool82-agent-only', '192.0.2.112', '', '', now(), NULL, NULL)`,
		envA, offlineHostID, disabledHostID); err != nil {
		t.Fatalf("insert node_agents fixtures: %v", err)
	}

	// 3. Retired hosts:
	//    (a) retired via official lifecycle API
	//    (b) CMDB retired only while node_agents still lacks retired_at
	//    (c) linked node_agents retired_at set while CMDB payload not yet backfilled
	//    (d) initially active then retired dynamically
	retAPIID := createHost(envA, "ret82-api", "192.0.2.120", "active")
	h.API(http.MethodPut, fmt.Sprintf("/api/v1/environments/%s/hosts/%s/lifecycle", envA, retAPIID), map[string]any{
		"revision": 1, "status": "retired",
		"reason": "P6-09 退役校验",
	}, http.StatusOK, nil)

	retCMDBOnlyID := createHost(envA, "ret82-cmdb-only", "192.0.2.121", "active")
	if _, err := h.DB.Exec(`INSERT INTO node_agents(id, environment_id, name, address, token_hash, host_asset_id, last_seen, retired_at)
		VALUES ('na-ret-cmdb-only-82', $1, 'ret82-cmdb-only', '192.0.2.121', '', $2, now(), NULL)`, envA, retCMDBOnlyID); err != nil {
		t.Fatalf("insert active agent for cmdb-retired host: %v", err)
	}
	if _, err := envADB.Exec(`UPDATE cmdb_instances SET payload = payload || '{"lifecycle_status":"retired","retired_at":"2026-12-13T00:00:00Z"}'::jsonb WHERE kind='cmdb_host_t' AND id=$1`, retCMDBOnlyID); err != nil {
		t.Fatalf("mark cmdb host retired: %v", err)
	}

	retNodeOnlyID := createHost(envA, "ret82-node-only", "192.0.2.122", "active")
	if _, err := h.DB.Exec(`INSERT INTO node_agents(id, environment_id, name, address, token_hash, host_asset_id, last_seen, retired_at)
		VALUES ('na-ret-node-only-82', $1, 'ret82-node-only', '192.0.2.122', '', $2, now(), now())`, envA, retNodeOnlyID); err != nil {
		t.Fatalf("insert retired agent for host: %v", err)
	}

	retTransitionID := createHost(envA, "ret82-transition", "192.0.2.123", "active")

	// 4. Cross-environment hosts (including identical hostName in envB and foreign appid row in envA schema).
	_ = createHost(envB, "cross82-only-b", "192.0.2.130", "active")
	envBSharedID := createHost(envB, "dup82-shared", "192.0.2.131", "active")
	envASharedID := createHost(envA, "dup82-shared", "192.0.2.132", "active")
	if _, err := envADB.Exec(`INSERT INTO cmdb_instances(kind, id, payload) VALUES
		('cmdb_host_t', 'foreign-host-82', '{"id":"foreign-host-82","appid":"other-app-82","host_name":"foreign82-leak","host_innerip":"192.0.2.139","lifecycle_status":"active"}'::jsonb)`); err != nil {
		t.Fatalf("insert foreign appid host in envA schema: %v", err)
	}

	// 5. Same-name hosts in the same environment:
	//    (a) one retired row (+ retired node_agents at .140) and one active unenrolled row at .141 with identical host_name
	//    (b) two active host ledger rows with identical host_name at .142 and .143
	if _, err := envADB.Exec(`INSERT INTO cmdb_instances(kind, id, payload) VALUES
		('cmdb_host_t', 'same82-ret-row', jsonb_build_object('id','same82-ret-row','appid',$1::text,'host_name','same82-ret-act','host_innerip','192.0.2.140','lifecycle_status','retired','retired_at','2026-12-13T00:00:00Z')),
		('cmdb_host_t', 'same82-act-row', jsonb_build_object('id','same82-act-row','appid',$1::text,'host_name','same82-ret-act','host_innerip','192.0.2.141','lifecycle_status','active')),
		('cmdb_host_t', 'same82-dup-1',   jsonb_build_object('id','same82-dup-1','appid',$1::text,'host_name','same82-two-active','host_innerip','192.0.2.142','lifecycle_status','active')),
		('cmdb_host_t', 'same82-dup-2',   jsonb_build_object('id','same82-dup-2','appid',$1::text,'host_name','same82-two-active','host_innerip','192.0.2.143','lifecycle_status','active'))`, envA); err != nil {
		t.Fatalf("insert same-name host ledger rows: %v", err)
	}
	if _, err := h.DB.Exec(`INSERT INTO node_agents(id, environment_id, name, address, token_hash, host_asset_id, retired_at)
		VALUES ('na-same-ret-82', $1, 'same82-ret-act', '192.0.2.140', '', 'same82-ret-row', now())`, envA); err != nil {
		t.Fatalf("insert retired node for same82-ret-row: %v", err)
	}

	// Create groups in both environments.
	createGroup := func(env, name, field, pattern string) string {
		t.Helper()
		var out struct {
			ID string `json:"id"`
		}
		conditions := []map[string]string{}
		if pattern != "" {
			conditions = append(conditions, map[string]string{"field": field, "op": "contains", "value": pattern})
		}
		h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/cmdb/dynamic-groups", env), map[string]any{
			"name": name, "conditions": conditions,
		}, http.StatusCreated, &out)
		return out.ID
	}

	gWeb := createGroup(envA, "未接入台账分组", "hostName", "WEB82-")
	gPool := createGroup(envA, "离线与停用分组", "hostName", "pool82-")
	gRet := createGroup(envA, "退役排除分组", "hostName", "ret82-")
	gCross := createGroup(envA, "跨环境隔离分组", "hostName", "cross82-")
	gSharedA := createGroup(envA, "同名跨环境A", "hostName", "dup82-shared")
	gForeign := createGroup(envA, "跨App隔离分组", "hostName", "foreign82-")
	gSameRetAct := createGroup(envA, "同环境退役同名", "hostName", "same82-ret-act")
	gSameTwoAct := createGroup(envA, "同环境双活同名", "hostName", "same82-two-active")
	gAddr := createGroup(envA, "按地址匹配", "address", "192.0.2.101")
	gAll := createGroup(envA, "全部活跃主机", "hostName", "")
	gSharedB := createGroup(envB, "同名跨环境B", "hostName", "dup82-shared")

	// Verify envB DB handle is distinct and unused foreign row stays in envB only.
	var envBHostCount int
	if err := envBDB.QueryRow(`SELECT count(*) FROM cmdb_instances WHERE kind='cmdb_host_t' AND payload->>'appid'=$1`, envB).Scan(&envBHostCount); err != nil || envBHostCount != 2 {
		t.Fatalf("expected 2 hosts in envB, got %d err=%v", envBHostCount, err)
	}

	readGroups := func(env string) map[string]map[string]any {
		t.Helper()
		var resp struct {
			Items []map[string]any `json:"items"`
		}
		h.API(http.MethodGet, fmt.Sprintf("/api/v1/environments/%s/cmdb/dynamic-groups", env), nil, http.StatusOK, &resp)
		byID := map[string]map[string]any{}
		for _, item := range resp.Items {
			id, _ := item["id"].(string)
			byID[id] = item
		}
		return byID
	}

	matchedOf := func(groups map[string]map[string]any, id string) []string {
		t.Helper()
		item := groups[id]
		if item == nil {
			t.Fatalf("dynamic group %s missing in response", id)
		}
		rawList, ok := item["matchedHosts"].([]any)
		if !ok {
			t.Fatalf("dynamic group %s matchedHosts is not an array: %#v", id, item["matchedHosts"])
		}
		out := make([]string, 0, len(rawList))
		for _, v := range rawList {
			s, ok := v.(string)
			if !ok {
				t.Fatalf("dynamic group %s matchedHosts contains non-string: %#v", id, v)
			}
			out = append(out, s)
		}
		return out
	}

	assertEqual := func(label string, got, want []string) {
		t.Helper()
		if !slices.Equal(got, want) {
			t.Fatalf("%s: got matchedHosts=%v, want %v", label, got, want)
		}
	}

	groupsA := readGroups(envA)
	groupsB := readGroups(envB)

	assertEqual("unenrolled active/planned/maintenance hosts (case-insensitive)", matchedOf(groupsA, gWeb), []string{"web82-auto", "web82-maint", "web82-one"})
	assertEqual("offline+disabled ledger hosts only (no orphan node_agents)", matchedOf(groupsA, gPool), []string{"pool82-disabled", "pool82-offline"})
	assertEqual("retired hosts excluded while active transition host still included", matchedOf(groupsA, gRet), []string{"ret82-transition"})
	assertEqual("cross-env host excluded from envA", matchedOf(groupsA, gCross), []string{})
	assertEqual("same-name host isolated to envA (count 1)", matchedOf(groupsA, gSharedA), []string{"dup82-shared"})
	assertEqual("same-name host isolated to envB (count 1)", matchedOf(groupsB, gSharedB), []string{"dup82-shared"})
	assertEqual("foreign appid host excluded in shared schema", matchedOf(groupsA, gForeign), []string{})
	assertEqual("same-name retired+active keeps active only", matchedOf(groupsA, gSameRetAct), []string{"same82-ret-act"})
	assertEqual("same-name two active ledger rows keep count parity", matchedOf(groupsA, gSameTwoAct), []string{"same82-two-active", "same82-two-active"})
	assertEqual("address matches host_innerip", matchedOf(groupsA, gAddr), []string{"web82-one"})

	// Exact parity with GET /api/v1/environments/{envA}/hosts filtered by lifecycleStatus != "retired".
	var hostList struct {
		Items []struct {
			HostName        string `json:"hostName"`
			LifecycleStatus string `json:"lifecycleStatus"`
			ChannelType     string `json:"channelType"`
		} `json:"items"`
	}
	h.API(http.MethodGet, fmt.Sprintf("/api/v1/environments/%s/hosts", envA), nil, http.StatusOK, &hostList)
	var expectedActive []string
	foundUnenrolled := false
	for _, hostItem := range hostList.Items {
		if hostItem.HostName == "web82-one" && hostItem.ChannelType == "none" {
			foundUnenrolled = true
		}
		if hostItem.LifecycleStatus != "retired" {
			expectedActive = append(expectedActive, hostItem.HostName)
		}
	}
	if !foundUnenrolled {
		t.Fatalf("expected web82-one to be unenrolled (channelType=none) in GET /hosts: %+v", hostList.Items)
	}
	slices.SortFunc(expectedActive, func(a, b string) int {
		if c := strings.Compare(strings.ToLower(a), strings.ToLower(b)); c != 0 {
			return c
		}
		return strings.Compare(a, b)
	})
	assertEqual("empty conditions match exact non-retired host ledger set from GET /hosts", matchedOf(groupsA, gAll), expectedActive)

	// Confirm unenrolled matched hosts are NOT enrolled in /nodes (execution eligibility untouched).
	var nodeList struct {
		Items []struct {
			Name string `json:"name"`
		} `json:"items"`
	}
	h.API(http.MethodGet, fmt.Sprintf("/api/v1/environments/%s/nodes", envA), nil, http.StatusOK, &nodeList)
	for _, n := range nodeList.Items {
		if n.Name == "web82-one" || n.Name == "web82-auto" {
			t.Fatalf("unenrolled ledger host %s unexpectedly appeared in /nodes", n.Name)
		}
	}

	// Dynamic transitions:
	// (a) Retire ret82-transition in envA -> immediately disappears from envA dynamic group.
	h.API(http.MethodPut, fmt.Sprintf("/api/v1/environments/%s/hosts/%s/lifecycle", envA, retTransitionID), map[string]any{
		"revision": 1, "status": "retired",
		"reason": "动态退役校验",
	}, http.StatusOK, nil)
	// (b) Retire dup82-shared in envB -> envB drops it while envA still matches its own dup82-shared!
	h.API(http.MethodPut, fmt.Sprintf("/api/v1/environments/%s/hosts/%s/lifecycle", envB, envBSharedID), map[string]any{
		"revision": 1, "status": "retired",
		"reason": "跨环境B退役校验",
	}, http.StatusOK, nil)

	groupsAAfterB := readGroups(envA)
	groupsBAfterB := readGroups(envB)
	assertEqual("envA drops newly retired ret82-transition", matchedOf(groupsAAfterB, gRet), []string{})
	assertEqual("envA retains its own dup82-shared after envB retires same name", matchedOf(groupsAAfterB, gSharedA), []string{"dup82-shared"})
	assertEqual("envB drops its retired dup82-shared", matchedOf(groupsBAfterB, gSharedB), []string{})

	// (c) Retire dup82-shared in envA too -> envA now returns empty.
	h.API(http.MethodPut, fmt.Sprintf("/api/v1/environments/%s/hosts/%s/lifecycle", envA, envASharedID), map[string]any{
		"revision": 1, "status": "retired",
		"reason": "跨环境A退役校验",
	}, http.StatusOK, nil)
	groupsAAfterA := readGroups(envA)
	assertEqual("envA drops its retired dup82-shared", matchedOf(groupsAAfterA, gSharedA), []string{})
}

func TestCMDBV1DynamicGroupsLargeLedgerPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	envID := h.EnvID
	envDB := h.EnvDB()
	prefix := fmt.Sprintf("/api/v1/environments/%s", envID)

	// 以前列表最多给 9999 台，多出来的主机哪里都看不到。现在一台不少。
	if _, err := envDB.Exec(`INSERT INTO cmdb_instances(kind, id, payload)
SELECT 'cmdb_host_t', 'win-' || lpad(i::text, 5, '0'), jsonb_build_object(
	'id', 'win-' || lpad(i::text, 5, '0'),
	'host_name', 'window-' || lpad(i::text, 5, '0'),
	'host_innerip', '192.0.2.1',
	'appid', $1::text,
	'lifecycle_status', 'active',
	'last_updated_date', to_char(timestamp '2026-12-10 00:00:00' + i * interval '1 second', 'YYYY-MM-DD HH24:MI:SS')
)
FROM generate_series(1, 10000) i ORDER BY i`, envID); err != nil {
		t.Fatalf("seed 10000 host ledger entries: %v", err)
	}

	createGroup := func(name, pattern string) string {
		t.Helper()
		var out struct {
			ID string `json:"id"`
		}
		h.API(http.MethodPost, prefix+"/cmdb/dynamic-groups", map[string]any{
			"name":       name,
			"conditions": []map[string]string{{"field": "hostName", "op": "contains", "value": pattern}},
		}, http.StatusCreated, &out)
		return out.ID
	}

	gLatest := createGroup("最新边界行", "window-10000")
	gOldest := createGroup("最旧截断行", "window-00001")
	gPrefix := createGroup("全窗口前缀", "window-")

	assertWindowParity := func(label string, wantLatest, wantOldest int) {
		t.Helper()
		var hostList struct {
			Items []struct {
				HostName        string `json:"hostName"`
				LifecycleStatus string `json:"lifecycleStatus"`
			} `json:"items"`
		}
		h.API(http.MethodGet, prefix+"/hosts", nil, http.StatusOK, &hostList)
		if len(hostList.Items) != 10000 {
			t.Fatalf("%s: GET /hosts returned %d items, want 10000", label, len(hostList.Items))
		}
		hostsLatest, hostsOldest := 0, 0
		activeHosts := make([]string, 0, len(hostList.Items))
		for _, item := range hostList.Items {
			if item.LifecycleStatus == "retired" {
				continue
			}
			activeHosts = append(activeHosts, item.HostName)
			switch item.HostName {
			case "window-10000":
				hostsLatest++
			case "window-00001":
				hostsOldest++
			}
		}
		if hostsLatest != wantLatest || hostsOldest != wantOldest {
			t.Fatalf("%s: GET /hosts latest=%d (want %d), oldest=%d (want %d)", label, hostsLatest, wantLatest, hostsOldest, wantOldest)
		}

		var groupList struct {
			Items []struct {
				ID           string   `json:"id"`
				MatchedHosts []string `json:"matchedHosts"`
			} `json:"items"`
		}
		h.API(http.MethodGet, prefix+"/cmdb/dynamic-groups", nil, http.StatusOK, &groupList)
		byID := map[string][]string{}
		for _, g := range groupList.Items {
			byID[g.ID] = g.MatchedHosts
		}
		if len(byID[gLatest]) != wantLatest {
			t.Fatalf("%s: dynamic-groups latest matched=%v, want len %d (GET /hosts=%d)", label, byID[gLatest], wantLatest, hostsLatest)
		}
		if len(byID[gOldest]) != wantOldest {
			t.Fatalf("%s: dynamic-groups oldest matched=%v, want len %d (GET /hosts=%d)", label, byID[gOldest], wantOldest, hostsOldest)
		}
		slices.SortFunc(activeHosts, func(a, b string) int {
			if c := strings.Compare(strings.ToLower(a), strings.ToLower(b)); c != 0 {
				return c
			}
			return strings.Compare(a, b)
		})
		if !slices.Equal(byID[gPrefix], activeHosts) {
			t.Fatalf("%s: dynamic-groups prefix matched %d hosts != GET /hosts active %d hosts", label, len(byID[gPrefix]), len(activeHosts))
		}
	}

	assertWindowParity("all hosts listed", 1, 1)
}

func TestCMDBModelInstanceCountsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	read := func() map[string]int {
		var page struct {
			Items []struct {
				Code      string
				Instances int
			}
		}
		h.API("GET", "/api/v1/environments/"+h.EnvID+"/cmdb/models", nil, 200, &page)
		counts := map[string]int{}
		for _, item := range page.Items {
			counts[item.Code] = item.Instances
		}
		return counts
	}
	before := read()
	if before["m_tenant"] != 0 {
		t.Fatal("unexpected seeded enterprise")
	}
	for _, app := range []string{h.EnvServer().LegacyAppID(), "outside"} {
		_, err := h.EnvDB().Exec(`WITH hosts AS (
 INSERT INTO cmdb_instances(kind,id,payload) SELECT 'cmdb_host_t',$1||n,jsonb_build_object('id',$1||n,'appid',$1::text)
 FROM generate_series(1,2) n
 ), processes AS (
 INSERT INTO cmdb_processes(id,payload) VALUES($1,jsonb_build_object('id',$1::text,'appid',$1::text,'name','worker','hostIds','[]'::jsonb))
) INSERT INTO cmdb_topology_nodes(app_id,id,name,level,updated_by)
 SELECT $1,level,level,level,'test' FROM unnest('{business,cluster,module}'::text[]) level`, app)
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err := h.EnvDB().Exec(`INSERT INTO config_master_data(id,parent_id,name,level,updated_by) VALUES
 ('corp',null,'企业','enterprise','test'), ('east','corp','华东','region','test'), ('core','east','核心区','security_domain','test')`); err != nil {
		t.Fatal(err)
	}
	after := read()
	for code, n := range before {
		want := 1
		if code == "m_host" {
			want = 2
		}
		if after[code]-n != want {
			t.Errorf("%s: before=%d after=%d", code, n, after[code])
		}
	}
}
