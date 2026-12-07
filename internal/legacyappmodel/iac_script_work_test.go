package legacyappmodel

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestAppModelIACScriptDispatchRecoveryPostgres(t *testing.T) {
	db := modelDB(t)
	root := t.TempDir()
	const env, app, user, host = "fixture-env", "fixture-app", "fixtureuser", "node.dc.example"
	const approved = "#!/bin/sh\nRESULT=success\n"
	var pings, submits, lookups atomic.Int32
	var blockLogin, unknownResult, replaceDuringLogin, nodeReplaced atomic.Bool
	var replacePath atomic.Value
	endpoint := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in document
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			t.Error(err)
			http.Error(w, "fixture", 500)
			return
		}
		var response document
		if r.Header.Get("appkey") == "login" {
			if blockLogin.Load() && pings.Load() > 0 {
				http.Error(w, "offline before submission", http.StatusServiceUnavailable)
				return
			}
			if replaceDuringLogin.CompareAndSwap(true, false) {
				path, _ := replacePath.Load().(string)
				data, err := os.ReadFile(path)
				if err != nil || os.Rename(path, path+".previous") != nil || os.WriteFile(path, data, 0640) != nil {
					t.Error("fixture could not replace staged file", err)
				}
			}
			response = document{"return": []document{{"token": "fixture-token", "perms": []string{"version=3000"}}}}
		} else {
			switch in.string("fun") {
			case "test.ping":
				pings.Add(1)
				response = document{"return": []document{{host: true}}}
			case "cmd.script":
				submits.Add(1)
				args, _ := in["arg"].([]any)
				if len(args) != 2 {
					t.Error("missing original cmd.script arguments", in)
					http.Error(w, "fixture", 500)
					return
				}
				id := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(fmt.Sprint(args[0])), "liveops-"), ".sh")
				var phase, jid string
				if err := db.QueryRow(`SELECT payload->>'status',coalesce(payload->>'jid','') FROM liveops_deployment_doc WHERE family=$1 AND id=$2`, iacSubJobFamily, id).Scan(&phase, &jid); err != nil || phase != "dispatching" || jid != "" {
					t.Error("dispatch fence or JID ordering missing", phase, jid, err)
				}
				if unknownResult.Load() {
					http.Error(w, "delivery unknown", http.StatusServiceUnavailable)
					return
				}
				response = document{"return": []document{{"jid": "fixture-" + id, "minions": []string{host}}}}
			case "jobs.lookup_jid":
				lookups.Add(1)
				response = document{"return": []document{{host: document{"retcode": 0, "stdout": "done"}}}}
			default:
				t.Error("unexpected provider operation", in)
				http.Error(w, "fixture", 500)
				return
			}
		}
		_ = json.NewEncoder(w).Encode(document{"code": "200", "data": response})
	}))
	defer endpoint.Close()
	registration := saltCommandRegistration{Project: env, AppID: app, ExecUser: user, Content: approved, SHA256: iacScriptDigest(approved), Outputs: []string{"RESULT"}}
	registry, err := json.Marshal([]saltCommandRegistration{registration})
	if err != nil {
		t.Fatal(err)
	}
	provider, err := WithCloudRuntime(nil, endpoint.URL, "", CloudCatalogSettings{SaltScriptRoot: root, SaltCommands: string(registry),
		SaltMasterAppID: "fixture-salt", SaltLoginKey: "login", SaltAPIKey: "salt"})
	if err != nil {
		t.Fatal(err)
	}
	provider.cloudRuntime.client.Transport = endpoint.Client().Transport
	check := func(*http.Request, []string) (bool, error) { return true, nil }
	binder := func(_ context.Context, _ *sql.Tx, e, a, actor string, hosts []string) (map[string]string, error) {
		if e != env || a != app || actor != "trusted-account" || len(hosts) != 1 || hosts[0] != host {
			return nil, nil
		}
		if nodeReplaced.Load() {
			return map[string]string{host: "replacement-node-identity"}, nil
		}
		return map[string]string{host: "original-node-identity"}, nil
	}
	mux := http.NewServeMux()
	wrap := func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.SetPathValue("project", env)
			h.ServeHTTP(w, r)
		})
	}
	sources := StorageSources{CheckManagedTargets: check, BindIACScriptNodes: binder}
	RegisterWithStorageSources(mux, db, wrap, nil, provider, sources)
	call := appDeployFixture(t, mux)
	request := document{"appid": app, "hosts": []string{host}, "agent": "saltstack", "execUser": user, "type": "script", "script": approved, "timeout": 60}
	queued := func(t *testing.T) string {
		t.Helper()
		pings.Store(0)
		blockLogin.Store(true)
		body, err := json.Marshal(request)
		if err != nil {
			t.Fatal(err)
		}
		id := objectField(call("POST", IACJobPrefix+"/create", app, string(body), "200"), "data").string("jobId")
		blockLogin.Store(false)
		return id
	}
	read := func(t *testing.T, id string) document {
		t.Helper()
		var raw []byte
		if err := db.QueryRow(`SELECT payload FROM liveops_deployment_doc WHERE family=$1 AND payload->>'parentJobId'=$2`, iacSubJobFamily, id).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		row, err := decodeDocument(raw)
		if err != nil {
			t.Fatal(err)
		}
		return row
	}
	worker := func(t *testing.T, selected *Provider, e, a string) {
		t.Helper()
		if err := ReconcileEnvironment(t.Context(), db, e, a, selected, sources, func(context.Context, string) (bool, error) { return true, nil }, nil); err != nil {
			t.Fatal(err)
		}
	}
	refresh := func(t *testing.T, id string) {
		t.Helper()
		if err := (service{db: db, provider: provider, checkManagedTargets: check, bindIACScriptNodes: binder}).refreshStoredIACScriptJob(t.Context(), env, app, id); err != nil {
			t.Fatal(err)
		}
	}
	aged := func(t *testing.T, id string) {
		t.Helper()
		if _, err := db.Exec(`UPDATE liveops_deployment_doc SET payload=jsonb_set(payload,'{scriptDeadline}','"2000-01-01T00:00:00Z"') - 'workerCheckedAt' WHERE family=$1 AND id=$2`, iacJobFamily, id); err != nil {
			t.Fatal(err)
		}
	}
	assert := func(t *testing.T, id, status string, jid bool) document {
		t.Helper()
		row := read(t, id)
		if row.string("status") != status || (row.string("jid") != "") != jid {
			t.Fatalf("status/JID = %q/%q, expected %s and JID present=%t", row.string("status"), row.string("jid"), status, jid)
		}
		return row
	}
	t.Run("restarts with one send across worker and refresh", func(t *testing.T) {
		id := queued(t)
		assert(t, id, "queued", false)
		worker(t, provider, "different-env", app)
		worker(t, provider, env, "different-app")
		assert(t, id, "queued", false)
		before := submits.Load()
		var parallel sync.WaitGroup
		parallel.Go(func() { worker(t, provider, env, app) })
		parallel.Go(func() { refresh(t, id) })
		parallel.Wait()
		row := read(t, id)
		if row.string("status") != "running" && row.string("status") != "success" || row.string("jid") == "" || submits.Load() != before+1 {
			t.Fatal("queued job did not resume exactly once", row, submits.Load()-before)
		}
		refresh(t, id)
		assert(t, id, "success", true)
	})
	t.Run("delivery unknown expires without provider", func(t *testing.T) {
		id := queued(t)
		unknownResult.Store(true)
		before := submits.Load()
		worker(t, provider, env, app)
		unknownResult.Store(false)
		assert(t, id, "unconfirmed", false)
		refresh(t, id)
		if submits.Load() != before+1 {
			t.Fatal("unconfirmed script was resent")
		}
		aged(t, id)
		worker(t, nil, env, app)
		row := assert(t, id, "timeout", false)
		if _, err := os.Stat(filepath.Join(root, row.string("scriptFile"))); !os.IsNotExist(err) {
			t.Fatal("expired owned script not removed", err)
		}
	})
	t.Run("crash after send fence never resends", func(t *testing.T) {
		id := queued(t)
		row := assert(t, id, "queued", false)
		if _, err := db.Exec(`UPDATE liveops_deployment_doc SET payload=jsonb_set(payload,'{status}','"dispatching"') WHERE family=$1 AND id=$2`, iacSubJobFamily, row.string("id")); err != nil {
			t.Fatal(err)
		}
		before := submits.Load()
		worker(t, provider, env, app)
		assert(t, id, "dispatching", false)
		aged(t, id)
		worker(t, nil, env, app)
		assert(t, id, "timeout", false)
		if submits.Load() != before {
			t.Fatal("dispatching script resent")
		}
	})
	t.Run("same bytes replacement during login blocks send and survives cleanup", func(t *testing.T) {
		id := queued(t)
		row := assert(t, id, "queued", false)
		path := filepath.Join(root, row.string("scriptFile"))
		replacePath.Store(path)
		replaceDuringLogin.Store(true)
		before := submits.Load()
		worker(t, provider, env, app)
		assert(t, id, "fail", false)
		refresh(t, id)
		row = assert(t, id, "fail", false)
		if raw, err := os.ReadFile(path); err != nil || string(raw) != approved || row.string("scriptCleanup") != "retained" || submits.Load() != before {
			t.Fatal("replaced script was submitted or removed", row, err)
		}
	})
	t.Run("rebound node or changed outputs block queued dispatch", func(t *testing.T) {
		id := queued(t)
		before := submits.Load()
		nodeReplaced.Store(true)
		worker(t, provider, env, app)
		nodeReplaced.Store(false)
		assert(t, id, "fail", false)
		id = queued(t)
		for key := range provider.cloudRuntime.saltCommands {
			changed := registration
			changed.Outputs = nil
			provider.cloudRuntime.saltCommands[key] = changed
		}
		worker(t, provider, env, app)
		for key := range provider.cloudRuntime.saltCommands {
			provider.cloudRuntime.saltCommands[key] = registration
		}
		assert(t, id, "fail", false)
		if submits.Load() != before {
			t.Fatal("changed authorization reached Salt")
		}
	})
	t.Run("legacy receipt polls while legacy dispatching only expires", func(t *testing.T) {
		for _, phase := range []string{"running", "dispatching"} {
			id, subID := uuid(), uuid()
			parent := document{"appid": app, "id": id, "type": "script", "executor": iacSaltExecutor, "createdBy": "trusted-account", "timeout": 60, "status": "running"}
			sub := document{"appid": app, "id": subID, "parentJobId": id, "status": phase, "host": host, "createdDate": "2000-01-01 00:00:00"}
			if phase == "running" {
				sub["jid"] = "legacy-receipt"
			}
			tx, err := db.BeginTx(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if err := saveDocument(t.Context(), tx, iacJobFamily, id, parent); err != nil {
				t.Fatal(err)
			}
			if err := saveDocument(t.Context(), tx, iacSubJobFamily, subID, sub); err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			before, polled := submits.Load(), lookups.Load()
			worker(t, provider, env, app)
			if phase == "running" {
				assert(t, id, "success", true)
				if lookups.Load() != polled+1 {
					t.Fatal("legacy JID was not polled")
				}
			} else {
				assert(t, id, "timeout", false)
			}
			if submits.Load() != before {
				t.Fatal("legacy script was resent")
			}
		}
	})
}
