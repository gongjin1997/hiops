package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"hiops/internal/agentproto"
	"hiops/internal/httpx"
)

func TestNodeLifecycleLeasesPostgres(t *testing.T) {
	dsn := os.Getenv("HIOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("HIOPS_TEST_DATABASE_URL is unset")
	}
	db := freshIntegrationDB(t, dsn)
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := applySchema(t.Context(), tx); err != nil {
		t.Fatal(err)
	}
	var installed bool
	if err := tx.QueryRow("SELECT to_regclass('relay_node_lifecycle') IS NOT NULL").Scan(&installed); err != nil || !installed {
		t.Fatalf("migration 61 did not create the lifecycle queue: installed=%t, error=%v", installed, err)
	}
	if _, err := tx.Exec(`INSERT INTO projects(id,name) VALUES('managed','Managed'),('outside','Outside');
INSERT INTO users(id,username,name,password_hash,is_admin) VALUES('actor','lifecycle-test','Lifecycle test','fixture',false);
INSERT INTO memberships(project_id,user_id,role) VALUES('managed','actor','admin');`); err != nil {
		t.Fatal(err)
	}
	for _, node := range []struct{ id, project, name, address string }{
		{"node-a", "managed", "managed-name", "192.0.2.21"},
		{"node-b", "managed", "different-name", "192.0.2.22"},
		{"node-outside", "outside", "managed-name", "192.0.2.21"},
	} {
		if _, err := tx.Exec(`INSERT INTO nodes(id,project_id,name,address,environment,token_hash)
 VALUES($1,$2,$3,$4,'staging',$5)`, node.id, node.project, node.name, node.address, releaseHash([]byte("fixture-node-token"))); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	s := &Server{DB: db}
	mux := http.NewServeMux()
	s.registerReleases(mux)
	s.registerNodeLifecycle(mux)
	call := func(node, path, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("X-Node-ID", node)
		req.Header.Set("Authorization", "Bearer fixture-node-token")
		out := httptest.NewRecorder()
		mux.ServeHTTP(out, req)
		if out.Code != want {
			t.Fatalf("%s received %d: %s; want %d", node, out.Code, out.Body.String(), want)
		}
		return out
	}
	queue := func(action string) (string, bool, error) {
		req := httptest.NewRequest(http.MethodPost, "/", nil)
		req.SetPathValue("project", "managed")
		req.Header.Set("ops-appid", "fixture-application")
		req.Header.Set("userid", "actor")
		return s.queueLegacyNodeAction(req, action, "managed-name", "192.0.2.21")
	}
	queueByID := func(action, node string) (string, bool, error) {
		req := httptest.NewRequest(http.MethodPost, "/", nil)
		req.SetPathValue("project", "managed")
		req.Header.Set("ops-appid", "fixture-application")
		req.Header.Set("userid", "actor")
		return s.queueNodeAction(req, action, "", "", node)
	}
	if _, matched, err := queueByID("status", "node-outside"); err != nil || matched {
		t.Fatalf("foreign ID resolution: matched=%t (%v)", matched, err)
	}
	byID, matched, err := queueByID("reload", "node-b")
	if err != nil || !matched || byID == "" {
		t.Fatalf("stable id should select the registered node: %q %t (%v)", byID, matched, err)
	}
	responseByID := call("node-b", agentproto.LifecycleClaimPath, "", http.StatusOK)
	var itemByID struct{ Work *agentproto.LifecycleWork }
	if err := json.Unmarshal(responseByID.Body.Bytes(), &itemByID); err != nil || itemByID.Work == nil || itemByID.Work.ID != byID || itemByID.Work.Action != "reload" {
		t.Fatalf("stable ID reload: %s (%v)", responseByID.Body, err)
	}
	receiptByID, err := json.Marshal(agentproto.LifecycleResult{Lease: itemByID.Work.Lease, State: "active", Success: true})
	if err != nil {
		t.Fatal(err)
	}
	call("node-b", agentproto.LifecycleResultPath+byID, string(receiptByID), http.StatusOK)

	checkReleaseGuard := func(want bool) {
		t.Helper()
		tx, err := db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		inFlight, err := nodeLifecycleInFlight(t.Context(), tx, "node-a")
		if err != nil || inFlight != want {
			t.Fatalf("pending lifecycle vs release gate: %t (%v), want %t", inFlight, err, want)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	checkReleaseGuard(false)
	unknownID, matched, err := queueByID("reload", "node-b")
	if err != nil || !matched || unknownID == "" {
		t.Fatalf("queue operation for uncertainty: %q %t (%v)", unknownID, matched, err)
	}
	claimedUnknown := call("node-b", agentproto.LifecycleClaimPath, "", http.StatusOK)
	if err := json.Unmarshal(claimedUnknown.Body.Bytes(), &itemByID); err != nil || itemByID.Work == nil || itemByID.Work.ID != unknownID {
		t.Fatalf("claim operation for uncertainty: %s (%v)", claimedUnknown.Body, err)
	}
	invalidReceipt, err := json.Marshal(agentproto.LifecycleResult{Lease: itemByID.Work.Lease, Success: true, Uncertain: true, State: "active"})
	if err != nil {
		t.Fatal(err)
	}
	call("node-b", agentproto.LifecycleResultPath+unknownID, string(invalidReceipt), http.StatusBadRequest)
	unknownReceipt, err := json.Marshal(agentproto.LifecycleResult{Lease: itemByID.Work.Lease, Uncertain: true})
	if err != nil {
		t.Fatal(err)
	}
	call("node-b", agentproto.LifecycleResultPath+unknownID, string(unknownReceipt), http.StatusOK)
	var unknownStatus string
	if err := db.QueryRow("SELECT status FROM relay_node_lifecycle WHERE id=$1 AND observed_state IS NULL AND finished_at IS NOT NULL", unknownID).Scan(&unknownStatus); err != nil || unknownStatus != "unknown" {
		t.Fatalf("reported uncertainty was not recorded: %q (%v)", unknownStatus, err)
	}

	id, matched, err := queue("start")
	if err != nil || !matched || id == "" {
		t.Fatalf("queue %q %t: %v", id, matched, err)
	}
	again, _, err := queue("start")
	if err != nil || again != id {
		t.Fatalf("duplicate start %q: %v", again, err)
	}
	if _, _, err := queue("stop"); err == nil {
		t.Fatal("conflicting action accepted")
	}
	if out := call("node-outside", agentproto.LifecycleClaimPath, "", 200); !strings.Contains(out.Body.String(), `"work":null`) {
		t.Fatalf("outside node claimed another environment's action: %s", out.Body)
	}
	out := call("node-a", agentproto.LifecycleClaimPath, "", 200)
	var task struct{ Work *agentproto.LifecycleWork }
	if err := json.Unmarshal(out.Body.Bytes(), &task); err != nil || task.Work == nil || task.Work.ID != id ||
		task.Work.Application != "fixture-application" || task.Work.Action != "start" || task.Work.Environment != "staging" {
		t.Fatalf("queued lifecycle work: %s (%v)", out.Body, err)
	}
	finish := func(node, state string, want int) {
		t.Helper()
		data, err := json.Marshal(agentproto.LifecycleResult{Lease: task.Work.Lease, State: state, Success: true})
		if err != nil {
			t.Fatal(err)
		}
		call(node, agentproto.LifecycleResultPath+id, string(data), want)
	}
	checkReleaseGuard(true)
	if release := call("node-a", httpx.LegacyPrefix+"/api/v1/agent/claim", "", http.StatusOK); !strings.Contains(release.Body.String(), `"work":null`) {
		t.Fatalf("release claim during a leased service action %s", release.Body)
	}
	finish("node-b", "active", http.StatusConflict)
	finish("node-a", "inactive", http.StatusBadRequest)
	finish("node-a", "active", http.StatusOK)
	finish("node-a", "active", http.StatusConflict)
	checkReleaseGuard(false)
	var status, state string
	if err := db.QueryRow("SELECT status,observed_state FROM relay_node_lifecycle WHERE id=$1", id).Scan(&status, &state); err != nil || status != "succeeded" || state != "active" {
		t.Fatalf("persisted lifecycle result: %q/%q (%v)", status, state, err)
	}
	pending, matched, err := queue("stop")
	if err != nil || !matched || pending == id {
		t.Fatalf("later operation %q %t (%v)", pending, matched, err)
	}
	stopping := call("node-a", agentproto.LifecycleClaimPath, "", http.StatusOK)
	if err := json.Unmarshal(stopping.Body.Bytes(), &task); err != nil || task.Work == nil || task.Work.ID != pending {
		t.Fatalf("stop lease: %s (%v)", stopping.Body, err)
	}
	stopReceipt, err := json.Marshal(agentproto.LifecycleResult{Lease: task.Work.Lease, State: "inactive", Success: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE nodes SET address='192.0.2.24' WHERE id='node-a'"); err != nil {
		t.Fatal(err)
	}
	call("node-a", agentproto.LifecycleResultPath+pending, string(stopReceipt), http.StatusConflict)
	if _, err := db.Exec("UPDATE relay_node_lifecycle SET lease_until=clock_timestamp()-interval '1 second' WHERE id=$1", pending); err != nil {
		t.Fatal(err)
	}
	call("node-a", agentproto.LifecycleClaimPath, "", http.StatusOK)
	if err := db.QueryRow("SELECT status FROM relay_node_lifecycle WHERE id=$1", pending).Scan(&status); err != nil || status != "unknown" {
		t.Fatalf("expired stale operation: %q (%v)", status, err)
	}
	// The unknown or finished lease must allow release processing.
	checkReleaseGuard(false)
	if _, matched, err := queueByID("stop", "node-a"); err != nil || !matched {
		t.Fatalf("new request for updated registration: matched=%t (%v)", matched, err)
	}
	if _, err := db.Exec("UPDATE memberships SET role='viewer' WHERE user_id='actor' AND project_id='managed'"); err != nil {
		t.Fatal(err)
	}
	if out := call("node-a", agentproto.LifecycleClaimPath, "", 200); !strings.Contains(out.Body.String(), `"work":null`) {
		t.Fatalf("revoked actor's operation was claimed: %s", out.Body)
	}
}
