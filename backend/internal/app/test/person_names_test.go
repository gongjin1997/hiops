package app_test

import (
	"strings"
	"testing"
)

// 记录里存的是账号编号，给人看的地方都要写姓名。除了初始管理员，编号是一串看不懂的字符。
func TestRecordsShowPersonNamesPostgres(t *testing.T) {
	s, h, admin, _ := enrollmentFixture(t)
	const zhang, li = "5f1c0b7e9a3d4c6f8b2e1d0a7c9f3e55", "a2b4c6d8e0f1a3b5c7d9e1f3a5b7c9d1"
	exec := func(stmt string) {
		t.Helper()
		stmt = strings.NewReplacer("{zhang}", zhang, "{li}", li).Replace(stmt)
		if _, err := s.DB.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	// 第二个人没有填姓名，用登录名
	exec(`INSERT INTO iam_users(id,username,name,password_hash) VALUES ('{zhang}','zhang.san','张三','x'),('{li}','li.si','','x')`)
	exec(`INSERT INTO exec_runs(id,environment_id,kind,parent_run_id,name,status,actor,created_at,finished_at) VALUES
 ('run','main','operation','','重启缓存','succeeded','{zhang}','2026-12-01T10:00:00Z','2026-12-01T10:00:05Z'),
 ('stack-run','main','template','','订单','succeeded','{zhang}','2026-12-01T09:00:00Z','2026-12-01T09:00:05Z');
 UPDATE exec_runs SET source_ref='t',inputs_json='{"templateId":"t","templateVersion":"","templateRevision":""}' WHERE id='stack-run';
 INSERT INTO ops_jobs(environment_id,id,name,kind,status,parameters,requester,fingerprint,deadline) VALUES ('main','job','磁盘检查','runscript','success','{}','{li}','fp',now());
 INSERT INTO deploy_stacks(environment_id,id,name,template_id,execution_run_id,created_by,created_at) VALUES ('main','stack','订单','t','stack-run','{zhang}','2026-12-01T09:00:00Z');
 INSERT INTO release_records(id,environment_id,name,application,artifact_id,artifact_name,artifact_version,
  artifact_filename,artifact_sha256,artifact_size,config_version_id,config_sha256,status,operation,requested_by)
 VALUES ('release','main','网关','gateway','pkg','app','1','file',repeat('a',64),1,'cfg',repeat('b',64),'succeeded','deploy','{li}');
 INSERT INTO observe_check_runs(id,environment_id,trigger_type,status,started_by) VALUES ('check','main','manual','passed','{zhang}'),('auto','main','periodic','passed','scheduler');
 INSERT INTO config_items(environment_id,id,key,updated_by) VALUES ('main','item','timeout','{zhang}');
 INSERT INTO config_item_revisions(environment_id,item_id,revision,label_name,service_name,key,value,sensitive,description,updated_by,updated_at) VALUES ('main','item',1,'','','timeout','',false,'','{li}',now());
 INSERT INTO deploy_components(environment_id,id,name,code,steps,updated_by,updated_at) VALUES ('main','component','检查','check','[]','{zhang}',now());
 INSERT INTO deploy_templates(environment_id,id,current_version) VALUES ('main','t','1');
 INSERT INTO deploy_template_versions(environment_id,template_id,revision,version,name,parameters,steps,created_at,updated_by,updated_at) VALUES ('main','t','r','1','订单','[]','[]',now(),'{zhang}',now());
 WITH g AS (INSERT INTO deploy_run_groups(environment_id,id,name,current_version,revision) VALUES ('main','g','组','1','r'))
 INSERT INTO deploy_run_group_versions(environment_id,group_id,version,members,updated_by,updated_at) VALUES ('main','g','1','[]','{li}',now());
 INSERT INTO software_artifacts(id,environment_id,artifact_type,name,version,filename,digest,size_bytes,storage_kind,body,created_by)
 VALUES ('package','main','release','nginx','1','nginx.tar',repeat('a',64),1,'inline','x','{zhang}')`)
	exec(`INSERT INTO delivery_v2_projects(id,environment_id,name,product,scenario,status,selected_services,force_reinstall_services,created_by)
 VALUES ('project','main','年底升级','erp','deploy','accepted','{}','{}','{zhang}');
 INSERT INTO delivery_acceptance_reports(id,project_id,environment_id,product,scenario,report_digest,snapshot_json,executor,accepted_by)
 VALUES ('report','project','main','erp','deploy','d','{}','张三','li.si');
 INSERT INTO delivery_product_versions(id,product,version,manifest_sha256,upgrade_from,created_by,disabled_at,disabled_by) VALUES ('version','erp','1','m','{}','{zhang}',now(),'{li}');
 INSERT INTO delivery_live_inventory(environment_id,service_name,target_key,product) VALUES ('main','web','host:a','erp');
 INSERT INTO delivery_live_inventory_events(id,environment_id,target_key,service_name,source_kind,actor) VALUES ('event','main','host:a','','ops_job','{li}')`)

	const env = "/api/v1/environments/main/"
	for path, want := range map[string]string{
		"executions?q=张三":                             `"actor":"张三"`,
		"executions?q=li.si":                          `"actor":"li.si"`,
		"ops/jobs/job":                                `"actor":"li.si"`,
		"executions/run":                              `"actorName":"张三"`,
		"executions/stack-run":                        `"owner":{"kind":"stack","id":"stack"}`,
		"check-runs/check":                            `"startedBy":"张三"`,
		"check-runs/auto":                             `"startedBy":"scheduler"`,
		"config-center/items":                         `"updatedBy":"张三"`,
		"config-center/items/item":                    `"updatedBy":"张三"`,
		"config-center/items/item/history":            `"updatedBy":"li.si"`,
		"deploy/records?kind=template":                `"createdBy":"张三"`,
		"deploy/records?kind=release":                 `"createdBy":"li.si"`,
		"deploy/stacks/stack":                         `"createdBy":"张三"`,
		"deploy/components":                           `"updatedBy":"张三"`,
		"deploy/templates/t/versions":                 `"updatedBy":"张三"`,
		"deploy/run-groups/g/versions":                `"updatedBy":"li.si"`,
		"artifacts":                                   `"createdByName":"张三"`,
		"delivery/projects":                           `"createdBy":"张三"`,
		"delivery/projects/project":                   `"createdBy":"张三"`,
		"delivery/projects/project/acceptance-report": `"acceptedBy":"li.si"`,
		"delivery/ledger":                             `"acceptedBy":"li.si"`,
		"product-versions":                            `"createdBy":"张三"`,
		"site/inventory/changes?serviceName=web&targetKey=host:a&state=pending": `"actor":"li.si"`,
	} {
		w := identityRequest(t, h, "GET", env+path, nil, admin, 200, nil)
		if body := w.Body.String(); !strings.Contains(body, want) {
			t.Errorf("%s: want %s in %.600s", path, want, body)
		}
	}
	w := identityRequest(t, h, "GET", "/api/v1/system/product-versions/version", nil, admin, 200, nil)
	if body := w.Body.String(); !strings.Contains(body, `"disabledBy":"li.si"`) {
		t.Errorf("停用人没有写成姓名：%.600s", body)
	}
}
