package app

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"hiops/internal/agentproto"
	"hiops/internal/httpx"
	"hiops/internal/store"
)

const enrollmentTestPath = testNativeAPI + "/environments/main/node-enrollments"

func enrollmentFixture(t *testing.T) (*Server, http.Handler, *http.Cookie, string) {
	t.Helper()
	const binary = "trusted agent release fixture"
	file := filepath.Join(t.TempDir(), "hiops-agent")
	if err := os.WriteFile(file, []byte(binary), 0700); err != nil {
		t.Fatal(err)
	}
	s, h := projectionServer(t, Options{EnrollmentAgentBinary: file, LegacyAppID: "enrollment-installed-app"})
	return s, h, loginProjectionUser(t, h, "admin"), tokenDigest(binary)
}

func enrollmentAgentCall(t *testing.T, h http.Handler, path, node, token string, in any) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("POST", "https:/"+httpx.LegacyPrefix+".invalid"+path, bytes.NewReader(raw))
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("X-Node-ID", node)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func expectEnrollmentCode(t *testing.T, w *httptest.ResponseRecorder, status int) {
	t.Helper()
	if w.Code != status {
		t.Fatalf("HTTP %d, want %d: %s", w.Code, status, w.Body.String())
	}
}

func issueEnrollmentFixture(t *testing.T, h http.Handler, path string, admin *http.Cookie, in nodeEnrollmentInput) agentproto.EnrollRecord {
	t.Helper()
	var record agentproto.EnrollRecord
	w := identityRequest(t, h, "POST", path, in, admin, 201, &record)
	if record.ID == "" || record.NodeID == "" || record.Status != "issued" || len(record.Token) != 64 ||
		record.ExpiresAt.IsZero() || !strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
		t.Fatalf("invalid issue result: id=%q node=%q status=%q", record.ID, record.NodeID, record.Status)
	}
	return record
}

func enrollmentClaim(record agentproto.EnrollRecord, digest, secret string) agentproto.EnrollClaim {
	return agentproto.EnrollClaim{ID: record.ID, Name: record.Name, Address: record.Address, AgentSHA256: digest, CredentialHash: tokenDigest(secret)}
}

func enrollmentObservation(record agentproto.EnrollRecord, digest string) agentproto.EnrollObserve {
	return agentproto.EnrollObserve{ID: record.ID, Name: record.Name, Address: record.Address, AgentSHA256: digest}
}

func assertEnrollmentNodeState(t *testing.T, db *sql.DB, node, digest string, online bool) {
	t.Helper()
	var hash string
	var heartbeat bool
	if err := db.QueryRow("SELECT token_hash,last_seen IS NOT NULL FROM nodes WHERE id=$1", node).Scan(&hash, &heartbeat); err != nil {
		t.Fatal(err)
	}
	if hash != digest || heartbeat != online {
		t.Fatalf("unexpected node state: credential matches=%t heartbeat=%t want=%t", hash == digest, heartbeat, online)
	}
}

func TestExistingHostNativeEnrollmentPostgres(t *testing.T) {
	s, h, admin, digest := enrollmentFixture(t)
	input := nodeEnrollmentInput{Name: "lan-node", Address: "192.0.2.81", Environment: "staging"}
	member := grantProjectionUser(t, h, admin, "main", "enrollment-operator", "operator")
	operator := loginProjectionUser(t, h, member.Username)
	identityRequest(t, h, "POST", enrollmentTestPath, input, nil, 401, nil)
	identityRequest(t, h, "POST", enrollmentTestPath, input, operator, 403, nil)
	identityRequest(t, h, "POST", enrollmentTestPath, nodeEnrollmentInput{Name: input.Name, Address: input.Address}, admin, 422, nil)
	identityRequest(t, h, "POST", enrollmentTestPath, nodeEnrollmentInput{Name: input.Name, Address: "not-an-ip", Environment: input.Environment}, admin, 422, nil)
	record := issueEnrollmentFixture(t, h, enrollmentTestPath, admin, input)
	assertEnrollmentNodeState(t, s.DB, record.NodeID, "", false)
	identityRequest(t, h, "POST", enrollmentTestPath, input, admin, 409, nil)
	other := createProjectionEnvironment(t, h, admin, "独立入网权限验收")
	foreignPath := testNativeAPI + "/environments/" + other + "/node-enrollments"
	identityRequest(t, h, "GET", foreignPath+"/"+record.ID, nil, admin, 404, nil)
	identityRequest(t, h, "POST", foreignPath+"/"+record.ID+"/revoke", nil, admin, 404, nil)
	var listed catalogItems[agentproto.EnrollRecord]
	list := identityRequest(t, h, "GET", enrollmentTestPath, nil, admin, 200, &listed)
	if len(listed.Items) != 1 || listed.Items[0].ID != record.ID || listed.Items[0].Token != "" ||
		strings.Contains(list.Body.String(), record.Token) {
		t.Fatal("list lost the reservation or exposed the bearer")
	}
	identityRequest(t, h, "GET", enrollmentTestPath+"/"+record.ID, nil, operator, 403, nil)
	secret := "random-fixture-token-from-the-target-machine"
	in := enrollmentClaim(record, digest, secret)
	expectEnrollmentCode(t, enrollmentAgentCall(t, h, agentproto.EnrollClaimPath, "", "wrong-token", in), 401)
	expectEnrollmentCode(t, enrollmentAgentCall(t, h, agentproto.EnrollObservePath, record.NodeID, secret, enrollmentObservation(record, digest)), 401)
	expectEnrollmentCode(t, enrollmentAgentCall(t, h, testNativeAPI+"/agent/claim", record.NodeID, record.Token, nil), 401)
	in.Address = "192.0.2.82"
	expectEnrollmentCode(t, enrollmentAgentCall(t, h, agentproto.EnrollClaimPath, "", record.Token, in), 409)
	in.Address, in.AgentSHA256 = record.Address, strings.Repeat("a", 64)
	expectEnrollmentCode(t, enrollmentAgentCall(t, h, agentproto.EnrollClaimPath, "", record.Token, in), 409)
	in.AgentSHA256 = digest
	in.CredentialHash = tokenDigest(record.Token)
	expectEnrollmentCode(t, enrollmentAgentCall(t, h, agentproto.EnrollClaimPath, "", record.Token, in), 409)
	in.CredentialHash = tokenDigest(secret)
	// Two requests with the same persisted secret model a retry after its first response was lost.
	var claims [2]*httptest.ResponseRecorder
	var wg sync.WaitGroup
	for i := range claims {
		wg.Go(func() { claims[i] = enrollmentAgentCall(t, h, agentproto.EnrollClaimPath, "", record.Token, in) })
	}
	wg.Wait()
	for _, result := range claims {
		expectEnrollmentCode(t, result, 200)
		var replay agentproto.EnrollRecord
		if err := json.Unmarshal(result.Body.Bytes(), &replay); err != nil || replay.Status != "claimed" || replay.NodeID != record.NodeID || replay.Token != "" {
			t.Fatalf("invalid claim replay: %v", err)
		}
	}
	assertEnrollmentNodeState(t, s.DB, record.NodeID, "", false)
	expectEnrollmentCode(t, enrollmentAgentCall(t, h, testNativeAPI+"/agent/claim", record.NodeID, secret, nil), 401)
	expectEnrollmentCode(t, enrollmentAgentCall(t, h, agentproto.EnrollClaimPath, "", record.Token, enrollmentClaim(record, digest, "other-secret")), 409)
	observation := enrollmentObservation(record, digest)
	expectEnrollmentCode(t, enrollmentAgentCall(t, h, agentproto.EnrollObservePath, "another-node", secret, observation), 401)
	observation.AgentSHA256 = strings.Repeat("a", 64)
	expectEnrollmentCode(t, enrollmentAgentCall(t, h, agentproto.EnrollObservePath, record.NodeID, secret, observation), 409)
	observation.AgentSHA256 = digest
	state := enrollmentAgentCall(t, h, agentproto.EnrollObservePath, record.NodeID, secret, observation)
	expectEnrollmentCode(t, state, 200)
	assertEnrollmentNodeState(t, s.DB, record.NodeID, tokenDigest(secret), true)
	if _, err := s.DB.Exec("UPDATE relay_node_enrollments SET expires_at=clock_timestamp()-interval '1 second' WHERE id=$1", record.ID); err != nil {
		t.Fatal(err)
	}
	expectEnrollmentCode(t, enrollmentAgentCall(t, h, agentproto.EnrollClaimPath, "", record.Token, in), 410)
	state = enrollmentAgentCall(t, h, agentproto.EnrollObservePath, record.NodeID, secret, observation)
	expectEnrollmentCode(t, state, 200)
	var recovered agentproto.EnrollRecord
	if err := json.Unmarshal(state.Body.Bytes(), &recovered); err != nil || recovered.Status != "online" || recovered.NodeID != record.NodeID || recovered.Token != "" {
		t.Fatalf("invalid online recovery response: %+v %v", recovered, err)
	}
	expectEnrollmentCode(t, enrollmentAgentCall(t, h, testNativeAPI+"/agent/claim", record.NodeID, secret, nil), 200)
	identityRequest(t, h, "POST", enrollmentTestPath+"/"+record.ID+"/revoke", nil, admin, 409, nil)
	identityRequest(t, h, "POST", enrollmentTestPath, nodeEnrollmentInput{Name: input.Name, Address: input.Address, NodeID: record.NodeID,
		Environment: input.Environment, ReplaceCredential: true}, admin, 409, nil)
	var auditCount int
	if err := s.DB.QueryRow(`SELECT count(*) FROM audit_events WHERE target=$1
 AND action IN ('node.enrollment.issue','node.enrollment.claimed','node.enrollment.online')`, record.ID).Scan(&auditCount); err != nil || auditCount != 3 {
		t.Fatalf("idempotent claim/observation audit count %d: %v", auditCount, err)
	}
}

func TestHostEnrollmentRejectsChangedAuthorityAndTargetPostgres(t *testing.T) {
	s, h, admin, digest := enrollmentFixture(t)
	requester := grantProjectionUser(t, h, admin, "main", "enrollment-issuer", "admin")
	issuer := loginProjectionUser(t, h, requester.Username)
	issue := func(name, address string, cookie *http.Cookie) agentproto.EnrollRecord {
		return issueEnrollmentFixture(t, h, enrollmentTestPath, cookie, nodeEnrollmentInput{Name: name, Address: address, Environment: "staging"})
	}
	const secret = "node-generated-recovery-secret-fixture"
	claim := func(ticket agentproto.EnrollRecord, code int) {
		t.Helper()
		expectEnrollmentCode(t, enrollmentAgentCall(t, h, agentproto.EnrollClaimPath, "", ticket.Token, enrollmentClaim(ticket, digest, secret)), code)
	}
	observe := func(ticket agentproto.EnrollRecord, code int) {
		t.Helper()
		expectEnrollmentCode(t, enrollmentAgentCall(t, h, agentproto.EnrollObservePath, ticket.NodeID, secret, enrollmentObservation(ticket, digest)), code)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := s.DB.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	revoked := issue("revoked-node", "192.0.2.85", admin)
	claim(revoked, 200)
	var reply agentproto.EnrollRecord
	identityRequest(t, h, "POST", enrollmentTestPath+"/"+revoked.ID+"/revoke", nil, admin, 200, &reply)
	if reply.Status != "revoked" || reply.Token != "" {
		t.Fatal("invalid revoke state")
	}
	claim(revoked, 410)
	observe(revoked, 401)
	assertEnrollmentNodeState(t, s.DB, revoked.NodeID, "", false)
	reissued := issue(revoked.Name, revoked.Address, admin)
	if reissued.ID == revoked.ID || reissued.NodeID != revoked.NodeID || reissued.Token == revoked.Token {
		t.Fatal("reissuing the same reservation changed its node or reused a bearer")
	}
	claim(reissued, 200)
	exec("UPDATE relay_node_enrollments SET expires_at=clock_timestamp()-interval '1 second' WHERE id=$1", reissued.ID)
	claim(reissued, 410)
	observe(reissued, 410)
	identityRequest(t, h, "GET", enrollmentTestPath+"/"+reissued.ID, nil, admin, 200, &reply)
	if reply.Status != "expired" || reply.Token != "" {
		t.Fatal("invalid expired state")
	}
	membershipChanged := issue("membership-node", "192.0.2.86", issuer)
	claim(membershipChanged, 200)
	identityRequest(t, h, "PUT", testSystemEnvironments+"/main/members/"+requester.ID, map[string]string{"role": "viewer"}, admin, 200, nil)
	observe(membershipChanged, 403)
	identityRequest(t, h, "PUT", testSystemEnvironments+"/main/members/"+requester.ID, map[string]string{"role": "admin"}, admin, 200, nil)
	claim(membershipChanged, 403)
	observe(membershipChanged, 403)
	assertEnrollmentNodeState(t, s.DB, membershipChanged.NodeID, "", false)

	targetChanged := issue("target-node", "192.0.2.87", admin)
	claim(targetChanged, 200)
	exec("UPDATE project_environments SET revision=revision+1 WHERE project_id='main' AND slug='staging'")
	observe(targetChanged, 409)
	identityChanged := issue("identity-node", "192.0.2.88", admin)
	claim(identityChanged, 200)
	exec("UPDATE nodes SET address='192.0.2.89' WHERE id=$1", identityChanged.NodeID)
	observe(identityChanged, 409)
	paused := issue("paused-node", "192.0.2.91", admin)
	claim(paused, 200)
	exec(`INSERT INTO ` + store.LegacyTablePrefix + `environment_bindings(env,source,source_name,name,enabled,creator,updater)
 VALUES('main','fixture','fixture','fixture',false,'fixture','fixture')`)
	observe(paused, 403)
	assertEnrollmentNodeState(t, s.DB, paused.NodeID, "", false)
}

func TestCMDBExistingHostEnrollmentPostgres(t *testing.T) {
	s, h, admin, digest := enrollmentFixture(t)
	const install = httpx.LegacyPrefix + "/cmdb/api/host/installAgent"
	const name, address = "cmdb-first-host", "192.0.2.101"
	var related struct {
		Code int                     `json:"code"`
		Data agentproto.EnrollRecord `json:"data"`
	}
	createAsset := func(db *sql.DB, app, id string) {
		t.Helper()
		_, err := db.Exec(`INSERT INTO legacy_cmdb_documents(kind,id,payload)
 VALUES('cmdb_host_t',$1,jsonb_build_object('id',$1::text,'appid',$2::text,'host_name',$3::text,'host_innerip',$4::text,
 'agent',false,'agent_status','false','status',false,'remark','retain manually managed field'))`, id, app, name, address)
		if err != nil {
			t.Fatal(err)
		}
	}
	assertAsset := func(db *sql.DB, id, wanted string) {
		t.Helper()
		var state, remarks string
		if err := db.QueryRow(`SELECT payload->>'agent_status',payload->>'remark'
 FROM legacy_cmdb_documents WHERE id=$1 AND kind='cmdb_host_t'`, id).Scan(&state, &remarks); err != nil || state != wanted || remarks != "retain manually managed field" {
			t.Fatalf("wrong CMDB projection for %s: state=%q remark=%q error=%v", id, state, remarks, err)
		}
	}
	createAsset(s.DB, "unrelated-app", "foreign-asset")
	in := map[string]string{"hostName": name, "hostIp": address, "environment": "staging"}
	identityRequest(t, h, "POST", install, in, admin, 200, &related)
	if related.Code != 201 || related.Data.Token != "" {
		t.Fatal("issued a CMDB ticket without an asset in the selected application")
	}
	createAsset(s.DB, "enrollment-installed-app", "base-asset")
	if _, err := s.DB.Exec(`INSERT INTO ` + store.LegacyTablePrefix + `master_configs(endpoint,address,username,secret,properties,creator,updater) VALUES('https://master.invalid','192.0.2.81','fixture','unused','{}','tester','tester')`); err != nil {
		t.Fatal(err)
	}
	missingMaster := identityRequest(t, h, "POST", install, map[string]any{"hostName": name, "hostIp": address, "environment": "staging", "masterId": 9999, "masterIp": "192.0.2.81"}, admin, 200, &related)
	if related.Code != 201 || !strings.Contains(missingMaster.Body.String(), "master不存在") {
		t.Fatal("missing explicit master ID fell back to its IP")
	}

	first := identityRequest(t, h, "POST", install, map[string]string{
		"hostName": name, "hostIp": address, "environment": "staging", "user": "legacy-account", "pwd": "private-fixture-credential",
	}, admin, 200, &related)
	if strings.Contains(first.Body.String(), "legacy-account") || strings.Contains(first.Body.String(), "private-fixture-credential") {
		t.Fatal("first-time enrollment echoed an ignored legacy account field")
	}
	base := related.Data
	if related.Code != 200 || base.Status != "issued" || base.Token == "" || !strings.Contains(first.Header().Get("Cache-Control"), "no-store") {
		t.Fatal("missing CMDB first-time host enrollment")
	}
	assertAsset(s.DB, "base-asset", "false")
	assertAsset(s.DB, "foreign-asset", "false")
	nextEnv := createProjectionEnvironment(t, h, admin, "CMDB 首次入网第二环境")
	other, err := s.legacyEnvironment(t.Context(), nextEnv)
	if err != nil {
		t.Fatal(err)
	}
	createAsset(other.db, nextEnv, "isolated-asset")
	identityRequest(t, h, "POST", testNativeAPI+"/session/environment", map[string]string{"environmentId": nextEnv}, admin, 200, nil)
	// A separately registered environment has a single eligible, nonproduction target.
	identityRequest(t, h, "POST", install, map[string]string{"hostName": name, "hostIp": address}, admin, 200, &related)
	isolated := related.Data
	if related.Code != 200 || isolated.Status != "issued" || isolated.NodeID == base.NodeID || isolated.Environment != "staging" {
		t.Fatalf("isolated CMDB scope did not issue a separate staging reservation: code=%d state=%q env=%q", related.Code, isolated.Status, isolated.Environment)
	}
	const baseSecret = "base-host-credential-generated-locally"
	expectEnrollmentCode(t, enrollmentAgentCall(t, h, agentproto.EnrollClaimPath, "", base.Token, enrollmentClaim(base, digest, baseSecret)), 200)
	assertAsset(s.DB, "base-asset", "false")
	expectEnrollmentCode(t, enrollmentAgentCall(t, h, agentproto.EnrollObservePath, base.NodeID, baseSecret, enrollmentObservation(base, digest)), 200)
	assertAsset(s.DB, "base-asset", "true")
	assertAsset(s.DB, "foreign-asset", "false")
	assertAsset(other.db, "isolated-asset", "false")

	const otherSecret = "other-host-credential-generated-locally"
	expectEnrollmentCode(t, enrollmentAgentCall(t, h, agentproto.EnrollClaimPath, "", isolated.Token, enrollmentClaim(isolated, digest, otherSecret)), 200)
	if _, err := other.db.Exec("DELETE FROM legacy_cmdb_documents WHERE kind='cmdb_host_t' AND id='isolated-asset'"); err != nil {
		t.Fatal(err)
	}
	createAsset(other.db, nextEnv, "replacement-asset")
	expectEnrollmentCode(t, enrollmentAgentCall(t, h, agentproto.EnrollObservePath, isolated.NodeID, otherSecret, enrollmentObservation(isolated, digest)), 409)
	assertAsset(other.db, "replacement-asset", "false")
	assertEnrollmentNodeState(t, s.DB, isolated.NodeID, "", false)

	identityRequest(t, h, "POST", testNativeAPI+"/session/environment", map[string]string{"environmentId": "main"}, admin, 200, nil)
	var status struct {
		Code int                     `json:"code"`
		Data agentproto.EnrollRecord `json:"data"`
	}
	identityRequest(t, h, "POST", install, in, admin, 200, &status)
	if status.Code != 200 || status.Data.Status != "online" || status.Data.NodeID != base.NodeID || status.Data.Token != "" {
		t.Fatal("already-online CMDB branch regressed")
	}
}

func TestEnrollmentKeepsExistingNodeCredentialsAndCandidatePostgres(t *testing.T) {
	s, h, admin, digest := enrollmentFixture(t)
	const oldNode, oldSecret = "historical-node", "already-configured-agent-credential"
	if _, err := s.DB.Exec(`INSERT INTO nodes(id,project_id,name,address,environment,token_hash)
 VALUES($1,'main','preexisting-host','192.0.2.107','staging',$2)`, oldNode, tokenDigest(oldSecret)); err != nil {
		t.Fatal(err)
	}
	input := nodeEnrollmentInput{Name: "preexisting-host", Address: "192.0.2.107", Environment: "staging"}
	identityRequest(t, h, "POST", enrollmentTestPath, input, admin, 409, nil)
	input.NodeID = oldNode
	identityRequest(t, h, "POST", enrollmentTestPath, input, admin, 409, nil)
	input.ReplaceCredential = true
	if _, err := s.DB.Exec(`INSERT INTO relay_node_agent_candidates(node_id,project_id,token_hash,version,digest)
 VALUES($1,'main',$2,'1.0.0',$3)`, oldNode, tokenDigest(oldSecret), digest); err != nil {
		t.Fatal(err)
	}
	identityRequest(t, h, "POST", enrollmentTestPath, input, admin, 409, nil)
	if _, err := s.DB.Exec("DELETE FROM relay_node_agent_candidates WHERE node_id=$1", oldNode); err != nil {
		t.Fatal(err)
	}
	record := issueEnrollmentFixture(t, h, enrollmentTestPath, admin, input)
	if record.NodeID != oldNode {
		t.Fatal("created a second node record for the same existing machine")
	}
	secret := "new-secret-from-preexisting-target"
	expectEnrollmentCode(t, enrollmentAgentCall(t, h, agentproto.EnrollClaimPath, "", record.Token, enrollmentClaim(record, digest, secret)), 200)
	assertEnrollmentNodeState(t, s.DB, oldNode, tokenDigest(oldSecret), false)
	expectEnrollmentCode(t, enrollmentAgentCall(t, h, testNativeAPI+"/agent/claim", oldNode, oldSecret, nil), 200)
	expectEnrollmentCode(t, enrollmentAgentCall(t, h, agentproto.EnrollObservePath, oldNode, secret, enrollmentObservation(record, digest)), 409)
	assertEnrollmentNodeState(t, s.DB, oldNode, tokenDigest(oldSecret), true)
}
