package version_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"hiops/internal/iam/perm"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"hiops/internal/app"
	"hiops/internal/delivery/version"
	"hiops/internal/httpx"
	"hiops/internal/openapi"
	"hiops/internal/testkit/sampleproduct"
)

type listEvidence struct {
	ID           string
	ServiceCount int
	Deployment   map[string]any
}

func observedDeployment(count int, running bool) map[string]any {
	return map[string]any{"deployedServiceCount": float64(count), "deploying": running}
}

func deploymentRows(t *testing.T, client versionClient, path string) map[string]listEvidence {
	t.Helper()
	var result struct {
		Items []listEvidence
		Total int
	}
	raw := client.get(t, path, 200, &result)
	if len(result.Items) != result.Total || bytes.Contains(raw, []byte("private-target")) || bytes.Contains(raw, []byte(`"deployment":null`)) {
		t.Fatal("bad response, null deployment or leaked target")
	}
	rows := map[string]listEvidence{}
	for _, row := range result.Items {
		if _, dup := rows[row.ID]; dup {
			t.Fatal("duplicate version")
		}
		rows[row.ID] = row
	}
	return rows
}

func deploymentFixture(t *testing.T, h *sampleproduct.ClusterHarness) {
	t.Helper()
	seedVisibleVersions(t, h)
	execVersionFixture(t, h.DB, `INSERT INTO delivery_version_services(id,version_id,service_name,position)
 SELECT v.id||n,v.id,'svc-'||n,n FROM (VALUES('local'),('other'),('platform'),('busy')) v(id)
 CROSS JOIN generate_series(1,4) n`)
}

func TestVersionDeploymentInventoryPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	deploymentFixture(t, h)
	execVersionFixture(t, h.DB, `INSERT INTO delivery_live_inventory(environment_id,product,version_id,version,service_name,target_key,target_kind,running_replicas) VALUES
 ($1,'sample','platform','v2','svc-1','private-target-a','host',1),
 ($1,'sample','platform','v2','svc-1','private-target-b','host',1),
 ($1,'sample','platform','v2','svc-2','private-target-c','container',3),
 ($1,'sample','platform','v2','svc-4','private-target-e','container',0),
 ($1,'sample','platform','v2','absent','private-target-f','host',1),
 ($1,'wrong','platform','v2','svc-4','private-target-g','host',1),
 ($1,'sample','platform','wrong','svc-4','private-target-h','host',1),
 ($1,'sample','','v2','svc-4','private-target-i','host',1),
 ($1,'sample','local','v1','svc-3','private-target-j','host',1),
 ($1,'sample','other','v0','svc-1','private-target-k','host',1),
 ($1,'sample','busy','v3','svc-1','private-target-l','host',1),
 ('main','sample','platform','v2','svc-4','private-target-m','host',1),
 ('main','sample','other','v0','svc-1','private-target-n','host',1)`, h.EnvID)
	reader, uid := n06Account(t, h, "deployment-reader", h.EnvID, "read")
	admin := versionClient{h: h}
	check := func(client versionClient, env, second string, count int) {
		t.Helper()
		rows := deploymentRows(t, client, n06List(env)+"?product=sample")
		if len(rows) != 4 || rows["empty"].ID == "" || !reflect.DeepEqual(rows["empty"].Deployment, observedDeployment(0, false)) || rows["platform"].ServiceCount != 4 || rows[second].ServiceCount != 4 ||
			!reflect.DeepEqual(rows["platform"].Deployment, observedDeployment(count, false)) ||
			!reflect.DeepEqual(rows[second].Deployment, observedDeployment(1, false)) {
			t.Fatal("unexpected count or service membership")
		}
	}
	check(reader, h.EnvID, "local", 2)
	check(admin, "main", "other", 1)
	for _, path := range []string{n06System, n06Detail("platform")} {
		if bytes.Contains(reader.get(t, path, 200, nil), []byte(`"deployment"`)) {
			t.Fatal("deployment on non-environment route")
		}
	}
	reader.get(t, n06List("main"), 404, nil)
	h.API("DELETE", "/api/v1/system/environments/"+h.EnvID+"/members/"+uid, nil, 200, nil)
	reader.get(t, n06List(h.EnvID), 404, nil)
	// The system list has no environment from which to derive deployment evidence.
	var list version.ProductVersionList
	admin.get(t, n06System+"?product=sample", 200, &list)
	if len(list.Items) != 4 {
		t.Fatal("metadata lookup failed")
	}
	for _, item := range list.Items {
		if item.Deployment != nil {
			t.Fatal("platform deployment data")
		}
	}
	t.Log("evidence 2/4 vs 1/4 across environments, zero replicas, unknown services and unfinished versions ignored, revoked 404")
}

func TestVersionDeploymentActivePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	deploymentFixture(t, h)
	reader, _ := n06Account(t, h, "deploy-active", h.EnvID, "read")
	path := n06List(h.EnvID)
	check := func(want map[string]any) {
		t.Helper()
		rows := deploymentRows(t, reader, path)
		if !reflect.DeepEqual(rows["platform"].Deployment, want) || !reflect.DeepEqual(rows["local"].Deployment, observedDeployment(0, false)) {
			t.Fatal("incorrect deployment evidence")
		}
	}
	check(observedDeployment(0, false))
	execVersionFixture(t, h.DB, `INSERT INTO delivery_v2_projects(id,environment_id,name,product,scenario,status,execution_run_id,target_version_id,plan_frozen)
 VALUES('proj',$1,'project','sample','upgrade','running','r','platform',true)`, h.EnvID)
	execVersionFixture(t, h.DB, `INSERT INTO delivery_v2_plan_items(id,project_id,environment_id,service_name,target_key,action,to_version_id,to_version,execution_id,execution_step_id,execution_status)
 VALUES('item','proj',$1,'svc-2','private-target','upgrade','platform','v2','r','st','running')`, h.EnvID)
	check(observedDeployment(0, false))
	execVersionFixture(t, h.DB, `INSERT INTO exec_runs(id,environment_id,kind,source_ref,service_name,status) VALUES('r',$1,'delivery_plan','proj','sample','running')`, h.EnvID)
	check(observedDeployment(0, false))
	execVersionFixture(t, h.DB, `INSERT INTO exec_steps(id,run_id,step_key,executor_type,status) VALUES('st','r','deploy','script','running')`)
	check(observedDeployment(0, true))
	for _, tc := range []struct{ name, table, column, normal, excluded string }{
		{"verify", "exec_runs", "kind", "delivery_plan", "delivery_verify"},
		{"wrong-project", "exec_runs", "source_ref", "proj", "unrelated"},
		{"other-env", "exec_runs", "environment_id", h.EnvID, "main"},
		{"finished", "exec_runs", "status", "running", "succeeded"},
		{"step-failed", "exec_steps", "status", "running", "failed"},
		{"stale-run", "delivery_v2_projects", "execution_run_id", "r", "new"},
		{"planned", "delivery_v2_projects", "status", "running", "planned"},
		{"wrong-product", "delivery_v2_projects", "product", "sample", "other"},
		{"uninstall", "delivery_v2_plan_items", "action", "upgrade", "remove"},
		{"different-service", "delivery_v2_plan_items", "service_name", "svc-2", "missing"},
		{"version-text", "delivery_v2_plan_items", "to_version", "v2", "v1"},
		{"version-id", "delivery_v2_plan_items", "to_version_id", "platform", "local"},
		{"unconfirmed", "delivery_v2_plan_items", "execution_status", "running", "unconfirmed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sql := "UPDATE " + tc.table + " SET " + tc.column + "=$1"
			execVersionFixture(t, h.DB, sql, tc.excluded)
			defer execVersionFixture(t, h.DB, sql, tc.normal)
			check(observedDeployment(0, false))
		})
	}
	execVersionFixture(t, h.DB, `INSERT INTO delivery_live_inventory(environment_id,product,service_name,target_key,version_id,version) VALUES($1,'sample','svc-1','private-target','platform','v2')`, h.EnvID)
	check(observedDeployment(1, true))
	execVersionFixture(t, h.DB, `UPDATE exec_runs SET finished_at=now()`)
	check(observedDeployment(1, false))
	if bytes.Contains(reader.get(t, n06System, 200, nil), []byte(`"deployment"`)) {
		t.Fatal("platform leaked active state")
	}
	t.Log("evidence live and in-flight data independent, no active flag without authorized project, run, step and item")
}

func TestVersionDeploymentPageAndErrorsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	execVersionFixture(t, h.DB, `INSERT INTO delivery_product_versions(id,product,version,manifest_sha256,status,created_at)
 SELECT 'p'||n,'many','v'||n,'test','ready','2026-01-01'::timestamptz-n*interval '1 second' FROM generate_series(1,205)n;
 INSERT INTO delivery_version_services(id,version_id,service_name) SELECT id,id,'web' FROM delivery_product_versions WHERE product='many'`)
	execVersionFixture(t, h.DB, `INSERT INTO delivery_live_inventory(environment_id,product,version,version_id,service_name,target_key)
 SELECT $1,product,version,id,'web','private-target-'||id FROM delivery_product_versions WHERE product='many'`, h.EnvID)
	admin := versionClient{h: h}
	admin.get(t, n06List(h.EnvID)+"?product=many&limit=201", 400, nil)
	for _, limit := range []int{1, 50, 200} {
		var result struct {
			Items []listEvidence
			Total int
		}
		admin.get(t, fmt.Sprintf("%s?product=many&limit=%d", n06List(h.EnvID), limit), 200, &result)
		if result.Total != limit || result.Total != len(result.Items) {
			t.Fatal("page size changed")
		}
		for i, it := range result.Items {
			if it.ID != fmt.Sprintf("p%d", i+1) || it.ServiceCount != 1 || !reflect.DeepEqual(it.Deployment, observedDeployment(1, false)) {
				t.Fatal("wrong order or denominator")
			}
		}
	}
	// No authenticated subject is available to the service for the extra projection.
	mux := http.NewServeMux()
	version.NewService(version.Options{DB: h.DB, ProjectAuth: func(http.ResponseWriter, *http.Request, perm.Level) (httpx.Actor, bool) {
		return httpx.Actor{ID: "missing-user"}, true
	}}).RegisterRoutes(mux)
	for _, table := range []string{"exec_steps", "delivery_live_inventory"} {
		execVersionFixture(t, h.DB, "ALTER TABLE "+table+" RENAME TO hidden_"+table)
		body := admin.get(t, n06List(h.EnvID), 500, nil)
		if !bytes.Contains(body, []byte("INTERNAL_ERROR")) || bytes.Contains(body, []byte(table)) || bytes.Contains(body, []byte("deployment")) {
			t.Fatal("query error not sanitized")
		}
		admin.get(t, n06System, 200, nil)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("GET", n06List(h.EnvID), nil))
		if w.Code != 200 || strings.Contains(w.Body.String(), `"deployment"`) {
			t.Fatal("queried restricted source without IAM permission")
		}
		execVersionFixture(t, h.DB, "ALTER TABLE hidden_"+table+" RENAME TO "+table)
	}
	t.Log("evidence 205 synthetic rows, 1/50/200/201 limits, sanitized query failure and restricted-source isolation")
}

func TestVersionDeploymentContractPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	var live openapi.Document
	h.API("GET", "/api/v1/openapi.json", nil, 200, &live)
	offline := app.CollectOpenAPIDocument()
	for _, doc := range []openapi.Document{offline, live} {
		checkServiceCountContract(t, doc)
		obj := doc.Components.Schemas["ProductVersionListItem"].(map[string]any)
		ref := obj["properties"].(map[string]any)["deployment"].(map[string]any)["$ref"]
		if ref != "#/components/schemas/VersionDeployment" || strings.Contains(fmt.Sprint(obj["required"]), "deployment") {
			t.Fatal("expected optional deployment")
		}
		schema := doc.Components.Schemas["VersionDeployment"].(map[string]any)
		fields := schema["properties"].(map[string]any)
		if fmt.Sprint(schema["required"]) != "[deployedServiceCount]" || len(fields) != 2 || fields["deploying"].(map[string]any)["type"] != "boolean" || fields["deployedServiceCount"].(map[string]any)["type"] != "integer" {
			t.Fatal("invalid deployment projection")
		}
	}
	for _, k := range []string{"VersionDeployment", "ProductVersionListItem", "ProductVersionList"} {
		a, _ := json.Marshal(live.Components.Schemas[k])
		b, _ := json.Marshal(offline.Components.Schemas[k])
		if !bytes.Equal(a, b) {
			t.Fatalf("runtime schema mismatch %s", k)
		}
	}
}
