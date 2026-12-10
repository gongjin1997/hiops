package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"sync"
	"testing"
	"time"

	"hiops/internal/deploy"
	"hiops/internal/deploy/contract"
)

func TestLegacyLocalControlWorkerRestartAndIsolation(t *testing.T) {
	if schema := os.Getenv("HIOPS_TEST_CONTROL_SCHEMA"); schema != "" {
		runControlWorkerProcess(t, schema)
		return
	}
	s, h := projectionServer(t, Options{})
	admin := loginProjectionUser(t, h, "admin")
	other := createProjectionEnvironment(t, h, admin, "控制步骤双环境")
	worker := grantProjectionUser(t, h, admin, other, "control-operator", "operator")
	scope, err := s.legacyEnvironment(t.Context(), other)
	if err != nil {
		t.Fatal(err)
	}
	type doc = map[string]any
	put := func(db *sql.DB, family, id string, fields doc) {
		t.Helper()
		raw, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		table, hasFamily := contract.TableForFamily(family)
		if hasFamily {
			_, err = db.Exec("INSERT INTO "+table+"(family,id,payload) VALUES($1,$2,$3)", family, id, raw)
		} else {
			_, err = db.Exec("INSERT INTO "+table+"(id,payload) VALUES($1,$2)", id, raw)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	ref := func(id, kind string) doc { return doc{"taskId": id, "taskType": kind} }
	seed := func(db *sql.DB, env, actor, prefix string) {
		t.Helper()
		g, p, child, src := prefix+"run", prefix+"root", prefix+"child", prefix+"source"
		// Both schemas carry identical job and release names, identifiers and models.
		put(db, "dp_appmodelgroupjob_t", g, doc{"appId": env, "createBy": actor, "jobName": "同名运行", "status": "running", "groupMembers": []doc{
			{"jobId": p, "status": "running"}, {"jobId": src, "status": "running"}}})
		put(db, "dp_appmodel_job_t", p, doc{"appId": env, "createBy": actor, "jobName": "同名作业", "groupId": g, "amId": "parent-model",
			"status": "running", "pluginType": "saltstack", "taskList": []doc{ref(prefix+"await", "sleepStep"), ref(child, "common"), ref(prefix+"tail", "startStep")}})
		put(db, "dp_appmodel_job_t", src, doc{"appId": env, "createBy": actor, "jobName": "同名源作业", "groupId": g, "amId": "source-model",
			"status": "running", "taskList": []doc{ref(prefix+"upstream", "providerFixture"), ref(prefix+"ready", "startStep")},
			"inputParams": []doc{{"key": "verified", "type": "string", "value": env}}})
		put(db, "dp_appmodel_job_t", child, doc{"appId": env, "createBy": actor, "jobName": "内嵌组合", "groupId": g, "parentId": p,
			"amId": "parent-model", "status": "create", "pluginType": "saltstack", "taskList": []doc{ref(prefix+"nested", "startStep")}})
		for _, task := range []struct {
			id, job, name, kind string
			body                doc
		}{
			{prefix + "await", p, "hold", "sleepStep", doc{"startAmId": "source-model", "startName": "ready", "dependList": []doc{{"dependKey": "verified", "mappingKey": "received"}}}},
			{prefix + "upstream", src, "externally confirmed", "providerFixture", nil},
			{prefix + "ready", src, "ready", "startStep", nil}, {prefix + "tail", p, "tail", "startStep", nil}, {prefix + "nested", child, "inner", "startStep", nil},
		} {
			put(db, "dp_appmodel_task_t", task.id, doc{"appId": env, "jobId": task.job, "taskType": task.kind, "taskName": task.name, "status": "create", "execBody": task.body})
		}
	}
	mainDB := mainEnvDB(t, s)
	seed(mainDB, "main", "initial-admin", "")
	seed(scope.db, other, worker.ID, "")
	state := func(db *sql.DB, id, want string) {
		t.Helper()
		var got string
		if err := db.QueryRow(`SELECT payload->>'status' FROM (
 SELECT id,payload FROM deploy_stacks
 UNION ALL SELECT id,payload FROM deploy_stack_tasks
 UNION ALL SELECT id,payload FROM deploy_run_group_stacks
) d WHERE id=$1 LIMIT 1`, id).Scan(&got); err != nil || got != want {
			t.Fatalf("%s status=%q want %q: %v", id, got, want, err)
		}
	}
	advance := func(target *Server, db *sql.DB, rounds int) {
		t.Helper()
		for range rounds {
			// Make the persisted three-second poll deadline due without sleeping.
			if _, err := db.Exec("UPDATE deploy_stacks SET payload=payload-'controlCheckedAt' WHERE payload ? 'controlCheckedAt'"); err != nil {
				t.Fatal(err)
			}
			var wg sync.WaitGroup
			var result [2]error
			for index := range result {
				wg.Go(func() {
					ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
					defer cancel()
					result[index] = target.ReconcileLegacyAppDeploy(ctx)
				})
			}
			wg.Wait()
			for _, err := range result {
				if err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	var schema string
	if err := s.DB.QueryRow("SELECT current_schema()").Scan(&schema); err != nil {
		t.Fatal(err)
	}
	process := func(rounds string) {
		t.Helper()
		executable, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, executable, "-test.run", "^TestLegacyLocalControlWorkerRestartAndIsolation$")
		cmd.Env = append(os.Environ(), "HIOPS_TEST_CONTROL_SCHEMA="+schema, "HIOPS_TEST_CONTROL_ROUNDS="+rounds)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("isolated worker process: %v %s", err, out)
		}
	}
	process("1")
	state(mainDB, "await", "running")
	state(mainDB, "nested", "create")
	state(mainDB, "tail", "create")
	state(scope.db, "await", "create")
	advance(scope.server, scope.db, 2)
	state(scope.db, "await", "running")
	state(scope.db, "upstream", "create")
	if _, err := mainDB.Exec("UPDATE deploy_stack_tasks SET payload=jsonb_set(payload,'{status}','\"success\"') WHERE id='upstream'"); err != nil {
		t.Fatal(err)
	}

	// Reconstruct the running platform and its environment worker from PG.
	opts := s.options
	opts.EnvironmentDSN = os.Getenv("HIOPS_TEST_DATABASE_URL")
	restarted, err := New(t.Context(), s.DB, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeProjectionScopes(restarted) })
	process("7")
	for _, id := range []string{"await", "ready", "nested", "child", "tail", "root", "source", "run"} {
		state(mainDB, id, "success")
	}
	state(scope.db, "await", "running")
	state(scope.db, "tail", "create")
	var applied string
	if err := mainDB.QueryRow("SELECT payload#>>'{inputParams,0,value}' FROM deploy_stacks WHERE id='root'").Scan(&applied); err != nil || applied != "main" {
		t.Fatalf("owned source parameters not used: %q: %v", applied, err)
	}
	var rows, entries int
	if err := mainDB.QueryRow("SELECT count(*),max(jsonb_array_length(payload->'execResult')) FROM deploy_stack_logs WHERE family='dp_appmodel_tasklog_t' AND payload->>'taskId'='await'").Scan(&rows, &entries); err != nil || rows != 1 || entries != 2 {
		t.Fatalf("waiting/success log replay count %d/%d: %v", rows, entries, err)
	}
	otherRestarted, err := restarted.legacyEnvironment(t.Context(), other)
	if err != nil {
		t.Fatal(err)
	}
	identityRequest(t, h, "DELETE", testSystemEnvironments+"/"+other+"/members/"+worker.ID, nil, admin, 200, nil)
	if _, err := scope.db.Exec("UPDATE deploy_stack_tasks SET payload=jsonb_set(payload,'{status}','\"success\"') WHERE id='upstream'"); err != nil {
		t.Fatal(err)
	}
	advance(otherRestarted.server, otherRestarted.db, 2)
	state(scope.db, "await", "running")
	state(scope.db, "ready", "create")
	identityRequest(t, h, "PUT", testSystemEnvironments+"/"+other+"/members/"+worker.ID, map[string]string{"role": "operator"}, admin, 200, nil)
	if _, err := scope.db.Exec("UPDATE deploy_stacks SET payload=jsonb_set(payload,'{status}','\"fail\"') WHERE id='source'"); err != nil {
		t.Fatal(err)
	}
	advance(otherRestarted.server, otherRestarted.db, 3)
	state(scope.db, "await", "stop")
	state(scope.db, "root", "stop")
	state(scope.db, "run", "fail")
	state(scope.db, "tail", "create")
	state(mainDB, "run", "success")

	// A waiting control task keeps its original timer and blocks later steps.
	now := time.Now()
	put(mainDB, "dp_appmodel_job_t", "expired-job", doc{"appId": "main", "createBy": "initial-admin", "status": "running", "taskList": []doc{ref("expired-task", "sleepStep"), ref("never", "startStep")}})
	put(mainDB, "dp_appmodel_task_t", "expired-task", doc{"appId": "main", "jobId": "expired-job", "taskType": "sleepStep", "taskName": "expired", "status": "running",
		"startDate": now.Add(-time.Minute).Format("2006-01-02 15:04:05"), "timeOut": "3", "execBody": doc{"skip": "${unresolved}"}})
	put(mainDB, "dp_appmodel_task_t", "never", doc{"appId": "main", "jobId": "expired-job", "taskType": "startStep", "status": "create"})
	advance(restarted, mainDB, 2)
	state(mainDB, "expired-task", "timeout")
	state(mainDB, "expired-job", "fail")
	state(mainDB, "never", "create")
}

func TestOriginalCommonYAMLUsesOwnedChildJobs(t *testing.T) {
	s, h := projectionServer(t, Options{})
	admin := loginProjectionUser(t, h, "admin")
	call := func(path string, input any, want string) map[string]any {
		t.Helper()
		out := startupStorageJSON(t, h, http.MethodPost, path, input, admin)
		if out["code"] != want {
			t.Fatalf("business code %s: %v", want, out)
		}
		return out
	}
	template := func(name, yaml string) string {
		t.Helper()
		out := call(deploy.Prefix+"/save", map[string]any{"amName": name, "amVersion": "1", "amType": "app", "share": "N",
			"steps": []map[string]any{{"stepType": "common", "stepName": "组合", "yamlString": yaml}, {"stepType": "startStep", "stepName": "after"}}}, "200")
		return out["data"].(string)
	}
	model := template("只含声明式控制", "steps:\n  - stepName: start\n    stepType: startStep\n  - stepName: nested\n    stepType: common\n    yamlString: |\n      steps:\n        - stepName: inner\n          stepType: startStep\n")
	deploy := func(id, name, code string) map[string]any {
		return call(deploy.DeployPrefix+"/deployApp", map[string]string{"jobName": name, "amId": id, "regions": "fixture", "timeOut": "8"}, code)
	}
	run := deploy(model, "共同作业", "200")["jobId"].(string)
	envDB := mainEnvDB(t, s)
	var all, jobs, tasks, children int
	err := envDB.QueryRow(`SELECT
 (SELECT count(*) FROM deploy_stacks WHERE family='dp_appmodel_job_t'),
 (SELECT count(*) FROM deploy_stack_tasks WHERE family='dp_appmodel_task_t'),
 (SELECT count(*) FROM deploy_stacks WHERE family='dp_appmodel_job_t' AND payload->>'parentId'=$1),
 (SELECT count(*) FROM deploy_stacks WHERE family='dp_appmodel_job_t' AND payload->>'status'='success')+(SELECT count(*) FROM deploy_stack_tasks WHERE family='dp_appmodel_task_t' AND payload->>'status'='success')`, run).Scan(&jobs, &tasks, &children, &all)
	if err != nil || jobs != 3 || tasks != 3 || children != 1 || all != 6 {
		t.Fatalf("job graph: %d,%d,%d,%d %v", jobs, tasks, children, all, err)
	}
	bad := template("含独立提供方组合", "steps:\n  - stepName: preset\n    stepType: installMinion\n")
	deploy(bad, "不能凭空通过", "201")
	if err := envDB.QueryRow("SELECT count(*) FROM deploy_stacks WHERE family='dp_appmodel_job_t'").Scan(&jobs); err != nil || jobs != 3 {
		t.Fatalf("unsupported provider left jobs %d: %v", jobs, err)
	}
}

func runControlWorkerProcess(t *testing.T, schema string) {
	dsn := os.Getenv("HIOPS_TEST_DATABASE_URL")
	u, err := url.Parse(dsn)
	if err != nil || u.Scheme != "postgres" && u.Scheme != "postgresql" {
		t.Fatalf("subprocess requires its isolated PostgreSQL test URL: %v", err)
	}
	params := u.Query()
	params.Set("search_path", schema)
	u.RawQuery = params.Encode()
	db, err := sql.Open("postgres", u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	worker, err := New(ctx, db, Options{EnvironmentDSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	defer closeProjectionScopes(worker)
	workerEnvDB := mainEnvDB(t, worker)
	rounds := 1
	if os.Getenv("HIOPS_TEST_CONTROL_ROUNDS") == "7" {
		rounds = 7
	}
	for range rounds {
		if _, err = workerEnvDB.ExecContext(ctx, "UPDATE deploy_stacks SET payload=payload-'controlCheckedAt' WHERE payload ? 'controlCheckedAt'"); err != nil {
			t.Fatal(err)
		}
		if err = worker.ReconcileLegacyAppDeploy(ctx); err != nil {
			t.Fatal(err)
		}
	}
}
