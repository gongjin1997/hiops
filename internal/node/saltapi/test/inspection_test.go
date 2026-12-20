package saltapi_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"hiops/internal/app"
	"hiops/internal/httpx"
	"hiops/internal/keyring"
	"hiops/internal/node/salt"
	"hiops/internal/node/saltapi"
	"hiops/internal/testkit"
)

type obj = map[string]any
type response struct {
	Items []struct {
		AssetID, Channel, MinionID, NodeID, Binding, BlockedReason, Status, FileStatus, Reason string
		MasterID                                                                               int
	}
	Total, NodeTotal, MasterTotal, OnlineTotal, TotalNodes, OnlineNodes, SaltMasters, SaltBindings, ManagedFiles int
	NodeFindings                                                                                                 []struct{ NodeID string }
	MasterFindings                                                                                               []struct{ ID int }
	NextCursor                                                                                                   string
	Error                                                                                                        httpx.ErrorBody
}
type inspectionFixture struct {
	t       *testing.T
	db, env *sql.DB
	h       http.Handler
	cookie  *http.Cookie
	mock    *masterStub
}

func (f *inspectionFixture) exec(db *sql.DB, q string, args ...any) {
	f.t.Helper()
	if _, err := db.ExecContext(f.t.Context(), q, args...); err != nil {
		f.t.Fatal(err)
	}
}
func (f *inspectionFixture) call(label string, input any, want int) response {
	f.t.Helper()
	body, _ := json.Marshal(input)
	if input == nil {
		body = nil
	}
	req := httptest.NewRequest("POST", "/api/v1/environments/main/salt/inspect", bytes.NewReader(body))
	req.AddCookie(f.cookie)
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, req)
	raw := w.Body.Bytes()
	if w.Code != want || bytes.Contains(raw, []byte("PRIVATE_SENTINEL")) || bytes.Contains(raw, []byte("registration-user")) {
		f.t.Fatalf("%s want %d got %d or raw data leaked", label, want, w.Code)
	}
	var result response
	if json.Unmarshal(raw, &result) != nil {
		f.t.Fatal("response")
	}
	if want >= 400 && (result.Error.Code != httpx.DefaultErrorCode(want) || result.Items != nil) {
		f.t.Fatalf("%s error %s", label, result.Error.Code)
	}
	if want == 500 && (w.Header().Get(httpx.RequestIDHeader) == "" || result.Error.Details["requestId"] != w.Header().Get(httpx.RequestIDHeader)) {
		f.t.Fatal("request ID")
	}
	return result
}
func newInspection(t *testing.T) *inspectionFixture {
	dsn := os.Getenv("HIOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set HIOPS_TEST_DATABASE_URL")
	}
	db := testkit.FreshDB(t, dsn)
	opts := app.Options{EnvironmentDSN: dsn, AdminPassword: "Isolated-Lab-Inspect-27"}
	s, err := app.New(t.Context(), db, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	w := httptest.NewRecorder()
	s.Handler(nil).ServeHTTP(w, httptest.NewRequest("POST", httpx.LegacyPrefix+"/api/v1/login", strings.NewReader(`{"username":"admin","password":"Isolated-Lab-Inspect-27"}`)))
	if w.Code != 200 {
		t.Fatal("login")
	}
	env, err := s.OpenEnvironment(t.Context(), "main")
	if err != nil {
		t.Fatal(err)
	}
	if env.LegacyAppID() != "main" {
		t.Fatal("app")
	}
	mux := http.NewServeMux()
	f := &inspectionFixture{t: t, db: db, env: env.DB, h: mux, cookie: w.Result().Cookies()[0], mock: &masterStub{t: t}}
	iam := s.IAMService()
	saltapi.NewService(saltapi.Options{
		ControlDB: db, CredentialKey: strings.Repeat("c", 64), Routes: httpx.NewRouteRegistry("", iam.AuthorizeMiddleware), ProjectAuth: iam.Project,
		OpenEnvDB: func(ctx context.Context, id string) (*sql.DB, string, error) {
			srv, err := s.OpenEnvironment(ctx, id)
			if err != nil {
				return nil, "", err
			}
			return srv.DB, srv.LegacyAppID(), nil
		},
		InspectionBackend: func(env, key string) *salt.SaltBackend {
			return salt.NewSaltBackend(env, key, salt.WithHTTPClient(&http.Client{Transport: f.mock}))
		},
	}).RegisterRoutes(mux)
	return f
}

const ruleID = "00000000-0000-4000-8000-000000000001"

func (f *inspectionFixture) seed() {
	f.exec(f.db, `INSERT INTO node_agents(id,project_id,name,environment,address,token_hash,last_seen,host_asset_id)
 SELECT 'node-'||k,'main','lab-'||k,'staging','192.0.2.'||i,'hash-'||k,now(), 'asset-'||k FROM generate_series(1,201) i, lateral (SELECT lpad(i::text,3,'0') k) d`)
	f.exec(f.env, `INSERT INTO cmdb_instances(kind,id,payload) SELECT 'cmdb_host_t','asset-'||k,jsonb_build_object(
 'id','asset-'||k,'appid','main','host_name','lab-'||k,'host_innerip','192.0.2.'||i,'pip','101','go_node_id','node-'||k)
 FROM generate_series(1,201) i,lateral(SELECT lpad(i::text,3,'0') k)d`)
	f.exec(f.env, `INSERT INTO cmdb_instances(kind,id,payload) VALUES ('cmdb_host_t','retired','{"id":"retired","appid":"main","lifecycle_status":"retired"}'),('cmdb_host_t','other','{"id":"other","appid":"other"}')`)
	sealed, err := keyring.SealCredential(strings.Repeat("c", 64), "salt-master/main/192.0.2.101", "PRIVATE_SENTINEL")
	if err != nil {
		f.t.Fatal("seal")
	}
	f.exec(f.env, `INSERT INTO node_salt_masters(id,endpoint,address,username,secret,properties,creator,updater) OVERRIDING SYSTEM VALUE
 SELECT i,'https://master-'||i||'.invalid',('192.0.2.'||i)::inet,'registration-user',$1,'{"source":"api_v1"}','initial-admin','initial-admin' FROM generate_series(1,101)i`, sealed)
	f.exec(f.env, `INSERT INTO node_salt_minion_bindings(app_id,asset_id,host_name,host_ip,master_id,minion_id,actor)
 SELECT 'main',id,payload->>'host_name',payload->>'host_innerip',101,'minion-'||right(id,3),'initial-admin' FROM cmdb_instances WHERE kind='cmdb_host_t' AND id IN ('asset-001','asset-002')`)
	f.exec(f.env, `INSERT INTO node_salt_file_rules(app_id,asset_id,source,destination,sha256,grant_id,master_revision,rule_version,actor)
 SELECT app_id,asset_id,'salt://file/lab.cfg','/opt/hiops/files/lab.cfg',repeat('1',64),grant_id,1,$1,'initial-admin' FROM node_salt_minion_bindings WHERE asset_id='asset-001'`, ruleID)
}

func selections(p response, n int) []obj {
	out := make([]obj, n)
	for j, h := range p.Items[:n] {
		out[j] = obj{"assetId": h.AssetID, "binding": h.Binding}
	}
	return out
}

func TestInspectionPagesPostgres(t *testing.T) {
	f := newInspection(t)
	if r := f.call("empty", nil, 200); r.NodeTotal != 0 || r.MasterTotal != 0 || r.NextCursor != "" || r.NodeFindings == nil || r.MasterFindings == nil {
		t.Fatal("empty")
	}
	if r := f.call("emptyHosts", obj{"mode": "candidates"}, 200); r.Total != 0 || r.Items == nil {
		t.Fatal("empty candidates")
	}
	f.seed()
	p := f.call("first", obj{}, 200)
	if p.NodeTotal != 201 || p.MasterTotal != 101 || p.OnlineTotal != 201 || p.TotalNodes != 200 || p.OnlineNodes != 200 || p.SaltMasters != 100 || p.NextCursor == "" || p.SaltBindings != 2 || p.ManagedFiles != 1 {
		t.Fatal("summary")
	}
	end := f.call("end", obj{"cursor": p.NextCursor}, 200)
	if end.TotalNodes != 1 || end.SaltMasters != 1 || end.NextCursor != "" || end.OnlineTotal != 201 {
		t.Fatal("last")
	}
	for j, v := range append(p.NodeFindings, end.NodeFindings...) {
		if v.NodeID != fmt.Sprintf("node-%03d", j+1) {
			t.Fatal("node", j)
		}
	}
	for j, v := range append(p.MasterFindings, end.MasterFindings...) {
		if v.ID != j+1 {
			t.Fatal("master", j)
		}
	}
	all := f.call("assets", obj{"mode": "candidates"}, 200)
	tail := f.call("last", obj{"mode": "candidates", "cursor": all.NextCursor}, 200)
	if all.Total != 201 || len(all.Items) != 200 || len(tail.Items) != 1 || tail.NextCursor != "" {
		t.Fatal("asset count", all.Total)
	}
	for j, v := range append(all.Items, tail.Items...) {
		if v.AssetID != fmt.Sprintf("asset-%03d", j+1) || v.Binding == "" {
			t.Fatal("host", j, v.BlockedReason)
		}
	}
	f.call("badCursor", obj{"mode": "candidates", "cursor": all.NextCursor, "channel": "agent"}, 400)
	f.call("", obj{"cursor": all.NextCursor}, 400)
	agents := f.call("agents", obj{"mode": "candidates", "channel": "agent"}, 200)
	if agents.Total != 199 || agents.Items[0].NodeID != "node-003" {
		t.Fatal("agent scope")
	}
	saltOnly := f.call("dual", obj{"mode": "candidates", "channel": "salt", "masterId": 101}, 200)
	if saltOnly.Total != 2 || saltOnly.Items[0].MasterID != 101 || saltOnly.Items[0].NodeID != "" || saltOnly.Items[0].Binding != all.Items[0].Binding {
		t.Fatal("salt scope")
	}
	if r := f.call("", obj{"mode": "candidates", "channel": "salt", "masterId": 1}, 200); r.Total != 0 {
		t.Fatal("master")
	}
	f.call("tooMany", obj{"mode": "check", "targets": selections(all, 33)}, 422)
	f.call("", obj{"mode": "check", "targets": []obj{}}, 422)
	dup := selections(all, 2)
	dup[1] = dup[0]
	f.call("", obj{"mode": "check", "targets": dup}, 422)
	if f.mock.pings != 0 {
		t.Fatal("probe on read")
	}
	f.exec(f.db, `UPDATE node_agents SET last_seen=now()-interval '3 min' WHERE id='node-003'`)
	f.exec(f.db, `UPDATE node_agents SET disabled_at=now() WHERE id='node-004'`)
	batch := f.call("batch", obj{"mode": "check", "targets": selections(all, 32)}, 200)
	if batch.Total != 32 || f.mock.pings != 2 {
		t.Fatal("batch", batch.Total, f.mock.pings)
	}
	for j, v := range batch.Items {
		want := "ok"
		if j == 2 {
			want = "timeout"
		} else if j == 3 {
			want = "rejected"
		}
		if v.AssetID != all.Items[j].AssetID || v.Status != want || v.Binding != all.Items[j].Binding {
			t.Fatal(j, v.Status)
		}
	}
	// Follow exactly the candidate pages in batches; compare every response.
	all.Items = append(all.Items, tail.Items...)
	for offset := 0; offset < len(all.Items); offset += 32 {
		chunk := selections(all, min(offset+32, len(all.Items)))[offset:]
		got := f.call("", obj{"mode": "check", "targets": chunk}, 200)
		if len(got.Items) != len(chunk) {
			t.Fatal("missing results")
		}
		for j, item := range got.Items {
			if item.AssetID != chunk[j]["assetId"] || item.Binding != chunk[j]["binding"] || item.Status == "" {
				t.Fatal("identity")
			}
		}
	}
	f.exec(f.env, "DELETE FROM node_salt_masters WHERE id<3")
	if r := f.call("", obj{}, 200); r.MasterTotal != 99 || f.call("", obj{"cursor": r.NextCursor}, 200).SaltMasters != 0 {
		t.Fatal("ended masters repeated")
	}
	f.exec(f.env, "ALTER TABLE node_salt_file_rules RENAME TO hidden_rules")
	f.call("countFailure", obj{}, 500)
	f.exec(f.env, "ALTER TABLE hidden_rules RENAME TO node_salt_file_rules")
	f.exec(f.env, "ALTER TABLE node_salt_masters RENAME TO hidden_masters")
	f.call("masterFailure", obj{}, 500)
	f.call("", obj{"mode": "candidates"}, 500)
}

type masterStub struct {
	t            *testing.T
	mu           sync.Mutex
	pings, files int
	state        string
	after        func()
	duringFile   func()
}

func (m *masterStub) RoundTrip(r *http.Request) (*http.Response, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	raw, _ := io.ReadAll(r.Body)
	deadline, ok := r.Context().Deadline()
	if !ok || time.Until(deadline) > 20*time.Second || r.URL.Host != "master-101.invalid" {
		m.t.Error("wrong scope or timeout")
		return nil, io.ErrUnexpectedEOF
	}
	reply := func(v ...any) (*http.Response, error) {
		b, _ := json.Marshal(obj{"return": v})
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(b))}, nil
	}
	if r.URL.Path == "/login" {
		if !bytes.Contains(raw, []byte("PRIVATE_SENTINEL")) {
			m.t.Error("credential")
		}
		return reply(obj{"token": "PRIVATE_SENTINEL", "expire": time.Now().Add(time.Hour).Unix()})
	}
	var calls []struct {
		Fun      string
		Tgt, Arg []string
		Kwarg    obj
		Match    string
	}
	if r.URL.Path != "/" || json.Unmarshal(raw, &calls) != nil || len(calls) == 0 || len(calls[0].Tgt) != 1 || r.Header.Get("X-Auth-Token") != "PRIVATE_SENTINEL" {
		m.t.Error("probe")
		return nil, io.ErrUnexpectedEOF
	}
	c := calls[0]
	id := c.Tgt[0]
	if id != "minion-001" && id != "minion-002" {
		m.t.Error("target")
	}
	if c.Fun == "test.ping" {
		if len(calls) != 2 || calls[1].Fun != "key.list_all" || calls[1].Match != id {
			m.t.Error("keys")
		}
		m.pings++
		if m.after != nil {
			m.after()
			m.after = nil
		}
		ping := obj{id: true}
		keys := obj{"minions": []string{id}}
		switch m.state {
		case "pingDeadline":
			return nil, context.DeadlineExceeded
		case "timeout":
			ping = obj{}
		case "unregistered":
			ping = obj{}
			keys = obj{"minions": []string{}}
		case "offline30086":
			ping = obj{id: "Minion did not return. [No response]\nThe minions may not have all finished running."}
		case "registered":
			ping = obj{id: "?"}
		case "denied", "rejected":
			ping = obj{}
			keys = obj{"minions_" + m.state: []string{id}}
		case "duplicateReg":
			ping = obj{}
			keys["minions_rejected"] = []string{id}
		case "unknown":
			return reply(obj{"wrong": true})
		}
		return reply(ping, obj{"data": obj{"return": keys}})
	}
	m.files++
	if m.duringFile != nil {
		m.duringFile()
		m.duringFile = nil
	}
	switch m.state {
	case "fileDeadline":
		return nil, context.DeadlineExceeded
	case "fileCancelled":
		return nil, context.Canceled
	case "noReply":
		return nil, io.ErrUnexpectedEOF
	case "partialDeadline":
		if id == "minion-001" {
			return nil, context.DeadlineExceeded
		}
	case "readDeadline":
		if c.Kwarg["hash_type"] == "sha256" {
			return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(timeoutReader{})}, nil
		}
	}
	if len(c.Arg) != 1 || len(calls) != 1 {
		m.t.Error("file")
		return nil, io.ErrUnexpectedEOF
	}
	path := c.Arg[0]
	if path != "/opt/hiops/files" && path != "/opt/hiops/files/lab.cfg" {
		m.t.Error("path")
	}
	switch c.Fun {
	case "file.is_hardlink":
		return reply(obj{id: false})
	case "file.stats":
		st := obj{"target": path, "mode": "0644", "type": "file"}
		if path == "/opt/hiops/files" {
			st["type"] = "dir"
		}
		if c.Kwarg["hash_type"] == "sha256" && m.state != "unverified" {
			st["sum"] = strings.Repeat("1", 64)
		}
		return reply(obj{id: st})
	}
	m.t.Error("unexpected operation")
	return nil, io.ErrUnexpectedEOF
}

func TestInspectionEvidencePostgres(t *testing.T) {
	f := newInspection(t)
	f.seed()
	p := f.call("selection", obj{"mode": "candidates", "limit": 3}, 200)
	one := selections(p, 1)
	file := obj{"path": "/opt/hiops/files/lab.cfg", "sha256": "sha256:" + strings.Repeat("1", 64)}
	req := obj{"mode": "check", "targets": one, "file": file}
	f.call("mixed", obj{"mode": "check", "targets": selections(p, 3), "file": file}, 403)
	f.call("badFile", obj{"mode": "check", "targets": one, "file": obj{"path": "/opt/hiops/files/../lab.cfg", "sha256": file["sha256"]}}, 422)
	f.call("", obj{"mode": "check", "targets": one, "file": obj{"path": file["path"], "sha256": "sha256:1234"}}, 422)
	f.call("", obj{"mode": "check", "targets": selections(p, 2), "file": obj{"ruleVersion": ruleID}}, 409)
	if f.mock.pings != 0 {
		t.Fatal("probe on invalid scope")
	}
	mixed := selections(p, 3)
	mixed = append(mixed[:1], mixed[2])
	f.mock.after = func() { f.exec(f.db, "UPDATE node_agents SET last_seen=clock_timestamp() WHERE id='node-003'") }
	if v := f.call("heartbeatDuringSalt", obj{"mode": "check", "targets": mixed}, 200).Items[1]; v.Channel != "agent" || v.Status != "ok" || v.NodeID != "node-003" {
		t.Fatalf("fresh heartbeat during mixed batch: %+v", v)
	}
	f.exec(f.db, "UPDATE node_agents SET last_seen=now()+interval '5 minutes' WHERE id='node-003'")
	if v := f.call("futureHeartbeat", obj{"mode": "check", "targets": mixed[1:]}, 200).Items[0]; v.Status != "timeout" {
		t.Fatal("future heartbeat accepted")
	}
	for _, state := range []string{"timeout", "offline30086", "unregistered", "registered", "denied", "rejected", "duplicateReg", "unknown"} {
		f.mock.state = state
		v := f.call(state, req, 200).Items[0]
		if state == "offline30086" {
			state = "timeout"
		}
		if state == "unknown" {
			state = "unchecked"
		}
		if v.Status != state || v.FileStatus != "unchecked" || f.mock.files != 0 {
			t.Fatal(state, v.Status, v.FileStatus)
		}
	}
	f.mock.state = "unverified"
	if v := f.call("noHash", req, 200).Items[0]; v.Status != "ok" || v.FileStatus != "unchecked" || v.Reason == "" {
		t.Fatal("unknown hash")
	}
	f.mock.state = ""
	if v := f.call("match", req, 200).Items[0]; v.Status != "ok" || v.FileStatus != "match" || v.Binding != p.Items[0].Binding {
		t.Fatal("hash", v.FileStatus)
	}
	file["sha256"] = "sha256:" + strings.Repeat("0", 64)
	if v := f.call("mismatch", req, 200).Items[0]; v.FileStatus != "mismatch" {
		t.Fatal("mismatch")
	}
	req["file"] = obj{"ruleVersion": ruleID}
	if v := f.call("rule", req, 200).Items[0]; v.FileStatus != "match" {
		t.Fatal("rule")
	}
	n := f.mock.files
	f.mock.after = func() { f.exec(f.env, "UPDATE node_salt_file_rules SET rule_version=gen_random_uuid()") }
	f.call("changedRule", req, 409)
	req["file"] = file
	f.mock.after = func() {
		f.exec(f.env, "UPDATE node_salt_minion_bindings SET grant_id=gen_random_uuid() WHERE asset_id='asset-001'")
	}
	f.call("changedGrant", req, 409)
	if f.mock.files != n {
		t.Fatal("file check after grant change")
	}
	old := f.mock.pings
	f.call("", req, 409)
	f.exec(f.env, "UPDATE node_salt_minion_bindings SET host_name='other' WHERE asset_id='asset-001'")
	blocked := f.call("blocked", obj{"mode": "candidates", "limit": 1}, 200).Items[0]
	if blocked.Channel != "salt" || blocked.BlockedReason == "" || blocked.NodeID != "" || blocked.Binding != "" {
		t.Fatal("agent fallback")
	}
	f.exec(f.env, "DELETE FROM node_salt_minion_bindings WHERE asset_id='asset-001'")
	f.call("", req, 409)
	if f.mock.pings != old {
		t.Fatal("wrong probe")
	}
	// Legacy owner binding and no name/address fallback for an unlinked Agent.
	legacy, err := keyring.SealCredential(strings.Repeat("c", 64), "master/main/101", "PRIVATE_SENTINEL")
	if err != nil {
		t.Fatal("legacy")
	}
	f.exec(f.env, `UPDATE node_salt_masters SET properties='{}',secret=$1,revision=revision+1 WHERE id=101`, legacy)
	f.exec(f.db, "UPDATE node_agents SET host_asset_id='' WHERE id='node-003'")
	f.exec(f.env, "UPDATE cmdb_instances SET payload=payload-'go_node_id' WHERE id='asset-003'")
	fresh := f.call("", obj{"mode": "candidates", "limit": 3}, 200)
	cross := f.call("unlinked", obj{"mode": "check", "targets": selections(fresh, 3)}, 200)
	if cross.Items[1].Status != "ok" || cross.Items[2].Status != "unregistered" {
		t.Fatal("legacy or guessed registration")
	}
	f.exec(f.env, "ALTER TABLE node_salt_minion_bindings RENAME TO unavailable")
	f.call("bindingFailure", obj{"mode": "check", "targets": selections(p, 3)[2:]}, 500)
}

func TestInspectionRevocationPostgres(t *testing.T) {
	f := newInspection(t)
	f.seed()
	p := f.call("", obj{"mode": "candidates", "limit": 3}, 200)
	req := obj{"mode": "check", "targets": selections(p, 1), "file": obj{"ruleVersion": ruleID}}
	f.exec(f.env, `UPDATE cmdb_instances SET payload=payload||'{"lifecycle_status":"retired"}'::jsonb WHERE id='asset-003'`)
	f.call("retired", obj{"mode": "check", "targets": selections(p, 3)[2:]}, 403)
	f.exec(f.db, `UPDATE iam_users SET is_admin=false WHERE id='initial-admin'`)
	f.exec(f.db, `INSERT INTO iam_memberships(project_id,user_id,role,level) VALUES('main','initial-admin','viewer','read') ON CONFLICT(project_id,user_id) DO UPDATE SET role='viewer',level='read'`)
	f.call("noExecute", req, 403)
	f.call("", obj{"mode": "candidates", "cursor": p.NextCursor}, 403)
	f.exec(f.db, `UPDATE iam_memberships SET role='operator',level='operate' WHERE project_id='main' AND user_id='initial-admin'`)
	f.mock.after = func() {
		f.exec(f.db, `UPDATE iam_memberships SET role='viewer',level='read' WHERE project_id='main' AND user_id='initial-admin'`)
	}
	f.call("revoked", req, 403)
	if f.mock.files != 0 || f.mock.pings != 1 {
		t.Fatal("permission change")
	}
	f.exec(f.db, `UPDATE iam_memberships SET role='operator',level='operate' WHERE project_id='main' AND user_id='initial-admin'`)
	f.mock.after = func() { f.exec(f.db, "DELETE FROM iam_sessions WHERE user_id='initial-admin'") }
	f.call("sessionGone", req, 403)
	if f.mock.files != 0 || f.mock.pings != 2 {
		t.Fatal("session change")
	}
}

type timeoutReader struct{}

func (timeoutReader) Read([]byte) (int, error) { return 0, context.DeadlineExceeded }

func TestInspectionFileTimeoutPostgres(t *testing.T) {
	f := newInspection(t)
	f.seed()
	p := f.call("selection", obj{"mode": "candidates", "limit": 2}, 200)
	file := obj{"path": "/opt/hiops/files/lab.cfg", "sha256": "sha256:" + strings.Repeat("1", 64)}
	req := obj{"mode": "check", "targets": selections(p, 1), "file": file}
	for _, tc := range []struct {
		state, status, file string
		started             bool
	}{
		{"pingDeadline", "unchecked", "unchecked", false},
		{"timeout", "timeout", "unchecked", false},
		{"fileDeadline", "ok", "mismatch", true},
		{"readDeadline", "ok", "mismatch", true},
		{"noReply", "ok", "unchecked", true},
		{"fileCancelled", "ok", "unchecked", true},
		{"unverified", "ok", "unchecked", true},
	} {
		f.mock.state = tc.state
		before := f.mock.files
		got := f.call(tc.state, req, 200).Items[0]
		if got.AssetID != p.Items[0].AssetID || got.Binding != p.Items[0].Binding || got.Status != tc.status || got.FileStatus != tc.file || (f.mock.files > before) != tc.started {
			t.Fatalf("%s %s/%s started %t", tc.state, got.Status, got.FileStatus, f.mock.files > before)
		}
	}
	f.mock.state = "partialDeadline"
	req["targets"] = selections(p, 2)
	got := f.call("mixedResult", req, 200)
	if got.Items[0].FileStatus != "mismatch" || got.Items[1].FileStatus != "match" {
		t.Fatal("timeout crossed targets")
	}

	// Even an observed timeout is invalid if the grant changed in flight.
	f.mock.state = "fileDeadline"
	f.mock.duringFile = func() {
		f.exec(f.env, "UPDATE node_salt_minion_bindings SET grant_id=gen_random_uuid() WHERE asset_id='asset-001'")
	}
	req["targets"] = selections(p, 1)
	f.call("driftDuringFile", req, 409)

	// An expired budget before any file request supplies no evidence.
	before := f.mock.files
	backend := salt.NewSaltBackend("main", "", salt.WithHTTPClient(&http.Client{Transport: f.mock}))
	expired, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	if match, err := backend.InspectFileDigest(expired, salt.SaltTarget{}, "/opt/hiops/files/lab.cfg", strings.Repeat("1", 64)); match || err != context.DeadlineExceeded || f.mock.files != before {
		t.Fatal("no time left before file phase")
	}
}
