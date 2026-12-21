package execution_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hiops/internal/app"
	delivwire "hiops/internal/delivery/wire"
	"hiops/internal/deploy/contract"
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/store"
	"hiops/internal/testkit"
	"hiops/internal/testkit/previoushttp"
)

type testHarness struct {
	t           *testing.T
	db          *sql.DB
	srv         *app.Server
	handler     http.Handler
	adminCookie *http.Cookie
	csrfCookie  *http.Cookie
	envID       string
}

func newHarness(t *testing.T) *testHarness {
	t.Helper()
	dsn := testkit.PostgresDSN(t)
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(24)
	t.Cleanup(func() { _ = db.Close() })

	srv, err := app.New(context.Background(), db, app.Options{
		AdminPassword:  "ExecKernel!2026",
		EnvironmentDSN: dsn,
		Delivery:       delivwire.Options{CredentialKey: strings.Repeat("5a", 32)},
	})
	if err != nil {
		t.Fatalf("app.New: %v", err)
	}
	t.Cleanup(func() { srv.Close() })

	h := srv.Handler(nil)
	th := &testHarness{t: t, db: db, srv: srv, handler: h}

	rec := th.doRaw(http.MethodPost, "/api/v1/login", map[string]string{
		"username": "admin",
		"password": "ExecKernel!2026",
	}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin login failed: HTTP %d %s", rec.Code, rec.Body.String())
	}
	for _, c := range rec.Result().Cookies() {
		switch c.Name {
		case httpx.SessionCookieName:
			th.adminCookie = c
		case httpx.CSRFCookieName:
			th.csrfCookie = c
		}
	}
	var envResp struct {
		ID string `json:"id"`
	}
	th.api(http.MethodPost, "/api/v1/system/environments", map[string]any{
		"name":  "exec-env-" + store.UID()[:8],
		"class": "staging",
	}, nil, http.StatusCreated, &envResp)
	th.envID = envResp.ID
	th.api(http.MethodPost, "/api/v1/session/environment", map[string]any{
		"environmentId": th.envID,
	}, nil, http.StatusOK, nil)
	return th
}

func (th *testHarness) doRaw(method, path string, body any, headers map[string]string) *httptest.ResponseRecorder {
	th.t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			th.t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, "https://hiops.invalid"+path, reader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if th.adminCookie != nil {
		req.AddCookie(th.adminCookie)
	}
	if th.csrfCookie != nil {
		req.AddCookie(th.csrfCookie)
		if method != http.MethodGet && method != http.MethodHead {
			req.Header.Set("X-CSRF-Token", th.csrfCookie.Value)
		}
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	th.handler.ServeHTTP(w, req)
	return w
}

func (th *testHarness) api(method, path string, body any, headers map[string]string, wantStatus int, out any) {
	th.t.Helper()
	rec := th.doRaw(method, path, body, headers)
	if wantStatus > 0 && rec.Code != wantStatus {
		th.t.Fatalf("%s %s: got HTTP %d, want %d: %s", method, path, rec.Code, wantStatus, rec.Body.String())
	}
	if out != nil && rec.Body.Len() > 0 {
		if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
			th.t.Fatalf("decode %s %s: %v (%s)", method, path, err, rec.Body.String())
		}
	}
}

// customProbeExecutor proves P5-15 extensibility: registering ONE StepExecutor adds a
// brand-new step type with ZERO edits to engine, worker SQL, or any other package.
type customProbeExecutor struct {
	mu       sync.Mutex
	attempts map[string]int
	hook     func(req execution.DispatchRequest) (execution.DispatchResult, error)
	qHook    func(req execution.QueryRequest) (execution.QueryResult, error)
	hosts    bool
	typ      string
}

func (e *customProbeExecutor) Type() string       { return e.typ }
func (e *customProbeExecutor) TargetsHosts() bool { return e.hosts }
func (e *customProbeExecutor) IdempotencyKey(req execution.DispatchRequest) string {
	return execution.DefaultIdempotencyKey(req)
}
func (e *customProbeExecutor) Descriptor() execution.ExecutorDescriptor {
	return execution.ExecutorDescriptor{
		Type:         e.typ,
		DisplayName:  "自定义探针步骤",
		Category:     "custom",
		TargetsHosts: e.hosts,
		Description:  "验证仅注册执行器即可扩展新步骤类型",
	}
}
func (e *customProbeExecutor) Validate(_ context.Context, raw json.RawMessage) error {
	if len(raw) == 0 {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return err
	}
	if bad, _ := m["invalid"].(bool); bad {
		return errors.New("probe input marked invalid")
	}
	return nil
}
func (e *customProbeExecutor) ExpandTargets(_ context.Context, req execution.ExpandRequest) ([]execution.TargetSpec, error) {
	var in struct {
		Hosts []string `json:"hosts"`
	}
	_ = json.Unmarshal(req.StepInput, &in)
	if len(in.Hosts) > 0 {
		out := make([]execution.TargetSpec, 0, len(in.Hosts))
		for _, h := range in.Hosts {
			out = append(out, execution.TargetSpec{Kind: execution.TargetHost, Key: h, ServiceName: req.ServiceName})
		}
		return out, nil
	}
	return []execution.TargetSpec{{Kind: execution.TargetExternal, Key: e.typ + ":" + req.StepKey, ServiceName: req.ServiceName}}, nil
}
func (e *customProbeExecutor) Dispatch(_ context.Context, req execution.DispatchRequest) (execution.DispatchResult, error) {
	e.mu.Lock()
	if e.attempts == nil {
		e.attempts = map[string]int{}
	}
	e.attempts[req.TargetKey]++
	e.mu.Unlock()
	if e.hook != nil {
		return e.hook(req)
	}
	return execution.DispatchResult{Done: true, Status: execution.StatusSucceeded, Message: "probe-ok"}, nil
}
func (e *customProbeExecutor) Query(_ context.Context, req execution.QueryRequest) (execution.QueryResult, error) {
	if e.qHook != nil {
		return e.qHook(req)
	}
	return execution.QueryResult{Done: true, Status: execution.StatusSucceeded, Message: "query-ok"}, nil
}
func (e *customProbeExecutor) Cancel(_ context.Context, _ execution.CancelRequest) error { return nil }
func (e *customProbeExecutor) RevokeCleanup(_ context.Context, _ execution.CancelRequest) error {
	return nil
}

// TestMigrationV146ThreeWayPostgres verifies Migration v146 across fresh install,
// idempotent replay, and step upgrade from v145 with existing rows (开发指南 §4.4).
func TestMigrationV146ThreeWayPostgres(t *testing.T) {
	ctx := context.Background()

	// 1. Fresh install + 2. Idempotent replay.
	th := newHarness(t)
	if _, err := th.db.ExecContext(ctx, execution.Schema); err != nil {
		t.Fatalf("idempotent replay of v146 execution.Schema failed: %v", err)
	}
	for _, tbl := range []string{"exec_runs", "exec_steps", "exec_targets", "exec_attempts", "exec_events", "exec_target_locks"} {
		var exists bool
		if err := th.db.QueryRowContext(ctx, `SELECT to_regclass($1) IS NOT NULL`, tbl).Scan(&exists); err != nil || !exists {
			t.Fatalf("expected table %s after v146 migration, exists=%v err=%v", tbl, exists, err)
		}
	}

	// 3. Step upgrade from v145 with pre-existing data via real app.New().
	upDSN := testkit.PostgresDSN(t)
	upDB, err := sql.Open("postgres", upDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer upDB.Close()

	allMigs := app.SchemaMigrations()
	var upTo145 []store.Migration
	for _, m := range allMigs {
		if m.Version <= 145 {
			upTo145 = append(upTo145, m)
		}
	}
	tx, err := upDB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyMigrations(ctx, tx, upTo145); err != nil {
		tx.Rollback()
		t.Fatalf("apply migrations 1..145: %v", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO api_idempotency_keys(scope_key,idem_key,method,path,request_sha256,status_code,response_body,expires_at) VALUES('pre-v146','k1','POST','/api/v1/test','sha1',200,'{"ok":true}'::bytea,now()+interval '1 hour') ON CONFLICT DO NOTHING`); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	upSrv, err := app.New(ctx, upDB, app.Options{
		AdminPassword:  "UpgradeV146!2026",
		EnvironmentDSN: upDSN,
		Delivery:       delivwire.Options{CredentialKey: strings.Repeat("5b", 32)},
	})
	if err != nil {
		t.Fatalf("step upgrade to v146 via app.New failed: %v", err)
	}
	defer upSrv.Close()

	var maxVer int
	if err := upDB.QueryRowContext(ctx, `SELECT max(version) FROM store_schema_versions`).Scan(&maxVer); err != nil || maxVer < 146 {
		t.Fatalf("expected store_schema_versions >= 146 after upgrade, got %d err=%v", maxVer, err)
	}
	var preCnt int
	if err := upDB.QueryRowContext(ctx, `SELECT count(*) FROM api_idempotency_keys WHERE scope_key='pre-v146' AND idem_key='k1'`).Scan(&preCnt); err != nil || preCnt != 1 {
		t.Fatalf("expected pre-v146 row preserved across upgrade, got %d err=%v", preCnt, err)
	}
}

// TestStepExecutorExtensibilityAndSSEStreamPostgres verifies:
//   - Registering a new step type ("customProbe") needs ONLY 1 Register() call with zero edits elsewhere
//   - GET /executions/step-types returns it
//   - POST /executions with Idempotency-Key returns 202 and replays cleanly
//   - GET /executions shows the kernel run in the unified view
//   - GET /executions/{id}/events streams SSE and resumes strictly after Last-Event-ID
func TestStepExecutorExtensibilityAndSSEStreamPostgres(t *testing.T) {
	ctx := context.Background()
	th := newHarness(t)
	execSvc := th.srv.ExecutionService()

	probe := &customProbeExecutor{typ: "customProbe", hosts: true}
	if err := execSvc.Registry.Register(probe); err != nil {
		t.Fatalf("Register customProbe: %v", err)
	}

	// Step types API lists the newly registered executor without touching any other file.
	var stepTypes struct {
		Items []execution.ExecutorDescriptor `json:"items"`
	}
	th.api(http.MethodGet, "/api/v1/environments/"+th.envID+"/executions/step-types", nil, nil, http.StatusOK, &stepTypes)
	foundCustom := false
	for _, it := range stepTypes.Items {
		if it.Type == "customProbe" && it.TargetsHosts {
			foundCustom = true
			break
		}
	}
	if !foundCustom {
		t.Fatalf("expected customProbe in step-types API, got %+v", stepTypes.Items)
	}

	// Create DAG run via HTTP with Idempotency-Key -> 202 Accepted.
	body := map[string]any{
		"kind":        execution.KindTemplate,
		"name":        "扩展步骤 DAG 验证",
		"serviceName": "probe-svc",
		"steps": []map[string]any{
			{"stepKey": "s1", "name": "准备控制", "executorType": "startStep"},
			{"stepKey": "s2", "name": "自定义探针", "executorType": "customProbe", "dependsOn": []string{"s1"}, "input": map[string]any{"hosts": []string{"h-ext-1", "h-ext-2"}}},
		},
	}
	var created execution.Run
	th.api(http.MethodPost, "/api/v1/environments/"+th.envID+"/executions", body,
		map[string]string{httpx.IdempotencyKeyHeader: "idem-ext-1"}, http.StatusAccepted, &created)
	if created.ID == "" || created.Status != execution.StatusPending {
		t.Fatalf("unexpected created run: %+v", created)
	}

	// Idempotent replay returns exact same run ID.
	var replayed execution.Run
	th.api(http.MethodPost, "/api/v1/environments/"+th.envID+"/executions", body,
		map[string]string{httpx.IdempotencyKeyHeader: "idem-ext-1"}, http.StatusAccepted, &replayed)
	if replayed.ID != created.ID {
		t.Fatalf("expected idempotent replay %s, got %s", created.ID, replayed.ID)
	}

	// Advance DAG to completion.
	for i := 0; i < 10; i++ {
		_, err := execSvc.AdvanceWithBurst(ctx, th.envID)
		if err != nil {
			t.Fatalf("AdvanceWithBurst: %v", err)
		}
		cur, err := execSvc.GetRun(ctx, th.envID, created.ID)
		if err != nil {
			t.Fatal(err)
		}
		if cur.Status == execution.StatusSucceeded {
			break
		}
	}
	var detail execution.Run
	th.api(http.MethodGet, "/api/v1/environments/"+th.envID+"/executions/"+created.ID, nil, nil, http.StatusOK, &detail)
	if detail.Status != execution.StatusSucceeded {
		t.Fatalf("expected run succeeded, got %+v", detail)
	}

	// Verify run appears in unified GET /api/v1/environments/{env}/executions list!
	var unified struct {
		Items []struct {
			ID         string `json:"id"`
			Status     string `json:"status"`
			DetailPath string `json:"detailPath"`
		} `json:"items"`
	}
	th.api(http.MethodGet, "/api/v1/environments/"+th.envID+"/executions", nil, nil, http.StatusOK, &unified)
	foundInUnified := false
	for _, it := range unified.Items {
		if it.ID == created.ID && it.Status == "succeeded" {
			foundInUnified = true
			break
		}
	}
	if !foundInUnified {
		t.Fatalf("expected kernel run %s in unified /executions list, got %+v", created.ID, unified.Items)
	}

	// Verify SSE event stream + Last-Event-ID resume returns only strictly newer events.
	sseRec := th.doRaw(http.MethodGet, "/api/v1/environments/"+th.envID+"/executions/"+created.ID+"/events?follow=false", nil, nil)
	if sseRec.Code != http.StatusOK || !strings.Contains(sseRec.Header().Get("Content-Type"), "text/event-stream") {
		t.Fatalf("unexpected SSE response: HTTP %d ct=%q body=%s", sseRec.Code, sseRec.Header().Get("Content-Type"), sseRec.Body.String())
	}
	allEvents, err := execSvc.ListEventsAfter(ctx, th.envID, created.ID, 0, 100)
	if err != nil || len(allEvents) < 4 {
		t.Fatalf("expected >=4 execution events, got %d err=%v", len(allEvents), err)
	}
	cutSeq := allEvents[1].Seq
	resumeRec := th.doRaw(http.MethodGet, "/api/v1/environments/"+th.envID+"/executions/"+created.ID+"/events?follow=false", nil,
		map[string]string{"Last-Event-ID": fmt.Sprintf("%d", cutSeq)})
	if resumeRec.Code != http.StatusOK {
		t.Fatalf("SSE resume failed: HTTP %d", resumeRec.Code)
	}
	resumeBody := resumeRec.Body.String()
	if strings.Contains(resumeBody, fmt.Sprintf("id: %d\n", allEvents[0].Seq)) || strings.Contains(resumeBody, fmt.Sprintf("id: %d\n", cutSeq)) {
		t.Fatalf("SSE resume replayed already-seen events <= %d:\n%s", cutSeq, resumeBody)
	}
	if !strings.Contains(resumeBody, fmt.Sprintf("id: %d\n", allEvents[len(allEvents)-1].Seq)) {
		t.Fatalf("SSE resume missed latest event %d:\n%s", allEvents[len(allEvents)-1].Seq, resumeBody)
	}
}

// TestServiceInstanceTargetLockAcrossDifferentTemplatesPostgres verifies P5-15 target lock:
// Two DIFFERENT templates targeting the SAME (env, serviceName, host) -> second is REJECTED;
// disjoint host -> allowed; once first finishes, original host succeeds again!
func TestServiceInstanceTargetLockAcrossDifferentTemplatesPostgres(t *testing.T) {
	ctx := context.Background()
	th := newHarness(t)
	th.handler = previoushttp.Handler(t, th.srv, nil, func(*app.Server) previoushttp.Options { return previoushttp.Options{} })
	envDB, err := th.srv.OpenEnvironmentDB(ctx, th.envID)
	if err != nil {
		t.Fatal(err)
	}
	for _, hSpec := range [][2]string{{"host-lock-1", "10.99.0.1"}, {"host-lock-2", "10.99.0.2"}} {
		if _, err := th.db.ExecContext(ctx, `INSERT INTO node_agents(id,project_id,name,environment,address,token_hash) VALUES($1,$2,$3,'staging',$4,$5)`,
			"node-"+hSpec[0], th.envID, hSpec[0], hSpec[1], "0000000000000000000000000000000000000000000000000000000000000000"); err != nil {
			t.Fatal(err)
		}
	}

	saveTpl := func(name string) string {
		var out map[string]any
		th.api(http.MethodPost, contract.Prefix+"/save", map[string]any{
			"amName": name, "amVersion": "1.0.0", "amType": "app", "share": "N",
			"steps": []map[string]any{
				{
					"stepType": "createStack", "stepName": "Catalog", "hostInfos": "${targetHosts}",
					"groupId": "grp-" + name, "groupName": name, "port": 8089,
					"processRule": name, "runUser": "ops", "workPath": "/opt/hiops/" + name, "logPath": "/opt/hiops/log",
					"command": []map[string]any{{"name": "Check", "script": "ok"}},
				},
				{"stepType": "startStep", "stepName": "Start"},
			},
		}, nil, http.StatusOK, &out)
		id, _ := out["data"].(string)
		if id == "" {
			t.Fatalf("save template %s failed: %+v", name, out)
		}
		return id
	}
	tplA := saveTpl("order-tpl-A")
	tplB := saveTpl("order-tpl-B")

	deployTpl := func(amID, jobName, svcName, host string) map[string]any {
		var out map[string]any
		th.api(http.MethodPost, httpx.LegacyPrefix+"/opsAppDeploy/api/deploy/deployApp", map[string]any{
			"amId":        amID,
			"jobName":     jobName,
			"serviceName": svcName,
			"regions":     "global",
			"timeOut":     "600",
			"inputParams": []map[string]any{
				{"key": "targetHosts", "type": "hosts", "value": []map[string]any{{"hostName": host, "ip": "10.99.0.1"}}},
			},
		}, nil, http.StatusOK, &out)
		return out
	}

	// 1. Deploy tplA for service "order-api" on host-1 -> accepted.
	r1 := deployTpl(tplA, "job-a-1", "order-api", "host-lock-1")
	job1, _ := r1["jobId"].(string)
	if fmt.Sprint(r1["code"]) != "200" || job1 == "" {
		t.Fatalf("first deploy tplA failed: %+v", r1)
	}

	// 2. Deploy DIFFERENT template tplB for SAME service "order-api" on SAME host-1 -> MUST BE REJECTED!
	r2 := deployTpl(tplB, "job-b-conflict", "order-api", "host-lock-1")
	if fmt.Sprint(r2["code"]) == "200" {
		t.Fatalf("expected DIFFERENT template tplB on same service instance (order-api@host-lock-1) to be rejected, got %+v", r2)
	}

	// 3. Deploy tplB for SAME service "order-api" on DIFFERENT host-2 -> allowed!
	r3 := deployTpl(tplB, "job-b-host2", "order-api", "host-lock-2")
	if fmt.Sprint(r3["code"]) != "200" || fmt.Sprint(r3["jobId"]) == "" {
		t.Fatalf("expected tplB on disjoint host-lock-2 to succeed, got %+v", r3)
	}

	// 4. Deploy tplB for DIFFERENT service "billing-api" on SAME host-1 -> allowed!
	r4 := deployTpl(tplB, "job-b-other-svc", "billing-api", "host-lock-1")
	if fmt.Sprint(r4["code"]) != "200" || fmt.Sprint(r4["jobId"]) == "" {
		t.Fatalf("expected different service billing-api on host-lock-1 to succeed, got %+v", r4)
	}

	// 5. Once job1 finishes, deploying tplB for "order-api" on host-lock-1 succeeds!
	if _, err := envDB.ExecContext(ctx, `UPDATE deploy_stacks SET payload=jsonb_set(payload,'{status}','"success"') WHERE family='dp_appmodel_job_t' AND id=$1`, job1); err != nil {
		t.Fatal(err)
	}
	r5 := deployTpl(tplB, "job-b-after-done", "order-api", "host-lock-1")
	if fmt.Sprint(r5["code"]) != "200" || fmt.Sprint(r5["jobId"]) == "" {
		t.Fatalf("expected tplB on order-api@host-lock-1 after job1 finished to succeed, got %+v", r5)
	}
}

// TestFailurePoliciesRetryToleranceOnFailureContinuePostgres verifies Issue 31 policies:
// step retry, step onFailure=continue -> succeeded_with_warnings, host batching + failureTolerancePercent,
// and default strict fail-fast cancellation.
func TestFailurePoliciesRetryToleranceOnFailureContinuePostgres(t *testing.T) {
	ctx := context.Background()
	th := newHarness(t)
	execSvc := th.srv.ExecutionService()

	var flakyCalls atomic.Int32
	execSvc.Registry.MustRegister(&customProbeExecutor{
		typ:   "policyProbe",
		hosts: true,
		hook: func(req execution.DispatchRequest) (execution.DispatchResult, error) {
			switch req.TargetKey {
			case "flaky-host":
				n := flakyCalls.Add(1)
				if n < 3 {
					return execution.DispatchResult{Done: true, Status: execution.StatusFailed, Message: fmt.Sprintf("transient fail #%d", n)}, nil
				}
				return execution.DispatchResult{Done: true, Status: execution.StatusSucceeded, Message: "recovered on 3rd attempt"}, nil
			case "always-fail", "bad-host-1":
				return execution.DispatchResult{Done: true, Status: execution.StatusFailed, Message: "permanent error"}, nil
			default:
				return execution.DispatchResult{Done: true, Status: execution.StatusSucceeded, Message: "ok"}, nil
			}
		},
	})

	driveToTerminal := func(runID string) execution.Run {
		t.Helper()
		for i := 0; i < 30; i++ {
			_, err := execSvc.AdvanceWithBurst(ctx, th.envID)
			if err != nil {
				t.Fatal(err)
			}
			cur, err := execSvc.GetRun(ctx, th.envID, runID)
			if err != nil {
				t.Fatal(err)
			}
			if execution.IsTerminalStatus(cur.Status) {
				return cur
			}
			time.Sleep(15 * time.Millisecond)
		}
		cur, _ := execSvc.GetRun(ctx, th.envID, runID)
		t.Fatalf("run %s did not reach terminal state: %+v", runID, cur)
		return cur
	}

	// 1. Step retry: retryCount=2 -> fails twice, succeeds on 3rd attempt -> succeeded!
	runRetry, err := execSvc.CreateRun(ctx, execution.CreateRunRequest{
		EnvID: th.envID, Kind: execution.KindTemplate, Name: "retry-test", ServiceName: "svc-retry", Actor: "admin",
		Steps: []execution.StepSpec{{
			Key: "s1", Name: "重试步骤", ExecutorType: "policyProbe",
			Input:  json.RawMessage(`{"hosts":["flaky-host"]}`),
			Policy: execution.StepPolicy{RetryCount: 2, RetryIntervalSeconds: 0},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Make retry due immediately for fast deterministic test.
	for i := 0; i < 10; i++ {
		_, _ = th.db.ExecContext(ctx, `UPDATE exec_targets SET next_retry_at=now()-interval '1 second' WHERE run_id=$1 AND next_retry_at IS NOT NULL`, runRetry.ID)
		_, _ = th.db.ExecContext(ctx, `UPDATE exec_runs SET due=now()-interval '1 second' WHERE id=$1`, runRetry.ID)
		_, _ = execSvc.AdvanceRun(ctx, runRetry.ID)
		cur, _ := execSvc.GetRun(ctx, th.envID, runRetry.ID)
		if execution.IsTerminalStatus(cur.Status) {
			if cur.Status != execution.StatusSucceeded || cur.Steps[0].Targets[0].AttemptCount != 3 {
				t.Fatalf("expected retry run succeeded after 3 attempts, got %+v", cur)
			}
			break
		}
	}

	// 2. onFailure="continue": step 1 fails -> succeeded_with_warnings, dependent step 2 still executes -> run succeeded_with_warnings!
	runCont, err := execSvc.CreateRun(ctx, execution.CreateRunRequest{
		EnvID: th.envID, Kind: execution.KindTemplate, Name: "continue-test", ServiceName: "svc-cont", Actor: "admin",
		Steps: []execution.StepSpec{
			{Key: "s1", Name: "允许失败步骤", ExecutorType: "policyProbe", Input: json.RawMessage(`{"hosts":["always-fail"]}`), Policy: execution.StepPolicy{OnFailure: execution.OnFailureContinue}},
			{Key: "s2", Name: "后续步骤", ExecutorType: "policyProbe", DependsOn: []string{"s1"}, Input: json.RawMessage(`{"hosts":["ok-host"]}`)},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	gotCont := driveToTerminal(runCont.ID)
	if gotCont.Status != execution.StatusSucceededWithWarnings || gotCont.Steps[0].Status != execution.StatusSucceededWithWarnings || gotCont.Steps[1].Status != execution.StatusSucceeded {
		t.Fatalf("expected onFailure=continue -> succeeded_with_warnings + downstream succeeded, got %+v", gotCont)
	}
	// P-07: a run that finished with warnings can retry the warned step.
	retried, err := execSvc.RetryRun(ctx, th.envID, runCont.ID, execution.ResolutionInput{ActorID: "admin"})
	if err != nil {
		t.Fatalf("retry of a run with warnings rejected: %v", err)
	}
	if retried.Status != execution.StatusRunning || retried.Steps[0].Status != execution.StatusPending || retried.Steps[1].Status != execution.StatusSucceeded {
		t.Fatalf("retry should reset only the warned step, got run=%s steps=%s/%s", retried.Status, retried.Steps[0].Status, retried.Steps[1].Status)
	}
	if again := driveToTerminal(runCont.ID); again.Status != execution.StatusSucceededWithWarnings {
		t.Fatalf("retried warned step should finish with warnings again, got %s", again.Status)
	}

	// 3. Host batching + failureTolerancePercent=25 (1 of 4 fails <= 25%) -> batch 2 proceeds -> succeeded_with_warnings!
	cancelFalse := false
	runTol, err := execSvc.CreateRun(ctx, execution.CreateRunRequest{
		EnvID: th.envID, Kind: execution.KindTemplate, Name: "tolerance-test", ServiceName: "svc-tol", Actor: "admin",
		Steps: []execution.StepSpec{{
			Key: "s1", Name: "分批容错步骤", ExecutorType: "policyProbe",
			Input:  json.RawMessage(`{"hosts":["bad-host-1","ok-2","ok-3","ok-4"]}`),
			Policy: execution.StepPolicy{BatchSize: 2, MaxConcurrency: 2, FailureTolerancePercent: 25, CancelOthersOnFailure: &cancelFalse},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	gotTol := driveToTerminal(runTol.ID)
	if gotTol.Status != execution.StatusSucceededWithWarnings {
		t.Fatalf("expected 1/4 failure with 25%% tolerance -> succeeded_with_warnings, got %+v", gotTol)
	}
	okTargets := 0
	for _, tgt := range gotTol.Steps[0].Targets {
		if tgt.Status == execution.StatusSucceeded {
			okTargets++
		}
	}
	if okTargets != 3 {
		t.Fatalf("expected 3 healthy hosts in batch 1 & 2 to succeed, got %d", okTargets)
	}

	// 4. Default strict fail-fast: failureTolerancePercent=0 -> batch 1 failure cancels batch 2 & downstream step!
	runStrict, err := execSvc.CreateRun(ctx, execution.CreateRunRequest{
		EnvID: th.envID, Kind: execution.KindTemplate, Name: "strict-test", ServiceName: "svc-strict", Actor: "admin",
		Steps: []execution.StepSpec{
			{Key: "s1", Name: "默认严格失败", ExecutorType: "policyProbe", Input: json.RawMessage(`{"hosts":["bad-host-1","ok-2","ok-3"]}`), Policy: execution.StepPolicy{BatchSize: 2}},
			{Key: "s2", Name: "下游步骤", ExecutorType: "policyProbe", DependsOn: []string{"s1"}, Input: json.RawMessage(`{"hosts":["ok-4"]}`)},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	gotStrict := driveToTerminal(runStrict.ID)
	if gotStrict.Status != execution.StatusFailed || gotStrict.Steps[1].Status != execution.StatusCancelled {
		t.Fatalf("expected strict fail-fast to fail run and cancel downstream step, got %+v", gotStrict)
	}
	downstream := gotStrict.Steps[1]
	if len(downstream.Targets) != 1 || !strings.Contains(downstream.ErrorMessage, "默认严格失败") || downstream.Targets[0].ErrorMessage != downstream.ErrorMessage || downstream.Targets[0].AttemptCount != 0 {
		t.Fatalf("dependent step and target should report the failed prerequisite without executing: %+v", downstream)
	}

}

// TestUnconfirmedLateWritebackAndAuditedManualActionsPostgres verifies Issues 25, 26, 27
// and the 3 audited manual resolution actions (reconcile, confirm-succeeded, abandon).
func TestUnconfirmedLateWritebackAndAuditedManualActionsPostgres(t *testing.T) {
	ctx := context.Background()
	th := newHarness(t)
	execSvc := th.srv.ExecutionService()

	var externalDone atomic.Bool
	var forceQueryErr atomic.Bool
	execSvc.Registry.MustRegister(&customProbeExecutor{
		typ:   "asyncProbe",
		hosts: true,
		hook: func(req execution.DispatchRequest) (execution.DispatchResult, error) {
			if req.TargetKey == "fast-sibling" {
				return execution.DispatchResult{Done: true, Status: execution.StatusSucceeded, Message: "fast ok"}, nil
			}
			return execution.DispatchResult{Done: false, Status: execution.StatusRunning, ExternalRef: "ext-" + req.TargetKey, Message: "dispatched"}, nil
		},
		qHook: func(req execution.QueryRequest) (execution.QueryResult, error) {
			if forceQueryErr.Load() && req.TargetKey == "broken-target" {
				return execution.QueryResult{}, errors.New("simulated corrupt backend payload")
			}
			if externalDone.Load() {
				return execution.QueryResult{Done: true, Status: execution.StatusSucceeded, Message: "late external success"}, nil
			}
			return execution.QueryResult{Done: false, Status: execution.StatusRunning, Message: "still running"}, nil
		},
	})

	// 1. Timeout -> unconfirmed WITHOUT cancelling fast sibling; retry rejected while external still running; reconcile writes back late success!
	run1, err := execSvc.CreateRun(ctx, execution.CreateRunRequest{
		EnvID: th.envID, Kind: execution.KindTemplate, Name: "unconf-test", ServiceName: "svc-unconf", Actor: "admin",
		Steps: []execution.StepSpec{{
			Key: "s1", Name: "异步步骤", ExecutorType: "asyncProbe",
			Input:  json.RawMessage(`{"hosts":["slow-host","fast-sibling"]}`),
			Policy: execution.StepPolicy{TimeoutSeconds: 30},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := execSvc.AdvanceRun(ctx, run1.ID); err != nil {
		t.Fatal(err)
	}
	// Expire slow-host deadline so it becomes unconfirmed while fast-sibling is already succeeded!
	if _, err := th.db.ExecContext(ctx, `UPDATE exec_targets SET deadline=now()-interval '5 seconds' WHERE run_id=$1 AND target_key='slow-host'`, run1.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := execSvc.AdvanceRun(ctx, run1.ID); err != nil {
		t.Fatal(err)
	}
	cur1, err := execSvc.GetRun(ctx, th.envID, run1.ID)
	if err != nil {
		t.Fatal(err)
	}
	if cur1.Status != execution.StatusUnconfirmed {
		t.Fatalf("expected run unconfirmed after target timeout, got %+v", cur1)
	}
	var slowTargetID string
	for _, tgt := range cur1.Steps[0].Targets {
		if tgt.TargetKey == "fast-sibling" && tgt.Status != execution.StatusSucceeded {
			t.Fatalf("unconfirmed peer must NOT cancel fast-sibling, got %+v", tgt)
		}
		if tgt.TargetKey == "slow-host" {
			slowTargetID = tgt.ID
			if tgt.Status != execution.StatusUnconfirmed {
				t.Fatalf("expected slow-host unconfirmed, got %+v", tgt)
			}
		}
	}

	// Retry while external job is still running MUST be rejected (Issue 26)!
	retryRec := th.doRaw(http.MethodPost, "/api/v1/environments/"+th.envID+"/executions/"+run1.ID+"/actions/retry", map[string]any{}, nil)
	if retryRec.Code == http.StatusOK {
		t.Fatalf("expected retry while external job is still running to be rejected, got 200: %s", retryRec.Body.String())
	}

	// External finishes -> reconcile API writes back terminal succeeded & releases target locks!
	externalDone.Store(true)
	var recOut httpx.CommandResult
	th.api(http.MethodPost, "/api/v1/environments/"+th.envID+"/executions/"+run1.ID+"/actions/reconcile",
		map[string]any{"targetId": slowTargetID}, nil, http.StatusOK, &recOut)
	if recOut.Status != execution.StatusSucceeded {
		t.Fatalf("expected reconcile late writeback -> succeeded, got %+v", recOut)
	}

	// 2. confirm-succeeded requires rationale; with rationale -> succeeds, resumes downstream DAG & writes audit!
	externalDone.Store(false)
	run2, err := execSvc.CreateRun(ctx, execution.CreateRunRequest{
		EnvID: th.envID, Kind: execution.KindTemplate, Name: "confirm-test", ServiceName: "svc-confirm", Actor: "admin",
		Steps: []execution.StepSpec{
			{Key: "s1", Name: "待确认步骤", ExecutorType: "asyncProbe", Input: json.RawMessage(`{"hosts":["confirm-host"]}`), Policy: execution.StepPolicy{TimeoutSeconds: 30}},
			{Key: "s2", Name: "后续验证", ExecutorType: "startStep", DependsOn: []string{"s1"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = execSvc.AdvanceRun(ctx, run2.ID)
	_, _ = th.db.ExecContext(ctx, `UPDATE exec_targets SET deadline=now()-interval '5 seconds' WHERE run_id=$1`, run2.ID)
	_, _ = execSvc.AdvanceRun(ctx, run2.ID)
	// F-13: the rationale is optional; an empty body confirms the target.
	var confOut httpx.CommandResult
	th.api(http.MethodPost, "/api/v1/environments/"+th.envID+"/executions/"+run2.ID+"/actions/confirm-succeeded",
		map[string]any{}, nil, http.StatusOK, &confOut)
	// Advance downstream step s2 -> run completes succeeded!
	_, _ = execSvc.AdvanceRun(ctx, run2.ID)
	afterConf, _ := execSvc.GetRun(ctx, th.envID, run2.ID)
	if afterConf.Status != execution.StatusSucceeded {
		t.Fatalf("expected confirm-succeeded to resume downstream s2 to succeeded, got %+v", afterConf)
	}

	// 3. Repeated internal errors isolate run3 to manual_intervention WITHOUT slowing healthy run4; abandon releases lock & audits!
	forceQueryErr.Store(true)
	run3, err := execSvc.CreateRun(ctx, execution.CreateRunRequest{
		EnvID: th.envID, Kind: execution.KindTemplate, Name: "broken-run", ServiceName: "svc-broken", Actor: "admin",
		Policy: execution.RunPolicy{MaxErrorCount: 2},
		Steps:  []execution.StepSpec{{Key: "s1", Name: "异常步骤", ExecutorType: "asyncProbe", Input: json.RawMessage(`{"hosts":["broken-target"]}`)}},
	})
	if err != nil {
		t.Fatal(err)
	}
	run4, err := execSvc.CreateRun(ctx, execution.CreateRunRequest{
		EnvID: th.envID, Kind: execution.KindTemplate, Name: "healthy-sibling", ServiceName: "svc-healthy", Actor: "admin",
		Steps: []execution.StepSpec{{Key: "s1", Name: "健康控制", ExecutorType: "startStep"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ {
		_, _ = th.db.ExecContext(ctx, `UPDATE exec_runs SET due=now()-interval '1 second' WHERE id IN ($1,$2)`, run3.ID, run4.ID)
		_, _ = execSvc.AdvanceWithBurst(ctx, th.envID)
	}
	got3, _ := execSvc.GetRun(ctx, th.envID, run3.ID)
	got4, _ := execSvc.GetRun(ctx, th.envID, run4.ID)
	if got3.Status != execution.StatusManualIntervention || got4.Status != execution.StatusSucceeded {
		t.Fatalf("expected broken run isolated to manual_intervention while healthy sibling succeeded; got run3=%s run4=%s", got3.Status, got4.Status)
	}
	// Abandon run3 with mandatory rationale -> failed + locks released!
	var abOut httpx.CommandResult
	th.api(http.MethodPost, "/api/v1/environments/"+th.envID+"/executions/"+run3.ID+"/actions/abandon",
		map[string]any{"rationale": "后端坏数据已人工处置并放弃本批次"}, nil, http.StatusOK, &abOut)
	if abOut.Status != execution.StatusFailed {
		t.Fatalf("expected abandon -> failed, got %+v", abOut)
	}
	var remainingLocks int
	if err := th.db.QueryRowContext(ctx, `SELECT count(*) FROM exec_target_locks WHERE run_id=$1`, run3.ID).Scan(&remainingLocks); err != nil || remainingLocks != 0 {
		t.Fatalf("expected target locks released on abandon, got %d err=%v", remainingLocks, err)
	}

	// P-09: internal errors only count while they come one after another; a clean pass resets the count.
	run5, err := execSvc.CreateRun(ctx, execution.CreateRunRequest{
		EnvID: th.envID, Kind: execution.KindTemplate, Name: "flaky-run", ServiceName: "svc-flaky", Actor: "admin",
		Policy: execution.RunPolicy{MaxErrorCount: 2},
		Steps:  []execution.StepSpec{{Key: "s1", Name: "偶发异常步骤", ExecutorType: "asyncProbe", Input: json.RawMessage(`{"hosts":["broken-target"]}`)}},
	})
	if err != nil {
		t.Fatal(err)
	}
	errorCount := func() int {
		t.Helper()
		var n int
		if err := th.db.QueryRowContext(ctx, `SELECT error_count FROM exec_runs WHERE id=$1`, run5.ID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	advance5 := func() {
		_, _ = th.db.ExecContext(ctx, `UPDATE exec_runs SET due=now()-interval '1 second' WHERE id=$1`, run5.ID)
		_, _ = execSvc.AdvanceRun(ctx, run5.ID)
	}
	forceQueryErr.Store(true)
	for i := 0; i < 4 && errorCount() == 0; i++ {
		advance5()
	}
	if errorCount() != 1 {
		t.Fatalf("expected one internal error recorded, got %d", errorCount())
	}
	forceQueryErr.Store(false)
	advance5()
	if n := errorCount(); n != 0 {
		t.Fatalf("expected a clean pass to reset error_count, got %d", n)
	}
	if got5, _ := execSvc.GetRun(ctx, th.envID, run5.ID); got5.Status == execution.StatusManualIntervention {
		t.Fatalf("run frozen after a single internal error: %+v", got5)
	}

	// Verify all 3 manual actions wrote audit_env_events!
	for _, action := range []string{"execution.reconcile", "execution.confirm_succeeded", "execution.abandon"} {
		var cnt int
		if err := th.db.QueryRowContext(ctx, `SELECT count(*) FROM audit_env_events WHERE project_id=$1 AND action=$2`, th.envID, action).Scan(&cnt); err != nil || cnt < 1 {
			t.Fatalf("expected audit_env_events entry for %s, got count=%d err=%v", action, cnt, err)
		}
	}
}

// TestThroughputBenchmark100ConcurrentRuns20StepsPostgres runs the exact P5-15 stress test:
// 100 concurrent executions × 20 steps (2,000 steps total) in the same environment under
// per-execution locking and burst advancement, recording exact completion time & wait latency.
func TestThroughputBenchmark100ConcurrentRuns20StepsPostgres(t *testing.T) {
	ctx := context.Background()
	th := newHarness(t)
	execSvc := th.srv.ExecutionService()
	execSvc.AdvanceCfg = execution.AdvanceConfig{
		BatchSize:    50,
		MaxBurst:     20,
		PollInterval: 50 * time.Millisecond,
		Concurrency:  16,
	}

	const numRuns = 100
	const stepsPerRun = 20

	steps := make([]execution.StepSpec, stepsPerRun)
	for i := 0; i < stepsPerRun; i++ {
		var deps []string
		if i > 0 {
			deps = []string{fmt.Sprintf("step-%02d", i)}
		}
		steps[i] = execution.StepSpec{
			Key:          fmt.Sprintf("step-%02d", i+1),
			Name:         fmt.Sprintf("步骤 %02d", i+1),
			ExecutorType: "startStep",
			DependsOn:    deps,
		}
	}

	tCreateStart := time.Now()
	runIDs := make([]string, numRuns)
	var createWG sync.WaitGroup
	errCh := make(chan error, numRuns)
	for i := 0; i < numRuns; i++ {
		createWG.Add(1)
		go func(idx int) {
			defer createWG.Done()
			r, err := execSvc.CreateRun(ctx, execution.CreateRunRequest{
				EnvID:       th.envID,
				Kind:        execution.KindTemplate,
				Name:        fmt.Sprintf("bench-run-%03d", idx+1),
				ServiceName: fmt.Sprintf("bench-svc-%03d", idx+1),
				Actor:       "bench-admin",
				Steps:       steps,
			})
			if err != nil {
				errCh <- err
				return
			}
			runIDs[idx] = r.ID
		}(i)
	}
	createWG.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent CreateRun failed: %v", err)
	}
	createDur := time.Since(tCreateStart)

	tRunStart := time.Now()
	rounds := 0
	for {
		n, err := execSvc.AdvanceWithBurst(ctx, th.envID)
		if err != nil {
			t.Fatalf("AdvanceWithBurst round %d: %v", rounds, err)
		}
		rounds++
		var doneCount int
		if err := th.db.QueryRowContext(ctx, `SELECT count(*) FROM exec_runs WHERE env_id=$1 AND status='succeeded'`, th.envID).Scan(&doneCount); err != nil {
			t.Fatal(err)
		}
		if doneCount == numRuns {
			break
		}
		if n == 0 || time.Since(tRunStart) > 60*time.Second {
			t.Fatalf("benchmark stalled or timed out: done=%d/%d rounds=%d elapsed=%s", doneCount, numRuns, rounds, time.Since(tRunStart))
		}
	}
	runDur := time.Since(tRunStart)
	snap := execSvc.Metrics.Snapshot()
	stepIntervalMs := float64(runDur.Milliseconds()) / float64(stepsPerRun)
	t.Logf("P5-15 Benchmark (100 concurrent runs x 20 DAG steps = 2000 steps): create=%s, execute=%s, avg_step_interval=%.1fms, burst_calls=%d, steps_dispatched=%d, avg_wait=%.1fms, max_wait=%dms",
		createDur.Round(time.Millisecond), runDur.Round(time.Millisecond), stepIntervalMs, rounds, snap.StepsDispatched, snap.AvgWaitMillis, snap.MaxWaitMillis)

	if os.Getenv("HIOPS_BENCH_STRICT") == "1" && runDur > 30*time.Second {
		t.Fatalf("benchmark exceeded strict 30s budget: %s", runDur)
	}
}
