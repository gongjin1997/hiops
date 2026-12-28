package app_test

import (
	"errors"
	"strings"
	"testing"

	"hiops/internal/cmdb/host"
	"hiops/internal/exec"
	"hiops/internal/ops"
)

// 主机上还有没跑完的发布、节点操作或作业时不能退役；退役以后发布、命令、执行都不再接受它。
func TestRetiredHostTakesNoWorkPostgres(t *testing.T) {
	s, h := projectionServer(t, Options{})
	envDB, admin := mainEnvDB(t, s), loginProjectionUser(t, h, "admin")
	exec1 := func(statement string, args ...any) {
		t.Helper()
		if _, err := envDB.Exec(statement, args...); err != nil {
			t.Fatal(err)
		}
	}
	const env = "/api/v1/environments/main"
	add := func(name, address string) string {
		t.Helper()
		var v host.HostAssetView
		identityRequest(t, h, "POST", env+"/hosts", map[string]any{"hostName": name, "address": address, "lifecycleStatus": "active"}, admin, 201, &v)
		return v.ID
	}
	exec1(`INSERT INTO node_agents(id,environment_id,name,address,token_hash,last_seen) VALUES('node-1','main','app-01','10.88.1.10','hash',now())`)
	linked, bare := add("app-01", "10.88.1.10"), add("old-01", "10.88.3.30")
	retire := func(want int, reason string) {
		t.Helper()
		body := identityRequest(t, h, "POST", env+"/hosts/batch-lifecycle", map[string]any{"hosts": []host.HostRevision{{ID: linked, Revision: 1}, {ID: bare, Revision: 1}}, "status": "retired"}, admin, want, nil).Body.String()
		if !strings.Contains(body, reason) {
			t.Fatalf("没有说明“%s”：%s", reason, body)
		}
	}

	digest := strings.Repeat("a", 64)
	exec1(`INSERT INTO release_records(id,environment_id,name,application,artifact_id,artifact_name,artifact_version,artifact_filename,artifact_sha256,artifact_size,config_version_id,config_content,config_sha256,operation,requested_by,request_hash)
 VALUES('rel','main','r','pay','art','pay','1','pay.bin',$1,3,'cfgv','k=v',$1,'deploy','initial-admin','hash')`, digest)
	exec1(`INSERT INTO release_tasks(id,release_id,node_id,node_name,status) VALUES('relt','rel','node-1','app-01','running')`)
	retire(409, "app-01：还有没跑完的发布任务")
	exec1(`UPDATE release_tasks SET status='succeeded'`)
	exec1(`INSERT INTO ops_jobs(job_oid,job_name,appid,job_group,status,content,timeout,apply_type,created_by,last_updated_by) VALUES('job','check','main','runscript','running','{}',300,0,'initial-admin','initial-admin')`)
	exec1(`INSERT INTO ops_tasks(id,job_oid,status,task_type,order_by_task,timeout_second) VALUES('task','job','running','runscript',1,300)`)
	exec1(`INSERT INTO ops_basic_jobs(job,kind,parameters,requester,fingerprint,deadline) VALUES('job','runscript','{}','initial-admin','fp',now()+interval '5 minutes')`)
	exec1(`INSERT INTO ops_basic_targets(id,job,task,node_id,node_name,address,credential_hash,ordinal,status) VALUES('bt','job','task','node-1','app-01','10.88.1.10','h',1,'running')`)
	retire(409, "app-01：还有没跑完的运维作业")
	exec1(`UPDATE ops_basic_targets SET status='success'`)
	retire(200, `"changed":2`)

	refused := identityRequest(t, h, "POST", env+"/releases", map[string]any{"name": "r2", "application": "pay", "artifactId": "art", "configVersionId": "cfgv", "nodeIds": []string{"node-1"}}, admin, 422, nil).Body.String()
	if !strings.Contains(refused, "node-1（已退服）") {
		t.Fatalf("发布没有说明主机已退役：%s", refused)
	}
	script := ops.ScriptRecord{ID: "registered", Name: "hostname", Type: "shell", Digest: releaseHash([]byte("hostname"))}
	exec1(`INSERT INTO ops_scripts(id,appid,script_name,type,content,sha256,script_status,created_by,created_date) VALUES ($1,'main',$2,'shell','hostname',$3,'approved','initial-admin',now())`, script.ID, script.Name, script.Digest)
	run, why := runRegisteredScript(t, s, h, admin, script, "app-01", nil)
	if run.Status != "failed" || len(run.Steps) != 1 || len(run.Steps[0].Targets) != 1 || !strings.Contains(why, "退役") {
		t.Fatalf("命令没有拒绝已退役主机：%s, %+v", why, run)
	}
	for name, address := range map[string]string{"app-01": "10.88.1.10", "old-01": "10.88.3.30"} {
		tx, err := envDB.BeginTx(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		_, err = exec.ResolveTargetsTx(t.Context(), tx, "main", []exec.Target{{HostName: name, Address: address}})
		_ = tx.Rollback()
		if !errors.Is(err, exec.ErrHostRetired) {
			t.Fatalf("%s 解析目标得到 %v", name, err)
		}
	}
}
