package legacyappmodel

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"liveops/internal/legacycmdb"
)

type ecsGraphFixture struct {
	*ecrFlow
	ready  atomic.Bool
	writes atomic.Int32
}

func newECSGraphFixture(t *testing.T) *ecsGraphFixture {
	t.Helper()
	f := &ecsGraphFixture{ecrFlow: newECRFlow(t)}
	cfg := ecsWireSiteConfig(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("userid") != ecrTestActor || r.Header.Get("appid") != ecrTestApp {
			t.Error("ECS gateway received different actor or app")
		}
		switch r.Header.Get("appKey") {
		case "create-deploy":
			f.writes.Add(1)
			ecsWireJSON(w, document{"data": document{"id": "test-deploy"}})
		case "check-deploy":
			if r.Header.Get("id") != "test-deploy" {
				t.Error("ECS worker lost the acknowledged id")
			}
			if !f.ready.Load() {
				ecsWireJSON(w, document{"metadata": document{"status": "RUNNING"}})
				return
			}
			hosts := map[string]any{"node-000": ecsWireHost("node-000", "instance-0", "192.0.2.1"), "node-001": ecsWireHost("node-001", "instance-1", "192.0.2.2")}
			ecsWireJSON(w, ecsWireResult(hosts, nil, 2, 2, 0))
		default:
			t.Error("unexpected ECS operation")
		}
	})
	site, err := NewECSProvider(ecrTestEnv, ECSProviderConfig{LocalApp: ecrTestApp, Sites: []ECSSiteConfig{cfg}})
	if err != nil {
		t.Fatal(err)
	}
	f.s.provider = f.s.provider.WithECSProvider(site)
	mux := http.NewServeMux()
	RegisterWithStorageSources(mux, f.s.db, func(h http.Handler) http.Handler { return h }, nil, f.s.provider, StorageSources{CredentialKey: f.s.credentialKey, ParameterApp: ecrTestApp, ParameterEnvironment: ecrTestEnv, AuthorizeCSBStack: f.s.authorizeCSBStack, AuthorizeDeploymentDictionary: f.s.authorizeDeploymentDictionary})
	f.call = appDeployFixture(t, mux)
	_, err = f.s.db.Exec(legacycmdb.Schema + `
 CREATE TABLE nodes(id text primary key,project_id text,name text,address text,environment text,token_hash text,disabled_at timestamptz);
 CREATE TABLE relay_node_lifecycle(id text primary key,project_id text,node_id text,application text,environment text,target_name text,target_address text,target_token_hash text,actor text,action text,status text,observed_state text);`)
	if err != nil {
		t.Fatal(err)
	}
	return f
}
func ecsGraphSteps() []document {
	return []document{
		{"stepType": ecsStepType, "stepName": "create nodes", "sourceName": "host-stack", "name": "node-", "count": 2, "volumetype": "SSD", "flavorRef": "fixture-flavor", "adminPass": "isolated-fixture-password", "outParam": "machines"},
		{"stepType": "startStep", "stepName": "tail"},
	}
}
func (f *ecsGraphFixture) nodePoll(ctx context.Context, in ResourceAgentWork) (ResourceAgentReceipt, error) {
	if in.Action != "status" || in.AppID != ecrTestApp || in.Actor != ecrTestActor {
		f.t.Fatal("unexpected agent request")
	}
	result := ResourceAgentReceipt{NodeID: "n-" + in.InstanceID, WorkID: ResourceAgentWorkID(ecrTestEnv, in), Address: in.Address, HostName: in.HostName}
	_, err := f.s.db.ExecContext(ctx, `INSERT INTO nodes(id,project_id,name,address,environment,token_hash) VALUES($1,$2,$3,$4,'lab','test-token') ON CONFLICT(id) DO NOTHING`, result.NodeID, ecrTestEnv, in.HostName, in.Address)
	if err != nil {
		return result, err
	}
	_, err = f.s.db.ExecContext(ctx, `INSERT INTO relay_node_lifecycle(id,project_id,node_id,application,environment,target_name,target_address,target_token_hash,actor,action,status,observed_state)
 VALUES($1,$2,$3,$4,'lab',$5,$6,'test-token',$7,'status','queued','') ON CONFLICT(id) DO NOTHING`, result.WorkID, ecrTestEnv, result.NodeID, in.AppID, in.HostName, in.Address, in.Actor)
	if err != nil {
		return result, err
	}
	err = f.s.db.QueryRowContext(ctx, "SELECT status,observed_state FROM relay_node_lifecycle WHERE id=$1", result.WorkID).Scan(&result.Status, &result.State)
	return result, err
}
func (f *ecsGraphFixture) exec(query string, args ...any) {
	f.t.Helper()
	if _, err := f.s.db.Exec(query, args...); err != nil {
		f.t.Fatal(err)
	}
}
func (f *ecsGraphFixture) checkHostOutput(job string) {
	f.t.Helper()
	work := f.work(job)
	value := work.inputs["machines"]
	if !ecsOutputMatches(work, "machines", value) || work.inputs["implicit-old"] != nil {
		f.t.Fatal("ECS output or alias ownership differed")
	}
	var hosts []document
	if err := json.Unmarshal([]byte(value.string("value")), &hosts); err != nil || len(hosts) != 2 || hosts[0].string("hostName") != "node-000" || hosts[1].string("ip") != "192.0.2.2" || hosts[1].string("desc") != "true" {
		f.t.Fatal("wrong original ordered JSON string")
	}
	for _, p := range f.public(job).objects("inputParams") {
		if p.string("key") == "machines" && p.string("type") == "hosts" && p.string("value") == value.string("value") {
			return
		}
	}
	f.t.Fatal("public job did not receive the verified original hosts string")
}

func TestECSHostsBeforeNodeCohortPostgres(t *testing.T) {
	for _, scenario := range []string{"success", "rotated-first-node", "inventory-conflict", "revoked-before-cloud", "stopped-before-cloud"} {
		t.Run(scenario, func(t *testing.T) {
			f := newECSGraphFixture(t)
			f.s.resourceAgent = f.nodePoll
			job, task := f.saveRun("ecs graph "+scenario, ecsGraphSteps(), []document{{"key": "implicit-old", "name": "machines", "type": "string", "value": "old"}})
			f.until(func() bool { return f.writes.Load() == 1 })
			if w := f.work(job); w.inputs["machines"] != nil || w.stackSteps[task].ECSDelivered {
				t.Fatal("published hosts at cloud acknowledgement")
			}
			if scenario == "revoked-before-cloud" {
				f.permit = false
				f.until(func() bool { return f.state(job) == "fail" })
				f.permit = true
				f.ready.Store(true)
				for range 4 {
					f.tickOnce()
				}
				if f.work(job).inputs["machines"] != nil || f.count("SELECT count(*) FROM relay_node_lifecycle") != 0 || f.state(f.task(job, "tail")) == "success" {
					t.Fatal("late VM result released revoked deployment")
				}
				return
			}
			if scenario == "stopped-before-cloud" {
				f.post(DeployPrefix+"/modifyJobStatus", ecrTestApp, document{"jobId": job, "newStatus": "stop"}, "200")
				f.ready.Store(true)
				f.until(func() bool { return len(f.work(job).stackSteps[task].ECSHosts) == 2 })
				for range 2 {
					f.tickOnce()
				}
				if f.work(job).inputs["machines"] != nil || f.count("SELECT count(*) FROM relay_node_lifecycle") != 0 {
					t.Fatal("stopped work released an output or contacted an agent")
				}
				f.post(DeployPrefix+"/modifyJobStatus", ecrTestApp, document{"jobId": job, "newStatus": "running"}, "200")
			}
			f.ready.Store(true)
			f.until(func() bool { return f.work(job).stackSteps[task].ECSDelivered })
			f.checkHostOutput(job)
			f.until(func() bool { return f.count("SELECT count(*) FROM relay_node_lifecycle") == 2 })
			f.exec("UPDATE relay_node_lifecycle SET status='succeeded',observed_state='active' WHERE target_name='node-000'")
			f.until(func() bool {
				nodes := f.work(job).stackSteps[task].ECSNodes
				return len(nodes) == 2 && nodes[0].Phase == "ready"
			})
			if f.state(f.task(job, "tail")) == "success" || f.count("SELECT count(*) FROM legacy_cmdb_documents WHERE kind='cmdb_host_t'") != 0 {
				t.Fatal("partial node result released deployment")
			}
			if scenario == "rotated-first-node" {
				f.exec("UPDATE nodes SET token_hash='different' WHERE name='node-000'")
			}
			if scenario == "inventory-conflict" {
				f.exec(`INSERT INTO legacy_cmdb_documents(kind,id,payload) VALUES('cmdb_host_t','old','{"id":"old","host_name":"preexisting","host_innerip":"192.0.2.2","appid":"owner"}')`)
			}
			f.exec("UPDATE relay_node_lifecycle SET status='succeeded',observed_state='active' WHERE target_name='node-001'")
			if scenario == "rotated-first-node" {
				f.until(func() bool { return f.state(job) == "fail" })
				if f.count("SELECT count(*) FROM legacy_cmdb_documents WHERE kind='cmdb_host_t'") != 0 || f.state(f.task(job, "tail")) == "success" {
					t.Fatal("earlier node credential change accepted")
				}
				return
			}
			f.until(func() bool { return f.state(job) == "success" })
			status := "success"
			want := 2
			if scenario == "inventory-conflict" {
				status = "unconfirmed"
				want = 1
			}
			body, err := readResourceExecution(f.public(task))
			if err != nil || body.string("cmdbReport") != status || f.count("SELECT count(*) FROM legacy_cmdb_documents WHERE kind='cmdb_host_t'") != want || f.writes.Load() != 1 || f.state(f.task(job, "tail")) != "success" {
				t.Fatal("incorrect final delivery", body.string("cmdbReport"), err)
			}
			if f.count(`SELECT count(*) FROM liveops_deployment_doc WHERE family=$1 AND payload->>'taskId'=$2 AND payload->>'ecsNodeLog'='true' AND payload->>'status'='success'`, taskLogFamily, task) != 2 {
				t.Fatal("per-node logs missing")
			}
			for _, id := range []string{job, task} {
				raw, _ := json.Marshal(f.public(id))
				if strings.Contains(string(raw), "isolated-fixture-password") {
					t.Fatal("public record exposed boot password")
				}
			}
		})
	}
}

func TestECSOriginalGraphEntriesPostgres(t *testing.T) {
	for _, entry := range []string{"group", "inline", "common"} {
		t.Run(entry, func(t *testing.T) {
			f := newECSGraphFixture(t)
			f.s.resourceAgent = f.nodePoll
			f.ready.Store(true)
			steps := ecsGraphSteps()
			var job, group string
			switch entry {
			case "group":
				model := f.model("ECS group model", steps)
				f.post(GroupPrefix+"/save", ecrTestApp, document{"groupName": "ECS group", "groupVersion": "1", "serviceName": "test", "microService": "app", "amMembers": []document{{"amId": model, "aliaName": "member"}}}, "200")
				def := f.post(GroupPrefix+"/query", ecrTestApp, document{"groupName": "ECS group"}, "200").objects("data")[0]
				run := objectField(f.post(GroupPrefix+"/deploy", ecrTestApp, document{"groupId": def.string("id"), "timeout": 120, "jobName": "ECS group run"}, "200"), "data")
				group, job = run.string("id"), run.objects("groupMembers")[0].string("jobId")
			case "inline":
				raw, _ := json.Marshal(document{"amId": "inline-ecs", "amName": "inline ecs", "amVersion": "1", "amType": "app", "share": "N", "steps": steps})
				job = objectField(f.post(IACJobPrefix+"/template/deploy", ecrTestApp, document{"kittingVersion": "1", "modelFormat": "json", "model": string(raw), "inputParams": document{}}, "200"), "data").string("jobId")
			case "common":
				raw, _ := json.Marshal(document{"steps": steps})
				id := f.model("ECS parent", []document{{"stepType": "common", "stepName": "nested", "yamlString": string(raw)}, {"stepType": "startStep", "stepName": "parent tail"}})
				job = f.post(DeployPrefix+"/deployApp", ecrTestApp, document{"amId": id, "jobName": "parent", "regions": "default", "timeOut": 120}, "200").string("jobId")
			}
			f.until(func() bool { return f.count("SELECT count(*) FROM relay_node_lifecycle") == 2 })
			f.exec("UPDATE relay_node_lifecycle SET status='succeeded',observed_state='active'")
			f.until(func() bool { return f.state(job) == "success" && (group == "" || f.state(group) == "success") })
			f.checkHostOutput(job)
			if f.writes.Load() != 1 {
				t.Fatal("duplicate ECS mutation from", entry)
			}
		})
	}
}
