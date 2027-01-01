package operation_test

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hiops/internal/agent/operation"
	"hiops/internal/agent/transport"
	"hiops/internal/agentproto"
)

func TestServiceCheckClaimKind(t *testing.T) {
	const valid = `{"work":{"kind":"check","serviceCheck":{"checkType":"tcp","host":"localhost","port":8080}}}`
	if w, err := operation.DecodeBasicOperationClaim(strings.NewReader(valid)); err != nil || w == nil || w.Kind != agentproto.CheckKind || w.ServiceCheck == nil {
		t.Fatalf("expected typed check: %v", err)
	}
	for _, raw := range []string{strings.Replace(valid, `"check"`, `"runscript"`, 1), `{"work":{"kind":"check"}}`, `{"work":{"kind":"check","serviceCheck":null}}`} {
		if _, err := operation.DecodeBasicOperationClaim(strings.NewReader(raw)); err == nil {
			t.Fatal("check must carry both its kind and matching parameters")
		}
	}
}

func TestServiceCheckProtoValidation(t *testing.T) {
	validDigest := strings.Repeat("a", 64)
	cases := []struct {
		name string
		work agentproto.ServiceCheckWork
		ok   bool
	}{
		{name: "valid http", work: agentproto.ServiceCheckWork{CheckType: "http", Method: "GET", URL: "http://127.0.0.1:8080/health", ExpectStatusMin: 200, ExpectStatusMax: 299}, ok: true},
		{name: "invalid http scheme", work: agentproto.ServiceCheckWork{CheckType: "http", URL: "file:///etc/passwd"}, ok: false},
		{name: "invalid http status", work: agentproto.ServiceCheckWork{CheckType: "http", URL: "http://127.0.0.1/", ExpectStatusMin: 300, ExpectStatusMax: 200}, ok: false},
		{name: "valid tcp", work: agentproto.ServiceCheckWork{CheckType: "tcp", Host: "127.0.0.1", Port: 5432}, ok: true},
		{name: "invalid tcp port", work: agentproto.ServiceCheckWork{CheckType: "tcp", Host: "127.0.0.1", Port: 70000}, ok: false},
		{name: "valid process", work: agentproto.ServiceCheckWork{CheckType: "process", ProcessName: "nginx", MinInstances: 1}, ok: true},
		{name: "empty process", work: agentproto.ServiceCheckWork{CheckType: "process"}, ok: false},
		{name: "valid script", work: agentproto.ServiceCheckWork{CheckType: "script", ScriptBinding: agentproto.BindScript("check", 1, "shell", validDigest)}, ok: true},
		{name: "missing registration", work: agentproto.ServiceCheckWork{CheckType: "script", ScriptBinding: agentproto.BindScript("", 1, "shell", validDigest)}, ok: false},
		{name: "missing revision", work: agentproto.ServiceCheckWork{CheckType: "script", ScriptBinding: agentproto.BindScript("check", 0, "shell", validDigest)}, ok: false},
		{name: "bad script digest", work: agentproto.ServiceCheckWork{CheckType: "script", ScriptBinding: agentproto.BindScript("check", 1, "shell", "not-hex")}, ok: false},
		{name: "unknown type", work: agentproto.ServiceCheckWork{CheckType: "dns"}, ok: false},
	}
	for _, tc := range cases {
		if got := tc.work.Valid(); got != tc.ok {
			t.Errorf("%s: Valid()=%v want %v", tc.name, got, tc.ok)
		}
	}

	w := agentproto.ServiceCheckWork{CheckID: "chk-1", CheckType: "tcp", Host: "127.0.0.1", Port: 80}
	rPass := &agentproto.ServiceCheckResult{CheckID: "chk-1", CheckType: "tcp", Verdict: agentproto.CheckVerdictPassed, DurationMS: 3}
	if !rPass.ValidFor(&w, true) || rPass.ValidFor(&w, false) {
		t.Fatalf("unexpected ValidFor on passed result")
	}
	rFail := &agentproto.ServiceCheckResult{CheckID: "chk-1", CheckType: "tcp", Verdict: agentproto.CheckVerdictFailed, DurationMS: 5}
	if !rFail.ValidFor(&w, false) || rFail.ValidFor(&w, true) {
		t.Fatalf("unexpected ValidFor on failed result")
	}
	exit0, exit1 := 0, 1
	a := agentproto.OperationResult{Success: true, ServiceCheck: &agentproto.ServiceCheckResult{CheckType: "script", Verdict: "passed", ExitCode: &exit0}}
	b := agentproto.OperationResult{Success: true, ServiceCheck: &agentproto.ServiceCheckResult{CheckType: "script", Verdict: "passed", ExitCode: &exit0}}
	c := agentproto.OperationResult{Success: true, ServiceCheck: &agentproto.ServiceCheckResult{CheckType: "script", Verdict: "passed", ExitCode: &exit1}}
	if !a.Equal(b) || a.Equal(c) {
		t.Fatalf("OperationResult.Equal failed on ServiceCheck comparison")
	}
}

func TestNodeServiceCheckHTTPAndTCP(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"ready"}`))
		case "/bad":
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte("down"))
		case "/slow":
			select {
			case <-time.After(3 * time.Second):
				w.WriteHeader(http.StatusOK)
			case <-r.Context().Done():
			}
		}
	}))
	defer srv.Close()

	a := operation.NewRunnerForTest(transport.Options{}, "", nil)
	// HTTP pass
	out := a.RunServiceCheck(context.Background(), &agentproto.OperationWork{
		Kind:    "check",
		Timeout: 10,
		ServiceCheck: &agentproto.ServiceCheckWork{
			CheckID:            "http-ok",
			CheckType:          "http",
			Method:             "GET",
			URL:                srv.URL + "/ok",
			ExpectStatusMin:    200,
			ExpectStatusMax:    299,
			ExpectBodyContains: "ready",
			TimeoutSeconds:     5,
		},
	})
	if !out.Success || out.ServiceCheck == nil || out.ServiceCheck.Verdict != agentproto.CheckVerdictPassed || out.ServiceCheck.StatusCode != 200 {
		t.Fatalf("expected HTTP pass, got %+v", out)
	}

	// HTTP fail (status code)
	out = a.RunServiceCheck(context.Background(), &agentproto.OperationWork{
		Kind:    "check",
		Timeout: 10,
		ServiceCheck: &agentproto.ServiceCheckWork{
			CheckID:         "http-bad",
			CheckType:       "http",
			URL:             srv.URL + "/bad",
			ExpectStatusMin: 200,
			ExpectStatusMax: 299,
			TimeoutSeconds:  5,
		},
	})
	if out.Success || out.ServiceCheck == nil || out.ServiceCheck.Verdict != agentproto.CheckVerdictFailed || out.ServiceCheck.StatusCode != 503 {
		t.Fatalf("expected HTTP fail 503, got %+v", out)
	}

	// HTTP timeout
	out = a.RunServiceCheck(context.Background(), &agentproto.OperationWork{
		Kind:    "check",
		Timeout: 5,
		ServiceCheck: &agentproto.ServiceCheckWork{
			CheckID:        "http-slow",
			CheckType:      "http",
			URL:            srv.URL + "/slow",
			TimeoutSeconds: 1,
		},
	})
	if out.Success || out.ServiceCheck == nil || out.ServiceCheck.Verdict != agentproto.CheckVerdictTimeout {
		t.Fatalf("expected HTTP timeout, got %+v", out)
	}

	// TCP pass
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	tcpAddr := ln.Addr().(*net.TCPAddr)
	out = a.RunServiceCheck(context.Background(), &agentproto.OperationWork{
		Kind:    "check",
		Timeout: 10,
		ServiceCheck: &agentproto.ServiceCheckWork{
			CheckID:        "tcp-ok",
			CheckType:      "tcp",
			Host:           "127.0.0.1",
			Port:           tcpAddr.Port,
			TimeoutSeconds: 3,
		},
	})
	if !out.Success || out.ServiceCheck == nil || out.ServiceCheck.Verdict != agentproto.CheckVerdictPassed {
		t.Fatalf("expected TCP pass, got %+v", out)
	}

	// TCP fail on closed port
	closedPort := tcpAddr.Port
	_ = ln.Close()
	out = a.RunServiceCheck(context.Background(), &agentproto.OperationWork{
		Kind:    "check",
		Timeout: 10,
		ServiceCheck: &agentproto.ServiceCheckWork{
			CheckID:        "tcp-closed",
			CheckType:      "tcp",
			Host:           "127.0.0.1",
			Port:           closedPort,
			TimeoutSeconds: 2,
		},
	})
	if out.Success || out.ServiceCheck == nil || out.ServiceCheck.Verdict != agentproto.CheckVerdictFailed {
		t.Fatalf("expected TCP fail, got %+v", out)
	}
}

func TestNodeServiceCheckProcess(t *testing.T) {
	proc := t.TempDir()
	mkProc := func(pid, state, comm string, args []string) {
		t.Helper()
		dir := filepath.Join(proc, pid)
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		_ = os.WriteFile(filepath.Join(dir, "stat"), []byte(pid+" ("+comm+") "+state+" 1 1 1 0 0 0 0 0 0 0 0 0 0 0 0 0 0 1 100"), 0600)
		_ = os.WriteFile(filepath.Join(dir, "comm"), []byte(comm+"\n"), 0600)
		_ = os.WriteFile(filepath.Join(dir, "cmdline"), []byte(strings.Join(args, "\x00")+"\x00"), 0600)
	}
	mkProc("101", "S", "order-svc", []string{"/opt/app/order-svc", "--port=8080"})
	mkProc("102", "S", "order-svc", []string{"/opt/app/order-svc", "--port=8081"})
	mkProc("103", "Z", "order-svc", []string{"/opt/app/order-svc", "--port=8082"})

	res := &agentproto.ServiceCheckResult{CheckType: "process"}
	operation.RunNodeProcessCheck(context.Background(), proc, &agentproto.ServiceCheckWork{
		CheckType:      "process",
		ProcessName:    "order-svc",
		ProcessPattern: `--port=808[01]`,
		MinInstances:   2,
	}, res)
	if res.Verdict != agentproto.CheckVerdictPassed || res.MatchedInstances != 2 {
		t.Fatalf("expected 2 live instances (skipping zombie), got %+v", res)
	}

	res2 := &agentproto.ServiceCheckResult{CheckType: "process"}
	operation.RunNodeProcessCheck(context.Background(), proc, &agentproto.ServiceCheckWork{
		CheckType:    "process",
		ProcessName:  "order-svc",
		MinInstances: 3,
	}, res2)
	if res2.Verdict != agentproto.CheckVerdictFailed || res2.MatchedInstances != 2 {
		t.Fatalf("expected failed when minInstances=3, got %+v", res2)
	}
}

func TestNodeServiceCheckRegisteredScript(t *testing.T) {
	cur, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	scriptBody := "#!/bin/sh\necho \"ok-$SVC\"\nexit ${WANT_CODE}\n"
	digest := agentproto.ScriptContentDigest(scriptBody)
	a := registeredScripts(t, map[string]string{"check": scriptBody}, agentproto.SignedScriptEntry{ScriptRevision: 1, ScriptID: "check", ScriptName: "check", Environment: "prod",
		ExecuteUser: cur.Username, ScriptType: "shell",
		Parameters: map[string]string{"SVC": `[a-z0-9-]+`, "WANT_CODE": `[0-9]+`}})
	zero := 0
	out := a.RunServiceCheck(context.Background(), &agentproto.OperationWork{
		Kind:        "check",
		Environment: "prod",
		User:        cur.Username,
		Timeout:     10,
		ServiceCheck: &agentproto.ServiceCheckWork{
			CheckID:        "script-ok",
			CheckType:      "script",
			ScriptBinding:  agentproto.BindScript("check", 1, "shell", digest),
			ScriptUser:     cur.Username,
			ScriptArgs:     map[string]string{"SVC": "api", "WANT_CODE": "0"},
			ExpectExitCode: &zero,
			TimeoutSeconds: 5,
		},
	})
	if !out.Success || out.ServiceCheck == nil || out.ServiceCheck.Verdict != agentproto.CheckVerdictPassed || out.ServiceCheck.ExitCode == nil || *out.ServiceCheck.ExitCode != 0 || !strings.Contains(out.ServiceCheck.Message, "ok-api") {
		t.Fatalf("expected registered script pass, got %+v", out)
	}

	// Non-zero exit fails when expecting 0
	out = a.RunServiceCheck(context.Background(), &agentproto.OperationWork{
		Kind:        "check",
		Environment: "prod",
		User:        cur.Username,
		Timeout:     10,
		ServiceCheck: &agentproto.ServiceCheckWork{
			CheckID:        "script-fail",
			CheckType:      "script",
			ScriptBinding:  agentproto.BindScript("check", 1, "shell", digest),
			ScriptUser:     cur.Username,
			ScriptArgs:     map[string]string{"SVC": "api", "WANT_CODE": "2"},
			ExpectExitCode: &zero,
			TimeoutSeconds: 5,
		},
	})
	if out.Success || out.ServiceCheck == nil || out.ServiceCheck.Verdict != agentproto.CheckVerdictFailed || out.ServiceCheck.ExitCode == nil || *out.ServiceCheck.ExitCode != 2 {
		t.Fatalf("expected registered script fail exit 2, got %+v", out)
	}

	// Unregistered digest rejected
	out = a.RunServiceCheck(context.Background(), &agentproto.OperationWork{
		Kind:        "check",
		Environment: "prod",
		User:        cur.Username,
		Timeout:     10,
		ServiceCheck: &agentproto.ServiceCheckWork{
			CheckID:        "script-unreg",
			CheckType:      "script",
			ScriptBinding:  agentproto.BindScript("check", 1, "shell", strings.Repeat("b", 64)),
			ScriptUser:     cur.Username,
			ScriptArgs:     map[string]string{"SVC": "api", "WANT_CODE": "0"},
			TimeoutSeconds: 5,
		},
	})
	if out.Success || out.ServiceCheck == nil || out.ServiceCheck.Verdict != agentproto.CheckVerdictFailed {
		t.Fatalf("expected unregistered digest rejection, got %+v", out)
	}
}
