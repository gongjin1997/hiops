package platform

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"liveops/internal/nodelifecycle"
)

func TestLegacyAppDeployWorkerRestartsWithoutPortalPostgres(t *testing.T) {
	dsn := os.Getenv("LIVEOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("LIVEOPS_TEST_DATABASE_URL is unset")
	}
	db := freshIntegrationDB(t, dsn)
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := applySchema(t.Context(), tx); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LIVEOPS_APPDEPLOY_CLOUD_NODE_BINDINGS", `[{"environment":"env-a","appId":"owned","instanceId":"vm-a","nodeId":"node-a"}]`)
	if _, err := tx.Exec(`INSERT INTO projects(id,name) VALUES('env-a','Current'),('env-b','Other');
INSERT INTO users(id,username,name,password_hash,is_admin,account_status) VALUES('actor','worker-admin','Admin','fixture',false,'active'),('revoked','worker-revoked','Other','fixture',false,'active'),('disabled','worker-disabled','Other','fixture',false,'disabled');
INSERT INTO memberships(project_id,user_id,role) VALUES('env-a','actor','admin'),('env-b','revoked','admin'),('env-a','disabled','admin');
INSERT INTO legacy_config_center_docs(kind,id,payload) VALUES('ops_configlabel_t','conf','{"appId":"owned","confId":"conf"}');`); err != nil {
		t.Fatal(err)
	}
	const token = "test-only-worker-node"
	if _, err := tx.Exec(`INSERT INTO nodes(id,project_id,name,address,environment,token_hash) VALUES('node-a','env-a','cloud-host','192.0.2.30','staging',$1)`, releaseHash([]byte(token))); err != nil {
		t.Fatal(err)
	}
	identity := func(id, kind string) string {
		sum := sha256.Sum256([]byte(id + "\x00" + kind))
		return hex.EncodeToString(sum[:])
	}
	for _, row := range []struct{ family, id, payload string }{
		{"op_service_t", "stack", `{"appId":"owned","executor":"cloud-hwc","status":"running","providerPhase":"requires-agent","macNum":"1","deployAppId":"model","deployConfId":"conf","createBy":"actor","stackName":"managed-resource"}`},
		{"op_service_t", "revoked", `{"appId":"owned","executor":"cloud-hwc","status":"running","providerPhase":"requires-agent","macNum":"1","createBy":"revoked"}`},
		{"op_service_t", "disabled", `{"appId":"owned","executor":"cloud-hwc","status":"running","providerPhase":"requires-agent","macNum":"1","createBy":"disabled"}`},
		{"op_service_t", "foreign", `{"appId":"outside","executor":"cloud-hwc","status":"running","providerPhase":"requires-agent","macNum":"1","createBy":"actor"}`},
		{"op_service_task_t", identity("stack", "createEC2"), `{"appId":"owned","opsId":"stack","taskType":"createEC2","status":"success","execBody":{"ECS_IDs":["vm-a"]}}`},
		{"op_service_task_t", identity("stack", "initAgent"), `{"appId":"owned","opsId":"stack","taskType":"initAgent","status":"create"}`},
		{"op_service_task_t", identity("stack", "deployApp"), `{"appId":"owned","opsId":"stack","taskType":"deployApp","status":"create","execBody":{"appModuleId":"model","deployConfId":"conf"}}`},
		{"op_service_task_t", identity("stack", "reportSubResult"), `{"appId":"owned","opsId":"stack","taskType":"reportSubResult","status":"create"}`},
		{"op_service_task_t", identity("revoked", "createEC2"), `{"appId":"owned","opsId":"revoked","taskType":"createEC2","status":"success","execBody":{"ECS_IDs":["vm-a"]}}`},
		{"op_service_task_t", identity("revoked", "initAgent"), `{"appId":"owned","opsId":"revoked","taskType":"initAgent","status":"create"}`},
		{"op_service_task_t", identity("disabled", "createEC2"), `{"appId":"owned","opsId":"disabled","taskType":"createEC2","status":"success","execBody":{"ECS_IDs":["vm-a"]}}`},
		{"op_service_task_t", identity("disabled", "initAgent"), `{"appId":"owned","opsId":"disabled","taskType":"initAgent","status":"create"}`},
		{"dp_appmodel_t", "model", `{"appId":"owned","amId":"model","amName":"local application","amType":"app","amVersion":"1","steps":[{"stepType":"startStep","stepName":"continue"}]}`},
	} {
		if _, err := tx.Exec("INSERT INTO liveops_deployment_doc(family,id,payload) VALUES($1,$2,$3::jsonb)", row.family, row.id, row.payload); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	server := func() *Server { return &Server{DB: db, options: Options{LegacyProject: "env-a", LegacyAppID: "owned"}} }
	process := server()
	run := func() {
		t.Helper()
		if err := process.ReconcileLegacyAppDeploy(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	ack := func(action string) {
		t.Helper()
		mux := http.NewServeMux()
		process.registerReleases(mux)
		call := func(path, body string) *httptest.ResponseRecorder {
			t.Helper()
			r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
			r.Header.Set("X-Node-ID", "node-a")
			r.Header.Set("Authorization", "Bearer "+token)
			out := httptest.NewRecorder()
			mux.ServeHTTP(out, r)
			if out.Code != http.StatusOK {
				t.Fatalf("native node returned %d: %s", out.Code, out.Body.String())
			}
			return out
		}
		var reply struct{ Work *nodelifecycle.Work }
		if err := json.Unmarshal(call(nodelifecycle.ClaimPath, "").Body.Bytes(), &reply); err != nil || reply.Work == nil || reply.Work.Action != action {
			t.Fatalf("node did not receive expected %s work: %+v %v", action, reply.Work, err)
		}
		body, err := json.Marshal(nodelifecycle.Result{Lease: reply.Work.Lease, State: "active", Success: true})
		if err != nil {
			t.Fatal(err)
		}
		call(nodelifecycle.ResultPath+reply.Work.ID, string(body))
	}
	nextIteration := func() {
		t.Helper()
		// Advance the persisted scheduler timestamp without sleeping. This
		// does not modify the order or any authenticated receipt.
		if _, err := db.Exec(`UPDATE liveops_deployment_doc SET payload=payload-'workerCheckedAt' WHERE family='op_service_t' AND id='stack'`); err != nil {
			t.Fatal(err)
		}
		process = server()
		run()
	}
	run()
	ack("start")
	nextIteration()
	nextIteration()
	ack("status")
	nextIteration()
	nextIteration()
	var status string
	var jobs, actions, foreignMarks, unauthorizedProgress int
	if err := db.QueryRow(`SELECT (SELECT payload->>'status' FROM liveops_deployment_doc WHERE family='op_service_t' AND id='stack'),
 (SELECT count(*) FROM liveops_deployment_doc WHERE family='dp_appmodel_job_t' AND payload->>'opsId'='stack' AND payload->>'status'='success'),
 (SELECT count(*) FROM relay_node_lifecycle),
 (SELECT count(*) FROM liveops_deployment_doc WHERE family='op_service_t' AND id='foreign' AND payload ? 'workerCheckedAt'),
 (SELECT count(*) FROM liveops_deployment_doc WHERE family='op_service_task_t' AND payload->>'opsId' IN ('disabled','revoked') AND payload ? 'agentNodes')`).Scan(&status, &jobs, &actions, &foreignMarks, &unauthorizedProgress); err != nil {
		t.Fatal(err)
	}
	if status != "success" || jobs != 1 || actions != 2 || foreignMarks != 0 || unauthorizedProgress != 0 {
		t.Fatal("durable worker lost, duplicated or crossed environment work", status, jobs, actions, foreignMarks, unauthorizedProgress)
	}
}
