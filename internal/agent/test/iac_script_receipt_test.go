package agent_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hiops/internal/agent/operation"
	"hiops/internal/agentproto"
)

func runIACScriptReceiptAgent(t *testing.T, root string) {
	t.Helper()
	opts := Options{Root: root, ServerURL: os.Getenv("IAC_RECEIPT_TEST_SERVER"),
		NodeID: os.Getenv("IAC_RECEIPT_TEST_NODE"), Token: os.Getenv("IAC_RECEIPT_TEST_TOKEN"),
		IACOperationsFile: os.Getenv("IAC_RECEIPT_TEST_MANIFEST"), PollInterval: 50 * time.Millisecond}
	if err := Run(t.Context(), opts); err != nil {
		t.Fatal(err)
	}
}

func launchIACReceiptAgent(t *testing.T, opts Options) *exec.Cmd {
	t.Helper()
	command := exec.Command(os.Args[0], "-test.run=^TestIACScriptReceiptRestartsOneRealExecution$")
	command.Env = append(os.Environ(), "IAC_RECEIPT_TEST_ROOT="+opts.Root,
		"IAC_RECEIPT_TEST_SERVER="+opts.ServerURL, "IAC_RECEIPT_TEST_NODE="+opts.NodeID,
		"IAC_RECEIPT_TEST_TOKEN="+opts.Token, "IAC_RECEIPT_TEST_MANIFEST="+opts.IACOperationsFile)
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if command.ProcessState == nil {
			_ = command.Process.Kill()
			_ = command.Wait()
		}
	})
	return command
}

func stopIACReceiptAgent(t *testing.T, command *exec.Cmd) {
	t.Helper()
	if err := command.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := command.Wait(); err == nil {
		t.Fatal("expected deliberately killed Agent process")
	}
}

func waitIACReceipt(t *testing.T, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for !condition() && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if !condition() {
		t.Fatal("receipt process did not reach the expected phase")
	}
}

func TestIACScriptReceiptRestartsOneRealExecution(t *testing.T) {
	if root := os.Getenv("IAC_RECEIPT_TEST_ROOT"); root != "" {
		runIACScriptReceiptAgent(t, root)
		return
	}
	for _, mode := range []string{"offline-before-acceptance", "accepted-reply-lost"} {
		t.Run(mode, func(t *testing.T) {
			const script = "printf 'ran\n' >> $TEST_ROOT/execution-count; printf 'original log\n'; VALUE='recorded output\nnext line'"
			a, w, _ := iacScriptFixture(t, script, "VALUE")
			a.Opts.NodeID, a.Opts.Token = "receipt-node", "fixture-registration-token"
			var resumed, assigned, ordinarySent, ordinaryReceived atomic.Bool
			var requests, commits, confirmed atomic.Int32
			var pendingBeforePost atomic.Bool
			var committed atomic.Pointer[agentproto.OperationResult]
			journal := filepath.Join(a.Opts.Root, iacScriptReceiptDir, iacScriptReceiptName)
			server := httptest.NewServer(http.HandlerFunc(func(resp http.ResponseWriter, req *http.Request) {
				if req.Header.Get("X-Node-ID") != a.Opts.NodeID || req.Header.Get("Authorization") != "Bearer "+a.Opts.Token {
					t.Error("unexpected registration identity")
					http.Error(resp, "fixture", 401)
					return
				}
				switch req.URL.Path {
				case "/agent/v1/claim":
					_, _ = resp.Write([]byte(`{"operations":true,"work":null}`))
				case agentproto.OperationPrefix + "claim":
					var work *agentproto.OperationWork
					if req.Header.Get(agentproto.ScriptReceiptHeader) == agentproto.ScriptReceiptVersion && assigned.CompareAndSwap(false, true) {
						work = w
					} else if !resumed.Load() && req.Header.Get(agentproto.ScriptReceiptHeader) == "" && ordinarySent.CompareAndSwap(false, true) {
						work = &agentproto.OperationWork{ID: "ordinary-check", Lease: strings.Repeat("a", 64), Kind: "runscript", Check: "hostname", Timeout: 100}
					}
					_ = json.NewEncoder(resp).Encode(map[string]*agentproto.OperationWork{"work": work})
				case agentproto.OperationPrefix + "ordinary-check/result":
					var ordinary agentproto.OperationResult
					if json.NewDecoder(req.Body).Decode(&ordinary) != nil || !ordinary.Success || ordinary.IACScript != nil || ordinary.Message == "" {
						t.Error("ordinary work did not remain available while the script receipt was pending")
					}
					ordinaryReceived.Store(true)
				case agentproto.OperationPrefix + w.ID + "/result":
					var result agentproto.OperationResult
					if req.Header.Get("X-Lease-Token") != w.Lease || json.NewDecoder(req.Body).Decode(&result) != nil ||
						!result.Success || result.Message != "original log" || result.IACScript == nil || result.IACScript.Outputs["VALUE"] != "recorded output\nnext line" {
						t.Error("invalid persisted script receipt")
						http.Error(resp, "fixture", 422)
						return
					}
					if _, err := os.Stat(journal); err == nil {
						pendingBeforePost.Store(true)
					}
					requests.Add(1)
					if !resumed.Load() && mode == "offline-before-acceptance" {
						resp.WriteHeader(http.StatusServiceUnavailable)
						return
					}
					if committed.CompareAndSwap(nil, &result) {
						commits.Add(1)
					} else if !committed.Load().Equal(result) {
						t.Error("Agent retried a different receipt")
						resp.WriteHeader(http.StatusConflict)
						return
					}
					if !resumed.Load() {
						connection, _, err := resp.(http.Hijacker).Hijack()
						if err != nil {
							t.Error(err)
							return
						}
						_ = connection.Close()
						return
					}
					confirmed.Add(1)
					_ = json.NewEncoder(resp).Encode(committed.Load())
				case "/agent/v1/inventory":
					resp.WriteHeader(http.StatusOK)
				case agentproto.ScriptRegistryKeyPath, agentproto.ScriptRegistryPath, agentproto.ScriptRegistryAckPath:
					http.NotFound(resp, req)
				default:
					t.Error("unexpected request", req.URL.Path)
					http.NotFound(resp, req)
				}
			}))
			defer server.Close()
			a.Base, a.Opts.ServerURL = server.URL, server.URL
			first := launchIACReceiptAgent(t, a.Opts)
			waitIACReceipt(t, func() bool { return requests.Load() != 0 && ordinaryReceived.Load() })
			if lock, err := lockRoot(a.Opts.Root); err == nil {
				lock.Close()
				t.Fatal("another process could use the same installation while the Agent was active")
			}
			stopIACReceiptAgent(t, first)
			raw, err := os.ReadFile(journal)
			if err != nil || !pendingBeforePost.Load() || bytes.Contains(raw, []byte(a.Opts.Token)) {
				t.Fatal("receipt was not durably recorded without the bearer token", err)
			}
			for _, change := range []func(*opAgent){
				func(other *opAgent) { other.Base = "http://127.0.0.1:1" },
				func(other *opAgent) { other.Opts.NodeID = "another-node" },
				func(other *opAgent) { other.Opts.Token = "rotated-token" },
			} {
				clientCopy := *a.Client
				other := operation.NewRunner(&clientCopy)
				change(other)
				if err := other.ReplayIACScriptReceipt(t.Context()); !errors.Is(err, errIACScriptReceiptBinding) || other.IACScriptReceiptAvailable() {
					t.Fatal("foreign configuration gained access to the pending receipt", err)
				}
			}
			copyRoot := t.TempDir()
			copyDir := filepath.Join(copyRoot, iacScriptReceiptDir)
			if err := os.Mkdir(copyDir, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(copyDir, iacScriptReceiptName), raw, 0600); err != nil {
				t.Fatal(err)
			}
			clientCopy := *a.Client
			other := operation.NewRunner(&clientCopy)
			other.Opts.Root = copyRoot
			if err := other.ReplayIACScriptReceipt(t.Context()); !errors.Is(err, errIACScriptReceiptBinding) {
				t.Fatal("copy to a different local installation was replayable", err)
			}
			if actual, err := os.ReadFile(journal); err != nil || !bytes.Equal(actual, raw) {
				t.Fatal("foreign configuration modified the protected journal", err)
			}
			expectedCommits := int32(0)
			if mode == "accepted-reply-lost" {
				expectedCommits = 1
			}
			if commits.Load() != expectedCommits {
				t.Fatal("fixture did not produce the intended network interruption", commits.Load())
			}
			resumed.Store(true)
			second := launchIACReceiptAgent(t, a.Opts)
			if second.Process.Pid == first.Process.Pid {
				t.Fatal("test did not start a distinct Agent process")
			}
			waitIACReceipt(t, func() bool {
				_, err := os.Stat(journal)
				return os.IsNotExist(err) && confirmed.Load() == 1
			})
			stopIACReceiptAgent(t, second)
			count, err := os.ReadFile(filepath.Join(a.Opts.Root, "execution-count"))
			if err != nil || string(count) != "ran\n" || requests.Load() < 2 || commits.Load() != 1 {
				t.Fatalf("script reran or receipt was duplicated: executions=%q attempts=%d commits=%d err=%v", count, requests.Load(), commits.Load(), err)
			}
		})
	}
}

func TestIACScriptReceiptExpiresOrEndsOnConflict(t *testing.T) {
	a, w, _ := iacScriptFixture(t, "VALUE=real", "VALUE")
	out := a.RunIACScriptOperation(t.Context(), w)
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(resp http.ResponseWriter, req *http.Request) {
		requests.Add(1)
		resp.WriteHeader(http.StatusConflict)
	}))
	defer server.Close()
	a.Base, a.HTTP = server.URL, server.Client()
	if !a.IACScriptReceiptAvailable() || a.SaveIACScriptReceipt(w, out) != nil {
		t.Fatal("failed to save fixture receipt")
	}
	if err := a.ReplayIACScriptReceipt(context.Background()); err != nil || requests.Load() != 1 || !a.IACScriptReceiptAvailable() {
		t.Fatal("definitive lease conflict did not clear the receipt", err)
	}
	w.IACScript.Deadline = time.Now().Add(-time.Minute)
	if err := a.SaveIACScriptReceipt(w, out); err != nil {
		t.Fatal(err)
	}
	if err := a.ReplayIACScriptReceipt(context.Background()); err != nil || requests.Load() != 1 || !a.IACScriptReceiptAvailable() {
		t.Fatal("expired receipt was transmitted or retained", err)
	}
}
