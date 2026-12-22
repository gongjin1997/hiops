package app_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"hiops/internal/agent"
	"hiops/internal/cmdb"
	"hiops/internal/configcenter"

	"hiops/internal/exec"
	"hiops/internal/httpx"
	"hiops/internal/node/salt"

	"hiops/internal/cmdb/catalog"
	"hiops/internal/cmdb/host"
	"hiops/internal/delivery/wire"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// --- from host_asset_aggregation_test.go ---
func TestHostAssetAggregationMasterDataMigrationAndRetireGuards(t *testing.T) {
	ctx := context.Background()
	db := environmentTestDB(t)
	s, err := New(ctx, db, Options{AdminPassword: testEnvironmentPassword})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	envDB := mainEnvDB(t, s)
	rawHandler := historicalHandler(t, s)
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Content-Type") == "" {
			r.Header.Set("Content-Type", "application/json")
		}
		rawHandler.ServeHTTP(w, r)
	})
	admin := loginProjectionUser(t, h, "admin")

	// =========================================================================
	// 1. Single Master Data Source & Deletion Protection (方案 6.13)
	// =========================================================================
	metaSave := func(name, typ, code, parentID string) string {
		t.Helper()
		var out map[string]any
		identityRequest(t, h, "POST", configcenter.MetadataPrefix+"/save", map[string]any{
			"sourceName": name,
			"sourceType": typ,
			"sourceObj":  map[string]any{"data": code},
			"parentId":   parentID,
			"parentCode": parentID,
			"isUsed":     "yes",
		}, admin, 200, &out)
		if out["code"] != "200" {
			t.Fatalf("metasource save failed: %+v", out)
		}
		id, _ := out["data"].(string)
		if id == "" {
			t.Fatalf("missing sourceId in %+v", out)
		}
		return id
	}
	entID := metaSave("汉得集团", "enterprise", "hand-ent", "default")
	regID := metaSave("华东一区", "region", "cn-east-1", entID)
	zoneID := metaSave("生产核心域", "security_domain", "prod-core", regID)

	// Legacy pushCmdb and receiveMainData channels are deleted; legacy_cmdb_push table is dropped.
	identityRequest(t, h, "POST", configcenter.MetadataPrefix+"/pushCmdb", map[string]any{"sourceId": entID}, admin, 404, nil)
	identityRequest(t, h, "POST", cmdb.Prefix+"/modelinstance/receiveMainData", map[string]any{}, admin, 404, nil)
	var pushExists bool
	if err := db.QueryRow(`SELECT to_regclass('legacy_cmdb_push') IS NOT NULL`).Scan(&pushExists); err != nil || pushExists {
		t.Fatalf("expected legacy_cmdb_push to be dropped, exists=%v err=%v", pushExists, err)
	}

	// CMDB reads enterprise/region/security_domain directly from master data with 0 CMDB copies.
	var srcTree map[string]any
	identityRequest(t, h, "GET", cmdb.Prefix+"/sourcemanager", nil, admin, 200, &srcTree)
	if ownMasterDataSources(srcTree) != 1 {
		t.Fatalf("expected sourcemanager to return 1 enterprise directly from master data, got %+v", srcTree)
	}
	var cmdbCopies int
	if err := envDB.QueryRow(`SELECT count(*) FROM cmdb_instances WHERE kind IN ('cmdb_m_tenant_t','cmdb_m_region_t','cmdb_m_security_area_t')`).Scan(&cmdbCopies); err != nil || cmdbCopies != 0 {
		t.Fatalf("expected 0 CMDB master-data copies, got %d (%v)", cmdbCopies, err)
	}
	// Direct mutation of m_tenant via CMDB modelinstance is rejected.
	var rejectMaster map[string]any
	identityRequest(t, h, "POST", cmdb.Prefix+"/modelinstance", map[string]any{
		"model_id": "m_tenant", "obj_name": "非法副本", "account_id": "bad", "association_type": "m_region_bk_mainline_m_tenant",
	}, admin, 200, &rejectMaster)
	if rejectMaster["status"] == float64(200) {
		t.Fatalf("expected CMDB m_tenant creation to be rejected, got %+v", rejectMaster)
	}

	// Region rule directly references master-data sourceIds (resolving code or ID).
	var ruleResp map[string]any
	identityRequest(t, h, "POST", "/api/v1/environments/main/region-rules", map[string]any{
		"name":               "核心生产归类规则",
		"priority":           10,
		"cidrs":              []string{"10.88.0.0/16"},
		"targetRegion":       "cn-east-1",
		"targetSecurityZone": zoneID,
	}, admin, 201, &ruleResp)
	ruleID, _ := ruleResp["id"].(string)
	if ruleResp["targetRegion"] != regID || ruleResp["targetSecurityZone"] != zoneID {
		t.Fatalf("expected region rule to store canonical master-data sourceIds (%s, %s), got %+v", regID, zoneID, ruleResp)
	}

	// Create host via unified /api/v1/environments/main/hosts -> auto-classified to master-data IDs.
	var hostView host.HostAssetView
	identityRequest(t, h, "POST", "/api/v1/environments/main/hosts", map[string]any{
		"hostName":        "core-app-01",
		"address":         "10.88.1.10",
		"lifecycleStatus": "planned",
	}, admin, 201, &hostView)
	if hostView.ID == "" || hostView.LifecycleStatus != catalog.HostLifecyclePlanned || hostView.RegionID != regID || hostView.SecurityZoneID != zoneID {
		t.Fatalf("unexpected unified host asset: %+v", hostView)
	}

	// Attempting to delete referenced enterprise/region/security_domain MUST fail and list referencing host & rule!
	for _, delID := range []string{zoneID, regID, entID} {
		var delOut map[string]any
		identityRequest(t, h, "POST", configcenter.MetadataPrefix+"/delete", map[string]any{"sourceId": delID}, admin, 200, &delOut)
		if delOut["code"] == "200" {
			t.Fatalf("expected deleting referenced master-data node %s to be blocked, got %+v", delID, delOut)
		}
		msg, _ := delOut["msg"].(string)
		if msg == "" || !containsAll(msg, "core-app-01", "核心生产归类规则") {
			t.Fatalf("expected deletion block message to list host and region rule, got %q", msg)
		}
	}

	// Test MigrateCMDBMasterDataCopiesToConfigCenterTx with an extra legacy CMDB copy.
	tx, err := envDB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO cmdb_instances(kind,id,payload) VALUES
		('cmdb_m_tenant_t','old-t1','{"id":"old-t1","inst_id":"old-t1","appid":"main","obj_name":"汉得集团","account_id":"hand-ent"}'),
		('cmdb_m_region_t','old-r-extra','{"id":"old-r-extra","inst_id":"old-r-extra","appid":"main","obj_name":"华北备区","account_id":"cn-north-1","belong":"old-t1"}'),
		('cmdb_m_security_area_t','old-z-extra','{"id":"old-z-extra","inst_id":"old-z-extra","appid":"main","obj_name":"灾备域","account_id":"dr-zone","belong":"old-r-extra"}'),
		('cmdb_host_t','legacy-copy-host','{"id":"legacy-copy-host","appid":"main","host_name":"dr-host-01","host_innerip":"10.99.1.5","group_id":"old-z-extra"}')`); err != nil {
		t.Fatal(err)
	}
	mdReport, err := catalog.MigrateCMDBMasterDataCopiesToConfigCenterTx(ctx, tx, "main", "main", "admin")
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if len(mdReport.AddedMasterNodes) != 2 || mdReport.UpdatedHosts < 1 || mdReport.DeletedCMDBCopies != 3 {
		t.Fatalf("unexpected master data migration report: %+v", mdReport)
	}
	if err := envDB.QueryRow(`SELECT count(*) FROM cmdb_instances WHERE kind IN ('cmdb_m_tenant_t','cmdb_m_region_t','cmdb_m_security_area_t')`).Scan(&cmdbCopies); err != nil || cmdbCopies != 0 {
		t.Fatalf("expected 0 CMDB master-data copies after migration, got %d (%v)", cmdbCopies, err)
	}
	var migratedHostRegion, migratedHostZone string
	if err := envDB.QueryRow(`SELECT coalesce(payload->>'region_id',''), coalesce(payload->>'security_area_id','') FROM cmdb_instances WHERE kind='cmdb_host_t' AND id='legacy-copy-host'`).Scan(&migratedHostRegion, &migratedHostZone); err != nil {
		t.Fatal(err)
	}
	if migratedHostRegion != "old-r-extra" || migratedHostZone != "old-z-extra" {
		t.Fatalf("expected migrated host to point at master-data IDs, got region=%q zone=%q", migratedHostRegion, migratedHostZone)
	}

	// =========================================================================
	// 2. Native Inventory Governance Migration & Model Constraints (方案 6.1)
	// =========================================================================
	// Seed a Go Agent node, Salt master + minion binding, and full native inventory records.
	goToken := "p404-node-token-0123456789abcdef"
	if _, err := db.Exec(`INSERT INTO node_agents(id,project_id,name,address,environment,token_hash,last_seen) VALUES
 ('node-p404-host','main','core-app-01','10.88.1.10','staging',$1,now()),
 ('node-p404-native','main','native-host-01','10.88.2.20','staging',$1,now())`, tokenDigest(goToken)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`
INSERT INTO cmdb_inventory_groups(project_id,id,tree,parent_id,name) VALUES
 ('main','inv-biz-root','business',NULL,'支付业务'),
 ('main','inv-biz-set','business','inv-biz-root','清算集群'),
 ('main','inv-biz-mod','business','inv-biz-set','网关模块'),
 ('main','inv-res-ent','resource',NULL,'原生企业'),
 ('main','inv-res-reg','resource','inv-res-ent','原生区域'),
 ('main','inv-res-zone','resource','inv-res-reg','原生安全域');
INSERT INTO cmdb_inventory_models(project_id,id,name,fields) VALUES
 ('main','mod-host','服务器主机','[{"key":"rack","type":"text","required":true},{"key":"cores","type":"number","required":false}]'),
 ('main','mod-switch','网络交换机','[{"key":"vendor","type":"text","required":true},{"key":"ports","type":"number","required":true},{"key":"managed","type":"boolean","required":true}]');
INSERT INTO cmdb_inventory_assets(project_id,id,model_id,name,external_key,environment,business_group,resource_group,node_id,attrs,revision) VALUES
 ('main','inv-asset-host-1','mod-host','native-host-01','ext-host-1','staging','inv-biz-mod','inv-res-zone','node-p404-native','{"rack":"R01","cores":16}',2),
 ('main','inv-asset-sw-1','mod-switch','core-sw-01','ext-sw-1','staging','inv-biz-mod','inv-res-zone',NULL,'{"vendor":"H3C","ports":48,"managed":true}',1);
INSERT INTO cmdb_inventory_assets(project_id,id,model_id,name,external_key,environment,business_group,resource_group,node_id,attrs,revision,retired_at) VALUES
 ('main','inv-asset-host-retired','mod-host','retired-native-01','ext-host-ret','staging','inv-biz-mod','inv-res-zone',NULL,'{"rack":"R99","ip":"10.88.2.99"}',3,now());
CREATE TABLE IF NOT EXISTS inventory_history(seq bigserial PRIMARY KEY,project_id text NOT NULL,object_id text NOT NULL,actor text NOT NULL,action text NOT NULL,reason text NOT NULL,revision integer NOT NULL,at timestamptz NOT NULL DEFAULT now());
INSERT INTO inventory_history(project_id,object_id,actor,action,reason,revision) VALUES
 ('main','inv-asset-host-1','initial-admin','asset.create','初始化核心主机',1),
 ('main','inv-asset-sw-1','initial-admin','asset.create','登记核心交换机',1);`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = db.Exec(`DROP TABLE IF EXISTS inventory_history`) })

	// Seed a Salt master and Salt-managed host + binding to verify Salt channel backfill.
	var saltHostView host.HostAssetView
	identityRequest(t, h, "POST", "/api/v1/environments/main/hosts", map[string]any{
		"hostName": "salt-app-01",
		"address":  "10.88.3.30",
	}, admin, 201, &saltHostView)
	var masterID int64
	if err := envDB.QueryRow(`INSERT INTO node_salt_masters(address,endpoint,username,secret,properties,creator,updater)
		VALUES('10.88.3.1'::inet,'https://salt.internal:8000','salt','\x00'::bytea,'{}'::jsonb,'initial-admin','initial-admin') RETURNING id`).Scan(&masterID); err != nil {
		t.Fatal(err)
	}
	if _, err := envDB.Exec(`UPDATE cmdb_instances SET payload = payload || jsonb_build_object('pip',$2::text) WHERE kind='cmdb_host_t' AND id=$1`,
		saltHostView.ID, strconv.FormatInt(masterID, 10)); err != nil {
		t.Fatal(err)
	}
	if _, err := envDB.Exec(`INSERT INTO node_salt_minion_bindings(app_id,asset_id,host_name,host_ip,master_id,minion_id,actor)
		VALUES('main',$1,'salt-app-01','10.88.3.30',$2,'minion-salt-01','initial-admin')`, saltHostView.ID, masterID); err != nil {
		t.Fatal(err)
	}

	// Run native inventory migration TWICE to verify full idempotency.
	runMig := func() *host.NativeInventoryMigrationReport {
		t.Helper()
		migTx, err := envDB.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		rep, err := host.MigrateNativeInventoryToCMDBTx(ctx, migTx, migTx, "main", "main", "initial-admin")
		if err != nil {
			_ = migTx.Rollback()
			t.Fatal(err)
		}
		if err := migTx.Commit(); err != nil {
			t.Fatal(err)
		}
		return rep
	}
	rep1 := runMig()
	if rep1.MigratedModels != 2 || rep1.MigratedColumns != 5 || rep1.MigratedBizNodes != 3 ||
		rep1.MigratedResNodes != 3 || rep1.MigratedHostAssets != 2 || rep1.MigratedInstances != 1 ||
		rep1.MigratedHistories != 2 || rep1.LinkedGoNodes < 1 || rep1.LinkedSaltBindings != 1 {
		t.Fatalf("unexpected first migration report: %+v", rep1)
	}
	rep2 := runMig()
	if rep2.MigratedModels != 0 || rep2.MigratedColumns != 0 || rep2.MigratedHostAssets != 0 ||
		rep2.MigratedInstances != 0 || rep2.MigratedHistories != 0 {
		t.Fatalf("expected second migration run to be idempotent, got %+v", rep2)
	}

	// Verify migrated custom model enforces required fields & strict types on CMDB /modelinstance!
	var missingReq map[string]any
	identityRequest(t, h, "POST", cmdb.Prefix+"/modelinstance", map[string]any{
		"model_id": "inv_mod_switch", "obj_name": "sw-bad-req", "account_id": "sw-bad-req",
		"ports": 24, "managed": true,
	}, admin, 200, &missingReq)
	if missingReq["status"] == float64(200) {
		t.Fatalf("expected missing required field vendor to be rejected, got %+v", missingReq)
	}
	var badType map[string]any
	identityRequest(t, h, "POST", cmdb.Prefix+"/modelinstance", map[string]any{
		"model_id": "inv_mod_switch", "obj_name": "sw-bad-bool", "account_id": "sw-bad-bool",
		"vendor": "Cisco", "ports": 24, "managed": "not-a-bool",
	}, admin, 200, &badType)
	if badType["status"] == float64(200) {
		t.Fatalf("expected invalid boolean type to be rejected, got %+v", badType)
	}
	var goodInst map[string]any
	identityRequest(t, h, "POST", cmdb.Prefix+"/modelinstance", map[string]any{
		"model_id": "inv_mod_switch", "obj_name": "sw-good-01", "account_id": "sw-good-01",
		"vendor": "Cisco", "ports": 24, "managed": true,
	}, admin, 200, &goodInst)
	if goodInst["status"] != float64(200) {
		t.Fatalf("expected valid migrated model instance to succeed, got %+v", goodInst)
	}

	// Verify 1:1 Go node & Salt execution channel fields on unified /api/v1/environments/main/hosts.
	var coreView, saltView, retiredView host.HostAssetView
	identityRequest(t, h, "GET", "/api/v1/environments/main/hosts/"+hostView.ID, nil, admin, 200, &coreView)
	if coreView.ChannelType != catalog.HostChannelAgent || coreView.GoNodeID != "node-p404-host" {
		t.Fatalf("expected core-app-01 to have agent channel linked to node-p404-host, got %+v", coreView)
	}
	identityRequest(t, h, "GET", "/api/v1/environments/main/hosts/"+saltHostView.ID, nil, admin, 200, &saltView)
	if saltView.ChannelType != catalog.HostChannelSalt || saltView.SaltMasterID != masterID || saltView.SaltMinionID != "minion-salt-01" {
		t.Fatalf("expected salt-app-01 to have salt channel fields, got %+v", saltView)
	}
	identityRequest(t, h, "GET", "/api/v1/environments/main/hosts/inv-asset-host-retired", nil, admin, 200, &retiredView)
	if retiredView.LifecycleStatus != catalog.HostLifecycleRetired {
		t.Fatalf("expected migrated retired native host to be retired in CMDB, got %+v", retiredView)
	}

	// =========================================================================
	// 3. Lifecycle Transitions, Resource Requests & Retirement Guards (方案 6.1)
	// =========================================================================
	// Transition core-app-01: planned -> active -> maintenance -> active.
	for _, st := range []string{"active", "maintenance", "active"} {
		var lv host.HostAssetView
		identityRequest(t, h, "PUT", "/api/v1/environments/main/hosts/"+hostView.ID+"/lifecycle", map[string]any{
			"status": st,
		}, admin, 200, &lv)
		if lv.LifecycleStatus != st {
			t.Fatalf("expected lifecycle %s, got %+v", st, lv)
		}
	}

	// Z4: Register host usage directly on core-app-01 -> state is immediately 'assigned' (no approval step) -> blocks retirement!
	var reqView host.HostReqView
	identityRequest(t, h, "POST", "/api/v1/environments/main/hosts/"+hostView.ID+"/requests", map[string]any{
		"purpose": "承载支付清算核心实例",
	}, admin, 201, &reqView)
	if reqView.ID == "" || reqView.State != "assigned" {
		t.Fatalf("expected direct host usage registration state=assigned, got %+v", reqView)
	}

	// Guard 1: Cannot retire while host usage record is 'assigned'.
	identityRequest(t, h, "PUT", "/api/v1/environments/main/hosts/"+hostView.ID+"/lifecycle", map[string]any{
		"status": "retired", "reason": "尝试在已登记使用中退役",
	}, admin, 409, nil)

	// Return host usage via API -> state becomes 'returned'.
	var returnedView host.HostReqView
	identityRequest(t, h, "POST", "/api/v1/environments/main/hosts/"+hostView.ID+"/requests/"+reqView.ID+"/return", map[string]any{
		"reason": "使用完毕归还主机",
	}, admin, 200, &returnedView)
	if returnedView.State != "returned" {
		t.Fatalf("expected host usage state=returned after return, got %+v", returnedView)
	}

	// Guard 3: Cannot retire while an in-flight release task exists on its Go node.
	if _, err := envDB.Exec(`
INSERT INTO software_artifacts(id,project_id,app_id,artifact_type,name,version,filename,digest,size_bytes,storage_kind,storage_location,source,body)
 VALUES('art-p404','main','main','release','pay-svc','1.0.0','pay.bin','aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa',3,'inline','inline://art-p404','Release','abc'::bytea);
INSERT INTO config_files(id,appid,project_id,group_name,environment,file_name,file_kind,current_version)
 VALUES('cfg-p404','main','main','staging','staging','pay-cfg','release',1);
INSERT INTO config_file_revisions(file_id,revision,version_id,contents,content_encoding)
 VALUES('cfg-p404',1,'cfgv-p404',convert_to('k=v','UTF8'),'utf8');`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`
INSERT INTO release_records(id,project_id,name,application,environment,artifact_id,artifact_name,artifact_version,artifact_filename,artifact_sha256,artifact_size,config_version_id,config_content,config_sha256,operation,requested_by,request_hash)
 VALUES('rel-p404','main','r1','pay-svc','staging','art-p404','pay-svc','1.0.0','pay.bin','aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa',3,'cfgv-p404','k=v','bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb','deploy','initial-admin','hash1');
INSERT INTO release_tasks(id,release_id,node_id,node_name,status)
 VALUES('relt-p404','rel-p404','node-p404-host','core-app-01','running');`); err != nil {
		t.Fatal(err)
	}
	identityRequest(t, h, "PUT", "/api/v1/environments/main/hosts/"+hostView.ID+"/lifecycle", map[string]any{
		"status": "retired", "reason": "尝试在发布任务运行中退役",
	}, admin, 409, nil)
	if _, err := db.Exec(`UPDATE release_tasks SET status='succeeded' WHERE id='relt-p404'`); err != nil {
		t.Fatal(err)
	}

	// Guard 4: Cannot retire while an in-flight ops job target exists.
	if _, err := envDB.Exec(`
INSERT INTO ops_jobs(job_oid,job_name,appid,job_group,status,content,timeout,apply_type,created_by,last_updated_by)
 VALUES('job-p404','check','main','runscript','running','{}',300,0,'initial-admin','initial-admin');
INSERT INTO ops_tasks(id,job_oid,status,task_type,order_by_task,timeout_second)
 VALUES('task-p404','job-p404','running','runscript',1,300);
INSERT INTO ops_basic_jobs(job,kind,parameters,requester,fingerprint,deadline)
 VALUES('job-p404','runscript','{}','initial-admin','fp-p404',now()+interval '5 minutes');
INSERT INTO ops_basic_targets(id,job,task,node_id,node_name,address,environment,credential_hash,ordinal,status,transport)
 VALUES('bt-p404','job-p404','task-p404','node-p404-host','core-app-01','10.88.1.10','staging','h',1,'running','agent');`); err != nil {
		t.Fatal(err)
	}
	identityRequest(t, h, "PUT", "/api/v1/environments/main/hosts/"+hostView.ID+"/lifecycle", map[string]any{
		"status": "retired", "reason": "尝试在运维作业运行中退役",
	}, admin, 409, nil)
	if _, err := envDB.Exec(`UPDATE ops_basic_targets SET status='success' WHERE id='bt-p404'`); err != nil {
		t.Fatal(err)
	}

	// Now all blockers are cleared -> retiring core-app-01 AND salt-app-01 MUST succeed!
	var retiredCore host.HostAssetView
	identityRequest(t, h, "PUT", "/api/v1/environments/main/hosts/"+hostView.ID+"/lifecycle", map[string]any{
		"status": "retired", "reason": "服务器硬件下线退役",
	}, admin, 200, &retiredCore)
	if retiredCore.LifecycleStatus != catalog.HostLifecycleRetired || retiredCore.RetiredAt == "" {
		t.Fatalf("expected retired core-app-01, got %+v", retiredCore)
	}
	identityRequest(t, h, "PUT", "/api/v1/environments/main/hosts/"+saltHostView.ID+"/lifecycle", map[string]any{
		"status": "retired", "reason": "Salt 主机下线退役",
	}, admin, 200, nil)

	// A retired host takes no resource request.
	identityRequest(t, h, "POST", "/api/v1/environments/main/hosts/"+hostView.ID+"/requests", map[string]any{
		"purpose": "已退役主机不可申请",
	}, admin, 409, nil)
	// A-01: retirement is reversible; retire it again for the target checks below.
	var restored host.HostAssetView
	identityRequest(t, h, "PUT", "/api/v1/environments/main/hosts/"+hostView.ID+"/lifecycle", map[string]any{
		"status": "active",
	}, admin, 200, &restored)
	if restored.LifecycleStatus != catalog.HostLifecycleActive || restored.RetiredAt != "" {
		t.Fatalf("expected restored core-app-01, got %+v", restored)
	}
	identityRequest(t, h, "PUT", "/api/v1/environments/main/hosts/"+hostView.ID+"/lifecycle", map[string]any{
		"status": "retired", "reason": "恢复后再次退役",
	}, admin, 200, nil)
	// A-04: if the node part of a retirement did not land, retiring again completes it.
	if _, err := db.Exec(`UPDATE node_agents SET retired_at=NULL WHERE id='node-p404-host'`); err != nil {
		t.Fatal(err)
	}
	identityRequest(t, h, "PUT", "/api/v1/environments/main/hosts/"+hostView.ID+"/lifecycle", map[string]any{
		"status": "retired", "reason": "补齐节点退役",
	}, admin, 200, nil)
	var nodeRetired bool
	if err := db.QueryRow(`SELECT retired_at IS NOT NULL FROM node_agents WHERE id='node-p404-host'`).Scan(&nodeRetired); err != nil || !nodeRetired {
		t.Fatalf("A-04: retiring a retired host again must retire its node, got %v err=%v", nodeRetired, err)
	}

	// =========================================================================
	// 4. Retired Hosts Rejected as Release, Ops Job, Exec & Deploy Targets
	// =========================================================================
	// 4a. Release targeting retired Go Agent node -> rejected (422 via Z4 host-scope check).
	var relErr struct {
		Error httpx.ErrorBody `json:"error"`
	}
	identityRequest(t, h, "POST", "/api/v1/environments/main/releases", map[string]any{
		"name":            "rel-retired-check",
		"application":     "pay-svc",
		"environment":     "staging",
		"artifactId":      "art-p404",
		"configVersionId": "cfgv-p404",
		"nodeIds":         []string{"node-p404-host"},
	}, admin, 422, &relErr)
	if relErr.Error.Code != httpx.ErrCodeValidationFailed || !containsAll(relErr.Error.Message, "已退服") {
		t.Fatalf("expected retired node release rejection, got %+v", relErr)
	}

	// 4b. A retired host must not be admitted by the current command API.
	current := s.Handler(nil)
	identityRequest(t, current, "POST", httpx.LegacyPrefix+"/foundation/api/basicom/runscript/start", map[string]any{"jobName": "retired_check"}, admin, 404, nil)
	var opsRes struct {
		Status string
		Steps  []struct {
			Targets []struct{ Status, TargetKey, ErrorMessage string }
		}
	}
	identityRequest(t, current, "POST", "/api/v1/environments/main/ops/commands", map[string]any{
		"name": "retired_check", "hosts": []string{"core-app-01"}, "scriptName": "hostname", "scriptDigest": releaseHash([]byte("hostname")), "scriptType": "shell", "timeout": 300,
	}, admin, http.StatusAccepted, &opsRes)
	if opsRes.Status != "failed" || len(opsRes.Steps) != 1 || len(opsRes.Steps[0].Targets) != 1 {
		t.Fatalf("retired host must fail before dispatch: %+v", opsRes)
	}
	target := opsRes.Steps[0].Targets[0]
	if target.TargetKey != "core-app-01" || target.Status != "failed" || !strings.Contains(target.ErrorMessage, "退役") {
		t.Fatalf("expected rejection for retired host, got %+v", target)
	}

	// 4c. Unified exec.ResolveHostChannelsTx rejects retired host with exec.ErrHostRetired.
	checkTx, err := envDB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer checkTx.Rollback()
	_, resolveErr := exec.ResolveHostChannelsTx(ctx, checkTx, "main", []exec.Target{
		{HostName: "core-app-01", Address: "10.88.1.10", Environment: "main"},
	}, true)
	if !errors.Is(resolveErr, exec.ErrHostRetired) {
		t.Fatalf("expected exec.ErrHostRetired for retired Go host, got %v", resolveErr)
	}
	_, resolveSaltErr := exec.ResolveHostChannelsTx(ctx, checkTx, "main", []exec.Target{
		{HostName: "salt-app-01", Address: "10.88.3.30", Environment: "main"},
	}, true)
	if !errors.Is(resolveSaltErr, exec.ErrHostRetired) {
		t.Fatalf("expected exec.ErrHostRetired for retired Salt host, got %v", resolveSaltErr)
	}

	// 4d. Deploy template / IAC node resolution excludes retired Go host, and SaltTargets excludes retired Salt host.
	iacNodes, err := readRegisteredIACNodes(ctx, checkTx, "main", "main", "initial-admin", []string{"core-app-01"}, true)
	if err != nil || len(iacNodes) != 0 {
		t.Fatalf("expected retired host to be excluded from deploy IAC nodes, got %+v err=%v", iacNodes, err)
	}
	var controlSchema string
	if err := db.QueryRow(`SELECT current_schema()`).Scan(&controlSchema); err != nil {
		t.Fatal(err)
	}
	saltTargets, err := salt.SaltTargets(ctx, checkTx, controlSchema, "main", "main", "salt-app-01")
	if err != nil || len(saltTargets) != 0 {
		t.Fatalf("expected retired host to be excluded from SaltTargets, got %+v err=%v", saltTargets, err)
	}
	_ = checkTx.Rollback()

	// Clean up rule & host references and verify deleting unreferenced master data succeeds once references are removed.
	identityRequest(t, h, "DELETE", "/api/v1/environments/main/region-rules/"+ruleID, nil, admin, 200, nil)
	if _, err := envDB.Exec(`DELETE FROM cmdb_instances WHERE kind='cmdb_host_t'`); err != nil {
		t.Fatal(err)
	}
	var delOK map[string]any
	identityRequest(t, h, "POST", configcenter.MetadataPrefix+"/delete", map[string]any{"sourceId": entID}, admin, 200, &delOK)
	if delOK["code"] != "200" {
		t.Fatalf("expected deleting unreferenced master-data tree to succeed, got %+v", delOK)
	}
}

func containsAll(s string, subs ...string) bool {
	for _, sub := range subs {
		if sub == "" {
			continue
		}
		found := false
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// --- from cmdb_collection_region_rules_test.go ---
func TestHostCollectionDefaultOnProvenanceAndRegionRules(t *testing.T) {
	db := environmentTestDB(t)
	ctx := context.Background()

	s, err := New(ctx, db, Options{
		AdminPassword: testEnvironmentPassword,
		Delivery:      wire.Options{CredentialKey: strings.Repeat("8a", 32)},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	envDB := mainEnvDB(t, s)
	h := historicalHandler(t, s)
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
	if _, err := db.Exec(`INSERT INTO node_agents(id,project_id,name,address,environment,token_hash)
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
		if err := envDB.QueryRow(`SELECT payload FROM cmdb_instances WHERE kind='cmdb_host_t' AND id=$1`, id).Scan(&raw); err != nil {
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
	if mapField(sources, "os_info")["source"] != catalog.FieldSourceCollected || mapField(sources, "region_code")["source"] != catalog.FieldSourceCollected {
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

	var preview catalog.ReclassifyReport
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
	var applied catalog.ReclassifyReport
	identityRequest(t, h, "POST", "/api/v1/environments/main/region-rules/reclassify/apply", map[string]any{}, admin, 200, &applied)
	if applied.Preview || applied.UpdatedHosts != 1 {
		t.Fatalf("unexpected reclassify apply result: %+v", applied)
	}
	afterApply := loadHost(host1ID)
	if afterApply["region_code"] != "cn-manual-zone" || afterApply["security_area"] != "edge-dmz" || afterApply["topology_node"] != "topo-edge-web" {
		t.Fatalf("reclassify apply did not match expectations: %+v", afterApply)
	}
}

// --- from assets_agent_test.go ---
func TestRegisteredNodeInventoryAndCMDBRescanPostgres(t *testing.T) {
	dsn := os.Getenv("HIOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("HIOPS_TEST_DATABASE_URL is unset")
	}
	db := freshIntegrationDB(t, dsn)
	s, err := New(t.Context(), db, Options{
		AdminPassword: testEnvironmentPassword,
		LegacyProject: "asset-env",
		LegacyAppID:   "asset-app",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := db.Exec(`INSERT INTO env_environments(id,name) VALUES('asset-env','asset-env') ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	envDB := mainEnvDB(t, s)
	if _, err := envDB.Exec(`INSERT INTO cmdb_instances(kind,id,payload)
 VALUES('cmdb_host_t','asset','{"id":"asset","appid":"asset-app","host_name":"asset-a","host_innerip":"192.0.2.32"}')`); err != nil {
		t.Fatal(err)
	}
	for _, node := range []struct {
		id, name, secret string
		disabled         bool
	}{{"registered-node", "asset-a", "fixture-node-secret", false}, {"disabled-node", "asset-disabled", "fixture-disabled-secret", true}} {
		_, err := db.Exec(`INSERT INTO node_agents(id,project_id,name,address,environment,token_hash,disabled_at)
 VALUES($1,'asset-env',$2,'192.0.2.32','staging',$3,CASE WHEN $4 THEN now() END)`, node.id, node.name, releaseHash([]byte(node.secret)), node.disabled)
		if err != nil {
			t.Fatal(err)
		}
	}

	mux := http.NewServeMux()
	s.ReleaseService().RegisterRoutes(mux)
	cmdb.Register(mux, envDB, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.Header.Set("ops-appid", "asset-app")
			r.Header.Set("userid", "fixture-operator")
			r.SetPathValue("project", "asset-env")
			next.ServeHTTP(w, r)
		})
	})
	inventory := `{"hostname":"asset-a","os":"linux","arch":"arm64","cpuCount":4,"memoryBytes":1048576,
 "processes":["fixture-process"],"accounts":[{"name":"fixture","uid":1200,"gid":1200,"home":"/home/fixture"}]}`
	report := func(node, token, payload string, status int) {
		t.Helper()
		request := httptest.NewRequest(http.MethodPost, agentAPIPrefix+"/inventory", strings.NewReader(payload))
		request.Header.Set("X-Node-ID", node)
		request.Header.Set("Authorization", "Bearer "+token)
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, request)
		if response.Code != status {
			t.Fatalf("inventory report for %s returned %d: %s", node, response.Code, response.Body.String())
		}
	}
	report("registered-node", "incorrect-token", inventory, http.StatusUnauthorized)
	report("disabled-node", "fixture-disabled-secret", inventory, http.StatusUnauthorized)
	report("registered-node", "fixture-node-secret", `{"hostname":"asset-a","os":"linux","arch":"arm64","cpuCount":0}`, http.StatusBadRequest)
	var count int
	if err := envDB.QueryRow("SELECT count(*) FROM cmdb_instances WHERE kind='node_asset_inventory'").Scan(&count); err != nil || count != 0 {
		t.Fatalf("invalid reports wrote %d records (%v)", count, err)
	}
	var lastSeen sql.NullTime
	if err := db.QueryRow("SELECT last_seen FROM node_agents WHERE id='registered-node'").Scan(&lastSeen); err != nil || lastSeen.Valid {
		t.Fatalf("invalid report changed heartbeat: %v (%v)", lastSeen, err)
	}

	report("registered-node", "fixture-node-secret", inventory, http.StatusOK)
	callRescan := func(name string, want int) {
		t.Helper()
		request := httptest.NewRequest(http.MethodPost, cmdb.Prefix+"/host/rescan", strings.NewReader(`["`+name+`"]`))
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, request)
		var result struct {
			Status int `json:"status"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || response.Code != http.StatusOK || result.Status != want {
			t.Fatalf("asset rescan returned %d %s (%v), want %d", response.Code, response.Body.String(), err, want)
		}
	}
	callRescan("asset-a", 200)

	var arch, memory, application string
	if err := envDB.QueryRow("SELECT payload->>'uname',payload->>'memory_size',payload->>'appid' FROM cmdb_instances WHERE kind='cmdb_host_t' AND id='asset'").
		Scan(&arch, &memory, &application); err != nil || arch != "arm64" || memory != "1048576" || application != "asset-app" {
		t.Fatalf("scanned asset: architecture=%q memory=%q application=%q (%v)", arch, memory, application, err)
	}
	if _, err := db.Exec(`UPDATE node_agents SET name='asset-b',address='192.0.2.33' WHERE id='registered-node'`); err != nil {
		t.Fatal(err)
	}
	if _, err := envDB.Exec(`INSERT INTO cmdb_instances(kind,id,payload)
VALUES('cmdb_host_t','asset-b','{"id":"asset-b","appid":"asset-app","host_name":"asset-b","host_innerip":"192.0.2.33"}')`); err != nil {
		t.Fatal(err)
	}
	callRescan("asset-b", -1)
	// A-05: the host already linked to this node keeps getting its reports after
	// the node is renamed and readdressed.
	if _, err := envDB.Exec(`UPDATE cmdb_instances SET payload=payload||'{"memory_size":"1"}' WHERE kind='cmdb_host_t' AND id='asset'`); err != nil {
		t.Fatal(err)
	}
	report("registered-node", "fixture-node-secret", inventory, http.StatusOK)
	var linkedMemory, linkedNode string
	if err := envDB.QueryRow("SELECT payload->>'memory_size',payload->>'go_node_id' FROM cmdb_instances WHERE kind='cmdb_host_t' AND id='asset'").
		Scan(&linkedMemory, &linkedNode); err != nil || linkedMemory != "1048576" || linkedNode != "registered-node" {
		t.Fatalf("A-05: linked host after rename: memory=%q node=%q (%v)", linkedMemory, linkedNode, err)
	}
	callRescan("asset-b", 200)

}

// --- from telemetry_test.go ---
func TestIncidentEpisodeAndIsolation(t *testing.T) {
	dsn := os.Getenv("HIOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set HIOPS_TEST_DATABASE_URL")
	}
	db := freshIntegrationDB(t, dsn)
	ctx := context.Background()
	s, e := New(ctx, db, Options{AdminPassword: "fixture-admin-password"})
	if e != nil {
		t.Fatal(e)
	}
	_, e = db.ExecContext(ctx, "INSERT INTO node_agents(id,project_id,name,environment,address,token_hash,last_seen) VALUES ('n1','main','local','staging','loopback','unused',now()-interval '10 minutes')")
	if e != nil {
		t.Fatal(e)
	}
	check := func(count int) {
		t.Helper()
		if e := s.ObserveService().SyncIncidents(ctx, "main"); e != nil {
			t.Fatal(e)
		}
		var actual int
		if e := db.QueryRow("SELECT count(*) FROM observe_incidents WHERE project_id='main'").Scan(&actual); e != nil || actual != count {
			t.Fatalf("incidents %d want %d err %v", actual, count, e)
		}
	}
	check(1)
	check(1)
	if _, e = db.Exec("UPDATE observe_incidents SET state='closed' WHERE project_id='main'"); e != nil {
		t.Fatal(e)
	}
	check(1)
	if _, e = db.Exec("UPDATE node_agents SET last_seen=now() WHERE id='n1'"); e != nil {
		t.Fatal(e)
	}
	check(1)
	var at sql.NullTime
	if e = db.QueryRow("SELECT source_resolved_at FROM observe_incidents").Scan(&at); e != nil || !at.Valid {
		t.Fatal("missing resolution")
	}
	if _, e = db.Exec("UPDATE node_agents SET last_seen=now()-interval '5 minutes' WHERE id='n1'"); e != nil {
		t.Fatal(e)
	}
	check(2)
	var wrong int
	if e = db.QueryRow("SELECT count(*) FROM observe_incidents WHERE project_id='other'").Scan(&wrong); e != nil || wrong != 0 {
		t.Fatal("scope mix")
	}
}

// ownMasterDataSources 统计主数据列表里非内置的条目：新环境自带资产模型初始化（K01）建的
// “空闲分组”企业（appid 为 cmdb_system），它不是用例写入的数据。
func ownMasterDataSources(resp map[string]any) int {
	rows, _ := resp["data"].([]any)
	n := 0
	for _, row := range rows {
		if m, ok := row.(map[string]any); ok && m["appid"] != "cmdb_system" {
			n++
		}
	}
	return n
}

func TestHostBoundAgentBeforeFirstHeartbeat(t *testing.T) {
	s, h := projectionServer(t, Options{})
	c := loginProjectionUser(t, h, "admin")
	if _, err := mainEnvDB(t, s).Exec(`INSERT INTO cmdb_instances(kind,id,payload)
 VALUES ('cmdb_host_t','bound','{"id":"bound","appid":"main","host_name":"bound","host_innerip":"192.0.2.1"}'),
 ('cmdb_host_t','idle','{"id":"idle","appid":"main","host_name":"idle","host_innerip":"192.0.2.2"}')`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`INSERT INTO node_agents(id,project_id,name,environment,address,token_hash,last_seen,host_asset_id)
 VALUES('registered','main','agent','staging','192.0.2.3','fixture',NULL,'bound')`); err != nil {
		t.Fatal(err)
	}
	var result struct{ Items []host.HostAssetView }
	identityRequest(t, h, "GET", "/api/v1/environments/main/hosts", nil, c, 200, &result)
	seen := map[string]bool{}
	for _, v := range result.Items {
		switch v.ID {
		case "bound":
			if v.GoNodeID != "registered" || v.GoNodeOnline || v.ChannelType != "agent" {
				t.Fatal("missing bound offline agent")
			}
		case "idle":
			if v.GoNodeID != "" || v.GoNodeOnline || v.ChannelType != "none" {
				t.Fatal("unexpected channel")
			}
		default:
			continue
		}
		seen[v.ID] = true
	}
	if len(seen) != 2 {
		t.Fatal("missing assets")
	}
}
