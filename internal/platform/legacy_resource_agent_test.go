package platform

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"liveops/internal/legacyappmodel"
	"liveops/internal/legacyobject"
	"liveops/internal/nodelifecycle"
)

func TestResourceAgentRegisteredNodeReceiptsPostgres(t *testing.T) {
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
	if _, err := tx.Exec(`
INSERT INTO projects(id,name) VALUES('env-a','Current'),('env-b','Other');
INSERT INTO users(id,username,name,password_hash,is_admin) VALUES('actor','fixture-admin','Admin','fixture',false),
 ('operator','fixture-operator','Operator','fixture',false);
INSERT INTO memberships(project_id,user_id,role) VALUES('env-a','actor','admin'),('env-a','operator','operator');`); err != nil {
		t.Fatal(err)
	}
	for _, item := range []struct{ id, project, name, address, token string }{
		{"node-a", "env-a", "cloud-host", "192.0.2.30", "fixture-managed-node"},
		{"node-b", "env-b", "other-host", "192.0.2.70", "fixture-foreign-node"},
	} {
		if _, err := tx.Exec(`INSERT INTO nodes(id,project_id,name,address,environment,token_hash) VALUES($1,$2,$3,$4,'staging',$5)`,
			item.id, item.project, item.name, item.address, releaseHash([]byte(item.token))); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	s := &Server{DB: db, options: Options{LegacyProject: "env-a", LegacyAppID: "owned"}}
	mux := http.NewServeMux()
	s.registerReleases(mux)
	lease := func(path, body, node, token string, expected int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		r.Header.Set("X-Node-ID", node)
		r.Header.Set("Authorization", "Bearer "+token)
		out := httptest.NewRecorder()
		mux.ServeHTTP(out, r)
		if out.Code != expected {
			t.Fatalf("node action returned %d: %s", out.Code, out.Body.String())
		}
		return out
	}
	bindings := map[string]string{"instance-a": "node-a", "instance-b": "node-b"}
	input := legacyappmodel.ResourceAgentWork{AppID: "owned", Actor: "actor", OrderID: "order", TaskID: "init",
		InstanceID: "instance-a", Attempt: 1, Action: "start"}
	run := func(work legacyappmodel.ResourceAgentWork) legacyappmodel.ResourceAgentReceipt {
		t.Helper()
		out, err := s.runResourceAgentOperation(t.Context(), bindings, work)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	unprivileged := input
	unprivileged.Actor = "operator"
	if out := run(unprivileged); out.Status != "waiting-approval" || out.WorkID != "" {
		t.Fatal("resource operation bypassed enrolled admin permission", out)
	}
	foreign := input
	foreign.InstanceID = "instance-b"
	if out := run(foreign); out.Status != "waiting-node" || out.NodeID != "" {
		t.Fatal("foreign node binding was accepted")
	}
	mismatch := input
	mismatch.HostName, mismatch.Address = "cloud-host", "192.0.2.31"
	if out := run(mismatch); out.Status != "waiting-node" || out.WorkID != "" {
		t.Fatal("an explicit cloud binding ignored the registered host address", out)
	}
	initial := run(input)
	if initial.Status != "queued" || initial.WorkID == "" || initial.State != "" {
		t.Fatal("resource task reported success before real node acknowledgement", initial)
	}
	if again := run(input); again.WorkID != initial.WorkID {
		t.Fatal("same logical resource action got two lease records")
	}
	another := input
	another.OrderID = "another"
	if out := run(another); out.Status != "waiting-node-job" || out.WorkID != "" {
		t.Fatal("parallel resource order attached unrelated node action", out)
	}
	foreignResponse := lease(nodelifecycle.ClaimPath, "", "node-b", "fixture-foreign-node", http.StatusOK)
	var claimed struct{ Work *nodelifecycle.Work }
	if err := json.Unmarshal(foreignResponse.Body.Bytes(), &claimed); err != nil || claimed.Work != nil {
		t.Fatal("foreign agent obtained another environment's lease", err)
	}
	enrolled := lease(nodelifecycle.ClaimPath, "", "node-a", "fixture-managed-node", http.StatusOK)
	if err := json.Unmarshal(enrolled.Body.Bytes(), &claimed); err != nil || claimed.Work == nil || claimed.Work.ID != initial.WorkID ||
		claimed.Work.Action != "start" || claimed.Work.Application != "owned" {
		t.Fatal("registered node did not receive intended work", err)
	}
	result, err := json.Marshal(nodelifecycle.Result{Lease: claimed.Work.Lease, State: "active", Success: true})
	if err != nil {
		t.Fatal(err)
	}
	lease(nodelifecycle.ResultPath+initial.WorkID, string(result), "node-a", "fixture-managed-node", http.StatusOK)
	after := run(input)
	if after.Status != "succeeded" || after.State != "active" || after.WorkID != initial.WorkID {
		t.Fatal("durable resource result did not come back from native node", after)
	}
	var count int
	if err := db.QueryRow("SELECT count(*) FROM relay_node_lifecycle").Scan(&count); err != nil || count != 1 {
		t.Fatal("completed operation was accidentally replayed", count, err)
	}
	legacyappmodel.RegisterWithStorageSources(mux, db, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.Header.Set("appid", "owned")
			if r.Header.Get("X-Test-Operator") == "true" {
				r.Header.Set("userid", "operator")
				r.Header.Set("LiveOps-Role", "operator")
			} else {
				r.Header.Set("userid", "actor")
				r.Header.Set("LiveOps-Role", "admin")
			}
			r.SetPathValue("project", "env-a")
			next.ServeHTTP(w, r)
		})
	}, nil, nil, legacyappmodel.StorageSources{Objects: legacyobject.ObjectStore{},
		ResourceAgent: func(ctx context.Context, work legacyappmodel.ResourceAgentWork) (legacyappmodel.ResourceAgentReceipt, error) {
			return s.runResourceAgentOperation(ctx, bindings, work)
		}})
	identity := func(kind string) string {
		sum := sha256.Sum256([]byte("stack\x00" + kind))
		return hex.EncodeToString(sum[:])
	}
	for _, row := range []struct{ family, id, payload string }{
		{"op_service_t", "stack", `{"appId":"owned","executor":"cloud-hwc","status":"running","providerPhase":"requires-agent","macNum":"1","deployAppId":"model","deployConfId":"conf","createBy":"actor","stackName":"managed-resource"}`},
		{"op_service_task_t", identity("createEC2"), `{"appId":"owned","opsId":"stack","taskType":"createEC2","status":"success","execBody":{"ECS_IDs":["instance-a"]}}`},
		{"op_service_task_t", identity("initAgent"), `{"appId":"owned","opsId":"stack","taskType":"initAgent","status":"create"}`},
		{"op_service_task_t", identity("deployApp"), `{"appId":"owned","opsId":"stack","taskType":"deployApp","status":"create","execBody":{"appModuleId":"model","deployConfId":"conf"}}`},
		{"op_service_task_t", identity("reportSubResult"), `{"appId":"owned","opsId":"stack","taskType":"reportSubResult","status":"create"}`},
		{"dp_appmodel_t", "model", `{"appId":"owned","amId":"model","amName":"managed local","amType":"app","amVersion":"1","steps":[{"stepType":"startStep","stepName":"continue"}]}`},
	} {
		if _, err := db.Exec("INSERT INTO liveops_deployment_doc(family,id,payload) VALUES ($1,$2,$3::jsonb)", row.family, row.id, row.payload); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`INSERT INTO legacy_config_center_docs(kind,id,payload)
VALUES('ops_configlabel_t','conf','{"appId":"owned","confId":"conf","labelName":"exact-config"}')`); err != nil {
		t.Fatal(err)
	}
	status := func() (string, string) {
		t.Helper()
		req := httptest.NewRequest("POST", legacyappmodel.ResourceStackPrefix+"/queryService", strings.NewReader(`{"operation":"queryTask","id":"stack"}`))
		result := httptest.NewRecorder()
		mux.ServeHTTP(result, req)
		var reply struct {
			Code string
			Data []struct{ Status, ProviderPhase string }
		}
		if err := json.Unmarshal(result.Body.Bytes(), &reply); err != nil || reply.Code != "200" || len(reply.Data) != 1 {
			t.Fatalf("resource job query returned %s (%v)", result.Body.String(), err)
		}
		return reply.Data[0].Status, reply.Data[0].ProviderPhase
	}
	ack := func(action, state string, success bool) string {
		t.Helper()
		nodeReply := lease(nodelifecycle.ClaimPath, "", "node-a", "fixture-managed-node", http.StatusOK)
		var native struct{ Work *nodelifecycle.Work }
		if err := json.Unmarshal(nodeReply.Body.Bytes(), &native); err != nil || native.Work == nil || native.Work.Action != action {
			t.Fatalf("unexpected actual node stage %s (%v)", nodeReply.Body.String(), err)
		}
		lease(nodelifecycle.ResultPath+native.Work.ID,
			fmt.Sprintf(`{"lease":%q,"state":%q,"success":%t}`, native.Work.Lease, state, success),
			"node-a", "fixture-managed-node", http.StatusOK)
		return native.Work.ID
	}
	if phase, waiting := status(); phase != "running" || waiting != "requires-agent" {
		t.Fatal("node without actual start was treated as usable", phase, waiting)
	}
	badStart := ack("start", "failed", false)
	if phase, received := status(); phase != "fail" || received != "agent-failed" {
		t.Fatal("failed start never finished its native stage", phase, received)
	}
	retry := func(operator bool, code string) {
		t.Helper()
		req := httptest.NewRequest("POST", legacyappmodel.ResourceStackPrefix+"/modifyStatckStatus", strings.NewReader(`{"stackId":"stack","newStatus":"running"}`))
		if operator {
			req.Header.Set("X-Test-Operator", "true")
		}
		res := httptest.NewRecorder()
		mux.ServeHTTP(res, req)
		var response struct{ Code string }
		if err := json.Unmarshal(res.Body.Bytes(), &response); err != nil || response.Code != code {
			t.Fatalf("resource retry status %s (%v)", res.Body.String(), err)
		}
	}
	retry(true, "201")
	retry(false, "200")
	if phase, received := status(); phase != "running" || received != "requires-agent" {
		t.Fatal("retry did not queue a new native agent action", phase, received)
	}
	if completed := ack("start", "active", true); completed == badStart {
		t.Fatal("retry reused the failed attempt")
	}
	for i := 0; i < 2; i++ {
		if phase, waiting := status(); phase != "running" || waiting != "requires-agent" {
			t.Fatal("start receipt accepted without second status verification", phase, waiting)
		}
	}
	if err := db.QueryRow("SELECT count(*) FROM liveops_deployment_doc WHERE family='dp_appmodel_job_t' AND payload->>'opsId'='stack'").Scan(&count); err != nil || count != 0 {
		t.Fatal("deployment started before edge status test", count, err)
	}
	ack("status", "active", true)
	if phase, received := status(); phase != "success" || received != "finished" {
		t.Fatal("agent receipt did not finish actual local application job", phase, received)
	}
	status()
	if err := db.QueryRow(`
SELECT count(*) FROM liveops_deployment_doc j JOIN liveops_deployment_doc t ON t.payload#>>'{execBody,job_id}'=j.id
WHERE j.family='dp_appmodel_job_t' AND j.payload->>'opsId'='stack' AND j.payload->>'status'='success'
AND t.family='op_service_task_t' AND t.payload->>'appId'='owned' AND t.payload->>'status'='success'`).Scan(&count); err != nil || count != 1 {
		t.Fatal("resource task receipt did not prove exactly one actual deployment", count, err)
	}

}
