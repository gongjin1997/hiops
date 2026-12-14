package catalog_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"hiops/internal/testkit/sampleproduct"
)

func createSecondTestEnv(t *testing.T, h *sampleproduct.ClusterHarness, name string) string {
	t.Helper()
	var envResp struct {
		ID string `json:"id"`
	}
	h.API(http.MethodPost, "/api/v1/system/environments", map[string]any{
		"name":      name,
		"class":     "staging",
		"stageRoot": filepath.Join(t.TempDir(), "stage-"+name),
	}, http.StatusCreated, &envResp)
	if envResp.ID == "" {
		t.Fatalf("expected non-empty environment id for %s", name)
	}
	return envResp.ID
}

func TestCMDBV1ListModelsBuiltinCompatPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	envID := h.EnvID

	// 1. Built-in 8 models seeded on environment creation must expose name/code/groupName while preserving legacy fields.
	var list struct {
		Items []map[string]any `json:"items"`
		Total int              `json:"total"`
	}
	h.API(http.MethodGet, fmt.Sprintf("/api/v1/environments/%s/cmdb/models?pageSize=200", envID), nil, http.StatusOK, &list)

	wantBuiltins := map[string]struct {
		name       string
		modelGroup string
		groupName  string
	}{
		"m_module":        {name: "模块", modelGroup: "t_biz", groupName: "业务拓扑"},
		"m_set":           {name: "集群", modelGroup: "t_biz", groupName: "业务拓扑"},
		"m_biz":           {name: "业务", modelGroup: "t_org", groupName: "组织架构"},
		"m_process":       {name: "进程", modelGroup: "t_biz", groupName: "业务拓扑"},
		"m_tenant":        {name: "企业", modelGroup: "t_org", groupName: "组织架构"},
		"m_region":        {name: "区域", modelGroup: "t_org", groupName: "组织架构"},
		"m_security_area": {name: "安全域", modelGroup: "t_org", groupName: "组织架构"},
		"m_host":          {name: "主机", modelGroup: "t_host", groupName: "主机管理"},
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
		// Legacy fields must be preserved unchanged.
		if got["uniqueId"] != code {
			t.Fatalf("model %s: legacy uniqueId=%v, want %q", code, got["uniqueId"], code)
		}
		if got["modelName"] != want.name {
			t.Fatalf("model %s: legacy modelName=%v, want %q", code, got["modelName"], want.name)
		}
		if got["modelGroup"] != want.modelGroup {
			t.Fatalf("model %s: legacy modelGroup=%v, want %q", code, got["modelGroup"], want.modelGroup)
		}
		if got["appid"] != "cmdb_system" {
			t.Fatalf("model %s: legacy appid=%v, want cmdb_system", code, got["appid"])
		}
	}

	// 2. Custom v1 model, legacy custom-group fallback, empty/null-safe row, and foreign appid isolation.
	h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/cmdb/models", envID), map[string]any{
		"code":        "Ledger_82",
		"name":        "样例账务库",
		"groupName":   "数据库资源",
		"description": "P6-09 兼容模型",
	}, http.StatusCreated, nil)

	envDB := h.EnvDB()
	if _, err := envDB.Exec(`INSERT INTO cmdb_models(id, payload) VALUES
		('legacy-fallback-82', jsonb_build_object('id','legacy-fallback-82','uniqueId','m_custom_legacy','modelName','遗留扩展模型','modelGroup','t_unmapped_group','appid',$1::text)),
		('legacy-blank-82', jsonb_build_object('id','legacy-blank-82','name',NULL,'code',NULL,'appid',$1::text)),
		('foreign-model-82', '{"id":"foreign-model-82","uniqueId":"m_foreign","modelName":"跨环境泄漏","appid":"other-env-appid"}'::jsonb)`, envID); err != nil {
		t.Fatalf("seed legacy models: %v", err)
	}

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
			if item["name"] != "样例账务库" || item["groupName"] != "数据库资源" || item["uniqueId"] != "Ledger_82" {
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
	legacy := byID["legacy-fallback-82"]
	if legacy == nil || legacy["code"] != "m_custom_legacy" || legacy["name"] != "遗留扩展模型" || legacy["groupName"] != "t_unmapped_group" || legacy["modelGroup"] != "t_unmapped_group" {
		t.Fatalf("unexpected legacy fallback model: %#v", legacy)
	}
	blank := byID["legacy-blank-82"]
	if blank == nil || blank["name"] != "" || blank["code"] != "" {
		t.Fatalf("expected blank-safe strings for null legacy model, got %#v", blank)
	}
}

func TestCMDBV1ListTopologyBuiltinAndTreeCompatPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	envID := h.EnvID

	// 1. Fresh environment must expose initial idle group with name="空闲分组" while keeping objName/objId/instId/groupType.
	var list struct {
		Items []map[string]any `json:"items"`
		Total int              `json:"total"`
	}
	h.API(http.MethodGet, fmt.Sprintf("/api/v1/environments/%s/cmdb/topology", envID), nil, http.StatusOK, &list)
	var idleNode map[string]any
	for _, n := range list.Items {
		if n["objName"] == "空闲分组" {
			idleNode = n
			break
		}
	}
	if idleNode == nil {
		t.Fatalf("expected initial seeded idle group in topology list, got %#v", list.Items)
	}
	if idleNode["name"] != "空闲分组" {
		t.Fatalf("expected initial idle group name='空闲分组', got %#v", idleNode["name"])
	}
	if idleNode["objId"] != "m_tenant" || idleNode["appid"] != "cmdb_system" || idleNode["instId"] == "" {
		t.Fatalf("legacy fields not preserved on idle group: %#v", idleNode)
	}
	if _, hasLevel := idleNode["level"]; hasLevel && idleNode["level"] != "" {
		t.Fatalf("idle group m_tenant should not be forced into a business level, got %#v", idleNode["level"])
	}

	// 2. Create canonical v1 business -> cluster -> module nodes plus legacy migrated/nested BizGroup tree nodes.
	var biz, cluster, mod struct {
		ID string `json:"id"`
	}
	h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/cmdb/topology", envID), map[string]any{
		"name":        "交易业务",
		"level":       "business",
		"description": "核心交易",
	}, http.StatusCreated, &biz)
	h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/cmdb/topology", envID), map[string]any{
		"name":     "东区集群",
		"parentId": biz.ID,
		"level":    "cluster",
	}, http.StatusCreated, &cluster)
	h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/cmdb/topology", envID), map[string]any{
		"name":     "记账模块",
		"parentId": cluster.ID,
		"level":    "module",
	}, http.StatusCreated, &mod)

	envDB := h.EnvDB()
	legacyTreePayload := map[string]any{
		"id":        "legacy-biz-tree-82",
		"instId":    "inst-root-82",
		"instName":  "legacy-root",
		"objId":     "m_biz",
		"objName":   "遗留业务树根",
		"appid":     envID,
		"type":      1,
		"groupType": 1,
		"child": []map[string]any{
			{
				"instId":   "inst-child-82",
				"instName": "遗留集群子节点",
				"objId":    "m_set",
				"child": []map[string]any{
					{
						"instId":  "inst-leaf-82",
						"objId":   "m_module",
						"objName": "遗留模块叶节点",
					},
				},
			},
		},
	}
	legacyRaw, _ := json.Marshal(legacyTreePayload)
	if _, err := envDB.Exec(`INSERT INTO cmdb_topology_nodes(id, payload) VALUES
		('legacy-biz-tree-82', $1::jsonb),
		('legacy-null-node-82', jsonb_build_object('id','legacy-null-node-82','name',NULL,'appid',$2::text)),
		('foreign-topo-82', '{"id":"foreign-topo-82","name":"跨环境拓扑","appid":"other-env-appid"}'::jsonb)`, string(legacyRaw), envID); err != nil {
		t.Fatalf("seed legacy topology nodes: %v", err)
	}

	list.Items = nil
	h.API(http.MethodGet, fmt.Sprintf("/api/v1/environments/%s/cmdb/topology", envID), nil, http.StatusOK, &list)
	byID := map[string]map[string]any{}
	for _, n := range list.Items {
		id, _ := n["id"].(string)
		if _, ok := n["name"].(string); !ok {
			t.Fatalf("topology node %s has non-string name: %#v", id, n["name"])
		}
		byID[id] = n
	}
	if _, leaked := byID["foreign-topo-82"]; leaked {
		t.Fatal("foreign appid topology node leaked into current environment topology list")
	}
	if byID[mod.ID] == nil || byID[mod.ID]["name"] != "记账模块" || byID[mod.ID]["parentId"] != cluster.ID || byID[mod.ID]["level"] != "module" {
		t.Fatalf("unexpected v1 module node: %#v", byID[mod.ID])
	}
	if byID["legacy-null-node-82"] == nil || byID["legacy-null-node-82"]["name"] != "" {
		t.Fatalf("expected string fallback on null topology node, got %#v", byID["legacy-null-node-82"])
	}

	legacyNode := byID["legacy-biz-tree-82"]
	if legacyNode == nil {
		t.Fatal("missing legacy-biz-tree-82 in topology list")
	}
	if legacyNode["name"] != "遗留业务树根" || legacyNode["level"] != "business" || legacyNode["objName"] != "遗留业务树根" || legacyNode["instName"] != "legacy-root" {
		t.Fatalf("unexpected normalized legacy root node: %#v", legacyNode)
	}
	children, ok := legacyNode["child"].([]any)
	if !ok || len(children) != 1 {
		t.Fatalf("expected 1 nested child node, got %#v", legacyNode["child"])
	}
	child0, _ := children[0].(map[string]any)
	if child0["name"] != "遗留集群子节点" || child0["level"] != "cluster" || child0["instName"] != "遗留集群子节点" {
		t.Fatalf("unexpected normalized child0: %#v", child0)
	}
	grandChildren, ok := child0["child"].([]any)
	if !ok || len(grandChildren) != 1 {
		t.Fatalf("expected 1 nested grandchild node, got %#v", child0["child"])
	}
	leaf0, _ := grandChildren[0].(map[string]any)
	if leaf0["name"] != "遗留模块叶节点" || leaf0["level"] != "module" || leaf0["objName"] != "遗留模块叶节点" {
		t.Fatalf("unexpected normalized leaf0: %#v", leaf0)
	}
}

func TestCMDBV1DynamicGroupsHostLedgerPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	envA := h.EnvID
	envB := createSecondTestEnv(t, h, "p609-cross-env")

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

	// 2. Offline & disabled Go Agent linked to active host ledger entries, plus an orphan online node_agents-only row.
	offlineHostID := createHost(envA, "pool82-offline", "192.0.2.110", "active")
	disabledHostID := createHost(envA, "pool82-disabled", "192.0.2.111", "active")
	if _, err := h.DB.Exec(`INSERT INTO node_agents(id, project_id, name, address, environment, token_hash, host_asset_id, last_seen, disabled_at, retired_at) VALUES
		('na-offline-82', $1, 'pool82-offline', '192.0.2.110', 'staging', '', $2, now() - interval '2 hours', NULL, NULL),
		('na-disabled-82', $1, 'pool82-disabled', '192.0.2.111', 'staging', '', $3, now(), now(), NULL),
		('na-orphan-82', $1, 'pool82-agent-only', '192.0.2.112', 'staging', '', '', now(), NULL, NULL)`,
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
		"status": "retired",
		"reason": "P6-09 退役校验",
	}, http.StatusOK, nil)

	retCMDBOnlyID := createHost(envA, "ret82-cmdb-only", "192.0.2.121", "active")
	if _, err := h.DB.Exec(`INSERT INTO node_agents(id, project_id, name, address, environment, token_hash, host_asset_id, last_seen, retired_at)
		VALUES ('na-ret-cmdb-only-82', $1, 'ret82-cmdb-only', '192.0.2.121', 'staging', '', $2, now(), NULL)`, envA, retCMDBOnlyID); err != nil {
		t.Fatalf("insert active agent for cmdb-retired host: %v", err)
	}
	if _, err := envADB.Exec(`UPDATE cmdb_instances SET payload = payload || '{"lifecycle_status":"retired","retired_at":"2026-12-13T00:00:00Z"}'::jsonb WHERE kind='cmdb_host_t' AND id=$1`, retCMDBOnlyID); err != nil {
		t.Fatalf("mark cmdb host retired: %v", err)
	}

	retNodeOnlyID := createHost(envA, "ret82-node-only", "192.0.2.122", "active")
	if _, err := h.DB.Exec(`INSERT INTO node_agents(id, project_id, name, address, environment, token_hash, host_asset_id, last_seen, retired_at)
		VALUES ('na-ret-node-only-82', $1, 'ret82-node-only', '192.0.2.122', 'staging', '', $2, now(), now())`, envA, retNodeOnlyID); err != nil {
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

	// 5. Same-name hosts in the same environment (legacy/migrated data cases):
	//    (a) one retired row (+ retired node_agents at .140) and one active unenrolled row at .141 with identical host_name
	//    (b) two active host ledger rows with identical host_name at .142 and .143
	if _, err := envADB.Exec(`INSERT INTO cmdb_instances(kind, id, payload) VALUES
		('cmdb_host_t', 'same82-ret-row', jsonb_build_object('id','same82-ret-row','appid',$1::text,'host_name','same82-ret-act','host_innerip','192.0.2.140','lifecycle_status','retired','retired_at','2026-12-13T00:00:00Z')),
		('cmdb_host_t', 'same82-act-row', jsonb_build_object('id','same82-act-row','appid',$1::text,'host_name','same82-ret-act','host_innerip','192.0.2.141','lifecycle_status','active')),
		('cmdb_host_t', 'same82-dup-1',   jsonb_build_object('id','same82-dup-1','appid',$1::text,'host_name','same82-two-active','host_innerip','192.0.2.142','lifecycle_status','active')),
		('cmdb_host_t', 'same82-dup-2',   jsonb_build_object('id','same82-dup-2','appid',$1::text,'host_name','same82-two-active','host_innerip','192.0.2.143','lifecycle_status','active'))`, envA); err != nil {
		t.Fatalf("insert same-name host ledger rows: %v", err)
	}
	if _, err := h.DB.Exec(`INSERT INTO node_agents(id, project_id, name, address, environment, token_hash, host_asset_id, retired_at)
		VALUES ('na-same-ret-82', $1, 'same82-ret-act', '192.0.2.140', 'staging', '', 'same82-ret-row', now())`, envA); err != nil {
		t.Fatalf("insert retired node for same82-ret-row: %v", err)
	}

	// Create dynamic groups in envA & envB, plus a legacy groupName row in envA.
	createGroup := func(env, name, field, pattern string) string {
		t.Helper()
		var out struct {
			ID string `json:"id"`
		}
		h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/cmdb/dynamic-groups", env), map[string]any{
			"name":         name,
			"matchField":   field,
			"matchPattern": pattern,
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

	if _, err := envADB.Exec(`INSERT INTO cmdb_dynamic_groups(id, payload) VALUES
		('legacy-dg-82', jsonb_build_object('id','legacy-dg-82','groupName','遗留动态分组','appId',$1::text,'matchField','hostName','matchPattern','web82-one'))`, envA); err != nil {
		t.Fatalf("insert legacy dynamic group: %v", err)
	}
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
	assertEqual("matchField=address matches host_innerip", matchedOf(groupsA, gAddr), []string{"web82-one"})

	legacyDG := groupsA["legacy-dg-82"]
	if legacyDG == nil || legacyDG["name"] != "遗留动态分组" || legacyDG["groupName"] != "遗留动态分组" {
		t.Fatalf("expected legacy dynamic group name compatibility, got %#v", legacyDG)
	}
	assertEqual("legacy dynamic group matchedHosts", matchedOf(groupsA, "legacy-dg-82"), []string{"web82-one"})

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
	assertEqual("empty pattern matches exact non-retired host ledger set from GET /hosts", matchedOf(groupsA, gAll), expectedActive)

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
		"status": "retired",
		"reason": "动态退役校验",
	}, http.StatusOK, nil)
	// (b) Retire dup82-shared in envB -> envB drops it while envA still matches its own dup82-shared!
	h.API(http.MethodPut, fmt.Sprintf("/api/v1/environments/%s/hosts/%s/lifecycle", envB, envBSharedID), map[string]any{
		"status": "retired",
		"reason": "跨环境B退役校验",
	}, http.StatusOK, nil)

	groupsAAfterB := readGroups(envA)
	groupsBAfterB := readGroups(envB)
	assertEqual("envA drops newly retired ret82-transition", matchedOf(groupsAAfterB, gRet), []string{})
	assertEqual("envA retains its own dup82-shared after envB retires same name", matchedOf(groupsAAfterB, gSharedA), []string{"dup82-shared"})
	assertEqual("envB drops its retired dup82-shared", matchedOf(groupsBAfterB, gSharedB), []string{})

	// (c) Retire dup82-shared in envA too -> envA now returns empty.
	h.API(http.MethodPut, fmt.Sprintf("/api/v1/environments/%s/hosts/%s/lifecycle", envA, envASharedID), map[string]any{
		"status": "retired",
		"reason": "跨环境A退役校验",
	}, http.StatusOK, nil)
	groupsAAfterA := readGroups(envA)
	assertEqual("envA drops its retired dup82-shared", matchedOf(groupsAAfterA, gSharedA), []string{})
}

func TestCMDBV1DynamicGroupsHostLedgerWindowOrderPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	envID := h.EnvID
	envDB := h.EnvDB()
	prefix := fmt.Sprintf("/api/v1/environments/%s", envID)

	// Seed 10,000 active unenrolled host ledger entries (exceeding catalog.SearchLimit = 9999)
	// with monotonically increasing last_updated_date so the newest row is window-10000 and
	// the oldest row is window-00001.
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
			"name":         name,
			"matchField":   "hostName",
			"matchPattern": pattern,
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
		if len(hostList.Items) != 9999 {
			t.Fatalf("%s: GET /hosts returned %d items, want 9999", label, len(hostList.Items))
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

	// 1. Default DESC ordering keeps newest window-10000 and drops oldest window-00001 in both APIs.
	assertWindowParity("desc_latest_in_oldest_out", 1, 0)

	// 2. NULLS LAST boundary: remove last_updated_date on window-10000 -> window-10000 falls out
	//    and window-00001 re-enters the 9,999 window in both GET /hosts and GET /cmdb/dynamic-groups.
	if _, err := envDB.Exec(`UPDATE cmdb_instances SET payload = payload - 'last_updated_date' WHERE kind='cmdb_host_t' AND id='win-10000'`); err != nil {
		t.Fatalf("clear last_updated_date on win-10000: %v", err)
	}
	assertWindowParity("nulls_last_drops_null_reincludes_oldest", 0, 1)
}
