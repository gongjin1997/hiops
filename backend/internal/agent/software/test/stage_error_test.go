package software_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"hiops/internal/agent/transport"
)

// Local filesystem errors during staging (such as EACCES/ENOSPC/EROFS wrapped in *os.PathError
// around syscall.Errno) must be reported immediately as terminal "failed" instead of being
// misclassified as transient net.Error and hanging the task until lease expiry.
func TestHandleReportsPermanentFailureOnReadOnlyVersionsDir(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("chmod 0500 does not block root writes")
	}
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	versionsDir := filepath.Join(root, "catalog", "versions")
	if err := os.MkdirAll(versionsDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(versionsDir, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(versionsDir, 0700) })

	var mu sync.Mutex
	var statuses []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/agent/v1/tasks/t-ro/report":
			var body struct {
				Status  string `json:"status"`
				Message string `json:"message"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				http.Error(w, "bad", http.StatusBadRequest)
				return
			}
			mu.Lock()
			statuses = append(statuses, body.Status)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"accepted":true,"cancelRequested":false,"leaseSeconds":75}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	mgr, err := newAgent(transport.Options{ServerURL: server.URL, Root: root, NodeID: "n1", Token: "test"})
	if err != nil {
		t.Fatal(err)
	}
	mgr.Handle(context.Background(), fixture("t-ro", "first", "value=1"))

	mu.Lock()
	defer mu.Unlock()
	if len(statuses) != 2 || statuses[0] != "running" || statuses[1] != "failed" {
		t.Fatalf("expected [running failed] on read-only versions dir, got %v", statuses)
	}
}

// A genuine transient network error (closed server / connection refused) must still avoid
// reporting terminal failure so the task can be recovered after lease expiry.
func TestHandleKeepsTransientNetworkErrorNonTerminal(t *testing.T) {
	var mu sync.Mutex
	var statuses []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/agent/v1/tasks/t-net/report":
			var body struct {
				Status string `json:"status"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			statuses = append(statuses, body.Status)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"accepted":true,"cancelRequested":false,"leaseSeconds":75}`))
		case "/agent/v1/tasks/t-net/artifact":
			// Both the initial response and every authenticated resume drop early.
			if pos := r.Header.Get("Range"); pos != "" {
				if pos != "bytes=5-" {
					t.Error("bad recovery offset", pos)
				}
				w.Header().Set("Content-Length", "14")
				w.Header().Set("Content-Range", "bytes 5-18/19")
				w.WriteHeader(http.StatusPartialContent)
			} else {
				w.Header().Set("Content-Length", "19")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("first"))
			}
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			if hj, ok := w.(http.Hijacker); ok {
				if conn, _, err := hj.Hijack(); err == nil {
					_ = conn.Close()
				}
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	mgr, err := newAgent(transport.Options{ServerURL: srv.URL, Root: root, NodeID: "n1", Token: "test"})
	if err != nil {
		t.Fatal(err)
	}
	mgr.Handle(context.Background(), fixture("t-net", "first-payload-bytes", "value=1"))

	mu.Lock()
	defer mu.Unlock()
	if len(statuses) != 1 || statuses[0] != "running" {
		t.Fatalf("transient artifact disconnect should stay non-terminal [running], got %v", statuses)
	}
}

// When cancel arrives right before GET /artifact, the server rejects the download with 409.
// The agent must probe its lease via /report and immediately emit terminal "cancelled" when
// cancelRequested=true instead of hanging until lease expiry.
func TestHandleCancelsPromptlyWhenArtifactRejectedByCancel(t *testing.T) {
	var mu sync.Mutex
	var statuses []string
	var reports int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/agent/v1/tasks/t-cancel/report":
			var body struct {
				Status string `json:"status"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			statuses = append(statuses, body.Status)
			reports++
			cancelReq := reports >= 2
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			if cancelReq {
				_, _ = w.Write([]byte(`{"accepted":true,"cancelRequested":true,"leaseSeconds":75}`))
			} else {
				_, _ = w.Write([]byte(`{"accepted":true,"cancelRequested":false,"leaseSeconds":75}`))
			}
		case "/agent/v1/tasks/t-cancel/artifact":
			http.Error(w, `{"error":{"code":"CONFLICT","message":"任务不可领取或租约已失效"}}`, http.StatusConflict)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	mgr, err := newAgent(transport.Options{ServerURL: srv.URL, Root: root, NodeID: "n1", Token: "test"})
	if err != nil {
		t.Fatal(err)
	}
	mgr.Handle(context.Background(), fixture("t-cancel", "first", "value=1"))

	mu.Lock()
	defer mu.Unlock()
	if len(statuses) != 3 || statuses[0] != "running" || statuses[1] != "running" || statuses[2] != "cancelled" {
		t.Fatalf("expected [running running cancelled] on cancel-induced 409, got %v", statuses)
	}
}
