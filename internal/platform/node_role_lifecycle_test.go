package platform

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"liveops/internal/legacyagent"
	"liveops/internal/nodeprovision"
	"liveops/internal/noderoleevidence"
)

type lifecycleFixtureNode struct {
	id, addr, secret, digest, nonce, role string
	directory                             int
}

type lifecycleDBFixture struct {
	t                         *testing.T
	server                    *Server
	handler                   http.Handler
	cookie                    *http.Cookie
	actor                     string
	root, leaf, master, agent lifecycleFixtureNode
}

func newLifecycleDBFixture(t *testing.T) *lifecycleDBFixture {
	t.Helper()
	s, h := projectionServer(t, Options{LegacyAppID: "installed-role-app"})
	f := &lifecycleDBFixture{t: t, server: s, handler: h, cookie: loginProjectionUser(t, h, "admin")}
	identity, err := s.sessionActor(f.browser())
	if err != nil {
		t.Fatal(err)
	}
	f.actor = identity.ID
	f.root = f.seed("router", "root-node", "192.0.2.81", 11, lifecycleFixtureNode{}, lifecycleFixtureNode{})
	f.leaf = f.seed("router", "leaf-node", "192.0.2.82", 12, f.root, lifecycleFixtureNode{})
	f.master = f.seed("master", "master-node", "192.0.2.83", 21, f.root, lifecycleFixtureNode{})
	f.agent = f.seed("agent", "agent-node", "192.0.2.84", 31, f.root, f.master)
	return f
}

func (f *lifecycleDBFixture) exec(query string, args ...any) {
	f.t.Helper()
	if _, err := f.server.DB.ExecContext(f.t.Context(), query, args...); err != nil {
		f.t.Fatal(err)
	}
}

func (f *lifecycleDBFixture) seed(role, id, addr string, directory int, router, master lifecycleFixtureNode) lifecycleFixtureNode {
	f.t.Helper()
	n := lifecycleFixtureNode{id: id, addr: addr, secret: "managed-role-fixture-" + id,
		digest: releaseHash([]byte(role)), nonce: releaseHash([]byte(id)), role: role, directory: directory}
	hash := releaseHash([]byte(n.secret))
	app := f.server.legacyAppID()
	f.exec(`INSERT INTO nodes(id,project_id,name,environment,address,token_hash,last_seen)
 VALUES($1,'main',$1,'staging',$2,$3,clock_timestamp())`, id, addr, hash)
	f.exec(`INSERT INTO relay_node_agent_candidates(node_id,project_id,token_hash,role,version,digest)
 VALUES ($1,'main',$2,$3,'installed-v1',$4),($1,'main',$2,$3,'candidate-v2',$5)`, id, hash, role, n.digest, strings.Repeat("b", 64))
	var encoded any
	if role == "agent" {
		f.exec(`INSERT INTO ap_agent_t(id,app_id,master_id,router_id,host_name,host_ip,state,version)
 VALUES($1,$2,$3,$4,$5,$6,0,'installed-v1')`, directory, app, strconv.Itoa(master.directory), strconv.Itoa(router.directory), id, addr)
	} else {
		cfg := nodeprovision.RoleConfig{Role: role, Application: app, Address: addr, Directory: directory, Parent: -1, Ports: []int{18081}}
		if router.id != "" {
			cfg.Parent, cfg.ParentAddress = router.directory, net.JoinHostPort(router.addr, "18081")
		}
		if role == "master" {
			cfg.Ports = []int{18082, 18083}
			f.exec(`INSERT INTO ap_master_t(id,app_id,router_id,host_name,host_ip,pub_port,rep_port,state,version)
 VALUES($1,$2,$3,$4,$5,18082,18083,0,'installed-v1')`, directory, app, cfg.Parent, id, addr)
		} else {
			f.exec(`INSERT INTO ap_router_t(id,app_id,parent_id,host_name,host_ip,tcp_port,state,version)
 VALUES($1,$2,$3,$4,$5,18081,0,'installed-v1')`, directory, app, cfg.Parent, id, addr)
		}
		config, err := json.Marshal(cfg)
		if err != nil {
			f.t.Fatal(err)
		}
		encoded = string(config)
	}
	f.exec(`INSERT INTO relay_node_agent_installs(id,node_id,project_id,actor,node_name,node_address,node_environment,node_token_hash,
 role,role_config,action,version,digest,observed_digest,status,claimed_at,finished_at)
 VALUES($1||'-install',$1,'main',$2,$1,$3,'staging',$4,$5,$6,'install','installed-v1',$7,$7,'succeeded',
 clock_timestamp()-interval '2 seconds',clock_timestamp()-interval '1 second')`, id, f.actor, addr, hash, role, encoded, n.digest)
	f.exec(`INSERT INTO relay_node_agent_boot_observations(node_id,project_id,token_hash,role,nonce_hash,digest,observed_at)
 VALUES($1,'main',$2,$3,$4,$5,clock_timestamp()-interval '1 second')`, id, hash, role, bootObservationKey(n.nonce), n.digest)
	if role != "agent" {
		f.exec(`INSERT INTO relay_node_role_active(project_id,node_id,role,app_id,directory_id,config,version,digest)
 VALUES('main',$1,$2,$3,$4,$5,'installed-v1',$6)`, id, role, app, directory, encoded, n.digest)
		if router.id != "" {
			f.exec(`INSERT INTO relay_node_role_events(id,project_id,child_node,child_role,child_nonce,parent_node,parent_directory,received_at)
 VALUES($1,'main',$2,$3,$4,$5,$6,clock_timestamp())`, releaseHash([]byte(id+"-event")), id, role, bootObservationKey(n.nonce), router.id, router.directory)
		}
	}
	return n
}

func (f *lifecycleDBFixture) browser() *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/role-request", nil).WithContext(f.t.Context())
	r.AddCookie(f.cookie)
	r.SetPathValue("project", "main")
	r.Header.Set("ops-appid", f.server.legacyAppID())
	r.Header.Set("userid", f.actor)
	r.Header.Set("Prefer", "respond-async")
	return r
}

func (f *lifecycleDBFixture) queueResult(n lifecycleFixtureNode, action, key string) (legacyagent.RoleActionResult, error) {
	r := f.browser()
	if key != "" {
		r.Header.Set("Idempotency-Key", key)
	}
	res, _, err := f.server.handleLegacyRoleLifecycle(r, n.role, action, n.directory)
	return res, err
}

func (f *lifecycleDBFixture) queue(n lifecycleFixtureNode, action, key string) string {
	f.t.Helper()
	res, err := f.queueResult(n, action, key)
	if err != nil || res.ID == "" || res.Status != "queued" {
		f.t.Fatalf("queue %s %s: %+v / %v", n.role, action, res, err)
	}
	return res.ID
}

func (f *lifecycleDBFixture) nodeCall(n lifecycleFixtureNode, path string, body any, headers map[string]string, status int, output any) {
	f.t.Helper()
	payload, err := json.Marshal(body)
	if err != nil {
		f.t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(payload)).WithContext(f.t.Context())
	r.Header.Set("X-Node-ID", n.id)
	r.Header.Set("Authorization", "Bearer "+n.secret)
	for key, value := range headers {
		r.Header.Set(key, value)
	}
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, r)
	if w.Code != status {
		f.t.Fatalf("%s [%s] status %d want %d, body %s", path, n.id, w.Code, status, w.Body)
	}
	if output != nil {
		if err := json.Unmarshal(w.Body.Bytes(), output); err != nil {
			f.t.Fatal(err)
		}
	}
}

func (f *lifecycleDBFixture) claim(n lifecycleFixtureNode, role, lease string, capability bool) *nodeprovision.Work {
	f.t.Helper()
	var output struct {
		Work *nodeprovision.Work `json:"work"`
	}
	headers := map[string]string{}
	if lease != "" {
		headers[nodeprovision.ClaimLeaseHeader] = lease
	}
	if capability {
		headers[nodeprovision.LifecycleHeader] = "1"
	}
	f.nodeCall(n, nodeprovision.ClaimPath+"?role="+role, nil, headers, http.StatusOK, &output)
	return output.Work
}

func (f *lifecycleDBFixture) poll(job, want string) {
	f.t.Helper()
	var result legacyagent.RoleActionResult
	identityRequest(f.t, f.handler, "GET", testNativeAPI+"/environments/main/role-lifecycle/"+job, nil, f.cookie, 200, &result)
	if result.ID != job || result.Status != want || result.Message == "" {
		f.t.Fatalf("poll role job: %+v want %s", result, want)
	}
}

func (f *lifecycleDBFixture) directory(n lifecycleFixtureNode, expectedState int) {
	f.t.Helper()
	var state int
	var version string
	err := f.server.DB.QueryRow("SELECT state,version FROM "+roleDirectoryTable(n.role)+" WHERE app_id=$1 AND id=$2", f.server.legacyAppID(), n.directory).Scan(&state, &version)
	if err != nil || state != expectedState || version != "installed-v1" {
		f.t.Fatalf("directory %s state=%d version=%q err=%v", n.id, state, version, err)
	}
}

func TestNodeRoleLifecycleReceiptFencesPostgres(t *testing.T) {
	f := newLifecycleDBFixture(t)
	n := f.leaf
	id := f.queue(n, "stop", "one-stop")
	if duplicate := f.queue(n, "stop", "one-stop"); duplicate != id {
		t.Fatalf("repeat reservation %s != %s", duplicate, id)
	}
	if duplicate := f.queue(n, "stop", ""); duplicate != id {
		t.Fatalf("repeat click %s != %s", duplicate, id)
	}
	_, err := f.queueResult(n, "start", "one-stop")
	var denied *releaseError
	if !errors.As(err, &denied) || denied.status != 409 {
		t.Fatalf("reused key: %v", err)
	}
	if _, _, err := f.server.queueLegacyRoleProvision(f.browser(), n.role, "upgrade", "candidate-v2", "", n.directory); err == nil {
		t.Fatal("upgrade overlapped pending stop")
	}
	lease := strings.Repeat("c", 64)
	if work := f.claim(n, n.role, lease, false); work != nil {
		t.Fatalf("old supervisor claimed %+v", work)
	}
	if work := f.claim(n, "master", lease, true); work != nil {
		t.Fatalf("wrong role claimed %+v", work)
	}
	work := f.claim(n, n.role, lease, true)
	if work == nil || work.ID != id || work.Version != "installed-v1" || work.Digest != n.digest || work.Config == nil {
		t.Fatalf("stop work: %+v", work)
	}
	if repeated := f.claim(n, n.role, lease, true); repeated == nil || repeated.ID != work.ID || repeated.Lease != lease {
		t.Fatalf("lost claim response not replayable: %+v", repeated)
	}
	f.poll(id, "leased")
	answer := nodeprovision.Result{Role: n.role, Lease: lease, Status: "succeeded", Nonce: f.root.nonce, Digest: n.digest}
	f.nodeCall(n, nodeprovision.ResultPath+id, answer, nil, 409, nil)
	answer.Nonce = n.nonce
	f.nodeCall(f.root, nodeprovision.ResultPath+id, answer, nil, 409, nil)
	answer.Role = "master"
	f.nodeCall(n, nodeprovision.ResultPath+id, answer, nil, 409, nil)
	answer.Role = n.role
	f.directory(n, 0)
	f.nodeCall(n, nodeprovision.ResultPath+id, answer, nil, 200, nil)
	f.nodeCall(n, nodeprovision.ResultPath+id, answer, nil, 200, nil)
	answer.Nonce = f.root.nonce
	f.nodeCall(n, nodeprovision.ResultPath+id, answer, nil, 409, nil)
	f.poll(id, "succeeded")
	f.directory(n, 1)
	var logged int
	if err := f.server.DB.QueryRow(`SELECT count(*) FROM ap_operate_log_t WHERE app_id=$1 AND target_id=$2 AND target_type=$3 AND created_by=$4
 AND operate_type='stop' AND operate_result='success' AND operate_log LIKE $5 AND host_name=$6 AND host_ip=$7 AND plugin_name='base_router'`,
		f.server.legacyAppID(), n.directory, n.role, f.actor, id+" %", n.id, n.addr).Scan(&logged); err != nil || logged != 1 {
		t.Fatalf("original audit rows=%d err=%v", logged, err)
	}
	if err := f.server.DB.QueryRow(`SELECT count(*) FROM (`+noderoleevidence.CurrentRouter+`) p WHERE p.project_id='main' AND p.node_id=$1`, n.id).Scan(&logged); err != nil || logged != 0 {
		t.Fatalf("stopped router health evidence=%d err=%v", logged, err)
	}
	f.nodeCall(n, nodeprovision.RoleHealthPath, nodeprovision.RoleEvent{ID: n.nonce, Role: n.role}, nil, 409, nil)

	start := f.queue(n, "start", "one-start")
	if work = f.claim(n, n.role, lease, true); work == nil || work.ID != start || work.Action != "start" {
		t.Fatalf("start work %+v", work)
	}
	answer.Nonce = n.nonce
	f.nodeCall(n, nodeprovision.ResultPath+start, answer, nil, 409, nil)
	answer.Nonce = releaseHash([]byte("new-leaf-boot"))
	f.nodeCall(n, nodeprovision.ObservePath, nodeprovision.Boot{Role: n.role, Nonce: answer.Nonce, Digest: n.digest}, nil, 200, nil)
	f.nodeCall(n, nodeprovision.ResultPath+start, answer, nil, 409, nil)
	var parentEvent nodeprovision.RoleEvent
	f.nodeCall(n, nodeprovision.RoleEventRequestPath, nodeprovision.RoleEvent{ID: answer.Nonce, Role: n.role}, nil, 200, &parentEvent)
	f.nodeCall(f.root, nodeprovision.RoleEventReceivePath, parentEvent, nil, 200, nil)
	f.nodeCall(n, nodeprovision.ResultPath+start, answer, nil, 200, nil)
	f.poll(start, "succeeded")
	f.directory(n, 0)

	f.exec("INSERT INTO projects(id,name) VALUES('isolated-role-env','Lifecycle test tenant')")
	f.exec("INSERT INTO memberships(project_id,user_id,role) VALUES('isolated-role-env',$1,'admin')", f.actor)
	identityRequest(t, f.handler, "GET", testNativeAPI+"/environments/isolated-role-env/role-lifecycle/"+start, nil, f.cookie, 404, nil)
}

func TestNodeRoleLifecycleRechecksPostgres(t *testing.T) {
	f := newLifecycleDBFixture(t)
	n := f.leaf
	lease := strings.Repeat("d", 64)
	f.exec("UPDATE ap_agent_t SET master_id='00021, 22' WHERE id=$1", f.agent.directory)
	for _, parent := range []lifecycleFixtureNode{f.root, f.master} {
		if _, err := f.queueResult(parent, "stop", ""); err == nil {
			t.Fatalf("parent with child %s was eligible", parent.id)
		}
	}
	f.exec("UPDATE ap_agent_t SET master_id='21' WHERE id=$1", f.agent.directory)
	f.exec("UPDATE relay_node_role_active SET observed_at=clock_timestamp()-interval '3 minutes' WHERE node_id=$1", f.master.id)
	if _, err := f.queueResult(f.agent, "stop", ""); err == nil {
		t.Fatal("Agent was eligible without ready Master")
	}

	queued := f.queue(n, "stop", "changed-directory")
	f.exec("UPDATE ap_router_t SET tcp_port=28081 WHERE id=$1", n.directory)
	if work := f.claim(n, n.role, lease, true); work != nil {
		t.Fatalf("stale directory work %+v", work)
	}
	f.poll(queued, "failed")
	f.directory(n, 0)
	f.exec("UPDATE ap_router_t SET tcp_port=18081 WHERE id=$1", n.directory)

	queued = f.queue(n, "stop", "expired-queue")
	f.exec("UPDATE relay_node_agent_installs SET created_at=clock_timestamp()-interval '16 minutes' WHERE id=$1", queued)
	f.poll(queued, "expired")
	f.directory(n, 0)

	queued = f.queue(n, "stop", "revoked-while-queued")
	f.exec("UPDATE memberships SET role='viewer' WHERE project_id='main' AND user_id=$1", f.actor)
	if work := f.claim(n, n.role, lease, true); work != nil {
		t.Fatalf("revoked work %+v", work)
	}
	f.exec("UPDATE memberships SET role='admin' WHERE project_id='main' AND user_id=$1", f.actor)
	f.poll(queued, "failed")

	id := f.queue(n, "stop", "new-child")
	if work := f.claim(n, n.role, lease, true); work == nil || work.ID != id {
		t.Fatalf("claim %+v", work)
	}
	f.exec(`INSERT INTO ap_router_t(app_id,parent_id,host_name,host_ip) VALUES ($1,$2,'late-child','192.0.2.85')`, f.server.legacyAppID(), n.directory)
	answer := nodeprovision.Result{Role: n.role, Lease: lease, Status: "succeeded", Nonce: n.nonce, Digest: n.digest}
	f.nodeCall(n, nodeprovision.ResultPath+id, answer, nil, 409, nil)
	f.poll(id, "unknown")
	f.directory(n, 0)
	f.exec("DELETE FROM ap_router_t WHERE host_name='late-child'")
	f.exec("UPDATE relay_node_agent_installs SET lease_until=clock_timestamp()-interval '1 second' WHERE id=$1", id)

	id = f.queue(n, "stop", "leased-expiry")
	if work := f.claim(n, n.role, lease, true); work == nil || work.ID != id {
		t.Fatalf("claim %+v", work)
	}
	f.exec("UPDATE relay_node_agent_installs SET lease_until=clock_timestamp()-interval '1 second' WHERE id=$1", id)
	f.nodeCall(n, nodeprovision.ResultPath+id, answer, nil, 409, nil)
	f.poll(id, "unknown")
	f.directory(n, 0)

	id = f.queue(n, "stop", "rebound-node")
	if work := f.claim(n, n.role, lease, true); work == nil || work.ID != id {
		t.Fatalf("claim %+v", work)
	}
	newToken := fmt.Sprintf("%s-renewed", n.secret)
	f.exec("UPDATE nodes SET token_hash=$2 WHERE id=$1", n.id, releaseHash([]byte(newToken)))
	f.nodeCall(n, nodeprovision.ResultPath+id, answer, nil, 401, nil)
	f.poll(id, "unknown")
	n.secret = newToken
	f.nodeCall(n, nodeprovision.ResultPath+id, answer, nil, 409, nil)
	f.directory(n, 0)
}

func TestNodeRoleLifecycleCoLocatedParentProofPostgres(t *testing.T) {
	f := newLifecycleDBFixture(t)
	master, router := f.master, f.root
	// The original master/save copies the parent Router's registered host.
	// Move the Master fixture to that same binding while preserving its role.
	f.exec("DELETE FROM ap_agent_t WHERE app_id=$1 AND id=$2", f.server.legacyAppID(), f.agent.directory)
	f.exec("UPDATE ap_master_t SET host_name=$2,host_ip=$3 WHERE id=$1", master.directory, router.id, router.addr)
	f.exec(`UPDATE relay_node_agent_installs SET node_id=$2,node_name=$2,node_address=$3,node_token_hash=$4,
 role_config=jsonb_set(role_config,'{address}',to_jsonb($3::text)) WHERE node_id=$1`, master.id, router.id, router.addr, releaseHash([]byte(router.secret)))
	f.exec(`UPDATE relay_node_role_active SET node_id=$2,config=jsonb_set(config,'{address}',to_jsonb($3::text))
 WHERE node_id=$1`, master.id, router.id, router.addr)
	f.exec(`UPDATE relay_node_agent_boot_observations SET node_id=$2,token_hash=$3 WHERE node_id=$1`, master.id, router.id, releaseHash([]byte(router.secret)))
	f.exec("UPDATE relay_node_role_events SET child_node=$2 WHERE child_node=$1", master.id, router.id)
	master.id, master.addr, master.secret = router.id, router.addr, router.secret

	lease := strings.Repeat("e", 64)
	id := f.queue(master, "stop", "master-stop")
	work := f.claim(master, master.role, lease, true)
	if work == nil || work.ID != id || work.Config.Parent != router.directory {
		t.Fatalf("co-located Master stop: %+v", work)
	}
	answer := nodeprovision.Result{Role: master.role, Lease: lease, Status: "succeeded", Nonce: master.nonce, Digest: master.digest}
	f.nodeCall(master, nodeprovision.ResultPath+id, answer, nil, 200, nil)
	f.directory(master, 1)
	f.directory(router, 0)

	id = f.queue(master, "start", "master-start")
	if work = f.claim(master, master.role, lease, true); work == nil || work.ID != id {
		t.Fatalf("co-located Master start: %+v", work)
	}
	answer.Nonce = releaseHash([]byte("co-located-master-new-boot"))
	f.nodeCall(master, nodeprovision.ObservePath, nodeprovision.Boot{Role: master.role, Nonce: answer.Nonce, Digest: master.digest}, nil, 200, nil)
	var event nodeprovision.RoleEvent
	f.nodeCall(master, nodeprovision.RoleEventRequestPath, nodeprovision.RoleEvent{ID: answer.Nonce, Role: master.role}, nil, 200, &event)
	f.nodeCall(router, nodeprovision.RoleEventReceivePath, event, nil, 409, nil)
	f.nodeCall(router, nodeprovision.RoleEventReceivePath, event, map[string]string{nodeprovision.ParentBootHeader: answer.Nonce}, 409, nil)
	f.nodeCall(router, nodeprovision.RoleEventReceivePath, event, map[string]string{nodeprovision.ParentBootHeader: router.nonce}, 200, nil)
	f.nodeCall(master, nodeprovision.ResultPath+id, answer, nil, 200, nil)
	f.directory(master, 0)
	f.directory(router, 0)
}

func TestNodeRoleLifecycleV87EvidencePostgres(t *testing.T) {
	db := environmentTestDB(t)
	ctx := t.Context()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `CREATE TABLE relay_schema_versions(version integer PRIMARY KEY,name text NOT NULL,
 checksum text NOT NULL,applied_at timestamptz NOT NULL DEFAULT now())`); err != nil {
		t.Fatal(err)
	}
	for _, m := range schemaMigrations() {
		if m.version > 87 {
			break
		}
		if _, err := tx.ExecContext(ctx, m.ddl); err != nil {
			t.Fatalf("v87 snapshot at %d: %v", m.version, err)
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO relay_schema_versions(version,name,checksum) VALUES($1,$2,$3)", m.version, m.name, tokenDigest(m.ddl)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	password, err := hashAccountPassword(testEnvironmentPassword)
	if err != nil {
		t.Fatal(err)
	}
	options := Options{LegacyAppID: "v87-installed-app"}
	f := &lifecycleDBFixture{t: t, server: &Server{DB: db, options: options}, actor: "v87-owner"}
	f.exec("INSERT INTO projects(id,name) VALUES('main','V87 installed environment')")
	f.exec("INSERT INTO users(id,username,name,password_hash,is_admin) VALUES($1,'v87admin','Test administrator',$2,true)", f.actor, password)
	f.exec("INSERT INTO memberships(project_id,user_id,role) VALUES('main',$1,'admin')", f.actor)
	root := f.seed("router", "v87-root", "192.0.2.91", 41, lifecycleFixtureNode{}, lifecycleFixtureNode{})
	f.server, err = New(ctx, db, options)
	if err != nil {
		t.Fatal(err)
	}
	f.handler = f.server.Handler(nil)
	f.cookie = loginProjectionUser(t, f.handler, "v87admin")
	id := f.queue(root, "stop", "v87-stop")
	work := f.claim(root, root.role, strings.Repeat("a", 64), true)
	if work == nil || work.ID != id || work.Version != "installed-v1" {
		t.Fatalf("v87 installed role was not available after migration: %+v", work)
	}
	f.nodeCall(root, nodeprovision.ResultPath+id, nodeprovision.Result{Role: root.role, Lease: work.Lease,
		Status: "succeeded", Nonce: root.nonce, Digest: root.digest}, nil, 200, nil)
	f.directory(root, 1)
	if _, err := f.queueResult(root, "start", "v87-root-start"); err == nil || !strings.Contains(err.Error(), "根路由") {
		t.Fatalf("root start: %v", err)
	}
}

func TestNodeRoleLifecycleLegacyFallbackPostgres(t *testing.T) {
	f := newLifecycleDBFixture(t)
	const siteDirectory = 60
	f.exec("INSERT INTO ap_router_t(id,app_id,host_name,host_ip,state) VALUES($1,$2,'site-target','192.0.2.95',0)", siteDirectory, f.server.legacyAppID())
	_, matched, err := f.server.handleLegacyRoleLifecycle(f.browser(), "router", "stop", siteDirectory)
	if matched || err != nil {
		t.Fatalf("external-only site directory: matched=%t err=%v", matched, err)
	}
	f.exec(`INSERT INTO nodes(id,project_id,name,address,environment,token_hash,disabled_at)
 VALUES('disabled-site-target','main','different-name','192.0.2.95','staging','fixture-hash',now())`)
	_, matched, err = f.server.handleLegacyRoleLifecycle(f.browser(), "router", "stop", siteDirectory)
	if !matched || err == nil {
		t.Fatalf("disabled local identity downgraded: matched=%t err=%v", matched, err)
	}
	f.exec("DELETE FROM relay_node_role_active WHERE node_id=$1", f.leaf.id)
	f.exec("UPDATE nodes SET name='registered-moved',address='192.0.2.96' WHERE id=$1", f.leaf.id)
	f.exec("UPDATE ap_router_t SET host_name='directory-moved',host_ip='192.0.2.97' WHERE id=$1", f.leaf.directory)
	_, matched, err = f.server.handleLegacyRoleLifecycle(f.browser(), "router", "stop", f.leaf.directory)
	if !matched || err == nil {
		t.Fatalf("previously managed directory downgraded: matched=%t err=%v", matched, err)
	}
}
