package workflow_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"hiops/internal/delivery/workflow"
	"hiops/internal/testkit/sampleproduct"
)

// A missing or unreadable service definition is different from a service
// deliberately imported with an empty check list.
func TestDeliveryVerifySourcesPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedCheckVersion(t, h)
	planExec(t, h.DB, `INSERT INTO delivery_product_versions(id,product,version,manifest_sha256,scope,env_id,format_version,status)
 VALUES ('another','shop','1.0',repeat('1',64),'platform','',2,'ready'),
 ('pending','sample','2.0',repeat('2',64),'platform','',2,'importing'),
 ('other','sample','3.0',repeat('3',64),'env_local','elsewhere',1,'ready'),
 ('broken','sample','4.0',repeat('4',64),'platform','',2,'ready'),
 ('absent','sample','5.0',repeat('5',64),'platform','',2,'ready'),
 ('malformed','sample','6.0',repeat('6',64),'platform','',2,'ready');
 INSERT INTO delivery_version_services(id,version_id,service_name,checks)
 SELECT id,id,'web',CASE id WHEN 'broken' THEN '{}'::jsonb WHEN 'malformed' THEN 'null'::jsonb ELSE '[]'::jsonb END
 FROM delivery_product_versions WHERE id IN ('another','pending','other','broken','malformed')`)
	for _, tc := range []struct{ id, version string }{
		{"missing", "1.0"}, {"another", "1.0"}, {"pending", "2.0"}, {"other", "3.0"},
		{"broken", "4.0"}, {"absent", "5.0"}, {"malformed", "6.0"}, {"checks", "wrong"},
	} {
		t.Run(tc.id, func(t *testing.T) {
			id, path := prepareVerification(t, h, tc.id, false)
			planExec(t, h.DB, `UPDATE delivery_v2_plan_items SET to_version_id=$2,to_version=$3 WHERE project_id=$1`, id, tc.id, tc.version)
			before := planState(t, h)
			resp := h.DoRaw(http.MethodPost, path, map[string]any{}, nil)
			defer resp.Body.Close()
			if resp.StatusCode != 422 || planState(t, h) != before {
				t.Fatalf("status=%d unchanged=%v", resp.StatusCode, planState(t, h) == before)
			}
		})
	}
}

func TestDeliveryVerifyLegacyVersionPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedCheckVersion(t, h)
	// Do not borrow another connection while holding the project lock.
	h.DB.SetMaxOpenConns(1)
	id, _ := prepareVerification(t, h, "历史台账只有版本名", false)
	planExec(t, h.DB, `UPDATE delivery_v2_plan_items SET to_version='1.0' WHERE project_id=$1`, id)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	p, err := h.Server.WorkflowService().VerifyProject(ctx, h.EnvID, id, "operator", "操作员", "user")
	if err != nil || p.Status != workflow.StatusVerifying {
		t.Fatalf("unique label status=%s err=%v", p.Status, err)
	}
	var versionID string
	if err := h.DB.QueryRowContext(ctx, `SELECT input_json->>'versionId' FROM exec_steps WHERE run_id=$1`, p.VerifyRunID).Scan(&versionID); err != nil || versionID != "checks" {
		t.Fatalf("resolved id=%q err=%v", versionID, err)
	}
	// A local import with the same label is ambiguous, even when only
	// one of the two versions contains a definition for this service.
	planExec(t, h.DB, `INSERT INTO delivery_product_versions(id,product,version,manifest_sha256,scope,env_id,format_version,status)
 VALUES('duplicate','sample','1.0',repeat('7',64),'env_local',$1,1,'ready')`, h.EnvID)
	id, path := prepareVerification(t, h, "同名版本不能猜测", false)
	planExec(t, h.DB, `UPDATE delivery_v2_plan_items SET to_version='1.0' WHERE project_id=$1`, id)
	h.API(http.MethodPost, path, map[string]any{}, 422, nil)
	planExec(t, h.DB, `UPDATE delivery_v2_plan_items SET to_version_id='checks' WHERE project_id=$1`, id)
	h.API(http.MethodPost, path, map[string]any{}, 202, nil)
}

// A rolling upgrade or a rollback can leave several versions of one
// service in the same project. Match checks and replica counts per target.
func TestDeliveryVerifyGroupsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedCheckVersion(t, h)
	id, path := prepareVerification(t, h, "混合版本调测", true)
	planExec(t, h.DB, `INSERT INTO delivery_product_versions(id,product,version,manifest_sha256,scope,env_id,format_version,status,connections)
 VALUES ('second','sample','2.0',repeat('2',64),'env_local',$1,1,'ready',
 '[{"name":"newdb","type":"postgres","urlParam":"LOCATION"}]')`, h.EnvID)
	planExec(t, h.DB, `UPDATE delivery_product_versions SET disabled_at=now() WHERE id='checks';
 INSERT INTO delivery_version_services(id,version_id,service_name,checks,connection_name)
 VALUES ('new-web','second','web',
 '[{"name":"新版存活","kind":"process","execution":"node","target":"web-v2"},{"name":"新版备用","kind":"process","execution":"node","target":"backup"}]',
 'newdb')`)
	planExec(t, h.DB, `UPDATE delivery_v2_plan_items SET target_key='host:first',replicas=1 WHERE project_id=$1`, id)
	planExec(t, h.DB, `INSERT INTO delivery_v2_plan_items(id,project_id,env_id,service_name,target_key,target_kind,seq,action,to_version_id,to_version,replicas)
 VALUES ('two',$1,$2,'web','host:two','host',1,'check','second','2.0',1),
 ('three',$1,$2,'web','host:three','host',2,'check','second','2.0',1),
 ('four',$1,$2,'web','container:group','container',3,'check','checks','1.0',4),
 ('worker-target',$1,$2,'worker','host:worker','host',4,'check','checks','1.0',1)`, id, h.EnvID)
	var p workflow.Project
	h.API(http.MethodPost, path, map[string]any{}, 202, &p)
	var steps, total, first, second, container, idle int
	if err := h.DB.QueryRowContext(t.Context(), `SELECT count(DISTINCT s.id),count(*),
 count(*) FILTER (WHERE t.target_key='host:first' AND input_json->>'versionId'='checks' AND input_json->>'expectedReplicas'='1'
 AND input_json->'check'->>'name'='存活' AND NOT input_json?'connectionUrlParam'),
 count(*) FILTER (WHERE t.target_key IN ('host:two','host:three') AND input_json->>'versionId'='second' AND input_json->>'version'='2.0'
 AND input_json->>'totalChecks'='2' AND input_json->>'connectionUrlParam'='LOCATION'
 AND input_json->'check'->>'name'=CASE WHEN input_json->>'checkIndex'='0' THEN '新版存活' ELSE '新版备用' END),
 count(*) FILTER (WHERE t.target_key='container:group' AND input_json->>'versionId'='checks' AND input_json->>'expectedReplicas'='4'),
 (SELECT count(*) FROM delivery_v2_plan_items WHERE project_id=$2 AND service_name='worker' AND check_status='unconfigured')
 FROM exec_steps s JOIN exec_targets t ON s.id=t.step_id AND t.run_id=s.run_id WHERE s.run_id=$1`, p.VerifyRunID, id).Scan(&steps, &total, &first, &second, &container, &idle); err != nil {
		t.Fatal(err)
	}
	if steps != 4 || total != 6 || first != 1 || second != 4 || container != 1 || idle != 1 {
		t.Fatalf("steps=%d targets=%d first=%d second=%d container=%d unconfigured=%d", steps, total, first, second, container, idle)
	}
}
