package platform

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"liveops/internal/legacyappmodel"
	"liveops/internal/legacycmdb"
	"liveops/internal/nodeprovision"
)

func TestModelBasementPlatformReceiptsAndAtomicAgentReportPostgres(t *testing.T) {
	s, handler := projectionServer(t, Options{})
	ctx := t.Context()
	var actor string
	if err := s.DB.QueryRowContext(ctx, "SELECT id FROM users WHERE username='admin'").Scan(&actor); err != nil {
		t.Fatal(err)
	}
	run := func(query string, args ...any) {
		t.Helper()
		if _, err := s.DB.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	type fixture struct{ id, name, address, role, digest string }
	router := fixture{"basement-router", "basement-router-host", "192.0.2.41", "router", strings.Repeat("a", 64)}
	master := fixture{"basement-master", "basement-master-host", "192.0.2.42", "master", strings.Repeat("b", 64)}
	agent := fixture{"basement-agent", "basement-agent-host", "192.0.2.43", "agent", strings.Repeat("c", 64)}
	online := fixture{"basement-online", "basement-online-host", "192.0.2.44", "agent", strings.Repeat("d", 64)}
	token := func(f fixture) string { return "basement-registered-fixture-" + f.id }
	post := func(f fixture, path string, input any, want int) []byte {
		t.Helper()
		raw, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw)).WithContext(ctx)
		req.Header.Set("X-Node-ID", f.id)
		req.Header.Set("Authorization", "Bearer "+token(f))
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s %s got HTTP %d, want %d: %s", f.role, path, w.Code, want, w.Body)
		}
		return w.Body.Bytes()
	}
	for _, f := range []fixture{router, master, agent, online} {
		run(`INSERT INTO nodes(id,project_id,name,environment,address,token_hash)
 VALUES($1,'main',$2,'staging',$3,$4)`, f.id, f.name, f.address, releaseHash([]byte(token(f))))
		post(f, nodeprovision.CandidatePath, nodeprovision.Candidate{Role: f.role, Version: "1.0", Digest: f.digest}, 200)
	}
	var parentID int
	if err := s.DB.QueryRowContext(ctx, `INSERT INTO ap_router_t(app_id,name,host_name,host_ip,host_arch_type,parent_id,tcp_port,http_port)
 VALUES('main','parent-router',$1,$2,'amd64',-1,8001,8002) RETURNING id`, router.name, router.address).Scan(&parentID); err != nil {
		t.Fatal(err)
	}
	run(`INSERT INTO ap_master_t(app_id,name,host_name,host_ip,host_arch_type,router_id,pub_port,rep_port)
 VALUES('main','master',$1,$2,'amd64',$3,9001,9002)`, master.name, master.address, parentID)

	backend := s.iacInstallMinionBackend().Basement
	order := func(role string) legacyappmodel.ModelBasementOrder {
		return legacyappmodel.ModelBasementOrder{Role: role, Project: "main", App: "main", Actor: actor,
			Action: legacyappmodel.DeployPrefix + "/deployApp", ModelJob: "fixture-model", ModelTask: "fixture-" + role, Deadline: time.Now().Add(time.Minute)}
	}
	in := func(f fixture, suffix string) legacyappmodel.ModelBasementTarget {
		return legacyappmodel.ModelBasementTarget{ID: legacyappmodel.ModelBasementTargetPrefix + f.id + suffix, Name: f.name, Address: f.address}
	}
	admit := func(o legacyappmodel.ModelBasementOrder, t0 legacyappmodel.ModelBasementTarget) (legacyappmodel.ModelBasementTarget, error) {
		t.Helper()
		tx, err := s.DB.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		target, err := backend.Admit(ctx, tx, o, t0)
		if err == nil {
			err = tx.Commit()
		}
		return target, err
	}
	observe := func(o legacyappmodel.ModelBasementOrder, target legacyappmodel.ModelBasementTarget, want string) {
		t.Helper()
		tx, err := s.DB.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		got, err := backend.Observe(ctx, tx, o, target)
		if err != nil || got != want {
			t.Fatalf("%s observation=%q want %q: %v", o.Role, got, want, err)
		}
	}
	wantRejection := func(err error) {
		t.Helper()
		var denied legacyappmodel.IACInstallRejection
		if !errors.As(err, &denied) {
			t.Fatalf("expected a bounded rejection, got %v", err)
		}
	}

	routerOrder := order("router")
	routerOrder.Config = legacyappmodel.ModelBasementConfig{ArchType: "amd64", RouterName: "parent-router",
		RouterMQPort: 8001, RouterHTTPPort: 8002, ListenParentProtocol: "http"}
	invalid := routerOrder
	invalid.Config.RouterHTTPPort++
	_, err := admit(invalid, in(router, "-wrong-port"))
	wantRejection(err)

	routerTarget, err := admit(routerOrder, in(router, ""))
	if err != nil || routerTarget.NodeID != router.id || routerTarget.InitiallyHealthy || routerTarget.Existing {
		t.Fatalf("router queue: %+v %v", routerTarget, err)
	}
	_, err = admit(routerOrder, in(router, "-occupied"))
	wantRejection(err)
	// This platform test fixtures an already-authorized native lease. The
	// product's authenticated handlers independently check the subsequent
	// boot, install result, health and actual parent event receipts.
	lease := strings.Repeat("a", 64)
	leaseTarget := func(target legacyappmodel.ModelBasementTarget) {
		run(`UPDATE relay_node_agent_installs SET status='leased',lease_hash=$2,claimed_at=clock_timestamp(),
 lease_until=clock_timestamp()+interval '1 minute' WHERE id=$1 AND status='queued'`, target.ID, releaseHash([]byte(lease)))
	}
	boot := func(f fixture, nonce string) {
		post(f, nodeprovision.ObservePath, nodeprovision.Boot{Role: f.role, Nonce: nonce, Digest: f.digest}, 200)
	}
	finish := func(f fixture, target legacyappmodel.ModelBasementTarget, nonce string) {
		post(f, nodeprovision.ResultPath+target.ID, nodeprovision.Result{Role: f.role, Lease: lease, Nonce: nonce, Digest: f.digest, Status: "succeeded"}, 200)
	}
	health := func(f fixture, nonce string) {
		post(f, nodeprovision.RoleHealthPath, nodeprovision.RoleEvent{ID: nonce, Role: f.role}, 200)
	}
	leaseTarget(routerTarget)
	routerNonce := strings.Repeat("1", 64)
	boot(router, routerNonce)
	finish(router, routerTarget, routerNonce)
	observe(routerOrder, routerTarget, "waiting_health")
	health(router, routerNonce)
	observe(routerOrder, routerTarget, "healthy")

	masterOrder := order("master")
	encrypt := false
	masterOrder.Config = legacyappmodel.ModelBasementConfig{MasterPubPort: 9001, MasterRepPort: 9002, MasterEnableEncrypt: &encrypt,
		RouterName: "parent-router", RouterLoginAddr: "192.0.2.41:8001", LoginParentProtocol: "http"}
	masterTarget, err := admit(masterOrder, in(master, ""))
	if err != nil {
		t.Fatal(err)
	}
	leaseTarget(masterTarget)
	masterNonce := strings.Repeat("2", 64)
	boot(master, masterNonce)
	var event nodeprovision.RoleEvent
	wire := post(master, nodeprovision.RoleEventRequestPath, nodeprovision.RoleEvent{ID: masterNonce, Role: master.role}, 200)
	if err := json.Unmarshal(wire, &event); err != nil || !nodeprovision.ValidDigest(event.ID) {
		t.Fatal("master did not get a bound parent event", err)
	}
	post(router, nodeprovision.RoleEventReceivePath, event, 200)
	finish(master, masterTarget, masterNonce)
	observe(masterOrder, masterTarget, "waiting_health")
	health(master, masterNonce)
	observe(masterOrder, masterTarget, "healthy")

	freshRouterBoot := strings.Repeat("3", 64)
	boot(router, freshRouterBoot)
	restarting, err := admit(routerOrder, in(router, "-restarting"))
	if err != nil || !restarting.Existing || restarting.InitiallyHealthy {
		t.Fatalf("restarting role must attach to old active role and wait: %+v %v", restarting, err)
	}
	observe(routerOrder, restarting, "waiting_health")
	observe(masterOrder, masterTarget, "waiting_health")
	health(router, freshRouterBoot)
	observe(routerOrder, restarting, "healthy")
	observe(masterOrder, masterTarget, "waiting_health")
	wire = post(master, nodeprovision.RoleEventRequestPath, nodeprovision.RoleEvent{ID: masterNonce, Role: master.role}, 200)
	if err := json.Unmarshal(wire, &event); err != nil {
		t.Fatal(err)
	}
	post(router, nodeprovision.RoleEventReceivePath, event, 200)
	health(master, masterNonce)
	observe(masterOrder, masterTarget, "healthy")

	agentOrder := order("agent")
	agentTarget, err := admit(agentOrder, in(agent, ""))
	if err != nil {
		t.Fatal(err)
	}
	post(agent, nodeprovision.CandidatePath, nodeprovision.Candidate{Version: "2.0", Digest: strings.Repeat("6", 64)}, 200)
	observe(agentOrder, agentTarget, "invalid_binding")
	post(agent, nodeprovision.CandidatePath, nodeprovision.Candidate{Version: "1.0", Digest: agent.digest}, 200)
	observe(agentOrder, agentTarget, "queued")
	run("UPDATE relay_node_agent_installs SET created_at=clock_timestamp()-interval '16 minutes' WHERE id=$1", agentTarget.ID)
	observe(agentOrder, agentTarget, "expired")
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := backend.Expire(ctx, tx, agentOrder, agentTarget); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	agentTarget, err = admit(agentOrder, in(agent, "-retry"))
	if err != nil {
		t.Fatal(err)
	}
	boot(online, strings.Repeat("5", 64))
	startingAgent, err := admit(agentOrder, in(online, "-starting"))
	if err != nil || startingAgent.InitiallyHealthy || !startingAgent.Existing {
		t.Fatalf("verified pre-enrolled Agent boot must wait for fresh health: %+v %v", startingAgent, err)
	}
	observe(agentOrder, startingAgent, "waiting_health")
	post(online, "/liveops/api/v1/agent/claim", nil, 200)
	observe(agentOrder, startingAgent, "healthy")
	existingAgent, err := admit(agentOrder, in(online, ""))
	if err != nil || !existingAgent.InitiallyHealthy || !existingAgent.Existing {
		t.Fatalf("live enrolled Agent did not skip install: %+v %v", existingAgent, err)
	}
	leaseTarget(agentTarget)
	agentNonce := strings.Repeat("4", 64)
	boot(agent, agentNonce)
	finish(agent, agentTarget, agentNonce)
	observe(agentOrder, agentTarget, "waiting_health")
	post(agent, "/liveops/api/v1/agent/claim", nil, 200)
	observe(agentOrder, agentTarget, "healthy")

	var rows int
	report := func(list []legacyappmodel.ModelBasementTarget) error {
		t.Helper()
		tx, err := s.DB.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		err = backend.Report(ctx, tx, agentOrder, list)
		if err == nil {
			err = tx.Commit()
		}
		return err
	}
	wantRejection(report([]legacyappmodel.ModelBasementTarget{agentTarget, agentTarget}))
	conflict := existingAgent
	conflict.AssetID = "foreign"
	wantRejection(report([]legacyappmodel.ModelBasementTarget{agentTarget, conflict}))
	if err := s.DB.QueryRowContext(ctx, "SELECT count(*) FROM legacy_cmdb_documents WHERE kind='cmdb_host_t'").Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("rejected cohort partly published assets: %d %v", rows, err)
	}
	// Check the CMDB savepoint itself: the first write must be rolled back
	// if a later host has an incompatible original asset binding.
	tx, err = s.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := legacycmdb.LockIACInstallCatalog(ctx, tx, agentOrder.App); err != nil {
		t.Fatal(err)
	}
	if err := legacycmdb.ReportBasementAgents(ctx, tx, agentOrder.App, actor, []legacycmdb.BasementAgent{
		{Name: agent.name, Address: agent.address}, {ID: "foreign", Name: online.name, Address: online.address},
	}); !legacycmdb.IsBusinessError(err) {
		t.Fatalf("CMDB conflict not returned: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.QueryRowContext(ctx, "SELECT count(*) FROM legacy_cmdb_documents WHERE kind='cmdb_host_t'").Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("CMDB savepoint left a partial first write: %d %v", rows, err)
	}
	if err := report([]legacyappmodel.ModelBasementTarget{agentTarget, existingAgent}); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.QueryRowContext(ctx, `SELECT count(*) FROM legacy_cmdb_documents WHERE kind='cmdb_host_t'
 AND payload->>'appid'='main' AND payload @> '{"status":true,"agent":true,"agent_status":"true"}'::jsonb`).Scan(&rows); err != nil || rows != 2 {
		t.Fatalf("missing verified Agent cohort: %d %v", rows, err)
	}
}
