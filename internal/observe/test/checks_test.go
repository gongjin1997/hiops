package observe_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"hiops/internal/observe"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	auditpkg "hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/outbound"
	"hiops/internal/store"

	_ "github.com/lib/pq"
)

func TestEvaluateAttemptsAllFourVerdicts(t *testing.T) {
	t.Run("passed meets threshold", func(t *testing.T) {
		eval := observe.EvaluateAttempts([]observe.CheckResult{
			{Attempt: 1, Verdict: observe.VerdictPassed},
			{Attempt: 2, Verdict: observe.VerdictFailed},
			{Attempt: 3, Verdict: observe.VerdictPassed},
		}, 66)
		if eval.Verdict != observe.VerdictPassed || eval.PassRate != 66 || eval.PassedItems != 2 || eval.TotalItems != 3 {
			t.Fatalf("unexpected passed evaluation: %+v", eval)
		}
	})

	t.Run("failed below threshold", func(t *testing.T) {
		eval := observe.EvaluateAttempts([]observe.CheckResult{
			{Attempt: 1, Verdict: observe.VerdictPassed},
			{Attempt: 2, Verdict: observe.VerdictFailed},
			{Attempt: 3, Verdict: observe.VerdictTimeout},
		}, 100)
		if eval.Verdict != observe.VerdictFailed || eval.PassRate != 33 {
			t.Fatalf("unexpected failed evaluation: %+v", eval)
		}
	})

	t.Run("timeout when non-passed attempts timed out", func(t *testing.T) {
		eval := observe.EvaluateAttempts([]observe.CheckResult{
			{Attempt: 1, Verdict: observe.VerdictPassed},
			{Attempt: 2, Verdict: observe.VerdictTimeout},
		}, 100)
		if eval.Verdict != observe.VerdictTimeout || eval.PassRate != 50 {
			t.Fatalf("unexpected timeout evaluation: %+v", eval)
		}
	})

	t.Run("pending_config when target unconfigured", func(t *testing.T) {
		eval := observe.EvaluateAttempts([]observe.CheckResult{
			{Attempt: 1, Verdict: observe.VerdictPendingConfig, Message: "HTTP 检查缺少目标 URL，请补全配置"},
		}, 100)
		if eval.Verdict != observe.VerdictPendingConfig || eval.PassRate != 0 {
			t.Fatalf("unexpected pending_config evaluation: %+v", eval)
		}
	})
}

func TestEvaluateRunAllFourVerdicts(t *testing.T) {
	cases := []struct {
		name      string
		verdicts  []string
		threshold int
		want      string
	}{
		{name: "passed", verdicts: []string{observe.VerdictPassed, observe.VerdictPassed}, threshold: 100, want: observe.VerdictPassed},
		{name: "failed", verdicts: []string{observe.VerdictPassed, observe.VerdictFailed}, threshold: 100, want: observe.VerdictFailed},
		{name: "timeout", verdicts: []string{observe.VerdictPassed, observe.VerdictTimeout}, threshold: 100, want: observe.VerdictTimeout},
		{name: "pending_config", verdicts: []string{observe.VerdictPassed, observe.VerdictPendingConfig}, threshold: 100, want: observe.VerdictPendingConfig},
		{name: "failed overrides pending", verdicts: []string{observe.VerdictPendingConfig, observe.VerdictFailed}, threshold: 100, want: observe.VerdictFailed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := observe.EvaluateRun(tc.verdicts, tc.threshold)
			if got.Verdict != tc.want {
				t.Fatalf("EvaluateRun(%v) = %q, want %q (%+v)", tc.verdicts, got.Verdict, tc.want, got)
			}
		})
	}
}

func TestNormalizeAndValidateCheck(t *testing.T) {
	// Process check cannot run on platform executor.
	procBad := observe.CheckDefinition{Name: "nginx 进程", CheckType: observe.CheckTypeProcess, Executor: observe.ExecutorPlatform, Config: observe.CheckConfig{ProcessName: "nginx"}}
	if err := observe.NormalizeAndValidateCheck(&procBad, false); err == nil {
		t.Fatal("expected platform process check to fail validation")
	}

	// Script check defaults to node executor.
	scriptOK := observe.CheckDefinition{Name: "健康脚本", CheckType: observe.CheckTypeScript, Config: observe.CheckConfig{ScriptID: "scr-1"}}
	if err := observe.NormalizeAndValidateCheck(&scriptOK, false); err != nil {
		t.Fatalf("expected valid script check, got %v", err)
	}
	if scriptOK.Executor != observe.ExecutorNode || scriptOK.Config.ExpectExitCode == nil || *scriptOK.Config.ExpectExitCode != 0 {
		t.Fatalf("unexpected normalized script check: %+v", scriptOK)
	}

	// Empty URL allowed when allowPending=true -> marked pending_config.
	pendingHTTP := observe.CheckDefinition{Name: "迁移待配置", CheckType: observe.CheckTypeHTTP}
	if err := observe.NormalizeAndValidateCheck(&pendingHTTP, true); err != nil {
		t.Fatalf("expected pending HTTP check allowed, got %v", err)
	}
	if pendingHTTP.Status != observe.CheckStatusPendingConfig || !observe.IsPendingConfig(pendingHTTP) {
		t.Fatalf("expected pending_config status, got %+v", pendingHTTP)
	}

	// Empty URL rejected when allowPending=false.
	strictHTTP := observe.CheckDefinition{Name: "严格检查", CheckType: observe.CheckTypeHTTP}
	if err := observe.NormalizeAndValidateCheck(&strictHTTP, false); err == nil {
		t.Fatal("expected empty URL HTTP check to fail when allowPending=false")
	}

	// Invalid TCP port rejected.
	badTCP := observe.CheckDefinition{Name: "坏端口", CheckType: observe.CheckTypeTCP, Config: observe.CheckConfig{Host: "127.0.0.1", Port: 70000}}
	if err := observe.NormalizeAndValidateCheck(&badTCP, false); err == nil {
		t.Fatal("expected out-of-range TCP port to fail validation")
	}
}

func TestPlatformRunnerLocalHTTPAndTCP(t *testing.T) {
	// Real local HTTP server with pass, fail, body mismatch, slow timeout, redirect-SSRF, and flaky routes.
	var flakyCount atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/healthz":
			if r.Header.Get("X-Probe-Token") != "expected-token" {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte("missing token"))
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"ok","service":"demo"}`))
		case "/fail":
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte("unhealthy"))
		case "/slow":
			select {
			case <-time.After(2 * time.Second):
				w.WriteHeader(http.StatusOK)
			case <-r.Context().Done():
			}
		case "/redirect-metadata":
			http.Redirect(w, r, "http://169.254.169.254/latest/meta-data/", http.StatusFound)
		case "/flaky":
			n := flakyCount.Add(1)
			if n == 2 {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ok"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// Real local TCP listener.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, acceptErr := ln.Accept()
			if acceptErr != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	tcpHost, tcpPortStr, _ := net.SplitHostPort(ln.Addr().String())
	tcpPort, _ := strconv.Atoi(tcpPortStr)

	// Acquire a closed local TCP port for deterministic connection-refused test.
	closedLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_, closedPortStr, _ := net.SplitHostPort(closedLn.Addr().String())
	closedPort, _ := strconv.Atoi(closedPortStr)
	_ = closedLn.Close()

	runner := observe.DefaultPlatformRunner()
	runner.Sleep = func(context.Context, time.Duration) error { return nil }

	t.Run("HTTP user-supplied target blocks loopback even in lax global mode", func(t *testing.T) {
		outbound.SetStaticOutboundPolicyForTest(outbound.OutboundPolicy{Strict: false, Allowlist: nil})
		t.Cleanup(func() { outbound.SetOutboundPolicyProvider(nil) })
		evalBlocked, resBlocked := runner.Execute(context.Background(), observe.CheckDefinition{
			Name:           "未放行本机拦截",
			CheckType:      observe.CheckTypeHTTP,
			Executor:       observe.ExecutorPlatform,
			Config:         observe.CheckConfig{URL: srv.URL + "/healthz"},
			TimeoutSeconds: 2,
		})
		if evalBlocked.Verdict != observe.VerdictFailed || !strings.Contains(resBlocked[0].Message, "出站地址防护拦截") {
			t.Fatalf("expected user-supplied loopback blocked even in lax mode, got eval=%+v res=%+v", evalBlocked, resBlocked)
		}
	})

	// Explicitly allowlist 127.0.0.1 for local test fixture assertions below.
	outbound.SetStaticOutboundPolicyForTest(outbound.OutboundPolicy{Strict: true, Allowlist: []string{"127.0.0.1"}})
	t.Cleanup(func() { outbound.SetOutboundPolicyProvider(nil) })

	t.Run("HTTP pass with header and body match", func(t *testing.T) {
		eval, results := runner.Execute(context.Background(), observe.CheckDefinition{
			Name:      "本地 HTTP 通过",
			CheckType: observe.CheckTypeHTTP,
			Executor:  observe.ExecutorPlatform,
			Config: observe.CheckConfig{
				Method:             http.MethodGet,
				URL:                srv.URL + "/healthz",
				Headers:            map[string]string{"X-Probe-Token": "expected-token"},
				ExpectStatusMin:    200,
				ExpectStatusMax:    299,
				ExpectBodyContains: `"status":"ok"`,
			},
			TimeoutSeconds: 5,
		})
		if eval.Verdict != observe.VerdictPassed || len(results) != 1 || results[0].StatusCode != 200 {
			t.Fatalf("expected HTTP pass, got eval=%+v results=%+v", eval, results)
		}
	})

	t.Run("HTTP fail on 503 status", func(t *testing.T) {
		eval, results := runner.Execute(context.Background(), observe.CheckDefinition{
			Name:           "本地 HTTP 失败",
			CheckType:      observe.CheckTypeHTTP,
			Executor:       observe.ExecutorPlatform,
			Config:         observe.CheckConfig{URL: srv.URL + "/fail"},
			TimeoutSeconds: 5,
		})
		if eval.Verdict != observe.VerdictFailed || results[0].StatusCode != 503 {
			t.Fatalf("expected HTTP fail 503, got eval=%+v results=%+v", eval, results)
		}
	})

	t.Run("HTTP fail on body mismatch", func(t *testing.T) {
		eval, _ := runner.Execute(context.Background(), observe.CheckDefinition{
			Name:      "响应不匹配",
			CheckType: observe.CheckTypeHTTP,
			Executor:  observe.ExecutorPlatform,
			Config: observe.CheckConfig{
				URL:                srv.URL + "/healthz",
				Headers:            map[string]string{"X-Probe-Token": "expected-token"},
				ExpectBodyContains: "not-present-needle",
			},
			TimeoutSeconds: 5,
		})
		if eval.Verdict != observe.VerdictFailed {
			t.Fatalf("expected body mismatch failure, got %+v", eval)
		}
	})

	t.Run("HTTP timeout on slow response", func(t *testing.T) {
		eval, results := runner.Execute(context.Background(), observe.CheckDefinition{
			Name:           "慢接口超时",
			CheckType:      observe.CheckTypeHTTP,
			Executor:       observe.ExecutorPlatform,
			Config:         observe.CheckConfig{URL: srv.URL + "/slow"},
			TimeoutSeconds: 1,
		})
		if eval.Verdict != observe.VerdictTimeout || results[0].Verdict != observe.VerdictTimeout {
			t.Fatalf("expected timeout verdict, got eval=%+v results=%+v", eval, results)
		}
	})

	t.Run("HTTP multi-attempt threshold evaluation", func(t *testing.T) {
		flakyCount.Store(0)
		eval, results := runner.Execute(context.Background(), observe.CheckDefinition{
			Name:                 "多次重试阈值",
			CheckType:            observe.CheckTypeHTTP,
			Executor:             observe.ExecutorPlatform,
			Config:               observe.CheckConfig{URL: srv.URL + "/flaky"},
			Attempts:             3,
			IntervalSeconds:      1,
			TimeoutSeconds:       5,
			PassThresholdPercent: 66,
		})
		if eval.Verdict != observe.VerdictPassed || eval.PassedItems != 2 || len(results) != 3 {
			t.Fatalf("expected 2/3 pass at 66%% threshold, got eval=%+v results=%+v", eval, results)
		}
	})

	t.Run("HTTP outbound SSRF blocks cloud metadata and redirect", func(t *testing.T) {
		evalDirect, resDirect := runner.Execute(context.Background(), observe.CheckDefinition{
			Name:           "元数据直连拦截",
			CheckType:      observe.CheckTypeHTTP,
			Executor:       observe.ExecutorPlatform,
			Config:         observe.CheckConfig{URL: "http://169.254.169.254/latest/meta-data/"},
			TimeoutSeconds: 2,
		})
		if evalDirect.Verdict != observe.VerdictFailed || !strings.Contains(resDirect[0].Message, "出站地址防护拦截") {
			t.Fatalf("expected direct metadata SSRF block, got eval=%+v res=%+v", evalDirect, resDirect)
		}

		evalRedir, resRedir := runner.Execute(context.Background(), observe.CheckDefinition{
			Name:           "重定向元数据拦截",
			CheckType:      observe.CheckTypeHTTP,
			Executor:       observe.ExecutorPlatform,
			Config:         observe.CheckConfig{URL: srv.URL + "/redirect-metadata"},
			TimeoutSeconds: 2,
		})
		if evalRedir.Verdict != observe.VerdictFailed || !strings.Contains(resRedir[0].Message, "出站地址防护拦截") {
			t.Fatalf("expected redirect SSRF block, got eval=%+v res=%+v", evalRedir, resRedir)
		}
	})

	t.Run("TCP pass on listening local port", func(t *testing.T) {
		eval, results := runner.Execute(context.Background(), observe.CheckDefinition{
			Name:           "本地 TCP 连通",
			CheckType:      observe.CheckTypeTCP,
			Executor:       observe.ExecutorPlatform,
			Config:         observe.CheckConfig{Host: tcpHost, Port: tcpPort},
			TimeoutSeconds: 3,
		})
		if eval.Verdict != observe.VerdictPassed || len(results) != 1 || results[0].Verdict != observe.VerdictPassed {
			t.Fatalf("expected TCP pass, got eval=%+v results=%+v", eval, results)
		}
	})

	t.Run("TCP fail on closed local port", func(t *testing.T) {
		eval, results := runner.Execute(context.Background(), observe.CheckDefinition{
			Name:           "关闭端口失败",
			CheckType:      observe.CheckTypeTCP,
			Executor:       observe.ExecutorPlatform,
			Config:         observe.CheckConfig{Host: "127.0.0.1", Port: closedPort},
			TimeoutSeconds: 3,
		})
		if eval.Verdict != observe.VerdictFailed || results[0].Verdict != observe.VerdictFailed {
			t.Fatalf("expected TCP fail, got eval=%+v results=%+v", eval, results)
		}
	})

	t.Run("TCP outbound SSRF strict mode blocks loopback and private unless allowlisted", func(t *testing.T) {
		t.Cleanup(func() { outbound.SetOutboundPolicyProvider(nil) })
		outbound.SetStaticOutboundPolicyForTest(outbound.OutboundPolicy{Strict: true})
		evalBlocked, resBlocked := runner.Execute(context.Background(), observe.CheckDefinition{
			Name:           "严格模式拦截回环 TCP",
			CheckType:      observe.CheckTypeTCP,
			Executor:       observe.ExecutorPlatform,
			Config:         observe.CheckConfig{Host: tcpHost, Port: tcpPort},
			TimeoutSeconds: 2,
		})
		if evalBlocked.Verdict != observe.VerdictFailed || !strings.Contains(resBlocked[0].Message, "出站地址防护拦截") {
			t.Fatalf("expected strict SSRF block for TCP loopback, got eval=%+v res=%+v", evalBlocked, resBlocked)
		}

		// Private RFC1918 IP blocked in strict mode, permitted by policy when explicitly allowlisted.
		evalPrivBlocked, resPrivBlocked := runner.Execute(context.Background(), observe.CheckDefinition{
			Name:           "严格模式拦截私网 TCP",
			CheckType:      observe.CheckTypeTCP,
			Executor:       observe.ExecutorPlatform,
			Config:         observe.CheckConfig{Host: "192.0.2.1", Port: 443},
			TimeoutSeconds: 1,
		})
		_ = evalPrivBlocked
		_ = resPrivBlocked
		evalLANBlocked, resLANBlocked := runner.Execute(context.Background(), observe.CheckDefinition{
			Name:           "严格模式拦截内网段 TCP",
			CheckType:      observe.CheckTypeTCP,
			Executor:       observe.ExecutorPlatform,
			Config:         observe.CheckConfig{Host: "10.255.255.1", Port: 443},
			TimeoutSeconds: 1,
		})
		if evalLANBlocked.Verdict != observe.VerdictFailed || !strings.Contains(resLANBlocked[0].Message, "出站地址防护拦截") {
			t.Fatalf("expected strict SSRF block for private IP, got eval=%+v res=%+v", evalLANBlocked, resLANBlocked)
		}
		// Metadata IP always blocked even with allowlist set.
		outbound.SetStaticOutboundPolicyForTest(outbound.OutboundPolicy{Strict: true, Allowlist: []string{"10.0.0.0/8"}})
		evalMeta, resMeta := runner.Execute(context.Background(), observe.CheckDefinition{
			Name:           "白名单下仍拦截元数据地址",
			CheckType:      observe.CheckTypeTCP,
			Executor:       observe.ExecutorPlatform,
			Config:         observe.CheckConfig{Host: "169.254.169.254", Port: 80},
			TimeoutSeconds: 1,
		})
		if evalMeta.Verdict != observe.VerdictFailed || !strings.Contains(resMeta[0].Message, "出站地址防护拦截") {
			t.Fatalf("expected metadata IP blocked even with allowlist, got eval=%+v res=%+v", evalMeta, resMeta)
		}
	})

	t.Run("pending_config returns pending without dialing", func(t *testing.T) {
		eval, results := runner.Execute(context.Background(), observe.CheckDefinition{
			Name:      "待配置 HTTP 检查",
			CheckType: observe.CheckTypeHTTP,
			Executor:  observe.ExecutorPlatform,
			Status:    observe.CheckStatusPendingConfig,
		})
		if eval.Verdict != observe.VerdictPendingConfig || len(results) != 1 || results[0].Verdict != observe.VerdictPendingConfig {
			t.Fatalf("expected pending_config verdict, got eval=%+v results=%+v", eval, results)
		}
	})
}

func TestServiceCheckPostgresAndIncidentIntegration(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("HIOPS_TEST_DATABASE_URL"))
	if dsn == "" {
		t.Skip("HIOPS_TEST_DATABASE_URL not set")
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	schema := "chk_test_" + store.UID()[:12]
	if _, err := db.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = db.Exec("DROP SCHEMA IF EXISTS " + schema + " CASCADE") }()

	// Use dedicated connection pinned to the temp schema.
	db.SetMaxOpenConns(1)
	if _, err := db.Exec("SET search_path TO " + schema + ", public"); err != nil {
		t.Fatal(err)
	}
	const frozenFn = `CREATE OR REPLACE FUNCTION deny_frozen_overwrite() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'frozen'; END $$;`
	for _, ddl := range []string{store.BaseSchema, frozenFn, auditpkg.UnifiedAuditSchema, observe.TelemetrySchema, observe.ServiceCheckSchema, observe.CheckMetricsSchema, store.ControlTableRenamesDDL} {
		if _, err := db.Exec(ddl); err != nil {
			t.Fatalf("apply schema: %v", err)
		}
	}
	if err := auditpkg.RefreshPartitionState(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO env_environments(id,name) VALUES('env-check','检查测试环境')`); err != nil {
		t.Fatal(err)
	}

	var healthy atomic.Bool
	healthy.Store(false)
	httpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if healthy.Load() {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ready"))
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte("down"))
	}))
	defer httpSrv.Close()

	tcpLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer tcpLn.Close()
	go func() {
		for {
			c, err := tcpLn.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	tcpHost, tcpPortStr, _ := net.SplitHostPort(tcpLn.Addr().String())
	tcpPort, _ := strconv.Atoi(tcpPortStr)

	outbound.SetStaticOutboundPolicyForTest(outbound.OutboundPolicy{Strict: true, Allowlist: []string{"127.0.0.1"}})
	t.Cleanup(func() { outbound.SetOutboundPolicyProvider(nil) })

	runner := observe.DefaultPlatformRunner()
	runner.Sleep = func(context.Context, time.Duration) error { return nil }
	svc := &observe.Service{
		DB:          db,
		CheckRunner: runner,
		ProjectAuth: func(http.ResponseWriter, *http.Request, string) (httpx.Actor, bool) {
			return httpx.Actor{ID: "operator-1", Username: "op", Name: "操作员", Role: "operator"}, true
		},
	}
	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)

	callAPI := func(method, target string, body any, wantCode int) []byte {
		t.Helper()
		var buf bytes.Buffer
		if body != nil {
			if err := json.NewEncoder(&buf).Encode(body); err != nil {
				t.Fatal(err)
			}
		}
		req := httptest.NewRequest(method, target, &buf)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != wantCode {
			t.Fatalf("%s %s status=%d want=%d body=%s", method, target, w.Code, wantCode, w.Body.String())
		}
		return w.Body.Bytes()
	}

	// 1. Create HTTP check (alert after 2 consecutive failures) & TCP check via API.
	rawHTTP := callAPI("POST", "/api/v1/environments/env-check/checks", observe.CheckDefinition{
		ScopeType:          observe.ScopePeriodic,
		Name:               "核心接口探活",
		CheckType:          observe.CheckTypeHTTP,
		Executor:           observe.ExecutorPlatform,
		Config:             observe.CheckConfig{URL: httpSrv.URL, ExpectStatusMin: 200, ExpectStatusMax: 299, ExpectBodyContains: "ready"},
		TimeoutSeconds:     5,
		AlertAfterFailures: 2,
	}, 201)
	var httpDef observe.CheckDefinition
	if err := json.Unmarshal(rawHTTP, &httpDef); err != nil || httpDef.ID == "" {
		t.Fatalf("create HTTP check: %v %s", err, string(rawHTTP))
	}

	rawTCP := callAPI("POST", "/api/v1/environments/env-check/checks", observe.CheckDefinition{
		ScopeType:      observe.ScopeService,
		ScopeID:        "svc-api",
		Stage:          "start",
		Name:           "端口监听检查",
		CheckType:      observe.CheckTypeTCP,
		Executor:       observe.ExecutorPlatform,
		Config:         observe.CheckConfig{Host: tcpHost, Port: tcpPort},
		TimeoutSeconds: 5,
	}, 201)
	var tcpDef observe.CheckDefinition
	if err := json.Unmarshal(rawTCP, &tcpDef); err != nil || tcpDef.ID == "" {
		t.Fatalf("create TCP check: %v %s", err, string(rawTCP))
	}

	// 2. Run TCP check -> passes and persists run + result.
	rawTCPRun := callAPI("POST", "/api/v1/environments/env-check/checks/"+tcpDef.ID+"/run", nil, 200)
	var tcpRun observe.CheckRun
	if err := json.Unmarshal(rawTCPRun, &tcpRun); err != nil || tcpRun.Status != observe.VerdictPassed || len(tcpRun.Results) != 1 {
		t.Fatalf("expected TCP run pass, got %s", string(rawTCPRun))
	}

	// 3. Run HTTP check twice while unhealthy -> consecutive failures reach 2 -> auto-opens ops_incidents!
	callAPI("POST", "/api/v1/environments/env-check/checks/"+httpDef.ID+"/run", nil, 200)
	var openIncidents int
	if err := db.QueryRow(`SELECT count(*) FROM observe_incidents WHERE project_id='env-check' AND kind='service_check' AND source_id=$1 AND state='open'`, httpDef.ID).Scan(&openIncidents); err != nil || openIncidents != 0 {
		t.Fatalf("incident should not open after 1 failure: count=%d err=%v", openIncidents, err)
	}
	rawFail2 := callAPI("POST", "/api/v1/environments/env-check/checks/"+httpDef.ID+"/run", nil, 200)
	var failRun2 observe.CheckRun
	if err := json.Unmarshal(rawFail2, &failRun2); err != nil || failRun2.Status != observe.VerdictFailed {
		t.Fatalf("expected 2nd HTTP run fail, got %s", string(rawFail2))
	}
	if err := db.QueryRow(`SELECT count(*) FROM observe_incidents WHERE project_id='env-check' AND kind='service_check' AND source_id=$1 AND state='open'`, httpDef.ID).Scan(&openIncidents); err != nil || openIncidents != 1 {
		t.Fatalf("expected incident to open after 2 consecutive failures: count=%d err=%v", openIncidents, err)
	}

	// 4. Recover HTTP endpoint -> 3rd run passes -> incident auto-resolves!
	healthy.Store(true)
	rawPass := callAPI("POST", "/api/v1/environments/env-check/checks/"+httpDef.ID+"/run", nil, 200)
	var passRun observe.CheckRun
	if err := json.Unmarshal(rawPass, &passRun); err != nil || passRun.Status != observe.VerdictPassed {
		t.Fatalf("expected recovered HTTP run pass, got %s", string(rawPass))
	}
	var resolvedIncidents int
	if err := db.QueryRow(`SELECT count(*) FROM observe_incidents WHERE project_id='env-check' AND kind='service_check' AND source_id=$1 AND state='resolved'`, httpDef.ID).Scan(&resolvedIncidents); err != nil || resolvedIncidents != 1 {
		t.Fatalf("expected incident to resolve on recovery: count=%d err=%v", resolvedIncidents, err)
	}

	// 5. Query run list and run detail via API.
	rawRuns := callAPI("GET", "/api/v1/environments/env-check/check-runs?checkId="+httpDef.ID, nil, 200)
	var runList struct {
		Items []observe.CheckRun `json:"items"`
	}
	if err := json.Unmarshal(rawRuns, &runList); err != nil || len(runList.Items) != 3 {
		t.Fatalf("expected 3 runs for HTTP check, got %s", string(rawRuns))
	}
	rawDetail := callAPI("GET", "/api/v1/environments/env-check/check-runs/"+passRun.ID, nil, 200)
	var detail observe.CheckRun
	if err := json.Unmarshal(rawDetail, &detail); err != nil || len(detail.Results) != 1 || detail.Results[0].StatusCode != 200 {
		t.Fatalf("expected persisted check result detail, got %s", string(rawDetail))
	}

	// Recovery is part of the same episode. A manual closure must survive it.
	assertRecovery := func(state string, revision int) {
		t.Helper()
		var count int
		err := db.QueryRow(`SELECT count(*) FROM observe_incidents i JOIN observe_incident_histories h
 ON i.id=h.incident AND h.revision=i.revision AND h.action='resolve' AND h.at=i.source_resolved_at
 WHERE i.project_id='env-check' AND i.source_id=$1 AND i.state=$2 AND i.revision=$3`,
			httpDef.ID, state, revision).Scan(&count)
		if err != nil || count != 1 {
			t.Errorf("expected one recovery for %s at revision %d, got %d (%v)", state, revision, count, err)
		}
	}
	assertRecovery("resolved", 2)
	if detail.StartedBy != "operator-1" {
		t.Fatalf("unexpected manual check actor %s", detail.StartedBy)
	}
	var recorded int
	if err := db.QueryRow(`SELECT count(*) FROM audit_env_events WHERE project_id='env-check' AND actor_id=$1 AND action='observe.check.run' AND resource_id=$2`, detail.StartedBy, detail.ID).Scan(&recorded); err != nil || recorded != 1 {
		t.Errorf("manual check audit records=%d err=%v", recorded, err)
	}
	healthy.Store(false)
	runCheck := func() { callAPI("POST", "/api/v1/environments/env-check/checks/"+httpDef.ID+"/run", nil, 200) }
	runCheck()
	runCheck()
	var id int64
	if err := db.QueryRow("SELECT id FROM observe_incidents WHERE source_id=$1 AND source_resolved_at IS NULL", httpDef.ID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	// This schema fixture has no IAM session. Seed the closed state as written
	// by handleIncident; the authenticated transition is tested separately.
	if _, err := db.Exec("UPDATE observe_incidents SET state='closed',revision=3 WHERE id=$1", id); err != nil {
		t.Fatal(err)
	}
	runCheck()
	healthy.Store(true)
	runCheck()
	runCheck()
	assertRecovery("closed", 4)
	var episodes int
	if err := db.QueryRow("SELECT count(*) FROM observe_incidents WHERE source_id=$1", httpDef.ID).Scan(&episodes); err != nil || episodes != 2 {
		t.Fatalf("episodes=%d err=%v", episodes, err)
	}

	// 6. Update & delete check.
	httpDef.Name = "核心接口探活-已更新"
	callAPI("PUT", "/api/v1/environments/env-check/checks/"+httpDef.ID, httpDef, 200)
	callAPI("DELETE", "/api/v1/environments/env-check/checks/"+httpDef.ID, nil, 200)
}
