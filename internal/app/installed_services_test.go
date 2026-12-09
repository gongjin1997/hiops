package app

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"hiops/internal/agentproto"
	"hiops/internal/store"
)

const testInstalledServices = testNativeAPI + "/environments/main/host-services"

func TestInstalledServiceOperationsPostgres(t *testing.T) {
	s, h := projectionServer(t, Options{})
	admin := loginProjectionUser(t, h, "admin")
	grantProjectionUser(t, h, admin, "main", "service-viewer", "viewer")
	viewer := loginProjectionUser(t, h, "service-viewer")
	grantProjectionUser(t, h, admin, "main", "service-operator", "operator")
	operator := loginProjectionUser(t, h, "service-operator")
	delegated := grantProjectionUser(t, h, admin, "main", "service-admin", "admin")
	delegate := loginProjectionUser(t, h, delegated.Username)
	foreign := createProjectionEnvironment(t, h, admin, "主机服务隔离环境")

	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := s.DB.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	const host = "managed-install-node"
	const spare = "spare-install-node"
	const token = "test-installed-service-node-credential"
	for _, node := range []string{host, spare} {
		exec(`INSERT INTO nodes(id,project_id,name,environment,address,token_hash)
 VALUES($1,'main',$1,'staging','192.0.2.20',$2)`, node, releaseHash([]byte(token)))
	}
	exec(`INSERT INTO ` + store.LegacyTablePrefix + `config_file(id,appid,project_id,group_name,environment,file_name,file_kind,current_version) VALUES('svc-config','main','main','staging','staging','config','release',1);
 INSERT INTO ` + store.LegacyTablePrefix + `config_revision(file_id,revision,version_id,contents,content_encoding)
 VALUES('svc-config',1,'svc-config-v1',convert_to('node.name: managed','UTF8'),'utf8')`)
	manifest := []byte(`{"kind":"elasticsearch","version":"8.19.25","sha512":"` + strings.Repeat("a", 128) + `"}`)
	for _, artifact := range []struct {
		ID, Version string
		Body        []byte
	}{
		{"search-v1", "8.19.25", manifest},
		{"search-v2", "8.19.26", []byte(strings.ReplaceAll(string(manifest), "8.19.25", "8.19.26"))},
		{"elf-fixture", "1.1", []byte("\x7fELF test release fixture")},
	} {
		exec(`INSERT INTO software_artifacts(id,project_id,app_id,artifact_type,name,version,filename,digest,size_bytes,storage_kind,storage_location,source,body) VALUES ($1,'main','main','release',$1,$2,'package',$3,octet_length($4::bytea),'inline','inline://'||$1,'Release',$4::bytea)`,
			artifact.ID, artifact.Version, releaseHash(artifact.Body), artifact.Body)
	}
	release := func(node, app, artifact, format string) releaseRecord {
		t.Helper()
		var out releaseRecord
		in := releaseInput{PackageFormat: format, Name: artifact, Application: app, Environment: "staging",
			ArtifactID: artifact, ConfigVersionID: "svc-config-v1", NodeIDs: []string{node}}
		identityRequest(t, h, "POST", testNativeAPI+"/environments/main/releases", in, admin, 201, &out)
		return out
	}
	installClaim := func(node string) *releaseWork {
		t.Helper()
		req := httptest.NewRequest("POST", testNativeAPI+"/agent/claim", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("X-Node-ID", node)
		req.Header.Set("X-HiOPS-Software-Install", "1")
		resp := httptest.NewRecorder()
		h.ServeHTTP(resp, req)
		expectEnrollmentCode(t, resp, 200)
		var out struct{ Work *releaseWork }
		if err := json.Unmarshal(resp.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out.Work
	}
	installFinish := func(node string, job releaseRecord, work *releaseWork) {
		t.Helper()
		if work == nil || work.ReleaseID != job.ID || work.TaskID != job.Nodes[0].ID {
			t.Fatalf("unexpected install lease for release %s: %+v", job.ID, work)
		}
		report := releaseTaskReport{LeaseToken: work.LeaseToken, Status: "succeeded", Progress: 100, Message: "已确认安装"}
		expectEnrollmentCode(t, enrollmentAgentCall(t, h, testNativeAPI+"/agent/tasks/"+work.TaskID+"/report", node, token, report), 200)
	}
	list := func(path string, cookie *http.Cookie, want int) []installedService {
		t.Helper()
		var out catalogItems[installedService]
		identityRequest(t, h, "GET", path, nil, cookie, want, &out)
		return out.Items
	}
	servicePath := testInstalledServices + "/" + host + "/operations"
	history := func() []installedServiceOperation {
		t.Helper()
		var out catalogItems[installedServiceOperation]
		identityRequest(t, h, "GET", servicePath+"?application=search", nil, viewer, 200, &out)
		return out.Items
	}
	request := func(path, key string, input installedServiceInput, cookie *http.Cookie) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(input)
		req := httptest.NewRequest("POST", path, bytes.NewReader(raw))
		if cookie != nil {
			req.AddCookie(cookie)
		}
		req.Header.Set("Idempotency-Key", key)
		resp := httptest.NewRecorder()
		h.ServeHTTP(resp, req)
		return resp
	}
	operationID := func(resp *httptest.ResponseRecorder) string {
		t.Helper()
		var out struct{ ID string }
		expectEnrollmentCode(t, resp, 202)
		if err := json.Unmarshal(resp.Body.Bytes(), &out); err != nil || out.ID == "" {
			t.Fatalf("missing operation ID: %s (%v)", resp.Body, err)
		}
		return out.ID
	}
	claim := func(node, path string) *agentproto.LifecycleWork {
		t.Helper()
		resp := enrollmentAgentCall(t, h, path, node, token, nil)
		expectEnrollmentCode(t, resp, 200)
		var out struct{ Work *agentproto.LifecycleWork }
		if err := json.Unmarshal(resp.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out.Work
	}
	report := func(node string, work *agentproto.LifecycleWork, receipt agentproto.LifecycleResult, want int) {
		t.Helper()
		receipt.Lease = work.Lease
		expectEnrollmentCode(t, enrollmentAgentCall(t, h, agentproto.LifecycleResultPath+work.ID, node, token, receipt), want)
	}
	assertLatest := func(id, status, state, health, reason string) {
		t.Helper()
		items := history()
		if len(items) == 0 {
			t.Fatal("operation history returned no items")
		}
		item := items[0]
		if item.ID != id || item.Status != status || item.State != state || item.Health != health || item.Reason != reason ||
			item.CreatedAt.IsZero() || (item.FinishedAt == nil) != (status == "queued" || status == "leased") {
			t.Fatalf("unexpected latest operation: %+v", item)
		}
	}

	v1 := release(host, "search", "search-v1", "elasticsearch-tar")
	if got := list(testInstalledServices, viewer, 200); len(got) != 0 {
		t.Fatalf("queued release appeared as installed: %+v", got)
	}
	input := installedServiceInput{Application: "search", ReleaseID: v1.ID, TaskID: v1.Nodes[0].ID, Action: "status"}
	expectEnrollmentCode(t, request(servicePath, "unconfirmed", input, admin), 409)
	installFinish(host, v1, installClaim(host))
	ordinary := release(spare, "ordinary", "elf-fixture", "")
	installFinish(spare, ordinary, installClaim(spare))
	expectEnrollmentCode(t, request(testInstalledServices+"/"+spare+"/operations", "ordinary", installedServiceInput{
		Application: "ordinary", ReleaseID: ordinary.ID, TaskID: ordinary.Nodes[0].ID, Action: "status",
	}, admin), 409)
	elf := release(spare, "elf", "elf-fixture", "executable")
	installFinish(spare, elf, installClaim(spare))
	got := list(testInstalledServices, viewer, 200)
	if len(got) != 2 || got[0] != (installedService{NodeID: host, NodeName: host, Application: "search", Environment: "staging",
		ReleaseID: v1.ID, TaskID: v1.Nodes[0].ID, PackageFormat: "elasticsearch-tar", Version: "8.19.25"}) ||
		got[1].TaskID != elf.Nodes[0].ID || got[1].PackageFormat != "executable" {
		t.Fatalf("unexpected installed software list: %+v", got)
	}
	identityRequest(t, h, "GET", testInstalledServices, nil, nil, 401, nil)
	identityRequest(t, h, "GET", servicePath, nil, viewer, 400, nil)
	identityRequest(t, h, "GET", servicePath+"?application=search", nil, nil, 401, nil)
	foreignPath := testNativeAPI + "/environments/" + foreign + "/host-services"
	if got := list(foreignPath, admin, 200); len(got) != 0 {
		t.Fatalf("foreign installation leak: %+v", got)
	}
	identityRequest(t, h, "GET", foreignPath+"/"+host+"/operations?application=search", nil, admin, 404, nil)
	expectEnrollmentCode(t, request(foreignPath+"/"+host+"/operations", "foreign", input, admin), 404)
	expectEnrollmentCode(t, request(servicePath, "unauthorized", input, nil), 401)
	expectEnrollmentCode(t, request(servicePath, "viewer", input, viewer), 403)
	expectEnrollmentCode(t, request(servicePath, "operator", input, operator), 403)
	expectEnrollmentCode(t, request(servicePath, "", input, admin), 400)

	queued := make(chan *httptest.ResponseRecorder, 2)
	for range 2 {
		go func() { queued <- request(servicePath, "status-first", input, admin) }()
	}
	id := operationID(<-queued)
	if retry := operationID(<-queued); retry != id {
		t.Fatalf("idempotent retry produced %q instead of %q", retry, id)
	}
	assertLatest(id, "queued", "", "", "")
	changed := input
	changed.Action = "stop"
	expectEnrollmentCode(t, request(servicePath, "status-first", changed, admin), 409)
	expectEnrollmentCode(t, request(servicePath, "competing", changed, admin), 409)
	identityRequest(t, h, "POST", testNativeAPI+"/environments/main/node-lifecycle",
		map[string]string{"nodeId": host, "action": "status"}, admin, 409, nil)
	identityRequest(t, h, "GET", testNativeAPI+"/environments/main/node-lifecycle/"+id, nil, admin, 404, nil)
	if claim(host, agentproto.LifecycleClaimPath) != nil || claim(spare, agentproto.InstalledServicesClaimPath) != nil {
		t.Fatal("old agent or another node claimed the installed service operation")
	}
	work := claim(host, agentproto.InstalledServicesClaimPath)
	if work == nil || work.ID != id || work.Installed == nil || work.Installed.TaskID != input.TaskID ||
		work.Installed.ReleaseID != input.ReleaseID || work.Installed.PackageFormat != "elasticsearch-tar" ||
		work.Installed.ArtifactSHA256 != releaseHash(manifest) || work.Installed.ConfigSHA256 != releaseHash([]byte("node.name: managed")) {
		t.Fatalf("incomplete installation binding: %+v", work)
	}
	assertLatest(id, "leased", "", "", "")
	var leaseRoom bool
	if err := s.DB.QueryRow(`SELECT lease_until>clock_timestamp()+interval '90 seconds' FROM relay_node_lifecycle WHERE id=$1`, id).Scan(&leaseRoom); err != nil || !leaseRoom {
		t.Fatalf("service lease insufficient for two 30-second operations: %t (%v)", leaseRoom, err)
	}
	receipt := agentproto.LifecycleResult{Success: true, State: "active", Health: "unhealthy", Reason: "health-check-failed"}
	report(spare, work, receipt, 409)
	report(host, work, agentproto.LifecycleResult{Success: true, State: "inactive", Health: "healthy"}, 400)
	report(host, work, receipt, 200)
	report(host, work, receipt, 200)
	report(host, work, agentproto.LifecycleResult{Success: true, State: "active", Health: "healthy"}, 409)
	assertLatest(id, "succeeded", "active", "unhealthy", "health-check-failed")

	transition := operationID(request(servicePath, "transition", input, admin))
	work = claim(host, agentproto.InstalledServicesClaimPath)
	if work == nil || work.ID != transition {
		t.Fatalf("transitional status action was not leased: %+v", work)
	}
	report(host, work, agentproto.LifecycleResult{Success: true, State: "activating", Health: "unknown"}, 200)
	assertLatest(transition, "succeeded", "activating", "unknown", "")

	input.Action = "restart"
	stale := operationID(request(servicePath, "superseded", input, admin))
	v2 := release(host, "search", "search-v2", "elasticsearch-tar")
	install := installClaim(host)
	if install == nil || claim(host, agentproto.InstalledServicesClaimPath) != nil {
		t.Fatal("install and typed service action obtained concurrent leases")
	}
	installFinish(host, v2, install)
	if claim(host, agentproto.InstalledServicesClaimPath) != nil {
		t.Fatal("typed operation claimed against a superseded installation")
	}
	assertLatest(stale, "failed", "", "unknown", "installation-changed")
	if replay := operationID(request(servicePath, "superseded", input, admin)); replay != stale {
		t.Fatalf("retry of a superseded operation returned %q, want %q", replay, stale)
	}
	expectEnrollmentCode(t, request(servicePath, "new-request-old-version", input, admin), 409)

	input.ReleaseID, input.TaskID = v2.ID, v2.Nodes[0].ID
	lost := operationID(request(servicePath, "lost-receipt", input, admin))
	current := claim(host, agentproto.InstalledServicesClaimPath)
	if current == nil || current.ID != lost {
		t.Fatalf("current version was not claimed: %+v", current)
	}
	v3 := release(host, "search", "search-v1", "elasticsearch-tar")
	if installClaim(host) != nil {
		t.Fatal("release was leased during a service operation")
	}
	exec("UPDATE relay_node_lifecycle SET lease_until=clock_timestamp()-interval '1 second' WHERE id=$1", lost)
	assertLatest(lost, "unknown", "", "unknown", "action-unconfirmed")
	report(host, current, agentproto.LifecycleResult{Success: true, State: "active", Health: "healthy"}, 409)
	installFinish(host, v3, installClaim(host))
	if claim(host, agentproto.InstalledServicesClaimPath) != nil {
		t.Fatal("lease expiry reoffered a potentially executed operation")
	}
	assertLatest(lost, "unknown", "", "unknown", "action-unconfirmed")

	input.ReleaseID, input.TaskID, input.Action = v3.ID, v3.Nodes[0].ID, "start"
	drift := operationID(request(servicePath, "drift-after-claim", input, admin))
	current = claim(host, agentproto.InstalledServicesClaimPath)
	if current == nil || current.ID != drift {
		t.Fatalf("service action for the drift test was not leased: %+v", current)
	}
	// Model a head change outside the normal release queue, which honors the service lease.
	setHead := func(task string) {
		t.Helper()
		exec(`UPDATE relay_release_installations i SET release_id=t.release_id,task_id=t.id,queue_seq=t.queue_seq
 FROM relay_release_tasks t WHERE i.node_id=$1 AND i.application='search' AND t.id=$2`, host, task)
	}
	setHead(v2.Nodes[0].ID)
	report(host, current, agentproto.LifecycleResult{Success: true, State: "active", Health: "healthy"}, 409)
	assertLatest(drift, "leased", "", "", "")
	exec("UPDATE relay_node_lifecycle SET lease_until=clock_timestamp()-interval '1 second' WHERE id=$1", drift)
	setHead(v3.Nodes[0].ID)
	assertLatest(drift, "unknown", "", "unknown", "action-unconfirmed")

	input.Action = "stop"
	memberPath := testSystemEnvironments + "/main/members/" + delegated.ID
	revoke := func(role string) {
		t.Helper()
		identityRequest(t, h, "PUT", memberPath, map[string]string{"role": role}, admin, 200, nil)
	}
	revokedBeforeClaim := operationID(request(servicePath, "revoked-queued", input, delegate))
	revoke("viewer")
	revoke("admin")
	if claim(host, agentproto.InstalledServicesClaimPath) != nil {
		t.Fatal("re-granted account revived a queued operation after revocation")
	}
	assertLatest(revokedBeforeClaim, "failed", "", "unknown", "")
	revokedAfterClaim := operationID(request(servicePath, "revoked-leased", input, delegate))
	current = claim(host, agentproto.InstalledServicesClaimPath)
	if current == nil || current.ID != revokedAfterClaim {
		t.Fatalf("authorized stop operation was not leased: %+v", current)
	}
	revoke("viewer")
	report(host, current, agentproto.LifecycleResult{Success: true, State: "inactive", Health: "not-running"}, 409)
	expectEnrollmentCode(t, request(servicePath, "while-may-still-be-running", input, admin), 409)
	exec("UPDATE relay_node_lifecycle SET lease_until=clock_timestamp()-interval '1 second' WHERE id=$1", revokedAfterClaim)
	assertLatest(revokedAfterClaim, "unknown", "", "unknown", "action-unconfirmed")

	last := operationID(request(servicePath, "valid-stop", input, admin))
	current = claim(host, agentproto.InstalledServicesClaimPath)
	if current == nil || current.ID != last {
		t.Fatalf("subsequent stop operation was not leased: %+v", current)
	}
	report(host, current, agentproto.LifecycleResult{Success: true, State: "inactive", Health: "not-running"}, 200)
	assertLatest(last, "succeeded", "inactive", "not-running", "")
	items := history()
	if len(items) != 8 || items[0].TaskID != v3.Nodes[0].ID || items[4].ReleaseID != v2.ID || items[7].ID != id {
		t.Fatalf("history lost an operation or its installation version: %+v", items)
	}
}
