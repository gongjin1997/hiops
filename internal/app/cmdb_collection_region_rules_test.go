package app

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"hiops/internal/agent"
	"hiops/internal/cmdb"
	"hiops/internal/delivery"
)

func TestHostCollectionDefaultOnProvenanceAndRegionRules(t *testing.T) {
	db := environmentTestDB(t)
	ctx := context.Background()

	s, err := New(ctx, db, Options{
		AdminPassword: testEnvironmentPassword,
		Delivery:      delivery.Options{CredentialKey: strings.Repeat("8a", 32)},
	})
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler(nil)
	api := httptest.NewServer(h)
	defer api.Close()

	admin := loginProjectionUser(t, h, "admin")

	// 1. Create ordered region rules in main environment.
	var rule1 map[string]any
	identityRequest(t, h, "POST", "/api/v1/environments/main/region-rules", map[string]any{
		"name":               "华东Web接入区",
		"priority":           10,
		"cidrs":              []string{"10.20.0.0/16"},
		"hostnamePatterns":   []string{"web-*"},
		"targetRegion":       "cn-east-1",
		"targetSecurityZone": "dmz",
		"targetTopologyNode": "topo-web",
	}, admin, 201, &rule1)
	rule1ID, _ := rule1["id"].(string)
	if rule1ID == "" {
		t.Fatalf("expected created rule id, got %+v", rule1)
	}

	var rule2 map[string]any
	identityRequest(t, h, "POST", "/api/v1/environments/main/region-rules", map[string]any{
		"name":               "华东应用区兜底",
		"priority":           20,
		"cidrs":              []string{"10.20.0.0/16"},
		"targetRegion":       "cn-east-1",
		"targetSecurityZone": "app",
		"targetTopologyNode": "topo-app",
	}, admin, 201, &rule2)

	// 2. Create two hosts in CMDB without region fields -> rule matching auto-classifies on creation.
	var hostCreateResp portalInput
	identityRequest(t, h, "POST", cmdb.Prefix+"/host", portalInput{
		"host_name":    "web-01",
		"host_innerip": "10.20.1.15",
	}, admin, 200, &hostCreateResp)
	host1Obj := mapField(hostCreateResp, "data")
	host1ID := portalText(host1Obj, "id")
	if host1ID == "" || portalText(host1Obj, "region_code") != "cn-east-1" || portalText(host1Obj, "security_area") != "dmz" || portalText(host1Obj, "topology_node") != "topo-web" {
		t.Fatalf("expected automatic region classification on create, got %+v", hostCreateResp)
	}

	// 3. Enroll web-01 as a Go Agent node and run agent WITHOUT HIOPS_AGENT_REPORT_INVENTORY env var (default ON).
	nodeToken := "p303-inventory-agent-token-0123456789"
	if _, err := db.Exec(`INSERT INTO nodes(id,project_id,name,address,environment,token_hash)
 VALUES('p303-node-1','main','web-01','10.20.1.15','staging',$1)`, tokenDigest(nodeToken)); err != nil {
		t.Fatal(err)
	}
	agentRoot := t.TempDir()
	if err := os.Chmod(agentRoot, 0700); err != nil {
		t.Fatal(err)
	}
	agentCtx, stopAgent := context.WithCancel(ctx)
	agentDone := make(chan error, 1)
	go func() {
		agentDone <- agent.Run(agentCtx, agent.Options{
			Root:              agentRoot,
			ServerURL:         api.URL,
			NodeID:            "p303-node-1",
			Token:             nodeToken,
			PollInterval:      30 * time.Millisecond,
			InventoryInterval: 100 * time.Millisecond,
		})
	}()
	shutdownAgent := sync.OnceFunc(func() {
		stopAgent()
		<-agentDone
	})
	defer shutdownAgent()

	loadHost := func(id string) map[string]any {
		t.Helper()
		var raw []byte
		if err := db.QueryRow(`SELECT payload FROM legacy_cmdb_documents WHERE kind='cmdb_host_t' AND id=$1`, id).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatal(err)
		}
		return doc
	}

	// Wait for default-on agent inventory collection (well within 5 minutes).
	deadline := time.Now().Add(8 * time.Second)
	var collected map[string]any
	for time.Now().Before(deadline) {
		doc := loadHost(host1ID)
		if doc["uname"] == runtime.GOARCH && doc["os_info"] == runtime.GOOS && doc["cpu"] != nil {
			collected = doc
			break
		}
		time.Sleep(40 * time.Millisecond)
	}
	if collected == nil {
		t.Fatalf("default-on agent did not populate system info in time; latest doc=%+v", loadHost(host1ID))
	}
	if engineeringInt(collected["memory_size"]) <= 0 {
		t.Fatalf("expected collected memory_size > 0, got %+v", collected["memory_size"])
	}
	sources, _ := collected["_field_sources"].(map[string]any)
	if mapField(sources, "os_info")["source"] != cmdb.FieldSourceCollected || mapField(sources, "region_code")["source"] != cmdb.FieldSourceCollected {
		t.Fatalf("expected collected provenance on os_info and region_code, got %+v", sources)
	}

	// 4. Manually override os_info and region_code via CMDB PUT /host -> wait for another collection cycle -> verify manual values are NOT overwritten!
	var putResp portalInput
	identityRequest(t, h, "PUT", cmdb.Prefix+"/host", portalInput{
		"id":          host1ID,
		"os_info":     "Manual-OS-Enterprise",
		"region_code": "cn-manual-zone",
	}, admin, 200, &putResp)
	if putResp["status"] != float64(200) {
		t.Fatalf("manual host update failed: %+v", putResp)
	}
	// Let agent send at least 2 more inventory reports (InventoryInterval=100ms).
	time.Sleep(350 * time.Millisecond)
	afterManual := loadHost(host1ID)
	if afterManual["os_info"] != "Manual-OS-Enterprise" || afterManual["region_code"] != "cn-manual-zone" {
		t.Fatalf("agent collection overwrote manual host fields: os_info=%v region_code=%v", afterManual["os_info"], afterManual["region_code"])
	}
	// Stop the 100ms background inventory loop before mutating region rules so
	// an asynchronous collection report cannot race with the preview-only assertion.
	shutdownAgent()

	// 5. Update rule1 targetRegion & targetSecurityZone -> preview reclassify -> apply reclassify.
	var updatedRule map[string]any
	identityRequest(t, h, "PUT", "/api/v1/environments/main/region-rules/"+rule1ID, map[string]any{
		"name":               "华东Web接入区",
		"priority":           10,
		"cidrs":              []string{"10.20.0.0/16"},
		"hostnamePatterns":   []string{"web-*"},
		"targetRegion":       "cn-south-1",
		"targetSecurityZone": "edge-dmz",
		"targetTopologyNode": "topo-edge-web",
	}, admin, 200, &updatedRule)

	var preview cmdb.ReclassifyReport
	identityRequest(t, h, "POST", "/api/v1/environments/main/region-rules/reclassify/preview", map[string]any{}, admin, 200, &preview)
	if !preview.Preview || preview.MatchedHosts != 1 || preview.UpdatedHosts != 1 || len(preview.Items) != 1 {
		t.Fatalf("unexpected reclassify preview: %+v", preview)
	}
	if preview.Items[0].After["region_code"] != "cn-manual-zone" || preview.Items[0].After["security_area"] != "edge-dmz" || preview.Items[0].After["topology_node"] != "topo-edge-web" {
		t.Fatalf("unexpected preview diff: %+v", preview.Items[0])
	}
	// Preview must NOT write DB
	beforeApply := loadHost(host1ID)
	if beforeApply["security_area"] != "dmz" {
		t.Fatalf("reclassify preview mutated DB: %v", beforeApply["security_area"])
	}

	// Apply reclassify -> updates non-manual security_area/topology_node, preserves manual region_code!
	var applied cmdb.ReclassifyReport
	identityRequest(t, h, "POST", "/api/v1/environments/main/region-rules/reclassify/apply", map[string]any{}, admin, 200, &applied)
	if applied.Preview || applied.UpdatedHosts != 1 {
		t.Fatalf("unexpected reclassify apply result: %+v", applied)
	}
	afterApply := loadHost(host1ID)
	if afterApply["region_code"] != "cn-manual-zone" || afterApply["security_area"] != "edge-dmz" || afterApply["topology_node"] != "topo-edge-web" {
		t.Fatalf("reclassify apply did not match expectations: %+v", afterApply)
	}
}
