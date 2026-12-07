package legacyappmodel

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"liveops/internal/legacyobject"
)

func TestProtectedDeploymentDefaultsFenceAfterIAM(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	var unblock sync.Once
	var auth, writes atomic.Int32
	f := newRuntimeStepFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("appKey") {
		case "token-fixture":
			if auth.Add(1) == 1 {
				close(started)
				select {
				case <-release:
				case <-r.Context().Done():
					return
				}
			}
			_, _ = w.Write([]byte(`{"access_token":"isolated-token"}`))
		case "write-fixture":
			writes.Add(1)
			_, _ = w.Write([]byte(`{"data":"success"}`))
		case "read-fixture":
			_, _ = w.Write([]byte(`{"data":[{"key":"flag","value":"protected-fixture","encrypt":true}]}`))
		default:
			t.Error("unexpected Runtime operation")
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer unblock.Do(func() { close(release) })
	registered := f.s.provider.runtimeGlobalParameters
	config := registered.config
	config.IAM = &RuntimeGlobalParameterIAMConfig{TokenKey: "token-fixture", Enterprise: "fixture-site", Account: "fixture-account", Secret: "fixture-secret"}
	iam, err := NewRuntimeGlobalParameterProvider("isolated", config, registered.client.Transport)
	if err != nil {
		t.Fatal(err)
	}
	*registered = *iam
	var decrypt atomic.Bool
	decrypt.Store(true)
	f.s.authorizeProtectedParameterDefaults = func(context.Context, *sql.Tx, string) (bool, error) { return decrypt.Load(), nil }
	allowDefaults := func(context.Context, *sql.Tx, string) (bool, error) { return true, nil }
	mux := http.NewServeMux()
	RegisterWithStorageSources(mux, f.s.db, func(h http.Handler) http.Handler { return h }, nil, f.s.provider, StorageSources{
		CredentialKey: f.s.credentialKey, AuthorizeRuntimeWrite: f.s.authorizeRuntimeWrite, AuthorizeParameterDefaults: allowDefaults,
		AuthorizeProtectedParameterDefaults: f.s.authorizeProtectedParameterDefaults,
	})
	call := appDeployFixture(t, mux)
	model := call("POST", Prefix+"/save", "owner", `{"amName":"protected before send","amVersion":"1","share":"N","amType":"app","defaultFlageId":"global","steps":[
 {"stepType":"startStep","stepName":"begin","fixture":"${flag}"},
 {"stepType":"syncIacConfigs","stepName":"write","configs":[{"key":"first","inputParam":"flag"}]}]}`, "200").string("data")
	fix := fmt.Sprintf(`{"amId":%q,"jobName":"protected send","regions":"global","timeOut":180}`, model)
	job := call("POST", DeployPrefix+"/deployApp", "owner", fix, "200").string("jobId")
	done := make(chan error, 1)
	go func() { done <- f.tick() }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("first protected item never reached IAM")
	}
	decrypt.Store(false)
	unblock.Do(func() { close(release) })
	waitRuntimeRecoveryWorker(t, done)
	if err := f.tick(); err != nil || writes.Load() != 0 || f.state(job) != "running" {
		t.Fatal("demotion during IAM did not stop the protected send", err)
	}
	statusPath := DeployPrefix + "/modifyJobStatus"
	call("POST", statusPath, "owner", fmt.Sprintf(`{"jobId":%q,"newStatus":"stop"}`, job), "200")
	call("POST", statusPath, "owner", fmt.Sprintf(`{"jobId":%q,"newStatus":"running"}`, job), "201")
	if f.state(job) != "stop" {
		t.Fatal("a stopped protected job resumed without decryption rights")
	}
	decrypt.Store(true)
	call("POST", statusPath, "owner", fmt.Sprintf(`{"jobId":%q,"newStatus":"running"}`, job), "200")
	for range 2 {
		if err := f.tick(); err != nil {
			t.Fatal(err)
		}
	}
	if writes.Load() != 1 || f.state(job) != "success" {
		t.Fatal("protected send did not recover after restoring the original actor's authority")
	}
}

func TestProtectedDeploymentDefaultsRetainsV79ExplicitWork(t *testing.T) {
	var writes atomic.Int32
	f := newRuntimeStepFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body document
		if json.NewDecoder(r.Body).Decode(&body) != nil || body.string("value") != "private-input-for-runtime" {
			t.Error("the upgraded worker did not preserve the original explicit input")
		}
		writes.Add(1)
		_, _ = w.Write([]byte(`{"data":"success"}`))
	}))
	job := f.submit("old explicit envelope", `[{"key":"first","inputParam":"flag"}]`)
	ctx := t.Context()
	tx, err := f.s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	work, found, err := f.s.readRuntimeWork(ctx, tx, job, "owner")
	if err != nil || !found {
		t.Fatal("missing fixture admission", err)
	}
	key, err := legacyobject.SelectWorkInputKey(ctx, tx, f.s.credentialKey)
	if err != nil {
		t.Fatal(err)
	}
	// Persist the literal shape written by v79, without depending on the
	// upgraded encoder's representation for a newly admitted job.
	sealed, err := key.Seal(work.inputBinding(), `{"flag":{"key":"flag","type":"string","value":"private-input-for-runtime"}}`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, "UPDATE liveops_appmodel_runtime_work SET sealed_inputs=$2 WHERE job_id=$1", job, sealed); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	f.s.authorizeProtectedParameterDefaults = func(context.Context, *sql.Tx, string) (bool, error) {
		t.Error("v79's unmarked explicit work was treated as a protected default")
		return false, nil
	}
	for range 2 {
		if err := f.tick(); err != nil {
			t.Fatal(err)
		}
	}
	if f.state(job) != "success" || writes.Load() != 1 {
		t.Fatal("the original non-admin write authority did not resume v79 work through its pinned provider")
	}
}
