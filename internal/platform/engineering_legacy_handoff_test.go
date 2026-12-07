package platform

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"liveops/internal/gaiaprovider"
)

func TestEngineeringGoonStandaloneHandoff(t *testing.T) {
	if dsn := os.Getenv("LIVEOPS_TEST_HANDOFF_DSN"); dsn != "" {
		processHistoricalHandoffAfterRestart(t, dsn)
		return
	}
	var creates, details atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var result portalInput
		switch {
		case r.URL.Path == "/reports":
			creates.Add(1)
			var request portalInput
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Error(err)
			}
			result = portalInput{"id": "new-" + strings.TrimSuffix(portalText(request, "jobName"), "即时验收报告")}
		case strings.HasPrefix(r.URL.Path, "/reports/imported-"):
			result = portalInput{"state": 1, "totalNum": 2, "totalSuccessNum": 1}
		case strings.HasPrefix(r.URL.Path, "/reports/new-"):
			details.Add(1)
			result = portalInput{"state": 1, "totalNum": 2, "totalSuccessNum": 2}
		default:
			t.Errorf("unexpected provider path %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		json.NewEncoder(w).Encode(portalInput{"code": 200, "data": result})
	}))
	defer provider.Close()
	reports := gaiaprovider.Reports{CreateURL: provider.URL + "/reports", DetailURL: provider.URL + "/reports/{reportId}"}
	server, handler := projectionServer(t, Options{Dialing: reports})
	db := server.DB
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	admin := loginProjectionUser(t, handler, "admin")
	const project = "standalone-legacy"
	if _, err := db.Exec(`INSERT INTO legacy_deploy_project(id,name,version,type) VALUES('standalone-legacy','旧单项','1','upgrade');
 INSERT INTO liveops_deployment_doc(family,id,payload) VALUES
 ('dp_appmodel_t','bounded-check','{"amId":"bounded-check","amName":"已登记验证","appId":"main","steps":[{"stepType":"startStep","stepName":"检查"}]}');`); err != nil {
		t.Fatal(err)
	}
	call := func(h http.Handler, id string, actor *http.Cookie) portalInput {
		t.Helper()
		var out portalInput
		identityRequest(t, h, "POST", engineeringServiceAPI+"/goon?id="+id, nil, actor, 200, &out)
		return out
	}
	seed := func(id, model string) {
		t.Helper()
		start := portalInput{
			"config": portalInput{"testType": "GAIA", "appId": "main", "reportName": id, "timeout": 300},
			"call":   portalInput{"beginTime": time.Now().UnixMilli()},
			"result": portalInput{"jobId": "imported-" + id},
		}
		test := portalInput{
			"config": portalInput{"scriptTestConfig": "require", "scriptTest": portalInput{"appId": "main", "testScriptId": model}},
			"result": portalInput{"gaiaTest": portalInput{}, "scriptTest": portalInput{}},
			"call":   portalInput{},
		}
		if _, err := db.Exec(`INSERT INTO legacy_deploy_service_log(id,project_id,app_id,service_id,service_name,deploy_type,deploy_level,batch_id,stage,status,start_result,dialing_test)
 VALUES($1,$2,'main',$1,$1,'appDeploy','M2',1,'start','run',$3,$4)`, id, project, marshalEngineering(start), marshalEngineering(test)); err != nil {
			t.Fatal(err)
		}
	}
	step := func(s *Server, id string) {
		t.Helper()
		if _, err := db.Exec("UPDATE liveops_engineering_items SET due=clock_timestamp() WHERE service=$1 AND state IN ('waiting','watch')", id); err != nil {
			t.Fatal(err)
		}
		if _, err := s.processEngineering(ctx); err != nil {
			t.Fatal(err)
		}
	}
	assert := func(id, stage, state string, pending, testTasks, jobs int) {
		t.Helper()
		var actualStage, actualState string
		var marks, tasks, executions int
		err := db.QueryRow(`SELECT l.stage,l.status,
 (SELECT count(*) FROM liveops_engineering_items x WHERE x.service=l.id AND x.receipt ? 'pendingTestFromStartup'),
 (SELECT count(*) FROM liveops_engineering_items i JOIN liveops_engineering_runs r ON r.id=i.run_id WHERE i.service=l.id AND r.stage='test'),
 (SELECT count(*) FROM liveops_engineering_items i JOIN liveops_engineering_runs r ON r.id=i.run_id JOIN liveops_deployment_doc d
 ON d.family='dp_appmodel_job_t' AND d.id=i.receipt#>>'{checks,0,jobId}' WHERE i.service=l.id AND r.stage='test')
 FROM legacy_deploy_service_log l WHERE l.id=$1`, id).Scan(&actualStage, &actualState, &marks, &tasks, &executions)
		if err != nil || actualStage != stage || actualState != state || marks != pending || tasks != testTasks || executions != jobs {
			t.Fatalf("%s got %s/%s marks=%d tasks=%d jobs=%d err=%v", id, actualStage, actualState, marks, tasks, executions, err)
		}
	}
	const recovered = "recover"
	seed(recovered, "bounded-check")
	if out := call(handler, recovered, admin); !recSuccess(out) {
		t.Fatal(out)
	}
	step(server, recovered)
	assert(recovered, "start", "run", 0, 0, 0)

	// Two identical reports can arrive through multiple manual refreshes.
	before := details.Load()
	var group sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < 3; i++ {
		group.Add(1)
		go func() {
			defer group.Done()
			<-start
			req := httptest.NewRequest("POST", engineeringServiceAPI+"/goon?id="+recovered, nil).WithContext(ctx)
			req.AddCookie(admin)
			res := httptest.NewRecorder()
			handler.ServeHTTP(res, req)
			var response portalInput
			if res.Code != 200 || json.Unmarshal(res.Body.Bytes(), &response) != nil || !recSuccess(response) {
				t.Errorf("replay %d %s", res.Code, res.Body.String())
			}
		}()
	}
	close(start)
	group.Wait()
	// A final incoming manual replay may itself have claimed the intent
	// after observing the phase transition. Use a separate row to prove
	// that the persisted intent remains recoverable by a restarted worker.
	if details.Load() <= before || creates.Load() != 1 {
		t.Fatal(details.Load(), creates.Load())
	}
	for i := 0; i < 4; i++ {
		step(server, recovered)
	}
	assert(recovered, "test", "success", 0, 1, 1)

	const restart = "restart"
	seed(restart, "bounded-check")
	if out := call(handler, restart, admin); !recSuccess(out) {
		t.Fatal(out)
	}
	step(server, restart)
	step(server, restart)
	assert(restart, "test", "create", 1, 0, 0)
	var schema string
	if err := db.QueryRow("SELECT current_schema()").Scan(&schema); err != nil {
		t.Fatal(err)
	}
	runHistoricalHandoffWorker(t, ctx, schema)
	assert(restart, "test", "success", 0, 1, 1)
	newServer, err := New(ctx, db, server.options)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		group.Add(1)
		go func() {
			defer group.Done()
			if _, err := newServer.scheduleHistoricalFollowup(ctx); err != nil {
				t.Error(err)
			}
		}()
	}
	group.Wait()
	for i := 0; i < 4; i++ {
		step(newServer, restart)
	}
	assert(restart, "test", "success", 0, 1, 1)

	for _, id := range []string{"cancelled", "test-failed"} {
		model := "bounded-check"
		if id == "test-failed" {
			model = "missing-local-model"
		}
		seed(id, model)
		if out := call(handler, id, admin); !recSuccess(out) {
			t.Fatal(out)
		}
		step(server, id)
		step(server, id)
		assert(id, "test", "create", 1, 0, 0)
	}
	var result portalInput
	identityRequest(t, handler, "POST", fmt.Sprintf("%s/cancel/single?projectId=%s&id=cancelled", engineeringAPI, project), nil, admin, 200, &result)
	if !recSuccess(result) {
		t.Fatal(result)
	}
	for i := 0; i < 4; i++ {
		step(newServer, "test-failed")
	}
	assert("cancelled", "test", "cancel", 0, 0, 0)
	assert("test-failed", "test", "fail", 0, 1, 0)

	const revoked = "revoked"
	operator := grantProjectionUser(t, handler, admin, "main", "handoff-operator", "operator")
	operatorCookie := loginProjectionUser(t, handler, operator.Username)
	seed(revoked, "bounded-check")
	if out := call(handler, revoked, operatorCookie); !recSuccess(out) {
		t.Fatal(out)
	}
	step(server, revoked)
	step(server, revoked)
	assert(revoked, "test", "create", 1, 0, 0)
	if _, err = db.Exec("UPDATE memberships SET role='viewer' WHERE project_id='main' AND user_id=$1", operator.ID); err != nil {
		t.Fatal(err)
	}
	step(newServer, revoked)
	assert(revoked, "test", "fail", 0, 0, 0)

	const isolated = "same-id"
	seed(isolated, "bounded-check")
	if out := call(handler, isolated, admin); !recSuccess(out) {
		t.Fatal(out)
	}
	step(server, isolated)
	step(server, isolated)
	assert(isolated, "test", "create", 1, 0, 0)
	other := createProjectionEnvironment(t, handler, admin, "另一工程环境")
	scope, err := server.legacyEnvironment(ctx, other)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = scope.db.Exec("INSERT INTO legacy_deploy_project(id,name,version,type) VALUES('standalone-legacy','同编号','1','upgrade')"); err != nil {
		t.Fatal(err)
	}
	if _, err = scope.db.Exec(`INSERT INTO legacy_deploy_service_log(id,project_id,app_id,service_id,deploy_type,deploy_level,batch_id,stage,status,dialing_test)
 VALUES('same-id','standalone-legacy',$1,'svc','appDeploy','M2',1,'test','create','{}')`, other); err != nil {
		t.Fatal(err)
	}
	if moved, err := scope.server.processEngineering(ctx); err != nil || moved {
		t.Fatal(moved, err)
	}
	var tasks int
	if err := scope.db.QueryRow("SELECT count(*) FROM liveops_engineering_items").Scan(&tasks); err != nil || tasks != 0 {
		t.Fatal(tasks, err)
	}
	assert(isolated, "test", "create", 1, 0, 0)
	for i := 0; i < 4; i++ {
		step(newServer, isolated)
	}
	assert(isolated, "test", "success", 0, 1, 1)
	var scheduleCount int
	if err = db.QueryRow("SELECT count(*) FROM liveops_engineering_schedules WHERE project=$1", project).Scan(&scheduleCount); err != nil || scheduleCount != 0 {
		t.Fatal(scheduleCount, err)
	}
}

func runHistoricalHandoffWorker(t *testing.T, ctx context.Context, schema string) {
	t.Helper()
	dsn := os.Getenv("LIVEOPS_TEST_DATABASE_URL")
	conn, err := url.Parse(dsn)
	if err != nil {
		t.Fatal("invalid test database URL")
	}
	if conn.Scheme == "postgres" || conn.Scheme == "postgresql" {
		query := conn.Query()
		query.Set("search_path", schema)
		conn.RawQuery = query.Encode()
		dsn = conn.String()
	} else {
		dsn += " search_path=" + schema
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	command := exec.CommandContext(ctx, executable, "-test.run", "^TestEngineeringGoonStandaloneHandoff$")
	command.Env = append(os.Environ(), "LIVEOPS_TEST_HANDOFF_DSN="+dsn)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("restart test-worker: %v, %s", err, output)
	}
}

func processHistoricalHandoffAfterRestart(t *testing.T, dsn string) {
	t.Helper()
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal("failed to open integration worker database")
	}
	defer db.Close()
	server, err := New(t.Context(), db, Options{AdminPassword: testEnvironmentPassword})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if _, err = db.Exec("UPDATE liveops_engineering_items SET due=clock_timestamp() WHERE service='restart' AND state IN ('waiting','watch')"); err != nil {
			t.Fatal(err)
		}
		if _, err = server.processEngineering(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}
