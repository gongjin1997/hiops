package legacyappmodel

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
)

func TestAppModelTerminalReconcileRestartsFromOwnedReceipts(t *testing.T) {
	first, other := modelDB(t), modelDB(t)
	seed := func(db *sql.DB, family, id string, row document) {
		t.Helper()
		body, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec("INSERT INTO liveops_deployment_doc(family,id,payload) VALUES($1,$2,$3)", family, id, body); err != nil {
			t.Fatal(err)
		}
	}
	read := func(db *sql.DB, family, id string) document {
		t.Helper()
		var raw []byte
		if err := db.QueryRow("SELECT payload FROM liveops_deployment_doc WHERE family=$1 AND id=$2", family, id).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		row, err := decodeDocument(raw)
		if err != nil {
			t.Fatal(err)
		}
		return row
	}
	expire := func(db *sql.DB) {
		t.Helper()
		if _, err := db.Exec("UPDATE liveops_deployment_doc SET payload=payload-'workerCheckedAt'"); err != nil {
			t.Fatal(err)
		}
	}
	for _, item := range []struct {
		db  *sql.DB
		app string
	}{{first, "app-a"}, {other, "app-b"}} {
		seed(item.db, modelGroupJobFamily, "run", document{"appId": item.app, "status": "running", "jobName": "old-run", "createBy": "operator", "subSubscribeId": "leaf",
			"groupMembers": []document{{"jobName": "alpha", "status": "running"}, {"jobId": "two", "status": "create"}}})
		seed(item.db, modelJobFamily, "one", document{"appId": item.app, "status": "timeout", "jobName": "alpha", "groupId": "old-run", "endDate": "original-receipt"})
		seed(item.db, modelJobFamily, "two", document{"appId": item.app, "status": "running", "groupId": "run"})
		seed(item.db, subscriptionFamily, "order", document{"appId": item.app, "status": "running", "createdBy": "operator", "type": "subscribe",
			"subSubscriptionId": "leaf", "jobId": "run", "attributes": document{"subscription_id": "top", "resource_hrns": []string{"resource"}}})
	}
	var calls atomic.Int32
	var receiptMu sync.Mutex
	var original []byte
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body document
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || r.Method != "POST" ||
			r.URL.Path != "/orders/top/result" || r.Header.Get("appid") != "app-a" ||
			r.Header.Get("userid") != "operator" || r.Header.Get("Idempotency-Key") != "subscription-result-order-2" {
			t.Error("result report escaped its bound order or identity")
			w.WriteHeader(400)
			return
		}
		attrs := objectField(body.objects("data")[0], "attributes")
		if attrs.string("status") != "2" || attrs.string("details") != "订购失败" || attrs["resource_hrns"] != nil {
			t.Error("incorrect terminal failure payload")
		}
		wire, _ := json.Marshal(body)
		receiptMu.Lock()
		defer receiptMu.Unlock()
		switch calls.Add(1) {
		case 1:
			original = wire
			w.WriteHeader(http.StatusAccepted)
		case 2:
			if string(wire) != string(original) {
				t.Error("retry changed the published payload")
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Error("already confirmed receipt was sent again")
			w.WriteHeader(400)
		}
	}))
	defer remote.Close()
	worker := func(db *sql.DB, env, app string, provider *Provider, allowed bool) error {
		return ReconcileEnvironment(t.Context(), db, env, app, provider, StorageSources{}, func(context.Context, string) (bool, error) {
			return allowed, nil
		}, nil)
	}
	if err := worker(first, "env-a", "app-a", nil, true); err != nil {
		t.Fatal(err)
	}
	if err := worker(other, "env-b", "app-b", nil, false); err != nil {
		t.Fatal(err)
	}
	group := read(first, modelGroupJobFamily, "run")
	if group.string("status") != "running" || group.objects("groupMembers")[0].string("status") != "timeout" ||
		group.objects("groupMembers")[0].string("endTime") != "original-receipt" ||
		read(other, modelGroupJobFamily, "run").objects("groupMembers")[0].string("status") != "running" {
		t.Fatal("receipt mapping, permission, or running child preservation failed")
	}
	if _, err := first.Exec(`UPDATE liveops_deployment_doc SET payload=jsonb_set(payload,'{status}','"success"')
	 WHERE family=$1 AND id='two' AND payload->>'appId'='app-a'`, modelJobFamily); err != nil {
		t.Fatal(err)
	}
	expire(first)
	newProvider := func() *Provider {
		t.Helper()
		p, err := NewProvider(remote.URL+"/orders", "", "test-token", "")
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	provider := newProvider()
	if err := worker(first, "env-a", "app-a", provider, true); err != nil {
		t.Fatal(err)
	}
	group = read(first, modelGroupJobFamily, "run")
	if group.string("status") != "fail" || group.objects("groupMembers")[1].string("status") != "success" || calls.Load() != 0 {
		t.Fatal("group was not reduced from both committed receipts before reporting")
	}
	if err := worker(first, "env-a", "app-a", provider, true); err == nil {
		t.Fatal("HTTP 202 accepted as terminal report")
	}
	sub := read(first, subscriptionFamily, "order")
	if sub.string("status") != "running" || sub.string("reportedKey") != "" || sub.string("reportStatus") != "2" {
		t.Fatal("uncertain report lost its persisted request")
	}
	// Simulate a lost response with an expired report attempt and a new process.
	if _, err := first.Exec(`UPDATE liveops_deployment_doc SET payload=payload || '{"reportAttempt":"old-attempt","reportAttemptAt":"2000-01-01T00:00:00Z"}'::jsonb
	 WHERE family=$1 AND id='order'`, subscriptionFamily); err != nil {
		t.Fatal(err)
	}
	expire(first)
	workerDone := make(chan error, 2)
	for range 2 {
		go func() { workerDone <- worker(first, "env-a", "app-a", newProvider(), true) }()
	}
	for range 2 {
		if err := <-workerDone; err != nil {
			t.Fatal(err)
		}
	}
	if err := worker(other, "env-b", "app-b", nil, true); err != nil {
		t.Fatal(err)
	}
	if err := worker(first, "env-a", "app-a", provider, true); err != nil {
		t.Fatal(err)
	}
	sub = read(first, subscriptionFamily, "order")
	if sub.string("status") != "fail" || sub.string("reportedKey") != "subscription-result-order-2" ||
		calls.Load() != 2 || read(other, subscriptionFamily, "order").string("status") != "running" {
		t.Fatal("confirmed report, duplicate protection, or environment isolation failed")
	}
	tx, err := first.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	_, err = updateRunFromMember(t.Context(), tx, "app-a", document{"jobId": "one", "groupId": "old-run", "status": "success"}, "late-receipt")
	if err != nil || tx.Commit() != nil {
		t.Fatal(err)
	}
	if got := read(first, modelGroupJobFamily, "run"); got.string("status") != "fail" ||
		got.objects("groupMembers")[0].string("status") != "timeout" || got.objects("groupMembers")[0].string("endTime") != "original-receipt" {
		t.Fatal("late receipt rewrote a terminal member or group")
	}
}

func TestAppModelIACLateReceiptUsesCurrentPhaseAndJID(t *testing.T) {
	db := modelDB(t)
	if _, err := db.Exec(`INSERT INTO liveops_deployment_doc(family,id,payload) VALUES
	 ($1,'parent','{"appid":"owned","status":"running"}'),
	 ($2,'child','{"appid":"owned","parentJobId":"parent","phase":"script","jid":"current","status":"running"}')`, iacJobFamily, iacSubJobFamily); err != nil {
		t.Fatal(err)
	}
	s := service{db: db}
	parent := document{"appid": "owned", "id": "parent"}
	receipt := document{"appid": "owned", "id": "child", "parentJobId": "parent", "phase": "file", "jid": "old", "status": "success"}
	if err := s.persistIACSubJob(t.Context(), parent, receipt, "running"); err != nil {
		t.Fatal(err)
	}
	var state, jid string
	if err := db.QueryRow("SELECT payload->>'status',payload->>'jid' FROM liveops_deployment_doc WHERE family=$1 AND id='child'", iacSubJobFamily).Scan(&state, &jid); err != nil || state != "running" || jid != "current" {
		t.Fatal("late file receipt advanced current script", err)
	}
	receipt["phase"], receipt["jid"] = "script", "current"
	if err := s.persistIACSubJob(t.Context(), parent, receipt, "running"); err != nil {
		t.Fatal(err)
	}
	receipt["status"] = "fail"
	if err := s.persistIACSubJob(t.Context(), parent, receipt, "running"); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow("SELECT payload->>'status' FROM liveops_deployment_doc WHERE family=$1 AND id='parent'", iacJobFamily).Scan(&state); err != nil || state != "success" {
		t.Fatal("current terminal receipt not preserved", err)
	}
}

func TestAppModelResourceOrderWaitsForOwnedDeploymentReceipt(t *testing.T) {
	db := modelDB(t)
	const app, id, job = "owned", "resource-stack", "model-job"
	taskID := resourceNetworkID(id, "deployApp")
	reportID := resourceNetworkID(id, "reportSubResult")
	if _, err := db.Exec(`INSERT INTO liveops_deployment_doc(family,id,payload) VALUES
	 ($1,$2,'{"appId":"owned","executor":"cloud-hwc","status":"running","providerPhase":"deployment-poll","deployAppId":"model","deployConfId":"conf","createBy":"operator"}'),
	 ($3,$4,'{"appId":"owned","opsId":"resource-stack","taskType":"deployApp","status":"running","execBody":{"appModuleId":"model","deployConfId":"conf","job_id":"model-job"}}'),
	 ($3,$5,'{"appId":"owned","opsId":"resource-stack","taskType":"reportSubResult","status":"create"}'),
	 ($6,$7,'{"appId":"owned","opsId":"resource-stack","amId":"model","status":"running"}')`,
		resourceOrderFamily, id, resourceTaskFamily, taskID, reportID, modelJobFamily, job); err != nil {
		t.Fatal(err)
	}
	worker := func() error {
		s := service{db: db}
		return s.checkHWCResourceDeployment(t.Context(), app, id)
	}
	read := func(family, id, key string) string {
		t.Helper()
		var result string
		if err := db.QueryRow("SELECT coalesce(payload->>$3,'') FROM liveops_deployment_doc WHERE family=$1 AND id=$2", family, id, key).Scan(&result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	setJob := func(scope, order, state, pause string) {
		t.Helper()
		if _, err := db.Exec(`UPDATE liveops_deployment_doc SET payload=payload || jsonb_build_object('appId',$3::text,
		 'opsId',$4::text,'status',$5::text,'stopScope',$6::text) WHERE family=$1 AND id=$2`, modelJobFamily, job, scope, order, state, pause); err != nil {
			t.Fatal(err)
		}
	}
	if err := worker(); err != nil || read(resourceTaskFamily, taskID, "status") != "running" ||
		read(resourceTaskFamily, reportID, "status") != "create" {
		t.Fatalf("creation/pending receipt advanced order: %v", err)
	}
	// Exercise the public stop/resume route while a deployment receipt is pending.
	mux := http.NewServeMux()
	Register(mux, db, func(next http.Handler) http.Handler { return next }, nil)
	call := appDeployFixture(t, mux)
	call("POST", ResourceStackPrefix+"/modifyStatckStatus", app, `{"stackId":"resource-stack","newStatus":"stop"}`, "200")
	if err := worker(); err != nil || read(resourceTaskFamily, taskID, "status") != "stop" {
		t.Fatalf("stopped resource stage changed on a poll: %v", err)
	}
	call("POST", ResourceStackPrefix+"/modifyStatckStatus", app, `{"stackId":"resource-stack","newStatus":"running"}`, "200")
	if read(resourceTaskFamily, taskID, "status") != "running" {
		t.Fatal("resume did not recover the pending receipt stage")
	}
	setJob(app, "other-stack", "success", "")
	if err := worker(); err == nil || read(resourceOrderFamily, id, "status") != "running" {
		t.Fatal("another stack's receipt was accepted")
	}
	setJob(app, id, "stop", "scheduler")
	if err := worker(); err != nil || read(resourceTaskFamily, taskID, "status") != "running" {
		t.Fatal("local scheduler stop was treated as confirmed provider terminal status", err)
	}
	setJob(app, id, "timeout", "")
	for range 2 {
		if err := worker(); err != nil {
			t.Fatal(err)
		}
	}
	if read(resourceOrderFamily, id, "status") != "timeout" ||
		read(resourceOrderFamily, id, "providerPhase") != "finished" ||
		read(resourceTaskFamily, taskID, "status") != "timeout" ||
		read(resourceTaskFamily, reportID, "providerPhase") != "no-subscription" {
		t.Fatal("terminal receipt did not atomically advance resource order and stage")
	}
	setJob(app, id, "success", "")
	if err := worker(); err != nil || read(resourceOrderFamily, id, "status") != "timeout" {
		t.Fatal("late confirmation rewrote the resource order", err)
	}
}

func TestAppModelReconcilesHistoricalGroupWithTerminalSnapshots(t *testing.T) {
	db := modelDB(t)
	const app, actor = "owned", "operator"
	seed := func(family, id string, payload document) {
		t.Helper()
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = db.Exec("INSERT INTO liveops_deployment_doc(family,id,payload) VALUES($1,$2,$3)", family, id, raw); err != nil {
			t.Fatal(err)
		}
	}
	type fixture struct {
		group           string
		snapshots, jobs []string
		pauseRoot       bool
		pauseJob        int
		foreignJob      int
		duplicateJob    bool
		historicalName  bool
		ambiguousName   bool
		differentName   bool
		expect          string
	}
	samples := []fixture{
		{group: "succeeded", snapshots: []string{"success", "SUCCESS"}, jobs: []string{"success", "success"}, historicalName: true, expect: "success"},
		{group: "failed", snapshots: []string{"stop", "fail", "success"}, jobs: []string{"stop", "fail", "success"}, expect: "fail"},
		{group: "stopped", snapshots: []string{"success", "stop"}, jobs: []string{"success", "stop"}, expect: "stop"},
		{group: "timed-out", snapshots: []string{"success", "timeout"}, jobs: []string{"success", "timeout"}, expect: "fail"},
		{group: "conflict", snapshots: []string{"success", "success"}, jobs: []string{"success", "fail"}, expect: "running"},
		{group: "conflict-with-new-receipt", snapshots: []string{"running", "success"}, jobs: []string{"fail", "stop"}, expect: "running"},
		{group: "missing-job", snapshots: []string{"success", "success"}, jobs: []string{"success", ""}, expect: "running"},
		{group: "pending-job", snapshots: []string{"success", "success"}, jobs: []string{"success", "running"}, expect: "running"},
		{group: "foreign-job", snapshots: []string{"success", "success"}, jobs: []string{"success", "success"}, foreignJob: 2, expect: "running"},
		{group: "paused-member", snapshots: []string{"success", "stop"}, jobs: []string{"success", "stop"}, pauseJob: 2, expect: "running"},
		{group: "paused-root", snapshots: []string{"success"}, jobs: []string{"success"}, pauseRoot: true, expect: "running"},
		{group: "duplicate-member", snapshots: []string{"success", "success"}, jobs: []string{"success", "success"}, duplicateJob: true, expect: "running"},
		{group: "empty-group", expect: "running"},
		{group: "ambiguous-name", snapshots: []string{"success"}, jobs: []string{"success"}, historicalName: true, ambiguousName: true, expect: "running"},
		{group: "identity-conflict", snapshots: []string{"success"}, jobs: []string{"success"}, differentName: true, expect: "running"},
	}
	for _, sample := range samples {
		members := make([]document, 0, len(sample.snapshots))
		runName := sample.group + "-name"
		run := document{"appId": app, "createBy": actor, "jobName": runName, "status": "running"}
		if sample.pauseRoot {
			run["stopScope"] = "scheduler"
		}
		for i, status := range sample.snapshots {
			jobID := sample.group + "-" + string(rune('a'+i))
			member := document{"jobId": jobID, "status": status, "amId": "model", "endTime": "2000-01-01 12:00:00"}
			job := document{"appId": app, "groupId": sample.group, "status": sample.jobs[i], "amId": "model"}
			if sample.historicalName && i == 0 {
				delete(member, "jobId")
				member["jobName"], job["jobName"], job["groupId"] = jobID+"-name", jobID+"-name", runName
			}
			if sample.duplicateJob && i == 1 {
				member["jobId"] = members[0]["jobId"]
			}
			if sample.ambiguousName {
				seed(modelJobFamily, jobID+"-another", job)
			}
			if sample.differentName {
				member["jobName"], job["jobName"] = "historical-name", "different-job"
			}
			if sample.foreignJob == i+1 {
				job["appId"] = "foreign"
			}
			if sample.pauseJob == i+1 {
				job["stopScope"] = "scheduler"
			}
			members = append(members, member)
			if sample.jobs[i] != "" {
				seed(modelJobFamily, jobID, job)
			}
		}
		run["groupMembers"] = members
		seed(modelGroupJobFamily, sample.group, run)
	}
	allow := func(context.Context, string) (bool, error) { return true, nil }
	read := func(id string) document {
		t.Helper()
		var raw []byte
		if err := db.QueryRow("SELECT payload FROM liveops_deployment_doc WHERE family=$1 AND id=$2", modelGroupJobFamily, id).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		row, err := decodeDocument(raw)
		if err != nil {
			t.Fatal(err)
		}
		return row
	}
	for round := range 2 {
		if err := ReconcileEnvironment(t.Context(), db, "fixture-env", app, nil, StorageSources{}, allow, nil); err != nil {
			t.Fatal(err)
		}
		for _, sample := range samples {
			t.Run(sample.group, func(t *testing.T) {
				row := read(sample.group)
				state := row.string("status")
				if state != sample.expect {
					t.Fatalf("round %d: status %q, want %q", round+1, state, sample.expect)
				}
				if terminalJob(state) != (row.string("endTime") != "" && row.string("endDate") != "") {
					t.Fatalf("round %d: group completion timestamps disagree with status %q", round+1, state)
				}
				members := row.objects("groupMembers")
				for i, status := range sample.snapshots {
					if terminalJob(status) && (members[i].string("status") != status ||
						members[i].string("endTime") != "2000-01-01 12:00:00") {
						t.Fatalf("round %d: terminal member snapshot changed", round+1)
					}
				}
				if sample.group == "conflict-with-new-receipt" && members[0].string("status") != "fail" {
					t.Fatalf("round %d: verified member was not saved while its sibling still needs review", round+1)
				}
			})
		}
	}
}
