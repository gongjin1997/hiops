package flow_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"hiops/internal/flow"
	"hiops/internal/keyring"
	"hiops/internal/store"
	"hiops/internal/testkit/sampleproduct"
)

// TestFlowP607RetryEventOrderBranchIsolationAndSkippedGuardPostgres verifies:
//  1. Retrying or resuming a failed deploy step records the operator's retry/resume
//     event strictly BEFORE the derived step "running" event in flow_events.seq order.
//  2. Retrying a single failed branch (a1) resets only its reachable skipped downstream
//     (a2), leaving an unrelated failed branch's skipped downstream (b2) and a join step
//     still blocked by b1 (join_ab) untouched with zero duplicate skipped events.
//  3. Retrying a skipped step directly while its upstream dependency is still failed is
//     rejected with HTTP 409 and writes zero flow_events rows.
//  4. Once a1 succeeds and b1 is retried, join_ab resets to pending and runs to completion.
func TestFlowP607RetryEventOrderBranchIsolationAndSkippedGuardPostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 0)

	nodeIDs := make([]string, 3)
	nodeToks := make([]string, 3)
	for i := range nodeIDs {
		var n struct {
			ID    string `json:"id"`
			Token string `json:"token"`
		}
		h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/nodes", map[string]any{
			"name":        "p607-retry-node-" + string(rune('1'+i)),
			"environment": "staging",
			"address":     "192.0.2." + string(rune('6'+i)) + "1",
		}, http.StatusCreated, &n)
		nodeIDs[i], nodeToks[i] = n.ID, n.Token
	}

	payload := []byte("p607-retry-order-payload")
	sum := sha256.Sum256(payload)
	artID := store.UID()
	if _, err := h.EnvDB().ExecContext(ctx, `INSERT INTO software_artifacts(
 id, project_id, app_id, artifact_type, name, version, filename, storage_kind, digest, size_bytes, body, created_by
) VALUES($1,$2,$3,'release','p607-svc','1.0.0','p607-svc.bin','inline',$4,$5,$6,'admin')`,
		artID, h.EnvID, h.EnvServer().LegacyAppID(), hex.EncodeToString(sum[:]), len(payload), payload); err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		VersionID string `json:"versionId"`
	}
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/configs", map[string]any{
		"name": "p607-retry-cfg", "environment": "staging", "content": "K=1\n",
	}, http.StatusCreated, &cfg)

	deployStep := func(key string, after []string, nodeIdx int) map[string]any {
		return map[string]any{
			"key": key, "kind": "deploy", "after": after,
			"release": map[string]any{
				"name": "p607-" + key, "application": "p607-svc", "environment": "staging",
				"artifactId": artID, "configVersionId": cfg.VersionID, "nodeIds": []string{nodeIDs[nodeIdx]},
			},
		}
	}
	var tpl struct {
		ID       string `json:"id"`
		Revision int    `json:"revision"`
	}
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/workflows/templates", map[string]any{
		"expectedRevision": 0,
		"spec": map[string]any{
			"name": "p607-two-branch-join",
			"steps": []map[string]any{
				deployStep("a1", []string{}, 0),
				deployStep("a2", []string{"a1"}, 0),
				deployStep("b1", []string{}, 1),
				deployStep("b2", []string{"b1"}, 1),
				deployStep("join_ab", []string{"a2", "b2"}, 2),
			},
		},
	}, http.StatusCreated, &tpl)

	resp := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/workflows/runs", map[string]any{
		"template": tpl.ID, "revision": tpl.Revision,
	}, map[string]string{"Idempotency-Key": "p607-order-" + store.UID()})
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("start workflow status=%d body=%s", resp.StatusCode, string(raw))
	}
	var started struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(raw, &started)
	runID := started.ID

	flowSvc := h.Server.FlowService()
	if err := flowSvc.AdvanceFlow(ctx, h.EnvID, runID); err != nil {
		t.Fatal(err)
	}
	// Fail both root deploy steps a1 and b1.
	wA1 := claimNode(t, h, nodeIDs[0], nodeToks[0])
	wB1 := claimNode(t, h, nodeIDs[1], nodeToks[1])
	if wA1 == nil || wB1 == nil {
		t.Fatalf("expected both a1 and b1 dispatched: a1=%v b1=%v", wA1, wB1)
	}
	reportNode(t, h, nodeIDs[0], nodeToks[0], wA1.TaskID, wA1.LeaseToken, "failed")
	reportNode(t, h, nodeIDs[1], nodeToks[1], wB1.TaskID, wB1.LeaseToken, "failed")
	// Advance until all downstream skipped steps settle and run terminates as failed.
	for range 3 {
		if err := flowSvc.AdvanceFlow(ctx, h.EnvID, runID); err != nil {
			t.Fatal(err)
		}
	}

	type flowEvt struct {
		Seq    int64  `json:"seq"`
		Step   string `json:"step"`
		Action string `json:"action"`
		Reason string `json:"reason"`
	}
	readDetail := func() (string, map[string]string, []flowEvt) {
		var det struct {
			Run    struct{ State string `json:"state"` } `json:"run"`
			Steps  []struct {
				Key   string `json:"key"`
				State string `json:"state"`
			} `json:"steps"`
			Events []flowEvt `json:"events"`
		}
		h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/workflows/runs/"+runID, nil, http.StatusOK, &det)
		st := map[string]string{}
		for _, s := range det.Steps {
			st[s.Key] = s.State
		}
		return det.Run.State, st, det.Events
	}

	rs, st, evtsBefore := readDetail()
	if rs != "failed" || st["a1"] != "failed" || st["a2"] != "skipped" || st["b1"] != "failed" || st["b2"] != "skipped" || st["join_ab"] != "skipped" {
		t.Fatalf("unexpected initial failure state: run=%s steps=%v", rs, st)
	}
	countStepAction := func(evts []flowEvt, step, action string) int {
		n := 0
		for _, ev := range evts {
			if ev.Step == step && ev.Action == action {
				n++
			}
		}
		return n
	}

	// Guard: directly retrying skipped step a2 while upstream a1 is still failed MUST 409 with zero events written.
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/workflows/runs/"+runID+"/actions/retry", map[string]any{
		"key": "a2", "reason": "尝试越过失败前置重试",
	}, http.StatusConflict, nil)
	rsAfterBad, _, evtsAfterBad := readDetail()
	if rsAfterBad != "failed" || len(evtsAfterBad) != len(evtsBefore) {
		t.Fatalf("skipped-with-failed-upstream retry mutated run: state=%s events=%d want %d", rsAfterBad, len(evtsAfterBad), len(evtsBefore))
	}

	// Single-step retry ONLY a1 -> must NOT reset unrelated b2 or blocked join_ab, and event order MUST be retry THEN running!
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/workflows/runs/"+runID+"/actions/retry", map[string]any{
		"key": "a1", "reason": "先修复分支 A",
	}, http.StatusOK, nil)
	rs, st, evtsAfterA1Retry := readDetail()
	if rs != "running" || st["a1"] != "running" || st["a2"] != "pending" || st["b1"] != "failed" || st["b2"] != "skipped" || st["join_ab"] != "skipped" {
		t.Fatalf("single-step retry a1 corrupted unrelated branch states: run=%s steps=%v", rs, st)
	}
	newEvts := evtsAfterA1Retry[len(evtsBefore):]
	if len(newEvts) != 2 || newEvts[0].Step != "a1" || newEvts[0].Action != "retry" || newEvts[1].Step != "a1" || newEvts[1].Action != "running" || newEvts[0].Seq >= newEvts[1].Seq {
		t.Fatalf("retry event order inverted (want retry before running): %+v", newEvts)
	}

	// Complete branch A (a1 -> a2). Unrelated b2 MUST still have only 1 skipped event (no churn!).
	wA1Retry := claimNode(t, h, nodeIDs[0], nodeToks[0])
	if wA1Retry == nil {
		t.Fatal("expected a1 retry work on node 0")
	}
	reportNode(t, h, nodeIDs[0], nodeToks[0], wA1Retry.TaskID, wA1Retry.LeaseToken, "succeeded")
	if err := flowSvc.AdvanceFlow(ctx, h.EnvID, runID); err != nil {
		t.Fatal(err)
	}
	wA2 := claimNode(t, h, nodeIDs[0], nodeToks[0])
	if wA2 == nil {
		t.Fatal("expected a2 dispatched after a1 succeeded")
	}
	reportNode(t, h, nodeIDs[0], nodeToks[0], wA2.TaskID, wA2.LeaseToken, "succeeded")
	if err := flowSvc.AdvanceFlow(ctx, h.EnvID, runID); err != nil {
		t.Fatal(err)
	}
	rs, st, evtsMid := readDetail()
	if rs != "failed" || st["a1"] != "succeeded" || st["a2"] != "succeeded" || st["b1"] != "failed" || st["b2"] != "skipped" || st["join_ab"] != "skipped" {
		t.Fatalf("unexpected state after branch A recovered: run=%s steps=%v", rs, st)
	}
	if c := countStepAction(evtsMid, "b2", "skipped"); c != 1 {
		t.Fatalf("unrelated b2 was churned into duplicate skipped events: count=%d", c)
	}
	if c := countStepAction(evtsMid, "join_ab", "skipped"); c != 1 {
		t.Fatalf("blocked join_ab was churned into duplicate skipped events: count=%d", c)
	}

	// Now retry b1 -> since a2 is already succeeded, BOTH b2 and join_ab MUST reset to pending!
	prevLen := len(evtsMid)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/workflows/runs/"+runID+"/actions/retry", map[string]any{
		"key": "b1", "reason": "再修复分支 B 并放行汇聚步骤",
	}, http.StatusOK, nil)
	rs, st, evtsAfterB1Retry := readDetail()
	if rs != "running" || st["b1"] != "running" || st["b2"] != "pending" || st["join_ab"] != "pending" {
		t.Fatalf("retrying b1 should reset b2 and join_ab to pending: run=%s steps=%v", rs, st)
	}
	b1New := evtsAfterB1Retry[prevLen:]
	if len(b1New) != 2 || b1New[0].Action != "retry" || b1New[1].Action != "running" || b1New[0].Seq >= b1New[1].Seq {
		t.Fatalf("b1 retry event order wrong: %+v", b1New)
	}
	// Finish b1 -> b2 -> join_ab -> run succeeded!
	wB1Retry := claimNode(t, h, nodeIDs[1], nodeToks[1])
	if wB1Retry == nil {
		t.Fatal("expected b1 retry work")
	}
	reportNode(t, h, nodeIDs[1], nodeToks[1], wB1Retry.TaskID, wB1Retry.LeaseToken, "succeeded")
	if err := flowSvc.AdvanceFlow(ctx, h.EnvID, runID); err != nil {
		t.Fatal(err)
	}
	wB2 := claimNode(t, h, nodeIDs[1], nodeToks[1])
	if wB2 == nil {
		t.Fatal("expected b2 dispatched after b1 succeeded")
	}
	reportNode(t, h, nodeIDs[1], nodeToks[1], wB2.TaskID, wB2.LeaseToken, "succeeded")
	if err := flowSvc.AdvanceFlow(ctx, h.EnvID, runID); err != nil {
		t.Fatal(err)
	}
	wJoin := claimNode(t, h, nodeIDs[2], nodeToks[2])
	if wJoin == nil {
		t.Fatal("expected join_ab dispatched after both a2 and b2 succeeded")
	}
	reportNode(t, h, nodeIDs[2], nodeToks[2], wJoin.TaskID, wJoin.LeaseToken, "succeeded")
	if err := flowSvc.AdvanceFlow(ctx, h.EnvID, runID); err != nil {
		t.Fatal(err)
	}
	rs, st, finalEvts := readDetail()
	if rs != "succeeded" || st["join_ab"] != "succeeded" {
		t.Fatalf("final run state=%s steps=%v", rs, st)
	}
	// Verify strictly monotonic seq across all events.
	seqs := make([]int64, len(finalEvts))
	for i, ev := range finalEvts {
		seqs[i] = ev.Seq
	}
	if !slices.IsSorted(seqs) {
		t.Fatalf("flow_events seq not sorted: %v", seqs)
	}
}

// TestFlowEncryptedConfigRevisionDecryptedDuringSaveAndAdvancePostgres verifies
// that workflow templates and AdvanceFlow pass Releases.CredentialKey to
// ReadReleasePayloadWithKey so encrypted release config revisions succeed end-to-end.
func TestFlowEncryptedConfigRevisionDecryptedDuringSaveAndAdvancePostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 0)
	credKey := h.Server.ReleaseService().CredentialKey
	if credKey == "" {
		t.Fatal("expected cluster harness to configure ReleaseService.CredentialKey")
	}
	var nodeOut struct {
		ID string `json:"id"`
	}
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/nodes", map[string]any{
		"name": "enc-cfg-node", "environment": "staging", "address": "192.0.2.91",
	}, http.StatusCreated, &nodeOut)

	payload := []byte("enc-cfg-artifact")
	sum := sha256.Sum256(payload)
	artID := store.UID()
	if _, err := h.EnvDB().ExecContext(ctx, `INSERT INTO software_artifacts(
 id, project_id, app_id, artifact_type, name, version, filename, storage_kind, digest, size_bytes, body, created_by
) VALUES($1,$2,$3,'release','enc-svc','1.0.0','enc-svc.bin','inline',$4,$5,$6,'admin')`,
		artID, h.EnvID, h.EnvServer().LegacyAppID(), hex.EncodeToString(sum[:]), len(payload), payload); err != nil {
		t.Fatal(err)
	}

	const fileID = "enc-flow-cfg"
	const verID = "enc-flow-cfg-v1"
	const plainText = "MODE=encrypted-ok\n"
	sealed, err := keyring.SealCredential(credKey, "config/"+fileID, plainText)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.EnvDB().ExecContext(ctx, `INSERT INTO config_files(id,appid,project_id,group_name,environment,file_name,file_kind,current_version)
 VALUES($1,$2,$3,'staging','staging','enc.conf','release',1)`, fileID, h.EnvServer().LegacyAppID(), h.EnvID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.EnvDB().ExecContext(ctx, `INSERT INTO config_file_revisions(file_id,revision,version_id,contents,content_encoding)
 VALUES($1,1,$2,$3,'sealed')`, fileID, verID, sealed); err != nil {
		t.Fatal(err)
	}

	var tpl struct {
		ID       string `json:"id"`
		Revision int    `json:"revision"`
	}
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/workflows/templates", map[string]any{
		"expectedRevision": 0,
		"spec": map[string]any{
			"name": "enc-cfg-flow",
			"steps": []map[string]any{{
				"key": "deploy_enc", "kind": "deploy", "after": []string{},
				"release": map[string]any{
					"name": "enc-release", "application": "enc-svc", "environment": "staging",
					"artifactId": artID, "configVersionId": verID, "nodeIds": []string{nodeOut.ID},
				},
			}},
		},
	}, http.StatusCreated, &tpl)

	resp := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/workflows/runs", map[string]any{
		"template": tpl.ID, "revision": tpl.Revision,
	}, map[string]string{"Idempotency-Key": "enc-run-" + store.UID()})
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("start encrypted-config workflow failed (%d): %s", resp.StatusCode, string(raw))
	}
	var run struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(raw, &run)

	if err := h.Server.FlowService().AdvanceFlow(ctx, h.EnvID, run.ID); err != nil {
		t.Fatal(err)
	}
	var stepState, configContent string
	if err := h.DB.QueryRowContext(ctx, `SELECT s.state, COALESCE(r.config_content,'')
 FROM flow_steps s LEFT JOIN release_records r ON r.id=s.release_id AND r.project_id=s.project_id
 WHERE s.project_id=$1 AND s.run_id=$2 AND s.key='deploy_enc'`, h.EnvID, run.ID).Scan(&stepState, &configContent); err != nil {
		t.Fatal(err)
	}
	if stepState != "running" || !strings.Contains(configContent, "MODE=encrypted-ok") {
		t.Fatalf("encrypted config deploy step did not materialize plaintext into release: state=%s hasPlain=%v", stepState, strings.Contains(configContent, "MODE=encrypted-ok"))
	}

	// Also verify schedule creation & binding validation decrypt the same sealed config via validateScheduledTarget.
	var sched flow.ScheduleRecord
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/schedules", map[string]any{
		"name":         "enc-cfg-schedule",
		"templateId":   tpl.ID,
		"revision":     tpl.Revision,
		"kind":         "once",
		"timezone":     "UTC",
		"localStart":   time.Now().UTC().Add(2 * time.Hour).Format(flow.ScheduleLocalLayout),
		"missedPolicy": "latest",
		"bindings": map[string]any{
			"deploy_enc": map[string]any{"configVersionId": verID},
		},
	}, http.StatusCreated, &sched)
	if sched.ID == "" || sched.State != "active" {
		t.Fatalf("expected active schedule with sealed config, got %+v", sched)
	}
}

// TestScheduleCompletedRejectsUpdatePostgres verifies that PUT /schedules/{id}
// rejects a completed one-shot schedule with HTTP 409 and preserves its state,
// matching 页面设计 7.14 and ChangeScheduleState.
func TestScheduleCompletedRejectsUpdatePostgres(t *testing.T) {
	a := newWeeklyAPI(t)
	ctx := t.Context()
	var tpl struct {
		ID       string
		Revision int
	}
	a.request(t, "POST", "/workflows/templates", "operator", "", map[string]any{
		"expectedRevision": 0,
		"spec":             flow.FlowSpec{Name: "一次任务防修改模板", Steps: []flow.FlowNode{{Key: "cp", Kind: "checkpoint"}}},
	}, 201, &tpl)
	start := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Minute)
	in := flow.ScheduleInput{
		Name: "已完成一次任务", TemplateID: tpl.ID, Revision: tpl.Revision, Kind: "once",
		Timezone: "UTC", LocalStart: start.Format(flow.ScheduleLocalLayout), MissedPolicy: "latest",
		Bindings: map[string]flow.ScheduleBinding{},
	}
	var created flow.ScheduleRecord
	a.request(t, "POST", "/schedules", "operator", "once-complete-create", in, 201, &created)
	if err := a.server.FlowService().ExecuteDueSchedule(ctx, "main", created.ID, start.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	// Completed one-shot schedule must reject PUT update with 409 and stay completed.
	updatedIn := in
	updatedIn.LocalStart = start.Add(24 * time.Hour).Format(flow.ScheduleLocalLayout)
	a.request(t, "PUT", "/schedules/"+created.ID, "operator", "", updatedIn, 409, nil)
	var detail struct {
		Schedule    flow.ScheduleRecord
		Occurrences []flow.ScheduleOccurrence
	}
	a.request(t, "GET", "/schedules/"+created.ID, "viewer", "", nil, 200, &detail)
	if detail.Schedule.State != "completed" || detail.Schedule.NextRunAt != nil || len(detail.Occurrences) != 1 {
		t.Fatalf("completed schedule was altered by rejected PUT: %+v", detail)
	}
}
