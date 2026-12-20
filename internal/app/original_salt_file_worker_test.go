package app

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
	"hiops/internal/node"
	"hiops/internal/node/salt"
	"hiops/internal/node/saltjob"
)

func TestSaltFileSubmissionRecoveryAndFencingPostgres(t *testing.T) {
	srv, handler := projectionServer(t, Options{Delivery: wire.Options{CredentialKey: strings.Repeat("36", 32)}})
	cookie := loginProjectionUser(t, handler, "admin")
	browser := httptest.NewRequest("POST", saltjob.OriginalSaltAPI, nil)
	browser.AddCookie(cookie)
	actor, err := srv.IAMService().SessionActor(browser)
	if err != nil {
		t.Fatal(err)
	}
	request := func(key string) *http.Request {
		r := httptest.NewRequest("POST", saltjob.OriginalSaltAPI, nil).WithContext(t.Context())
		r.AddCookie(cookie)
		r.SetPathValue("project", "main")
		r.Header.Set("userid", actor.ID)
		r.Header.Set("ops-appid", srv.LegacyAppID())
		r.Header.Set("X-HiOPS-Role", "admin")
		if key != "" {
			r.Header.Set("Idempotency-Key", key)
		}
		return r
	}
	configure := func(method, path string, body httpx.PortalInput) httpx.PortalInput {
		t.Helper()
		raw, _ := json.Marshal(body)
		r := httptest.NewRequest(method, path, bytes.NewReader(raw)).WithContext(t.Context())
		r.Header.Set("X-HiOPS-Environment", "main")
		r.AddCookie(cookie)
		out := httptest.NewRecorder()
		handler.ServeHTTP(out, r)
		var result httpx.PortalInput
		if out.Code != 200 || json.Unmarshal(out.Body.Bytes(), &result) != nil || !(result["code"] == "200" || path == httpx.LegacyPrefix+"/cmdb/api/host/report" && result["ret"] == float64(0)) {
			t.Fatalf("%s %s %d %s", method, path, out.Code, out.Body)
		}
		return result
	}
	master := configure("POST", salt.MasterConfigPath+"/saveSaltMaster", httpx.PortalInput{"masterApi": "https://127.0.0.1:1", "masterIp": "127.0.0.1", "username": "site-proof", "password": "fixture-private"})
	id := master["data"].(map[string]any)["id"]
	create := func(name, address string) (string, string) {
		env := configure("POST", httpx.LegacyPrefix+"/cmdb/api/host/report", httpx.PortalInput{"host_name": name, "host_innerip": address, "pip": "1"})
		asset := env["data"].([]any)[0].(map[string]any)["id"].(string)
		grant := configure("PUT", salt.SaltMinionBindingPath, httpx.PortalInput{"assetId": asset, "masterId": id, "minionId": name, "expectedVersion": ""})
		return asset, grant["data"].(map[string]any)["bindingVersion"].(string)
	}
	first, grant := create("worker-a", "192.0.2.76")
	secondAsset, other := create("worker-b", "192.0.2.77")
	const source = "salt://file/application/worker.conf"
	const destination = "/opt/hiops/files/application/worker.conf"
	rule := httpx.PortalInput{"assetId": first, "bindingVersion": grant, "source": source, "destination": destination, "sha256": strings.Repeat("a", 64), "expectedVersion": ""}
	saved := configure("PUT", salt.SaltMinionFilesPath, rule)
	version := saved["data"].(map[string]any)["ruleVersion"].(string)
	scope := node.SaltScope{External: map[string]int64{grant: 1, other: 1}}
	mainScope, err := srv.legacyEnvironment(t.Context(), srv.LegacyProject())
	if err != nil {
		t.Fatal(err)
	}
	envDB := mainScope.db
	a := mainScope.server.NodeService().NewOriginalAgentAPI()
	input := node.SaltActionInput{Client: "local_async", Function: "cp.get_file", Args: []string{source, destination}, Targets: json.RawMessage(`["worker-a","worker-b"]`)}
	if _, err := a.SubmitSaltFile(request("mixed"), scope, input); err == nil {
		t.Fatal("admitted a mixed set without a file rule for worker-b")
	}
	countJobs := func(want int) {
		t.Helper()
		var n int
		if err := envDB.QueryRow("SELECT count(*) FROM node_salt_file_jobs").Scan(&n); err != nil || n != want {
			t.Fatalf("jobs=%d want=%d err=%v", n, want, err)
		}
	}
	countJobs(0)
	input.Targets = json.RawMessage(`["worker-a"]`)
	input.ExpectedRule = &version
	type submission struct {
		id  string
		err error
	}
	result := make(chan submission, 6)
	for range 6 {
		go func() {
			out, e := a.SubmitSaltFile(request("same-operation"), scope, input)
			if e != nil {
				result <- submission{err: e}
				return
			}
			result <- submission{id: out["return"].([]httpx.PortalInput)[0]["jid"].(string)}
		}()
	}
	var jid string
	for range 6 {
		v := <-result
		if v.err != nil || len(v.id) != 32 || jid != "" && jid != v.id {
			t.Fatalf("non-idempotent submission %#v %v", v.id, v.err)
		}
		jid = v.id
	}
	countJobs(1)
	createParents := input
	createParents.Args = []string{source, destination, "makedirs=True"}
	if _, err = a.SubmitSaltFile(request("same-operation"), scope, createParents); err == nil {
		t.Fatal("same key reused with a different directory creation intent")
	} else {
		var rejected *httpx.ReleaseError
		if !errors.As(err, &rejected) || rejected.Status != 409 {
			t.Fatalf("changed intent must conflict: %v", err)
		}
	}
	unsupported := input
	unsupported.Args = []string{source, destination, "makedirs=False"}
	if _, err = a.SubmitSaltFile(request("unsupported"), scope, unsupported); err == nil {
		t.Fatal("unexpected third argument admitted")
	}
	lookup := func(id string) httpx.PortalInput {
		t.Helper()
		out, e := a.LookupSaltFile(request(""), scope, node.SaltActionInput{Client: "runner", Function: "jobs.lookup_jid", Args: []string{id}})
		if e != nil {
			t.Fatal(e)
		}
		return out
	}
	pending := lookup(jid)
	if len(pending["return"].([]httpx.PortalInput)[0]) != 0 || pending["jobs"].(httpx.PortalInput)["worker-a"].(httpx.PortalInput)["state"] != "pending" {
		t.Fatal(pending)
	}
	if len(lookup(strings.Repeat("0", 32))["jobs"].(httpx.PortalInput)) != 0 {
		t.Fatal("unknown JID returned targets")
	}
	if _, e := a.LookupSaltFile(request(""), node.SaltScope{External: map[string]int64{other: 1}}, node.SaltActionInput{JID: jid}); e == nil {
		t.Fatal("unrelated target ticket read a job")
	}
	next, e := a.SubmitSaltFile(request("second"), scope, createParents)
	if e != nil {
		t.Fatal(e)
	}
	secondID := next["return"].([]httpx.PortalInput)[0]["jid"].(string)
	repeated, e := a.SubmitSaltFile(request("second"), scope, createParents)
	if e != nil || repeated["return"].([]httpx.PortalInput)[0]["jid"] != secondID {
		t.Fatalf("third argument was not idempotent: %v %v", repeated, e)
	}
	w, e := srv.claimSaltFile(t.Context())
	if e != nil || w.Job() != jid || w.Previous() != "ready" || w.MakeDirs() {
		t.Fatalf("first claim %+v %v", w, e)
	}
	if _, e = srv.claimSaltFile(t.Context()); !errors.Is(e, sql.ErrNoRows) {
		t.Fatalf("overlap on same destination: %v", e)
	}
	if _, e = envDB.Exec("UPDATE node_salt_file_targets SET next_attempt=$1 WHERE job=$2", time.Now().Add(-time.Minute), jid); e != nil {
		t.Fatal(e)
	}
	recovered, e := srv.claimSaltFile(t.Context())
	if e != nil || recovered.Previous() != "submitting" || recovered.Job() != jid || recovered.MakeDirs() {
		t.Fatalf("restart claim %+v %v", recovered, e)
	}
	outcome := srv.runSaltFileWork(t.Context(), recovered)
	if outcome.State() != "unknown" {
		t.Fatalf("ambiguous send replayed: %+v", outcome)
	}
	if e = srv.finishSaltFile(t.Context(), recovered, outcome); e != nil {
		t.Fatal(e)
	}
	if e = srv.finishSaltFile(t.Context(), w, node.NewSaltFileOutcome("failed", "late")); e != nil {
		t.Fatal(e)
	}
	result0 := lookup(jid)
	if result0["jobs"].(httpx.PortalInput)["worker-a"].(httpx.PortalInput)["state"] != "unknown" ||
		!strings.HasPrefix(result0["return"].([]httpx.PortalInput)[0]["worker-a"].(string), "salt请求失败：error: ") ||
		result0["jobs"].(httpx.PortalInput)["worker-a"].(httpx.PortalInput)["reason"] != outcome.Reason() {
		t.Fatal(result0)
	}
	second, e := srv.claimSaltFile(t.Context())
	if e != nil || second.Job() != secondID || !second.MakeDirs() {
		t.Fatalf("following job %+v %v", second, e)
	}
	rule["expectedVersion"] = version
	rule["sha256"] = strings.Repeat("b", 64)
	configure("PUT", salt.SaltMinionFilesPath, rule)
	if _, e = srv.currentSaltFileAuthority(t.Context(), second); e == nil {
		t.Fatal("old worker still authorized after file rule changed")
	}
	outcome = srv.runSaltFileWork(t.Context(), second)
	if outcome.State() != "failed" || !strings.Contains(outcome.Reason(), "授权") {
		t.Fatal(outcome)
	}
	if e = srv.finishSaltFile(t.Context(), second, outcome); e != nil {
		t.Fatal(e)
	}
	failed := lookup(secondID)
	if failed["jobs"].(httpx.PortalInput)["worker-a"].(httpx.PortalInput)["state"] != "failed" ||
		failed["return"].([]httpx.PortalInput)[0]["worker-a"] != "salt请求失败：error: "+outcome.Reason() {
		t.Fatal(failed)
	}
	if _, e = a.SubmitSaltFile(request("stale"), scope, input); e == nil {
		t.Fatal("stale form admitted")
	}
	input.ExpectedRule = nil
	if _, e = a.SubmitSaltFile(request("same-operation"), scope, input); e == nil {
		t.Fatal("same key rebound to a new authorized file revision")
	}
	countJobs(2)
	configure("PUT", salt.SaltMinionFilesPath, httpx.PortalInput{
		"assetId": secondAsset, "bindingVersion": other, "source": source, "destination": destination,
		"sha256": strings.Repeat("a", 64), "expectedVersion": "",
	})
	input.Targets = json.RawMessage(`["worker-a","worker-b"]`)
	batch, err := a.SubmitSaltFile(request("both"), scope, input)
	if err != nil {
		t.Fatal(err)
	}
	batchID := batch["return"].([]httpx.PortalInput)[0]["jid"].(string)
	history := configure("GET", salt.SaltMinionFilesPath+"?assetId="+secondAsset, nil)
	recent := history["data"].(map[string]any)["recentJobs"].([]any)
	if len(recent) != 1 || recent[0].(map[string]any)["jid"] != batchID {
		t.Fatalf("scoped history did not recover batch ID: %v", recent)
	}
	// Exercise the parameters sent by the Minion page, including its binding
	// version. A scoped lookup of a batch discloses only the selected host.
	r := request("")
	proof := a.SaltProof(r, time.Now().Unix()+120, node.SaltScope{External: map[string]int64{other: 1}}.Encode())
	raw, err := json.Marshal(httpx.PortalInput{"type": "salt", "client": "runner", "fun": "jobs.lookup_jid",
		"jid": batchID, "expectedBindingVersion": other})
	if err != nil {
		t.Fatal(err)
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	r.Header.Set("X-Auth-Token", proof)
	reply := httptest.NewRecorder()
	a.SaltAction(reply, r)
	var envelope struct {
		Jobs map[string]struct{ State string }
	}
	if reply.Code != 200 || json.Unmarshal(reply.Body.Bytes(), &envelope) != nil ||
		len(envelope.Jobs) != 1 || envelope.Jobs["worker-b"].State != "pending" {
		t.Fatalf("browser lookup of batch returned %d %s", reply.Code, reply.Body)
	}
	// Accepted jobs return only a verdict on the last poll. The worker must
	// preserve this target's upstream receipt, without affecting the other row.
	const upstreamJID = "20261220000102000003"
	upstreamProof := strings.Repeat("e", 64)
	_, err = envDB.Exec(`UPDATE node_salt_file_targets SET state='accepted', upstream_jid=$2, upstream_proof=$3,
 next_attempt=clock_timestamp()-interval '1 second' WHERE job=$1 AND host_name='worker-a'`, batchID, upstreamJID, upstreamProof)
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := srv.claimSaltFile(t.Context())
	if err != nil || claimed.Previous() != "accepted" || claimed.Job() != batchID {
		t.Fatalf("accepted claim %v: %v", claimed.Previous(), err)
	}
	if err = srv.finishSaltFile(t.Context(), claimed, node.NewSaltFileOutcome("succeeded", "")); err != nil {
		t.Fatal(err)
	}
	var matches int
	err = envDB.QueryRow(`SELECT count(*) FROM node_salt_file_targets WHERE job=$1 AND
 ((host_name='worker-a' AND state='succeeded' AND upstream_jid=$2 AND upstream_proof=$3)
 OR (host_name='worker-b' AND state='ready' AND upstream_jid IS NULL AND upstream_proof IS NULL))`, batchID, upstreamJID, upstreamProof).Scan(&matches)
	if err != nil || matches != 2 {
		t.Fatalf("terminal receipt and sibling: matches=%d err=%v", matches, err)
	}
}
