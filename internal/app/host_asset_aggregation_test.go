package app

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"testing"

	"hiops/internal/cmdb"
	"hiops/internal/configcenter"
	"hiops/internal/exec"
	"hiops/internal/httpx"
	"hiops/internal/node/salt"
	"hiops/internal/store"
)

func TestHostAssetAggregationMasterDataMigrationAndRetireGuards(t *testing.T) {
	ctx := context.Background()
	db := environmentTestDB(t)
	s, err := New(ctx, db, Options{AdminPassword: testEnvironmentPassword})
	if err != nil {
		t.Fatal(err)
	}
	rawHandler := s.Handler(nil)
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Content-Type") == "" {
			r.Header.Set("Content-Type", "application/json")
		}
		rawHandler.ServeHTTP(w, r)
	})
	admin := loginProjectionUser(t, h, "admin")

	// Provision a second admin for separation-of-duties resource request approval.
	secondAdmin := grantProjectionUser(t, h, admin, "main", "approver-p404", "admin")
	approverCookie := loginProjectionUser(t, h, secondAdmin.Username)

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
	if srcTree["total"] != float64(1) {
		t.Fatalf("expected sourcemanager to return 1 enterprise directly from master data, got %+v", srcTree)
	}
	var cmdbCopies int
	if err := db.QueryRow(`SELECT count(*) FROM legacy_cmdb_documents WHERE kind IN ('cmdb_m_tenant_t','cmdb_m_region_t','cmdb_m_security_area_t')`).Scan(&cmdbCopies); err != nil || cmdbCopies != 0 {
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
	var hostView cmdb.HostAssetView
	identityRequest(t, h, "POST", "/api/v1/environments/main/hosts", map[string]any{
		"hostName":        "core-app-01",
		"address":         "10.88.1.10",
		"lifecycleStatus": "planned",
	}, admin, 201, &hostView)
	if hostView.ID == "" || hostView.LifecycleStatus != cmdb.HostLifecyclePlanned || hostView.RegionID != regID || hostView.SecurityZoneID != zoneID {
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
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO legacy_cmdb_documents(kind,id,payload) VALUES
		('cmdb_m_tenant_t','old-t1','{"id":"old-t1","inst_id":"old-t1","appid":"main","obj_name":"汉得集团","account_id":"hand-ent"}'),
		('cmdb_m_region_t','old-r-extra','{"id":"old-r-extra","inst_id":"old-r-extra","appid":"main","obj_name":"华北备区","account_id":"cn-north-1","belong":"old-t1"}'),
		('cmdb_m_security_area_t','old-z-extra','{"id":"old-z-extra","inst_id":"old-z-extra","appid":"main","obj_name":"灾备域","account_id":"dr-zone","belong":"old-r-extra"}'),
		('cmdb_host_t','legacy-copy-host','{"id":"legacy-copy-host","appid":"main","host_name":"dr-host-01","host_innerip":"10.99.1.5","group_id":"old-z-extra"}')`); err != nil {
		t.Fatal(err)
	}
	mdReport, err := cmdb.MigrateCMDBMasterDataCopiesToConfigCenterTx(ctx, tx, "main", "main", "admin")
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if len(mdReport.AddedMasterNodes) != 2 || mdReport.UpdatedHosts < 1 || mdReport.DeletedCMDBCopies != 3 {
		t.Fatalf("unexpected master data migration report: %+v", mdReport)
	}
	if err := db.QueryRow(`SELECT count(*) FROM legacy_cmdb_documents WHERE kind IN ('cmdb_m_tenant_t','cmdb_m_region_t','cmdb_m_security_area_t')`).Scan(&cmdbCopies); err != nil || cmdbCopies != 0 {
		t.Fatalf("expected 0 CMDB master-data copies after migration, got %d (%v)", cmdbCopies, err)
	}
	var migratedHostRegion, migratedHostZone string
	if err := db.QueryRow(`SELECT coalesce(payload->>'region_id',''), coalesce(payload->>'security_area_id','') FROM legacy_cmdb_documents WHERE kind='cmdb_host_t' AND id='legacy-copy-host'`).Scan(&migratedHostRegion, &migratedHostZone); err != nil {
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
	if _, err := db.Exec(`INSERT INTO nodes(id,project_id,name,address,environment,token_hash,last_seen) VALUES
 ('node-p404-host','main','core-app-01','10.88.1.10','staging',$1,now()),
 ('node-p404-native','main','native-host-01','10.88.2.20','staging',$1,now())`, tokenDigest(goToken)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`
INSERT INTO inventory_groups(project_id,id,tree,parent_id,name) VALUES
 ('main','inv-biz-root','business',NULL,'支付业务'),
 ('main','inv-biz-set','business','inv-biz-root','清算集群'),
 ('main','inv-biz-mod','business','inv-biz-set','网关模块'),
 ('main','inv-res-ent','resource',NULL,'原生企业'),
 ('main','inv-res-reg','resource','inv-res-ent','原生区域'),
 ('main','inv-res-zone','resource','inv-res-reg','原生安全域');
INSERT INTO inventory_models(project_id,id,name,fields) VALUES
 ('main','mod-host','服务器主机','[{"key":"rack","type":"text","required":true},{"key":"cores","type":"number","required":false}]'),
 ('main','mod-switch','网络交换机','[{"key":"vendor","type":"text","required":true},{"key":"ports","type":"number","required":true},{"key":"managed","type":"boolean","required":true}]');
INSERT INTO inventory_assets(project_id,id,model_id,name,external_key,environment,business_group,resource_group,node_id,attrs,revision) VALUES
 ('main','inv-asset-host-1','mod-host','native-host-01','ext-host-1','staging','inv-biz-mod','inv-res-zone','node-p404-native','{"rack":"R01","cores":16}',2),
 ('main','inv-asset-sw-1','mod-switch','core-sw-01','ext-sw-1','staging','inv-biz-mod','inv-res-zone',NULL,'{"vendor":"H3C","ports":48,"managed":true}',1);
INSERT INTO inventory_assets(project_id,id,model_id,name,external_key,environment,business_group,resource_group,node_id,attrs,revision,retired_at) VALUES
 ('main','inv-asset-host-retired','mod-host','retired-native-01','ext-host-ret','staging','inv-biz-mod','inv-res-zone',NULL,'{"rack":"R99","ip":"10.88.2.99"}',3,now());
INSERT INTO inventory_history(project_id,object_id,actor,action,reason,revision) VALUES
 ('main','inv-asset-host-1','initial-admin','asset.create','初始化核心主机',1),
 ('main','inv-asset-sw-1','initial-admin','asset.create','登记核心交换机',1);`); err != nil {
		t.Fatal(err)
	}

	// Seed a Salt master and Salt-managed host + binding to verify Salt channel backfill.
	var saltHostView cmdb.HostAssetView
	identityRequest(t, h, "POST", "/api/v1/environments/main/hosts", map[string]any{
		"hostName": "salt-app-01",
		"address":  "10.88.3.30",
	}, admin, 201, &saltHostView)
	var masterID int64
	if err := db.QueryRow(`INSERT INTO `+store.LegacyTablePrefix+`master_configs(address,endpoint,username,secret,properties,creator,updater)
		VALUES('10.88.3.1'::inet,'https://salt.internal:8000','salt','\x00'::bytea,'{}'::jsonb,'initial-admin','initial-admin') RETURNING id`).Scan(&masterID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE legacy_cmdb_documents SET payload = payload || jsonb_build_object('pip',$2::text) WHERE kind='cmdb_host_t' AND id=$1`,
		saltHostView.ID, strconv.FormatInt(masterID, 10)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO `+store.LegacyTablePrefix+`salt_minion_bindings(app_id,asset_id,host_name,host_ip,master_id,minion_id,actor)
		VALUES('main',$1,'salt-app-01','10.88.3.30',$2,'minion-salt-01','initial-admin')`, saltHostView.ID, masterID); err != nil {
		t.Fatal(err)
	}

	// Run native inventory migration TWICE to verify full idempotency.
	runMig := func() *cmdb.NativeInventoryMigrationReport {
		t.Helper()
		migTx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		rep, err := cmdb.MigrateNativeInventoryToCMDBTx(ctx, migTx, migTx, "main", "main", "initial-admin")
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
	var coreView, saltView, retiredView cmdb.HostAssetView
	identityRequest(t, h, "GET", "/api/v1/environments/main/hosts/"+hostView.ID, nil, admin, 200, &coreView)
	if coreView.ChannelType != cmdb.HostChannelAgent || coreView.GoNodeID != "node-p404-host" {
		t.Fatalf("expected core-app-01 to have agent channel linked to node-p404-host, got %+v", coreView)
	}
	identityRequest(t, h, "GET", "/api/v1/environments/main/hosts/"+saltHostView.ID, nil, admin, 200, &saltView)
	if saltView.ChannelType != cmdb.HostChannelSalt || saltView.SaltMasterID != masterID || saltView.SaltMinionID != "minion-salt-01" {
		t.Fatalf("expected salt-app-01 to have salt channel fields, got %+v", saltView)
	}
	identityRequest(t, h, "GET", "/api/v1/environments/main/hosts/inv-asset-host-retired", nil, admin, 200, &retiredView)
	if retiredView.LifecycleStatus != cmdb.HostLifecycleRetired {
		t.Fatalf("expected migrated retired native host to be retired in CMDB, got %+v", retiredView)
	}

	// =========================================================================
	// 3. Lifecycle Transitions, Resource Requests & Retirement Guards (方案 6.1)
	// =========================================================================
	// Transition core-app-01: planned -> active -> maintenance -> active.
	for _, st := range []string{"active", "maintenance", "active"} {
		var lv cmdb.HostAssetView
		identityRequest(t, h, "PUT", "/api/v1/environments/main/hosts/"+hostView.ID+"/lifecycle", map[string]any{
			"status": st,
		}, admin, 200, &lv)
		if lv.LifecycleStatus != st {
			t.Fatalf("expected lifecycle %s, got %+v", st, lv)
		}
	}

	// Submit a resource request on core-app-01 -> appears in Approval Center -> blocks retirement!
	var reqView cmdb.HostReqView
	identityRequest(t, h, "POST", "/api/v1/environments/main/hosts/"+hostView.ID+"/requests", map[string]any{
		"purpose": "承载支付清算核心实例",
	}, admin, 201, &reqView)
	if reqView.ID == "" || reqView.State != "requested" {
		t.Fatalf("unexpected host request: %+v", reqView)
	}

	// Verify resource request appears in Approval Center with host name.
	var apprList struct {
		Items []struct {
			ID    string `json:"id"`
			Type  string `json:"type"`
			Title string `json:"title"`
		} `json:"items"`
	}
	identityRequest(t, h, "GET", "/api/v1/environments/main/approvals?type=resource_request", nil, approverCookie, 200, &apprList)
	foundInApproval := false
	for _, it := range apprList.Items {
		if it.ID == reqView.ID && containsAll(it.Title, "core-app-01") {
			foundInApproval = true
		}
	}
	if !foundInApproval {
		t.Fatalf("expected host resource request %s in Approval Center with host name, got %+v", reqView.ID, apprList.Items)
	}

	// Guard 1: Cannot retire while resource request is 'requested'.
	identityRequest(t, h, "PUT", "/api/v1/environments/main/hosts/"+hostView.ID+"/lifecycle", map[string]any{
		"status": "retired", "reason": "尝试在申请审批中退役",
	}, admin, 409, nil)

	// Approve request via Approval Center -> state becomes 'assigned'.
	identityRequest(t, h, "POST", "/api/v1/environments/main/approvals/resource_request/"+reqView.ID+"/decision", map[string]any{
		"action": "approve", "reason": "审批通过分配主机",
	}, approverCookie, 200, nil)

	// Guard 2: Cannot retire while resource request is 'assigned'.
	identityRequest(t, h, "PUT", "/api/v1/environments/main/hosts/"+hostView.ID+"/lifecycle", map[string]any{
		"status": "retired", "reason": "尝试在已分配时退役",
	}, admin, 409, nil)

	// Return the resource request so no active request remains.
	if _, err := db.Exec(`UPDATE inventory_requests SET state='returned', revision=revision+1 WHERE id=$1`, reqView.ID); err != nil {
		t.Fatal(err)
	}

	// Guard 3: Cannot retire while an in-flight release task exists on its Go node.
	if _, err := db.Exec(`
INSERT INTO software_artifacts(id,project_id,app_id,artifact_type,name,version,filename,digest,size_bytes,storage_kind,storage_location,source,body)
 VALUES('art-p404','main','main','release','pay-svc','1.0.0','pay.bin','aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa',3,'inline','inline://art-p404','Release','abc'::bytea);
INSERT INTO ` + store.LegacyTablePrefix + `config_file(id,appid,project_id,group_name,environment,file_name,file_kind,current_version)
 VALUES('cfg-p404','main','main','staging','staging','pay-cfg','release',1);
INSERT INTO ` + store.LegacyTablePrefix + `config_revision(file_id,revision,version_id,contents,content_encoding)
 VALUES('cfg-p404',1,'cfgv-p404',convert_to('k=v','UTF8'),'utf8');
INSERT INTO relay_releases(id,project_id,name,application,environment,artifact_id,artifact_name,artifact_version,artifact_filename,artifact_sha256,artifact_size,config_version_id,config_content,config_sha256,operation,requested_by,request_hash)
 VALUES('rel-p404','main','r1','pay-svc','staging','art-p404','pay-svc','1.0.0','pay.bin','aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa',3,'cfgv-p404','k=v','bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb','deploy','initial-admin','hash1');
INSERT INTO relay_release_tasks(id,release_id,node_id,node_name,status)
 VALUES('relt-p404','rel-p404','node-p404-host','core-app-01','running');`); err != nil {
		t.Fatal(err)
	}
	identityRequest(t, h, "PUT", "/api/v1/environments/main/hosts/"+hostView.ID+"/lifecycle", map[string]any{
		"status": "retired", "reason": "尝试在发布任务运行中退役",
	}, admin, 409, nil)
	if _, err := db.Exec(`UPDATE relay_release_tasks SET status='succeeded' WHERE id='relt-p404'`); err != nil {
		t.Fatal(err)
	}

	// Guard 4: Cannot retire while an in-flight ops job target exists.
	if _, err := db.Exec(`
INSERT INTO ops_job_t(job_oid,job_name,appid,job_group,status,content,timeout,apply_type,created_by,last_updated_by)
 VALUES('job-p404','check','main','runscript','running','{}',300,0,'initial-admin','initial-admin');
INSERT INTO ops_task_t(id,job_oid,status,task_type,order_by_task,timeout_second)
 VALUES('task-p404','job-p404','running','runscript',1,300);
INSERT INTO `+store.LegacyTablePrefix+`basic_jobs(job,kind,parameters,requester,fingerprint,deadline)
 VALUES('job-p404','runscript','{}','initial-admin','fp-p404',now()+interval '5 minutes');
INSERT INTO `+store.LegacyTablePrefix+`basic_targets(id,job,task,node_id,node_name,address,environment,credential_hash,ordinal,status,transport)
 VALUES('bt-p404','job-p404','task-p404','node-p404-host','core-app-01','10.88.1.10','staging','h',1,'running','agent');`); err != nil {
		t.Fatal(err)
	}
	identityRequest(t, h, "PUT", "/api/v1/environments/main/hosts/"+hostView.ID+"/lifecycle", map[string]any{
		"status": "retired", "reason": "尝试在运维作业运行中退役",
	}, admin, 409, nil)
	if _, err := db.Exec(`UPDATE `+store.LegacyTablePrefix+`basic_targets SET status='success' WHERE id='bt-p404'`); err != nil {
		t.Fatal(err)
	}

	// Now all blockers are cleared -> retiring core-app-01 AND salt-app-01 MUST succeed!
	var retiredCore cmdb.HostAssetView
	identityRequest(t, h, "PUT", "/api/v1/environments/main/hosts/"+hostView.ID+"/lifecycle", map[string]any{
		"status": "retired", "reason": "服务器硬件下线退役",
	}, admin, 200, &retiredCore)
	if retiredCore.LifecycleStatus != cmdb.HostLifecycleRetired || retiredCore.RetiredAt == "" {
		t.Fatalf("expected retired core-app-01, got %+v", retiredCore)
	}
	identityRequest(t, h, "PUT", "/api/v1/environments/main/hosts/"+saltHostView.ID+"/lifecycle", map[string]any{
		"status": "retired", "reason": "Salt 主机下线退役",
	}, admin, 200, nil)

	// Cannot un-retire a retired host or submit a resource request against it.
	identityRequest(t, h, "PUT", "/api/v1/environments/main/hosts/"+hostView.ID+"/lifecycle", map[string]any{
		"status": "active",
	}, admin, 409, nil)
	identityRequest(t, h, "POST", "/api/v1/environments/main/hosts/"+hostView.ID+"/requests", map[string]any{
		"purpose": "已退役主机不可申请",
	}, admin, 409, nil)

	// =========================================================================
	// 4. Retired Hosts Rejected as Release, Ops Job, Exec & Deploy Targets
	// =========================================================================
	// 4a. Release targeting retired Go Agent node -> rejected (400).
	var relErr map[string]any
	identityRequest(t, h, "POST", "/api/v1/environments/main/releases", map[string]any{
		"name":            "rel-retired-check",
		"application":     "pay-svc",
		"environment":     "staging",
		"artifactId":      "art-p404",
		"configVersionId": "cfgv-p404",
		"nodeIds":         []string{"node-p404-host"},
	}, admin, 400, &relErr)
	if !containsAll(portalText(relErr, "error"), "所选节点") {
		t.Fatalf("expected retired node release rejection, got %+v", relErr)
	}

	// 4b. Basic ops job targeting retired Go Agent host -> rejected (code 201, message mentions retired).
	var opsRes map[string]any
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/foundation/api/basicom/runscript/start", map[string]any{
		"jobName":     "retired_check",
		"taskExeType": "runscript",
		"jobType":     0,
		"timeout":     300,
		"serverList":  []map[string]any{{"hostName": "core-app-01", "ip1": "10.88.1.10"}},
		"jobParameters": map[string]any{
			"scriptType": "shell",
			"script":     "hostname",
		},
	}, admin, 200, &opsRes)
	if opsRes["code"] == "200" || !containsAll(portalText(opsRes, "message"), "已退役") {
		t.Fatalf("expected ops job on retired host to be rejected, got %+v", opsRes)
	}

	// 4c. Unified exec.ResolveHostChannelsTx rejects retired host with exec.ErrHostRetired.
	checkTx, err := db.BeginTx(ctx, nil)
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
	if err := checkTx.QueryRow(`SELECT current_schema()`).Scan(&controlSchema); err != nil {
		t.Fatal(err)
	}
	saltTargets, err := salt.SaltTargets(ctx, checkTx, controlSchema, "main", "main", "salt-app-01")
	if err != nil || len(saltTargets) != 0 {
		t.Fatalf("expected retired host to be excluded from SaltTargets, got %+v err=%v", saltTargets, err)
	}
	_ = checkTx.Rollback()

	// Clean up rule & host references and verify deleting unreferenced master data succeeds once references are removed.
	identityRequest(t, h, "DELETE", "/api/v1/environments/main/region-rules/"+ruleID, nil, admin, 200, nil)
	if _, err := db.Exec(`DELETE FROM legacy_cmdb_documents WHERE kind='cmdb_host_t'`); err != nil {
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
