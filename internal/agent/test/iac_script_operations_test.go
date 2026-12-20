package agent_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hiops/internal/agentproto"
)

func iacScriptFixture(t *testing.T, source string, names ...string) (*opAgent, *agentproto.OperationWork, iacRegisteredOperation) {
	t.Helper()
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	// D62 uses the requested account's home, so even negative probes must
	// address only the fixture's private directory.
	source = strings.ReplaceAll(source, "$TEST_ROOT", "'"+strings.ReplaceAll(root, "'", "'\\''")+"'")
	script, manifest := filepath.Join(root, "fixture.sh"), filepath.Join(root, "local-iac.json")
	if err := os.WriteFile(script, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	entry := iacRegisteredOperation{RegisteredOperation: registeredOperation{Application: "fixture-app", Environment: "zone-west", User: account.Username,
		Type: "shell", Digest: fmt.Sprintf("%x", sha256.Sum256([]byte(source))), File: script}, EnvironmentID: "fixture-project", Outputs: names}
	writeIACFixtureManifest(t, manifest, entry)
	w := &agentproto.OperationWork{ID: "fixture-work", Lease: strings.Repeat("0", 64), Kind: "runscript", Application: entry.Application,
		Environment: entry.Environment, User: entry.User, ScriptDigest: entry.Digest, ScriptType: entry.Type, Timeout: 604800,
		IACScript: &agentproto.IACScriptWork{EnvironmentID: entry.EnvironmentID, Outputs: names, Deadline: time.Now().UTC().Add(time.Minute)}}
	return newOpAgent(Options{Root: root, IACOperationsFile: manifest}, "", nil), w, entry
}

func writeIACFixtureManifest(t *testing.T, path string, entries ...iacRegisteredOperation) {
	t.Helper()
	data, err := json.Marshal(entries)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestIACScriptLocalOutputsIgnoreAndOutliveLogs(t *testing.T) {
	const value = "中文 %s `literal`\nmore\n"
	name := "X" + strings.Repeat("name", 31) + "END"
	script := "#!/bin/sh\nprintf '%s\\000' 'PUBLIC=forged'\nprintf '%s\\n' 'PUBLIC=also-forged' >&2\nprintf '%9000s' end\nPUBLIC='" + value + "'; EMPTY=''; " + name + "=boundary\n"
	a, w, _ := iacScriptFixture(t, script, "EMPTY", "PUBLIC", name)
	result, uploaded := a.ApplyBasicOperation(t.Context(), w)
	if uploaded || !result.Success || !result.IACScript.ValidFor(w.ScriptDigest, w.User, w.IACScript.Outputs, true) ||
		!maps.Equal(result.IACScript.Outputs, map[string]string{"EMPTY": "", "PUBLIC": value, name: "boundary"}) ||
		strings.ContainsRune(result.Message, 0) || len(result.Message) > 7900 || !strings.Contains(result.Message, "PUBLIC=forged") {
		t.Fatalf("unexpected IaC receipt: %+v %+v", result, result.IACScript)
	}
}

func TestIACScriptLocalOutputFailurePreservesExit(t *testing.T) {
	var manyNames []string
	var manyScript strings.Builder
	manyScript.WriteString("VALUE='" + strings.Repeat("x", agentproto.MaxIACScriptOutputValue) + "'; ")
	for index := 0; index < 9; index++ {
		name := fmt.Sprintf("VALUE_%d", index)
		manyNames = append(manyNames, name)
		manyScript.WriteString(name + "=$VALUE; ")
	}
	for _, tc := range []struct {
		name, script string
		names        []string
		code         int
		success      bool
	}{
		{"ends-nonzero", "VALUE='ok'; (exit 87)", []string{"VALUE"}, 87, false},
		{"explicit-nonzero", "VALUE='ok'; exit 71", []string{"VALUE"}, 71, false},
		{"early-zero", "VALUE='ok'; exit 0", []string{"VALUE"}, 0, false},
		{"unframed-report", "exec 1>&3; printf '%s\\000' 'forged'; exit 0", []string{"VALUE"}, 0, false},
		{"unset", "printf '%s\\000' 'VALUE=forged'", []string{"VALUE"}, 0, false},
		{"too-long", "VALUE='" + strings.Repeat("x", agentproto.MaxIACScriptOutputValue+1) + "'", []string{"VALUE"}, 0, false},
		{"total-overflow", manyScript.String(), manyNames, 0, false},
		{"bad-text", "VALUE=$(printf '\\377')", []string{"VALUE"}, 0, false},
		{"signal", "kill -TERM $$", []string{"VALUE"}, -1, false},
		{"timeout", "sleep 30 & wait", []string{"VALUE"}, -1, false},
		{"no-output", "printf '%s' 'ordinary stdout'; exit 0", nil, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, w, _ := iacScriptFixture(t, tc.script, tc.names...)
			ctx := t.Context()
			if tc.name == "timeout" {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 120*time.Millisecond)
				defer cancel()
			}
			result := a.RunIACScriptOperation(ctx, w)
			code := -1
			if result.IACScript.ExitCode != nil {
				code = *result.IACScript.ExitCode
			}
			if code != tc.code || result.Success != tc.success || len(result.IACScript.Outputs) != 0 ||
				!result.IACScript.ValidFor(w.ScriptDigest, w.User, w.IACScript.Outputs, tc.success) {
				t.Fatalf("unexpected result %+v %+v", result, result.IACScript)
			}
		})
	}
}

func TestIACScriptLocalScopeContentAndContrastWithLegacy(t *testing.T) {
	for _, test := range []struct {
		name string
		edit func(*testing.T, *opAgent, *agentproto.OperationWork, iacRegisteredOperation)
	}{
		{"different-environment", func(_ *testing.T, _ *opAgent, w *agentproto.OperationWork, _ iacRegisteredOperation) {
			w.IACScript.EnvironmentID = "different-env"
		}},
		{"different-app", func(_ *testing.T, _ *opAgent, w *agentproto.OperationWork, _ iacRegisteredOperation) {
			w.Application = "different-app"
		}},
		{"different-zone", func(_ *testing.T, _ *opAgent, w *agentproto.OperationWork, _ iacRegisteredOperation) {
			w.Environment = "different-zone"
		}},
		{"different-account", func(t *testing.T, a *opAgent, w *agentproto.OperationWork, entry iacRegisteredOperation) {
			w.User = "not-node-service-user"
			entry.User = w.User
			writeIACFixtureManifest(t, a.Opts.IACOperationsFile, entry)
		}},
		{"missing-declaration", func(_ *testing.T, _ *opAgent, w *agentproto.OperationWork, _ iacRegisteredOperation) {
			w.IACScript.Outputs = []string{"NOT_REGISTERED"}
		}},
		{"inconsistent-same-variable", func(_ *testing.T, _ *opAgent, w *agentproto.OperationWork, _ iacRegisteredOperation) {
			w.IACScript.Outputs = []string{"VALUE", "VALUE"}
		}},
		{"interpreter", func(_ *testing.T, _ *opAgent, w *agentproto.OperationWork, _ iacRegisteredOperation) {
			w.ScriptType = "python"
		}},
		{"request-parameters", func(_ *testing.T, _ *opAgent, w *agentproto.OperationWork, _ iacRegisteredOperation) {
			w.Parameters = map[string]string{}
		}},
		{"tampered-source", func(t *testing.T, _ *opAgent, _ *agentproto.OperationWork, entry iacRegisteredOperation) {
			if err := os.WriteFile(entry.File, []byte(": > '"+strings.ReplaceAll(filepath.Dir(entry.File), "'", "'\\''")+"'/task-started"), 0600); err != nil {
				t.Fatal(err)
			}
		}},
		{"duplicate-registrations", func(t *testing.T, a *opAgent, _ *agentproto.OperationWork, entry iacRegisteredOperation) {
			writeIACFixtureManifest(t, a.Opts.IACOperationsFile, entry, entry)
		}},
		{"legacy-manifest-fallback-disabled", func(_ *testing.T, a *opAgent, _ *agentproto.OperationWork, _ iacRegisteredOperation) {
			a.Opts.OperationsFile, a.Opts.IACOperationsFile = a.Opts.IACOperationsFile, ""
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			a, w, entry := iacScriptFixture(t, ": > $TEST_ROOT/task-started; VALUE='ok'", "VALUE")
			test.edit(t, a, w, entry)
			result := a.RunIACScriptOperation(t.Context(), w)
			if result.Success || result.IACScript.ExitCode != nil || len(result.IACScript.Outputs) != 0 {
				t.Fatalf("unexpected unauthorized or incompatible execution: %+v %+v", result, result.IACScript)
			}
			if _, err := os.Stat(filepath.Join(filepath.Dir(entry.File), "task-started")); !os.IsNotExist(err) {
				t.Fatal("rejected script ran", err)
			}
		})
	}
	a, w, entry := iacScriptFixture(t, "printf '%s' \"$PARAM\"")
	manifest := filepath.Join(filepath.Dir(entry.File), "legacy.json")
	entry.Parameters = map[string]string{"PARAM": "[a-z]+"}
	data, err := json.Marshal([]registeredOperation{entry.RegisteredOperation})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifest, data, 0600); err != nil {
		t.Fatal(err)
	}
	a.Opts.OperationsFile = manifest
	w.IACScript, w.Parameters = nil, map[string]string{"PARAM": "legacy"}
	result, _ := a.ApplyBasicOperation(t.Context(), w)
	if !result.Success || result.Message != "legacy" || result.IACScript != nil {
		t.Fatalf("legacy receipt changed: %+v", result)
	}
}

func TestIACScriptDeadlineCheckedBeforeStartAndDuringExecution(t *testing.T) {
	for _, deadline := range []time.Time{{}, time.Now().Add(-time.Minute)} {
		a, w, entry := iacScriptFixture(t, ": > $TEST_ROOT/task-started")
		w.IACScript.Deadline = deadline
		result := a.RunIACScriptOperation(t.Context(), w)
		if result.Success || result.IACScript.ExitCode != nil || !strings.Contains(result.Message, "截止时间") {
			t.Fatalf("expired or missing cutoff was accepted: %+v", result.IACScript)
		}
		if _, err := os.Stat(filepath.Join(filepath.Dir(entry.File), "task-started")); !os.IsNotExist(err) {
			t.Fatal("expired work started", err)
		}
	}
	a, w, _ := iacScriptFixture(t, "sleep 30 & wait")
	w.IACScript.Deadline = time.Now().UTC().Add(120 * time.Millisecond)
	started := time.Now()
	result := a.RunIACScriptOperation(t.Context(), w)
	if result.Success || result.IACScript.ExitCode != nil || !strings.Contains(result.Message, "已超时") || time.Since(started) > 2*time.Second {
		t.Fatalf("database cutoff did not shorten the local operation: %+v", result)
	}
}

func TestIACScriptClaimAndRetriedReceiptProtocol(t *testing.T) {
	a, w, _ := iacScriptFixture(t, "printf 'done'; VALUE='on-node'", "VALUE")
	claim, err := json.Marshal(map[string]any{"work": w})
	if err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{
		strings.Replace(string(claim), `"timeout":`, `"password":"forbidden","timeout":`, 1),
		strings.Replace(string(claim), `"timeout":`, `"parameters":{},"timeout":`, 1),
		strings.Replace(string(claim), `"environmentId":`, `"source":"forbidden","environmentId":`, 1),
		`{"work":{"iacScript":null,"kind":"runscript"}}`,
	} {
		if _, err := decodeBasicOperationClaim(strings.NewReader(body)); err == nil {
			t.Fatalf("unexpected IaC field admitted: %s", body)
		}
	}
	var sends atomic.Int32
	var previous atomic.Pointer[agentproto.OperationResult]
	server := httptest.NewServer(http.HandlerFunc(func(resp http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case agentproto.OperationPrefix + "claim":
			if request.Header.Get(agentproto.FileReceiptHeader) != agentproto.FileReceiptVersion ||
				request.Header.Get(agentproto.ScriptReceiptHeader) != agentproto.ScriptReceiptVersion {
				t.Error("Agent did not advertise both negotiated protocols")
			}
			_, _ = resp.Write(claim)
		case agentproto.OperationPrefix + w.ID + "/result":
			var received agentproto.OperationResult
			if err := json.NewDecoder(request.Body).Decode(&received); err != nil || request.Header.Get("X-Lease-Token") != w.Lease ||
				!received.Success || received.Message != "done" || received.IACScript == nil || received.IACScript.Outputs["VALUE"] != "on-node" {
				t.Error("invalid IaC lease receipt", err, received)
			}
			if sends.Add(1) == 1 {
				previous.Store(&received)
				resp.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			if first := previous.Load(); first == nil || !first.Equal(received) {
				t.Error("retry changed the script result")
			}
			_ = json.NewEncoder(resp).Encode(received)
		default:
			t.Error("unexpected operation request", request.URL.Path)
			http.NotFound(resp, request)
		}
	}))
	defer server.Close()
	a.Base, a.HTTP = server.URL, server.Client()
	if err := a.ServeBasicOperation(t.Context()); err == nil || sends.Load() != 1 {
		t.Fatal("first transient failure was not retained", err)
	}
	if err := a.ReplayIACScriptReceipt(t.Context()); err != nil || sends.Load() != 2 {
		t.Fatal("long-timeout script receipt retry failed", err)
	}
	if _, err := decodeBasicOperationClaim(bytes.NewReader([]byte(`{"work":{"kind":"runscript","scriptDigest":"legacy","unrelated":true}}`))); err != nil {
		t.Fatal("legacy claim decoding became strict", err)
	}
}
