package ops_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"hiops/internal/agentproto"
	"hiops/internal/ops"
	"hiops/internal/store"
	"hiops/internal/testkit"
)

// The nodes have independent identities but the same job, target, log and request IDs.
func TestSharedSchemaJobLifecyclePostgres(t *testing.T) {
	db := testkit.Platform(t)
	mux := http.NewServeMux()
	(&ops.Service{DB: db}).RegisterBasicAgent(mux)
	for _, env := range []string{"east", "west", "south"} {
		testkit.AddEnvironment(t, db, env)
		if _, err := db.Exec(`INSERT INTO node_agents(id,environment_id,name,address,token_hash)
    VALUES($1,$1,'worker','192.0.2.1',$2)`, env, store.TokenDigest("fixture-"+env)); err != nil {
			t.Fatal(err)
		}
		statusSQL(t, db, `INSERT INTO ops_scripts(environment_id,id,script_name,type,file_id,sha256,execute_user,script_status,registry_revision)
 VALUES ($1,'script','install','shell',$2,encode(sha256(convert_to($1::text,'UTF8')),'hex'),$1,'approved',1)`, env, testkit.ScriptFile(t, db, env, env))
		testkit.ExecEnv(t, db, env,
			`INSERT INTO ops_jobs(environment_id,id,name,kind,requester,request_key,fingerprint,parameters,deadline)
   SELECT $1,'job','install','runscript','operator','same','fp',
 jsonb_build_object('user',execute_user,'scriptId',id,'scriptType',type,'scriptRevision',registry_revision,'scriptDigest',sha256),now()+interval '10 minutes'
 FROM ops_scripts WHERE environment_id=$1 AND id='script'`,
			`INSERT INTO ops_job_targets(environment_id,id,job,node_id,node_name,address,credential_hash,status)
   SELECT environment_id,'target','job',id,name,address,token_hash,'queued' FROM node_agents WHERE environment_id=$1`,
			`INSERT INTO ops_job_logs(environment_id,id,job,running_log) VALUES($1,'log','job','[]')`)
	}
	post := func(env, path, body, lease string) []byte {
		t.Helper()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, agentproto.OperationPrefix+path, strings.NewReader(body))
		req.Header.Set("X-Node-ID", env)
		req.Header.Set("Authorization", "Bearer fixture-"+env)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Lease-Token", lease)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s %s: HTTP %d", env, path, rec.Code)
		}
		return rec.Body.Bytes()
	}
	check := func(env, job, target, end string) {
		t.Helper()
		var gotJob, gotTarget, gotEnd string
		err := db.QueryRow(`SELECT j.status,t.status,coalesce(l.running_log::jsonb->0->>'message','')
  FROM ops_jobs j JOIN ops_job_targets t ON (t.environment_id,t.job)=(j.environment_id,j.id)
  JOIN ops_job_logs l ON (l.environment_id,l.job)=(j.environment_id,j.id)
  WHERE j.environment_id=$1 AND j.id='job' AND jsonb_array_length(l.running_log::jsonb)<=1`, env).Scan(&gotJob, &gotTarget, &gotEnd)
		if err != nil || gotJob != job || gotTarget != target || gotEnd != end {
			t.Fatalf("env %s job %s target %s log %s: %v", env, gotJob, gotTarget, gotEnd, err)
		}
	}
	var claim struct{ Work agentproto.OperationWork }
	if json.Unmarshal(post("east", "claim", "", ""), &claim) != nil || claim.Work.Environment != "east" || claim.Work.ID != "target" || claim.Work.User != "east" || claim.Work.ScriptDigest != agentproto.ScriptContentDigest("east") || claim.Work.Lease == "" {
		t.Fatal("job not claimed in its environment")
	}
	check("east", "running", "running", "")
	check("west", "running", "queued", "")
	post("south", "claim", "", "")
	check("south", "running", "running", "")
	for _, env := range []string{"west", "south"} {
		testkit.ExecEnv(t, db, env, `UPDATE ops_jobs SET deadline=now()-interval '1 minute' WHERE environment_id=$1`)
	}
	for _, env := range []string{"east", "west", "south"} {
		if expired, err := ops.ExpireBasicJob(t.Context(), db, env); err != nil || expired != (env != "east") {
			t.Fatalf("expiry in %s: %v %v", env, expired, err)
		}
	}
	check("south", "fail", "fail", "fail")
	for env, want := range map[string]string{"west": "等待领取超时", "south": "执行超时，节点结果未确认"} {
		var message string
		if err := db.QueryRow(`SELECT receipt->>'message' FROM ops_job_targets WHERE environment_id=$1 AND id='target'`, env).Scan(&message); err != nil || !strings.HasPrefix(message, want) {
			t.Fatalf("%s timeout receipt %q: %v", env, message, err)
		}
	}
	check("west", "fail", "fail", "fail")
	check("east", "running", "running", "")
	for range 2 {
		post("east", "target/result", `{"success":true,"exitCode":0}`, claim.Work.Lease)
	}
	check("east", "success", "success", "success")
	check("west", "fail", "fail", "fail")
}
