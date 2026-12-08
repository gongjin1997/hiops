package agent

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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

func TestModelFilePauseAndRestartReplaysReceiptWithoutAnotherDelivery(t *testing.T) {
	for _, restartPhase := range []string{"savedReceipt", "afterRename"} {
		t.Run(restartPhase, func(t *testing.T) {
			root := t.TempDir()
			account, err := user.Current()
			if err != nil {
				t.Fatal(err)
			}
			wanted := []byte("registered model fixture\n")
			digest := sha256.Sum256(wanted)
			work := agentproto.OperationWork{
				ID: "target-fixture", Lease: strings.Repeat("1", 64), Kind: "sendfile", Application: "fixture-app", Environment: "fixture-zone",
				Path: "/opt/hiops/files/model-fixture.txt", Size: int64(len(wanted)), SHA256: hex.EncodeToString(digest[:]), Mode: 0600,
				OwnerPrimaryGroup: true, User: account.Uid, Timeout: 60,
				ModelFile: &agentproto.ModelFileWork{Deadline: time.Now().Add(time.Minute).UTC()},
			}
			var paused, loseReceipt atomic.Bool
			paused.Store(true)
			loseReceipt.Store(true)
			var claimed, requests, downloaded, reported atomic.Int32
			file := filepath.Join(root, "exchange", work.Application, work.Environment, "model-fixture.txt")
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case agentproto.OperationPrefix + "claim":
					if r.Header.Get(agentproto.ModelFileHeader) == agentproto.ModelFileVersion && claimed.CompareAndSwap(0, 1) {
						json.NewEncoder(w).Encode(map[string]any{"work": work})
						return
					}
					json.NewEncoder(w).Encode(map[string]any{"work": nil})
				case agentproto.OperationPrefix + work.ID + "/file":
					if r.Header.Get("X-Lease-Token") != work.Lease {
						http.Error(w, "wrong lease", http.StatusForbidden)
						return
					}
					requests.Add(1)
					if paused.Load() {
						w.WriteHeader(http.StatusServiceUnavailable)
						return
					}
					downloaded.Add(1)
					w.Write(wanted)
				case agentproto.OperationPrefix + work.ID + "/result":
					var got agentproto.OperationResult
					data, err := os.ReadFile(file)
					if err != nil || !bytes.Equal(data, wanted) || r.Header.Get("X-Lease-Token") != work.Lease ||
						json.NewDecoder(r.Body).Decode(&got) != nil || !got.Equal(modelFileSuccess(&work)) {
						t.Error("model receipt did not correspond to the original lease and real local file")
						w.WriteHeader(http.StatusUnprocessableEntity)
						return
					}
					reported.Add(1)
					if loseReceipt.Load() {
						w.WriteHeader(http.StatusServiceUnavailable)
						return
					}
					json.NewEncoder(w).Encode(got)
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			opts := Options{Root: root, NodeID: "fixture-node", Token: "fixture-credential"}
			step := func(a *agent) {
				t.Helper()
				if err := a.serveBasicOperation(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			agentBeforeRestart := &agent{opts: opts, base: server.URL, http: server.Client()}
			step(agentBeforeRestart)
			if _, err := os.Stat(file); !os.IsNotExist(err) || requests.Load() != 1 || downloaded.Load() != 0 || reported.Load() != 0 {
				t.Fatal("paused model leaked bytes or sent a terminal receipt")
			}
			dir := filepath.Join(root, modelFileDirectory)
			record, err := agentBeforeRestart.loadPendingModelFile(dir)
			if err != nil || record == nil || record.Work.Lease != work.Lease || record.Result != nil {
				t.Fatal("pause lost the original private lease")
			}

			paused.Store(false)
			step(&agent{opts: opts, base: server.URL, http: server.Client()})
			if downloaded.Load() != 1 || reported.Load() != 1 {
				t.Fatal("resuming did not use the checked original file download")
			}
			record, err = agentBeforeRestart.loadPendingModelFile(dir)
			if err != nil || record == nil || !record.Prepared || record.Result == nil {
				t.Fatal("lost response discarded the node's durable result")
			}
			if restartPhase == "afterRename" {
				// Reproduce a stop between the verified atomic rename and
				// persistence of the receipt. The bytes on disk remain real.
				record.Result = nil
				if err := savePendingModelFile(dir, record); err != nil {
					t.Fatal(err)
				}
			}
			loseReceipt.Store(false)
			step(&agent{opts: opts, base: server.URL, http: server.Client()})
			if claimed.Load() != 1 || downloaded.Load() != 1 || reported.Load() != 2 {
				t.Fatal("restart did not replay exactly one receipt for the original delivery")
			}
			if pending, err := agentBeforeRestart.loadPendingModelFile(dir); err != nil || pending != nil {
				t.Fatal("acknowledged model file lease was not cleared")
			}
		})
	}
}
