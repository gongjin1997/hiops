package legacyappmodel

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"liveops/internal/legacycmdb"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestAppModelIACPackageDeployment(t *testing.T) {
	exerciseIACDeploymentPackageEntry(t, false)
}

func TestAppModelIACDirectPackageDeployment(t *testing.T) {
	exerciseIACDeploymentPackageEntry(t, true)
}

func exerciseIACDeploymentPackageEntry(t *testing.T, direct bool) {
	t.Helper()
	db := modelDB(t)
	if _, err := db.Exec(legacycmdb.Schema); err != nil {
		t.Fatal(err)
	}
	fileRoot, scriptRoot := t.TempDir(), t.TempDir()
	const content, script = "fixture uploaded release bytes", "#!/bin/sh\nprintf rollout\n"
	const base, target = "release.tgz", "/opt/liveops/release"
	input := filepath.Join(fileRoot, base)
	if err := os.WriteFile(input, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	var transfers, executes, lookups atomic.Int32
	var fileReady, scriptReady atomic.Bool
	scriptReady.Store(true)
	var executionGatewayCalls atomic.Int32
	endpoint := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		executionGatewayCalls.Add(1)
		var request document
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || r.Header.Get("appid") != "salt-system" {
			t.Error("invalid application deployment management request")
			http.Error(w, "", 400)
			return
		}
		out := document{}
		if r.Header.Get("appkey") == "login" {
			out["return"] = []document{{"token": "fixture", "perms": []string{"version=3000"}}}
		} else {
			switch request.string("fun") {
			case "test.ping":
				out["return"] = []document{{"managed": true}}
			case "cp.get_file":
				transfers.Add(1)
				args := request["arg"].([]any)
				file := fmt.Sprint(args[0])
				copied, err := os.ReadFile(filepath.Join(fileRoot, filepath.Base(file)))
				if !strings.HasPrefix(file, "salt://file/job-") || args[1] != target || fmt.Sprint(request["tgt"]) != "[managed]" ||
					err != nil || string(copied) != content {
					t.Error("original file stage did not use the registered verified bytes")
				}
				out["return"] = []document{{"jid": "file-jid", "minions": []string{"managed"}}}
			case "cmd.script":
				executes.Add(1)
				args := request["arg"].([]any)
				file := fmt.Sprint(args[0])
				copied, err := os.ReadFile(filepath.Join(scriptRoot, filepath.Base(file)))
				if !fileReady.Load() || !strings.HasPrefix(file, "salt://script/package-") || args[1] != "runas=operator" || err != nil || string(copied) != script {
					t.Error("script ran before confirmed transfer or with different content")
				}
				out["return"] = []document{{"jid": "script-jid", "minions": []string{"managed"}}}
			case "jobs.lookup_jid":
				lookups.Add(1)
				switch request.string("jid") {
				case "file-jid":
					if fileReady.Load() {
						out["return"] = []document{{"managed": target}}
					} else {
						out["return"] = []document{{}}
					}
				case "script-jid":
					if scriptReady.Load() {
						out["return"] = []document{{"managed": document{"retcode": 0, "stdout": "registered package deployed"}}}
					} else {
						out["return"] = []document{{}}
					}
				default:
					t.Error("unexpected provider job")
				}
			default:
				t.Error("unknown deployment stage")
				http.Error(w, "", 400)
				return
			}
		}
		_ = json.NewEncoder(w).Encode(document{"code": "200", "data": out})
	}))
	defer endpoint.Close()
	mode, sourceReference, directURL, uploadPath := "http-upload", "registered-upload", "", base
	var fetches atomic.Int32
	if direct {
		source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/approved-release.tar" || r.Method != http.MethodGet {
				http.NotFound(w, r)
				return
			}
			if r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" {
				t.Error("deployment caller credentials reached package source")
			}
			b, err := os.ReadFile(input)
			if err != nil {
				http.Error(w, "fixture input missing", http.StatusNotFound)
				return
			}
			fetches.Add(1)
			_, _ = w.Write(b)
		}))
		t.Cleanup(source.Close)
		t.Cleanup(func() {
			if !t.Failed() && fetches.Load() < 2 {
				t.Errorf("expected at least the changed and accepted packages to be read, got %d", fetches.Load())
			}
		})
		mode, directURL, uploadPath = "http-direct", source.URL+"/approved-release.tar", ""
		sourceReference = directURL
	}
	registry, err := json.Marshal([]saltCommandRegistration{{
		Project: "env", AppID: "owner", ExecUser: "operator", Content: script, SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(script))),
		Package: &saltPackageRegistration{Reference: "registered-upload", DirectURL: directURL, Path: uploadPath, Name: base, Type: "tar", Target: target, SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(content)))},
	}})
	if err != nil {
		t.Fatal(err)
	}
	provider, err := WithCloudRuntime(nil, endpoint.URL+"/runtime", "", CloudCatalogSettings{
		SaltAPIKey: "salt", SaltLoginKey: "login", SaltMasterAppID: "salt-system", SaltFileRoot: fileRoot, SaltScriptRoot: scriptRoot, SaltCommands: string(registry),
	})
	if err != nil {
		t.Fatal(err)
	}
	provider.cloudRuntime.client.Transport = endpoint.Client().Transport
	var revoked atomic.Bool
	router := func() *http.ServeMux {
		mux := http.NewServeMux()
		RegisterWithStorageSources(mux, db, func(h http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				project := "env"
				if r.URL.Query().Get("fixture") == "other" {
					project = "different"
				}
				r.SetPathValue("project", project)
				h.ServeHTTP(w, r)
			})
		}, nil, provider, StorageSources{BindPackageNodes: func(_ context.Context, _ *sql.Tx, env, actor string, addresses map[string]string) (map[string]string, error) {
			if revoked.Load() || env != "env" || actor == "" || len(addresses) != 1 || addresses["managed"] != "192.0.2.12" {
				return nil, nil
			}
			return map[string]string{"managed": "stable-enrollment"}, nil
		}, CheckManagedTargets: func(r *http.Request, hosts []string) (bool, error) {
			return !revoked.Load() && r.PathValue("project") == "env" && appID(r) == "owner" && len(hosts) == 1 && hosts[0] == "managed", nil
		}})
		return mux
	}
	call := appDeployFixture(t, router())
	bootstrap := document{"type": mode, "fromUrl": sourceReference, "toPath": target}
	packages := document{"name": base, "type": "tar", "hosts": document{"managed": "192.0.2.12"}, "executedBy": "operator", "command": script}
	wire := func() string {
		value, err := json.Marshal(document{"type": "applicationDeploy", "name": "registered-release", "bootstrap": bootstrap, "packages": packages})
		if err != nil {
			t.Fatal(err)
		}
		return string(value)
	}
	const launch = IACJobPrefix + "/execJob"
	// Exercise the registered HTTP route with all deployment inputs otherwise
	// valid. Changing only cleanup scope cannot admit, download or dispatch.
	var foreignPayload document
	if err := json.Unmarshal([]byte(wire()), &foreignPayload); err != nil {
		t.Fatal(err)
	}
	foreignPayload["name"] = "foreign-before-provider"
	foreignPayload["policies"] = document{"hosts": document{"not-my-node": "192.0.2.12"}}
	encodedForeign, err := json.Marshal(foreignPayload)
	if err != nil {
		t.Fatal(err)
	}
	var rowsBefore, rowsAfter int
	if err := db.QueryRow("SELECT count(*) FROM liveops_deployment_doc").Scan(&rowsBefore); err != nil {
		t.Fatal(err)
	}
	fetchBefore, gatewayBefore := fetches.Load(), executionGatewayCalls.Load()
	call("POST", launch, "owner", string(encodedForeign), "201")
	if err := db.QueryRow("SELECT count(*) FROM liveops_deployment_doc").Scan(&rowsAfter); err != nil {
		t.Fatal(err)
	}
	if rowsBefore != rowsAfter || fetches.Load() != fetchBefore || executionGatewayCalls.Load() != gatewayBefore {
		t.Fatal("foreign cleanup changed the job store, fetched an artifact, or contacted the execution gateway")
	}
	call("POST", launch, "outside", wire(), "201")
	call("POST", launch+"?fixture=other", "owner", wire(), "201")
	bootstrap["fromUrl"] = "https://example.invalid/unregistered"
	call("POST", launch, "owner", wire(), "201")
	bootstrap["fromUrl"] = sourceReference
	packages["command"] = script + "\nprintf extra\n"
	call("POST", launch, "owner", wire(), "201")
	packages["command"] = script
	if transfers.Load() != 0 || executes.Load() != 0 {
		t.Fatal("unregistered content reached delivery")
	}
	if err := os.WriteFile(input, []byte("modified"), 0600); err != nil {
		t.Fatal(err)
	}
	call("POST", launch, "owner", wire(), "201")
	if transfers.Load() != 0 {
		t.Fatal("release with changed SHA-256 was delivered")
	}
	if err := os.WriteFile(input, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	job := call("POST", launch, "owner", wire(), "200").string("jobId")
	poll := IACJobPrefix + "/logs/" + job
	call("GET", poll, "outside", "", "201")
	call("GET", poll+"?fixture=other", "owner", "", "201")
	if lookups.Load() != 0 || executes.Load() != 0 || transfers.Load() != 1 {
		t.Fatal("wrong environment advanced an application deployment")
	}
	if result := objectField(call("GET", poll, "owner", "", "200"), "data"); result.string("status") != "running" {
		t.Fatal("missing file receipt changed deployment status", result)
	}
	fileReady.Store(true)
	if result := objectField(call("GET", poll, "owner", "", "200"), "data"); result.string("status") != "running" || executes.Load() != 1 {
		t.Fatal("confirmation did not submit the registered script once", result)
	}
	if _, err := db.Exec(`INSERT INTO liveops_deployment_doc(family,id,payload) VALUES ($1,'provider-result-group',
jsonb_build_object('appId','owner','status','running','groupMembers',jsonb_build_array(jsonb_build_object('jobId',$2::text,'status','running'))));`, modelGroupJobFamily, job); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE liveops_deployment_doc SET payload=payload || '{"groupId":"provider-result-group"}'::jsonb WHERE family=$1 AND id=$2`, modelJobFamily, job); err != nil {
		t.Fatal(err)
	}
	result := objectField(call("GET", poll, "owner", "", "200"), "data")
	evidence := objectField(objectField(result, "stages"), "managed")
	if evidence.string("fileJid") != "file-jid" || evidence.string("scriptJid") != "script-jid" || evidence.string("fileStatus") != "success" || result.string("hostRegistrationState") != "released" {
		t.Fatalf("missing the two independent node receipts: %+v", evidence)
	}
	logs := objectField(result, "logs").objects("managed")
	if result.string("status") != "success" || len(logs) < 2 || logs[len(logs)-1].string("logText") != "registered package deployed" {
		t.Fatal("actual host deployment result did not persist", result)
	}
	var state, fileTask, scriptTask string
	if err := db.QueryRow("SELECT payload->>'status', payload#>>'{taskList,0,taskType}',payload#>>'{taskList,1,taskType}' FROM liveops_deployment_doc WHERE family=$1 AND id=$2",
		modelJobFamily, job).Scan(&state, &fileTask, &scriptTask); err != nil || state != "success" || fileTask != "sendFile" || scriptTask != "script" {
		t.Fatal("original application deployment view did not reflect two actual steps", state, fileTask, scriptTask, err)
	}
	var groupState, memberState string
	if err := db.QueryRow(`SELECT payload->>'status',payload#>>'{groupMembers,0,status}' FROM liveops_deployment_doc WHERE family=$1 AND id='provider-result-group'`, modelGroupJobFamily).Scan(&groupState, &memberState); err != nil || groupState != "success" || memberState != "success" {
		t.Fatal("original run did not reflect the provider's terminal member outcome", groupState, memberState, err)
	}
	again := call("POST", launch, "owner", wire(), "200").string("jobId")
	revoked.Store(true)
	result = objectField(call("GET", IACJobPrefix+"/logs/"+again, "owner", "", "200"), "data")
	if result.string("status") != "fail" || executes.Load() != 1 {
		t.Fatal("revoked creator still advanced file transfer to the command stage", result)
	}
	revoked.Store(false)
	stopped := call("POST", launch, "owner", wire(), "200").string("jobId")
	if _, err := db.Exec(`INSERT INTO liveops_deployment_doc(family,id,payload) VALUES ($1,'external-group',
jsonb_build_object('appId','owner','status','running','jobName','historical-name','groupMembers',
 jsonb_build_array(jsonb_build_object('jobId',$2::text,'status','running'))));
`, modelGroupJobFamily, stopped); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE liveops_deployment_doc SET payload=payload || '{"groupId":"historical-name"}'::jsonb WHERE family=$1 AND id=$2`, modelJobFamily, stopped); err != nil {
		t.Fatal(err)
	}
	call("POST", GroupPrefix+"/stop/external-group", "outside", "", "201")
	call("POST", GroupPrefix+"/stop/external-group", "owner", "", "200")
	var local, providerState, scope string
	if err := db.QueryRow(`SELECT payload->>'status',payload->>'providerStatus',payload->>'stopScope' FROM liveops_deployment_doc WHERE family=$1 AND id=$2`, modelJobFamily, stopped).Scan(&local, &providerState, &scope); err != nil || local != "stop" || providerState != "running" || scope != "scheduler" {
		t.Fatal("group scheduler stop reported a provider outcome prematurely", local, providerState, scope, err)
	}
	deleteBody := fmt.Sprintf(`{"jobIds":[%q]}`, stopped)
	call("POST", DeployPrefix+"/deleteJobs", "owner", deleteBody, "201")
	result = objectField(call("GET", IACJobPrefix+"/logs/"+stopped, "owner", "", "200"), "data")
	if result.string("status") != "stop" || executes.Load() != 1 || transfers.Load() != 3 {
		t.Fatal("confirmed in-flight transfer started another operation after local stop", result, executes.Load(), transfers.Load())
	}
	call("POST", DeployPrefix+"/deleteJobs", "owner", deleteBody, "200")
	reattach := call("POST", launch, "owner", wire(), "200").string("jobId")
	path := IACJobPrefix + "/logs/" + reattach
	if result := objectField(call("GET", path, "owner", "", "200"), "data"); result.string("status") != "running" || executes.Load() != 2 {
		t.Fatal("resume fixture did not track the real script JID", result)
	}
	modify := DeployPrefix + "/modifyJobStatus"
	call("POST", modify, "owner", fmt.Sprintf(`{"jobId":%q,"newStatus":"stop"}`, reattach), "200")
	resume := fmt.Sprintf(`{"jobId":%q,"newStatus":"running"}`, reattach)
	call("POST", modify+"?fixture=other", "owner", resume, "201")
	call("POST", modify, "foreign", resume, "201")
	call("POST", modify, "owner", resume, "200")
	if result := objectField(call("GET", path, "owner", "", "200"), "data"); result.string("status") != "success" || executes.Load() != 2 || transfers.Load() != 4 {
		t.Fatal("reattachment failed to use the single actual provider outcome", result, executes.Load(), transfers.Load())
	}

	scriptReady.Store(false)
	groupMember := call("POST", launch, "owner", wire(), "200").string("jobId")
	groupPoll := IACJobPrefix + "/logs/" + groupMember
	if row := objectField(call("GET", groupPoll, "owner", "", "200"), "data"); row.string("status") != "running" || executes.Load() != 3 {
		t.Fatal("group fixture should have exactly one more tracked script", row)
	}
	if _, err := db.Exec(`INSERT INTO liveops_deployment_doc(family,id,payload) VALUES ($1,'tracked-group',
jsonb_build_object('appId','owner','status','running','jobName','tracked-history','groupMembers',
jsonb_build_array(jsonb_build_object('jobId',$2::text,'status','running'))))`, modelGroupJobFamily, groupMember); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE liveops_deployment_doc SET payload=payload || '{"groupId":"tracked-history"}'::jsonb
WHERE family=$1 AND id=$2`, modelJobFamily, groupMember); err != nil {
		t.Fatal(err)
	}
	call("POST", GroupPrefix+"/stop/tracked-group", "owner", "", "200")
	call = appDeployFixture(t, router())
	resumeMember := fmt.Sprintf(`{"jobId":%q,"newStatus":"running"}`, groupMember)
	call("POST", modify+"?fixture=other", "owner", resumeMember, "201")
	call("POST", modify, "foreign", resumeMember, "201")
	call("POST", modify, "owner", resumeMember, "200")
	if row := objectField(call("GET", groupPoll, "owner", "", "200"), "data"); row.string("status") != "running" || executes.Load() != 3 {
		t.Fatal("reattachment inferred a missing receipt or executed again", row)
	}
	if err := db.QueryRow(`SELECT payload->>'status',payload#>>'{groupMembers,0,status}' FROM liveops_deployment_doc WHERE family=$1 AND id='tracked-group'`, modelGroupJobFamily).Scan(&groupState, &memberState); err != nil || groupState != "running" || memberState != "running" {
		t.Fatal("reattachment did not restore group tracking", groupState, memberState, err)
	}
	scriptReady.Store(true)
	if row := objectField(call("GET", groupPoll, "owner", "", "200"), "data"); row.string("status") != "success" || executes.Load() != 3 || transfers.Load() != 5 {
		t.Fatal("expected terminal receipt for the same tracked script", row)
	}
	if err := db.QueryRow(`SELECT payload->>'status',payload#>>'{groupMembers,0,status}' FROM liveops_deployment_doc WHERE family=$1 AND id='tracked-group'`, modelGroupJobFamily).Scan(&groupState, &memberState); err != nil || groupState != "success" || memberState != "success" {
		t.Fatal("real terminal receipt was not folded into the restored group", groupState, memberState, err)
	}
}

func TestIACPackageCleanupBindsOnlyRequestedHosts(t *testing.T) {
	requested := document{"one": "192.0.2.11", "two": "2001:db8::12"}
	cases := []struct {
		name   string
		policy string
		ok     bool
	}{
		{"omitted", "{}", true},
		{"empty", `{"policies":{"hosts":{}}}`, true},
		{"subset", `{"policies":{"hosts":{"two":"2001:0db8:0:0:0:0:0:12"}}}`, true},
		{"wrong-name", `{"policies":{"hosts":{"foreign":"192.0.2.11"}}}`, false},
		{"other-address", `{"policies":{"hosts":{"one":"192.0.2.12"}}}`, false},
		{"wrong-type", `{"policies":{"hosts":["one"]}}`, false},
		{"non-address", `{"policies":{"hosts":{"one":42}}}`, false},
		{"zone", `{"policies":{"hosts":{"two":"2001:db8::12%eth0"}}}`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d, err := decodeDocument([]byte(tc.policy))
			if err != nil {
				t.Fatal(err)
			}
			if got := validateIACPackageCleanupHosts(d, requested); (got == nil) != tc.ok {
				t.Fatalf("cleanup scope accepted=%v, expected %v", got == nil, tc.ok)
			}
		})
	}
}

func TestIACPackageForeignCleanupStopsBeforeSource(t *testing.T) {
	f := service{}
	r := httptest.NewRequest(http.MethodPost, IACJobPrefix+"/execJob", nil)
	r.Header.Set("appid", "local-app")
	r.Header.Set("userid", "operator")
	in, err := decodeDocument([]byte(`{"type":"applicationDeploy","name":"fixture","bootstrap":{"type":"http-direct"},"packages":{"hosts":{"approved":"192.0.2.31"}},"policies":{"hosts":{"other":"192.0.2.31"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	result, err := f.executeLegacyIACPackage(r, in)
	if err == nil || !strings.Contains(err.Error(), "清理") || result.Fields.string("jobId") != "" {
		t.Fatalf("invalid cleanup made it past admission: %v", err)
	}
}

func TestIACPackageDeadlineReleasesHostWithoutCloudOrCreator(t *testing.T) {
	db := modelDB(t)
	if _, err := db.Exec(legacycmdb.Schema); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	froot, sroot := t.TempDir(), t.TempDir()
	id, app, env, actor := "owned-job", "app", "fixture-env", "creator"
	pkg, script := "job-"+id+"-a.tgz", "package-"+id+".sh"
	first, second := []byte("accepted bytes"), []byte("accepted script")
	fileSHA, scriptSHA := fmt.Sprintf("%x", sha256.Sum256(first)), fmt.Sprintf("%x", sha256.Sum256(second))
	if err := os.WriteFile(filepath.Join(froot, pkg), first, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sroot, script), second, 0600); err != nil {
		t.Fatal(err)
	}
	s := service{db: db, parameterEnvironment: env}
	job := document{"id": id, "appid": app, "executor": managedIACPackageExecutor, "project": env, "createdBy": actor, "status": "unconfirmed", "packageDeadline": workerTimestamp(time.Now().Add(-time.Second)),
		"createdDate": time.Now().Format(timeFormat), "hostRegistrationState": "active", "packageFile": pkg, "scriptFile": script, "packageSHA256": fileSHA, "scriptSHA256": scriptSHA}
	tx, err := s.lockWrites(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	c := &CloudRuntime{catalog: CloudCatalogSettings{SaltFileRoot: froot, SaltScriptRoot: sroot}}
	if err := savePackageStaging(ctx, tx, c, job); err != nil {
		t.Fatal(err)
	}
	if err := legacycmdb.ReserveDeploymentHosts(ctx, tx, env, app, id, actor, []legacycmdb.DeploymentHost{{Name: "node", Address: "192.0.2.31", NodeBinding: "verified", Cleanup: true}}); err != nil {
		t.Fatal(err)
	}
	if err := saveDocument(ctx, tx, iacJobFamily, id, job); err != nil {
		t.Fatal(err)
	}
	sub := document{"id": "sub", "appid": app, "parentJobId": id, "host": "node", "phase": "file", "status": "unconfirmed", "jid": "before-timeout"}
	if err := saveDocument(ctx, tx, iacSubJobFamily, "sub", sub); err != nil {
		t.Fatal(err)
	}
	mirror := document{"appId": app, "jobId": id, "executor": managedIACPackageExecutor, "status": "unconfirmed", "createBy": actor}
	if err := saveDocument(ctx, tx, modelJobFamily, id, mirror); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	restart := service{db: db, parameterEnvironment: env}
	run := func() {
		r := packageActorRequest(ctx, job)
		if err := restart.refreshIACPackage(r, app, id); err != nil {
			t.Fatal(err)
		}
	}
	run()
	var status, scope, jid string
	err = db.QueryRow(`SELECT j.payload->>'status',j.payload->>'hostRegistrationState',ch.payload->>'jid' FROM liveops_deployment_doc j,liveops_deployment_doc ch
 WHERE j.family=$1 AND j.id=$2 AND ch.family=$3 AND ch.id='sub'`, iacJobFamily, id, iacSubJobFamily).Scan(&status, &scope, &jid)
	if err != nil || status != "timeout" || scope != "released" || jid != "before-timeout" {
		t.Fatal("deadline did not preserve actual receipt", status, scope, jid, err)
	}
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM legacy_cmdb_documents WHERE payload->>'host_name'='node' AND payload->>'appid'='app'`).Scan(&count); err != nil || count != 0 {
		t.Fatal(count, err)
	}
	// An administrator replaced this file after admission. Its old name gives
	// the cleanup worker no right to remove the new content.
	if err := os.Rename(filepath.Join(sroot, script), filepath.Join(sroot, "previous")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sroot, script), second, 0600); err != nil {
		t.Fatal(err)
	}
	run()
	run()
	if _, err := os.Stat(filepath.Join(froot, pkg)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("original artifact left", err)
	}
	if v, err := os.ReadFile(filepath.Join(sroot, script)); err != nil || string(v) != string(second) {
		t.Fatal("changed file was removed", err)
	}
	if err := db.QueryRow(`SELECT payload->>'packageFilesState' FROM liveops_deployment_doc WHERE family=$1 AND id=$2`, iacJobFamily, id).Scan(&status); err != nil || status != "review" {
		t.Fatal(status, err)
	}
}

func TestIACPackageAdditionalEnvironmentRequiresExactCommandScope(t *testing.T) {
	runtime := &CloudRuntime{saltCommands: map[saltCommandKey]saltCommandRegistration{
		{project: "env-b", app: "app-b"}: {Package: &saltPackageRegistration{Name: "test"}},
		{project: "env-c", app: "app-c"}: {},
	}}
	installed := &Provider{cloudRuntime: runtime}
	child := (*Provider)(nil).WithIACPackageScope(installed, "env-b", "app-b")
	if child == nil || child.iacPackageCloud("env-b", "app-b") != runtime || child.cloudRuntime != nil || child.iacPackageCloud("env-b", "app-c") != nil || child.iacPackageCloud("env-c", "app-b") != nil {
		t.Fatal("additional environment is not bound to its own package transport")
	}
	if (*Provider)(nil).WithIACPackageScope(installed, "env-c", "app-c") != nil {
		t.Fatal("a command without a package granted a package connection")
	}
}
