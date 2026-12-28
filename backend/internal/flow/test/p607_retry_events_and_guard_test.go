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
			"name":    "p607-retry-node-" + string(rune('1'+i)),
			"address": "192.0.2." + string(rune('6'+i)) + "1",
		}, http.StatusCreated, &n)
		nodeIDs[i], nodeToks[i] = n.ID, n.Token
	}

	payload := []byte("p607-retry-order-payload")
	sum := sha256.Sum256(payload)
	artID := store.UID()
	if _, err := h.EnvDB().ExecContext(ctx, `INSERT INTO software_artifacts(
 id, environment_id, app_id, artifact_type, name, version, filename, storage_kind, digest, size_bytes, body, created_by
) VALUES($1,$2,$3,'release','p607-svc','1.0.0','p607-svc.bin','inline',$4,$5,$6,'admin')`,
		artID, h.EnvID, h.EnvServer().LegacyAppID(), hex.EncodeToString(sum[:]), len(payload), payload); err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		VersionID string `json:"versionId"`
	}
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/configs", map[string]any{
		"name": "p607-retry-cfg", "content": "K=1\n",
	}, http.StatusCreated, &cfg)

	deployStep := func(key string, after []string, nodeIdx int) map[string]any {
		return map[string]any{
			"key": key, "kind": "deploy", "after": after,
			"release": map[string]any{
				"name": "p607-" + key, "application": "p607-svc",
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
	type interval struct{ StartedAt, EndedAt time.Time }
	var times map[string]interval
	readDetail := func() (string, map[string]string, []flowEvt) {
		var det struct {
			Run struct {
				State string `json:"state"`
			} `json:"run"`
			Steps []struct {
				Key                string `json:"key"`
				StartedAt, EndedAt time.Time
				State              string `json:"state"`
			} `json:"steps"`
			Events []flowEvt `json:"events"`
		}
		h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/workflows/runs/"+runID, nil, http.StatusOK, &det)
		times = map[string]interval{}
		st := map[string]string{}
		for _, s := range det.Steps {
			times[s.Key] = interval{s.StartedAt, s.EndedAt}
			switch s.State {
			case "pending", "skipped":
				if !s.StartedAt.IsZero() || !s.EndedAt.IsZero() {
					t.Fatalf("unstarted step contains times: %+v", s)
				}
			case "running", "waiting":
				if s.StartedAt.IsZero() || !s.EndedAt.IsZero() {
					t.Fatalf("active step timestamps: %+v", s)
				}
			case "failed", "succeeded":
				if s.StartedAt.IsZero() || s.EndedAt.Before(s.StartedAt) {
					t.Fatalf("terminal step timestamps: %+v", s)
				}
			}
			st[s.Key] = s.State
		}
		return det.Run.State, st, det.Events
	}

	rs, st, evtsBefore := readDetail()
	firstA, firstB := times["a1"], times["b1"]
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
	if times["a1"].StartedAt.Before(firstA.EndedAt) || times["b1"] != firstB {
		t.Fatalf("retry changed wrong interval: before=%v/%v after=%v", firstA, firstB, times)
	}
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
		"name": "enc-cfg-node", "address": "192.0.2.91",
	}, http.StatusCreated, &nodeOut)

	payload := []byte("enc-cfg-artifact")
	sum := sha256.Sum256(payload)
	artID := store.UID()
	if _, err := h.EnvDB().ExecContext(ctx, `INSERT INTO software_artifacts(
 id, environment_id, app_id, artifact_type, name, version, filename, storage_kind, digest, size_bytes, body, created_by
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
	if _, err := h.EnvDB().ExecContext(ctx, `INSERT INTO config_files(id,appid,environment_id,group_name,file_name,file_kind,current_version)
 VALUES($1,$2,$3,'staging','enc.conf','release',1)`, fileID, h.EnvServer().LegacyAppID(), h.EnvID); err != nil {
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
					"name": "enc-release", "application": "enc-svc",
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
 FROM flow_steps s LEFT JOIN release_records r ON r.id=s.release_id AND r.environment_id=s.environment_id
 WHERE s.environment_id=$1 AND s.run_id=$2 AND s.key='deploy_enc'`, h.EnvID, run.ID).Scan(&stepState, &configContent); err != nil {
		t.Fatal(err)
	}
	if stepState != "running" || !strings.Contains(configContent, "MODE=encrypted-ok") {
		t.Fatalf("encrypted config deploy step did not materialize plaintext into release: state=%s hasPlain=%v", stepState, strings.Contains(configContent, "MODE=encrypted-ok"))
	}

	// Also verify schedule creation & binding validation decrypt the same sealed config via validateBoundTargets.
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

	t.Run("manualBindingIntent", func(t *testing.T) {
		headers := map[string]string{"Idempotency-Key": "bound-run-" + store.UID()}
		const step = "deploy_enc"
		start := func(binding string, artifact string, nodes []string, want int) string {
			t.Helper()
			resp := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/workflows/runs", map[string]any{
				"template": tpl.ID, "revision": tpl.Revision,
				"bindings": map[string]any{binding: map[string]any{"artifactId": artifact, "nodeIds": nodes}},
			}, headers)
			defer resp.Body.Close()
			if resp.StatusCode != want {
				t.Fatalf("manual run = HTTP %d, want %d", resp.StatusCode, want)
			}
			if want >= 400 {
				var envelope struct {
					Error struct {
						Details struct{ Fields []struct{ Field string } }
					}
				}
				if want == http.StatusUnprocessableEntity {
					if err := json.NewDecoder(resp.Body).Decode(&envelope); err != nil || len(envelope.Error.Details.Fields) != 1 || envelope.Error.Details.Fields[0].Field != "bindings."+binding {
						t.Fatalf("bad binding path, got %+v, decode error %v", envelope, err)
					}
				}
				return ""
			}
			var result struct{ ID string }
			if err := json.NewDecoder(resp.Body).Decode(&result); err != nil || result.ID == "" {
				t.Fatalf("missing workflow run id, error %v", err)
			}
			return result.ID
		}
		start("ghost", artID, []string{nodeOut.ID}, http.StatusUnprocessableEntity)
		id := start(step, "  "+artID+" ", []string{" " + nodeOut.ID, "", nodeOut.ID}, http.StatusCreated)
		replayed := start(step, artID, []string{nodeOut.ID}, http.StatusOK)
		if replayed != id {
			t.Fatalf("different run IDs on retry: %s, %s", id, replayed)
		}
		start(step, "different", []string{nodeOut.ID}, http.StatusConflict)
		var stored flow.FlowTemplateSpec
		var execution []byte
		if err := h.DB.QueryRowContext(ctx, `SELECT execution_spec FROM flow_runs WHERE environment_id=$1 AND id=$2`, h.EnvID, id).Scan(&execution); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(execution, &stored); err != nil || len(stored.Steps) != 1 || stored.Steps[0].Release == nil {
			t.Fatalf("missing execution spec, error %v", err)
		}
		input := stored.Steps[0].Release
		if input.ArtifactID != artID || input.ConfigVersionID != verID || !slices.Equal(input.NodeIDs, []string{nodeOut.ID}) {
			t.Fatal("run did not retain the normalized overrides and fixed config")
		}
	})
}

// TestScheduleCompletedRejectsUpdatePostgres verifies that PUT /schedules/{id}
// rejects a completed one-shot schedule with HTTP 409 and preserves its state,
// matching 页面设计「定时任务」 and ChangeScheduleState.
func TestScheduleCompletedRejectsUpdatePostgres(t *testing.T) {
	a := newWeeklyAPI(t)
	ctx := t.Context()
	var tpl struct {
		ID       string
		Revision int
	}
	a.request(t, "POST", "/workflows/templates", "operator", "", map[string]any{
		"expectedRevision": 0,
		"spec":             flow.FlowTemplateSpec{Name: "一次任务防修改模板", Steps: []flow.FlowStepSpec{{Key: "cp", Kind: "checkpoint"}}},
	}, 201, &tpl)
	start := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Minute)
	in := flow.FlowScheduleCreateRequest{
		Name: "已完成一次任务", TemplateID: tpl.ID, Revision: tpl.Revision, Kind: "once",
		Timezone: "UTC", LocalStart: start.Format(flow.ScheduleLocalLayout), MissedPolicy: "latest",
		Bindings: map[string]flow.FlowScheduleBinding{},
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

// TestFlowSupersededRetryConflictAtomicityAndPreDispatchRecoveryPostgres verifies:
//  1. When a failed deploy step already created a release whose failed node(s) have
//     been superseded by a newer release (or blocked), retry and resume MUST return
//     HTTP 409, preserve the original run/step state and release_id, and create zero
//     extra release_records / release_tasks / flow_events (never falling back to a full
//     template re-release that replays already-succeeded nodes).
//  2. Multi-branch atomicity: when resume/retry spans a retryable branch (a1) and a
//     superseded branch (b1), the entire transaction rolls back cleanly — neither branch
//     commits partial retry releases or state resets; retrying only a1 still succeeds.
//  3. Pre-dispatch recoverable failure (release_id IS NULL, e.g. node temporarily offline
//     before AdvanceFlow created any release) still resets to pending and succeeds once
//     the node is re-enabled.
func TestFlowSupersededRetryConflictAtomicityAndPreDispatchRecoveryPostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 0)

	ids := make([]string, 4)
	toks := make([]string, 4)
	for i := range ids {
		var n struct {
			ID    string `json:"id"`
			Token string `json:"token"`
		}
		h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/nodes", map[string]any{
			"name":    "sup-node-" + string(rune('1'+i)),
			"address": "192.0.2." + string(rune('4'+i)) + "1",
		}, http.StatusCreated, &n)
		ids[i], toks[i] = n.ID, n.Token
	}

	payload := []byte("superseded-guard-payload")
	sum := sha256.Sum256(payload)
	artID := store.UID()
	if _, err := h.EnvDB().ExecContext(ctx, `INSERT INTO software_artifacts(
 id, environment_id, app_id, artifact_type, name, version, filename, storage_kind, digest, size_bytes, body, created_by
) VALUES($1,$2,$3,'release','sup-svc','1.0.0','sup-svc.bin','inline',$4,$5,$6,'admin')`,
		artID, h.EnvID, h.EnvServer().LegacyAppID(), hex.EncodeToString(sum[:]), len(payload), payload); err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		VersionID string `json:"versionId"`
	}
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/configs", map[string]any{
		"name": "sup-cfg", "content": "S=1\n",
	}, http.StatusCreated, &cfg)

	flowSvc := h.Server.FlowService()
	startRun := func(tplID string, rev int) string {
		t.Helper()
		resp := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/workflows/runs", map[string]any{
			"template": tplID, "revision": rev,
		}, map[string]string{"Idempotency-Key": "sup-run-" + store.UID()})
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("start run status=%d body=%s", resp.StatusCode, string(raw))
		}
		var out struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(raw, &out)
		if err := flowSvc.AdvanceFlow(ctx, h.EnvID, out.ID); err != nil {
			t.Fatal(err)
		}
		return out.ID
	}
	stepInfo := func(runID, key string) (string, string, string) {
		t.Helper()
		var rs, ss, rid string
		if err := h.DB.QueryRowContext(ctx, `SELECT r.state, s.state, COALESCE(s.release_id,'')
 FROM flow_runs r JOIN flow_steps s ON s.environment_id=r.environment_id AND s.run_id=r.id
 WHERE r.environment_id=$1 AND r.id=$2 AND s.key=$3`, h.EnvID, runID, key).Scan(&rs, &ss, &rid); err != nil {
			t.Fatal(err)
		}
		return rs, ss, rid
	}
	dbCounts := func(runID string) (releases, tasks, events int) {
		t.Helper()
		if err := h.DB.QueryRowContext(ctx, `SELECT
 (SELECT count(*) FROM release_records WHERE environment_id=$1),
 (SELECT count(*) FROM release_tasks WHERE release_id IN (SELECT id FROM release_records WHERE environment_id=$1)),
 (SELECT count(*) FROM flow_events WHERE environment_id=$1 AND run_id=$2)`, h.EnvID, runID).Scan(&releases, &tasks, &events); err != nil {
			t.Fatal(err)
		}
		return
	}

	// 1) Multi-branch template: branch A (a1 on node0+node1 -> a2), branch B (b1 on node2+node3 -> b2).
	var multiTpl struct {
		ID       string `json:"id"`
		Revision int    `json:"revision"`
	}
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/workflows/templates", map[string]any{
		"expectedRevision": 0,
		"spec": map[string]any{
			"name": "sup-multi-branch",
			"steps": []map[string]any{
				{"key": "a1", "kind": "deploy", "after": []string{}, "release": map[string]any{
					"name": "branch-a1", "application": "sup-app-a",
					"artifactId": artID, "configVersionId": cfg.VersionID, "nodeIds": []string{ids[0], ids[1]},
				}},
				{"key": "a2", "kind": "checkpoint", "after": []string{"a1"}},
				{"key": "b1", "kind": "deploy", "after": []string{}, "release": map[string]any{
					"name": "branch-b1", "application": "sup-app-b",
					"artifactId": artID, "configVersionId": cfg.VersionID, "nodeIds": []string{ids[2], ids[3]},
				}},
				{"key": "b2", "kind": "checkpoint", "after": []string{"b1"}},
			},
		},
	}, http.StatusCreated, &multiTpl)

	// Run A: on a1 (node0 ok, node1 fail); on b1 (node2 ok, node3 fail).
	runA := startRun(multiTpl.ID, multiTpl.Revision)
	for i, status := range []string{"succeeded", "failed", "succeeded", "failed"} {
		w := claimNode(t, h, ids[i], toks[i])
		if w == nil {
			t.Fatalf("runA missing work for node %d", i)
		}
		reportNode(t, h, ids[i], toks[i], w.TaskID, w.LeaseToken, status)
	}
	if err := flowSvc.AdvanceFlow(ctx, h.EnvID, runA); err != nil {
		t.Fatal(err)
	}
	rsA, ssA1, origRelA1 := stepInfo(runA, "a1")
	_, ssB1, origRelB1 := stepInfo(runA, "b1")
	if rsA != "failed" || ssA1 != "failed" || ssB1 != "failed" || origRelA1 == "" || origRelB1 == "" {
		t.Fatalf("unexpected runA state: run=%s a1=%s/%s b1=%s/%s", rsA, ssA1, origRelA1, ssB1, origRelB1)
	}

	// Supersede ONLY branch B (sup-app-b on node2 + node3) with a newer succeeded release!
	var bOnlyTpl struct {
		ID       string `json:"id"`
		Revision int    `json:"revision"`
	}
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/workflows/templates", map[string]any{
		"expectedRevision": 0,
		"spec": map[string]any{
			"name": "sup-b-supersede",
			"steps": []map[string]any{
				{"key": "b_new", "kind": "deploy", "after": []string{}, "release": map[string]any{
					"name": "b-newer", "application": "sup-app-b",
					"artifactId": artID, "configVersionId": cfg.VersionID, "nodeIds": []string{ids[2], ids[3]},
				}},
			},
		},
	}, http.StatusCreated, &bOnlyTpl)
	runB := startRun(bOnlyTpl.ID, bOnlyTpl.Revision)
	for _, i := range []int{2, 3} {
		w := claimNode(t, h, ids[i], toks[i])
		if w == nil {
			t.Fatalf("runB missing work for node %d", i)
		}
		reportNode(t, h, ids[i], toks[i], w.TaskID, w.LeaseToken, "succeeded")
	}
	if err := flowSvc.AdvanceFlow(ctx, h.EnvID, runB); err != nil {
		t.Fatal(err)
	}

	relBefore, taskBefore, evtBefore := dbCounts(runA)

	// 1a) Single-step retry on superseded b1 -> HTTP 409, zero DB writes, original release_id preserved!
	for _, ep := range []struct {
		path string
		body map[string]any
	}{
		{"/api/v1/environments/" + h.EnvID + "/workflows/runs/" + runA + "/actions/retry", map[string]any{"key": "b1"}},
		{"/api/v1/environments/" + h.EnvID + "/workflows/runs/" + runA + "/actions/retry", map[string]any{}},
	} {
		h.API(http.MethodPost, ep.path, ep.body, http.StatusConflict, nil)
		if err := flowSvc.AdvanceFlow(ctx, h.EnvID, runA); err != nil {
			t.Fatal(err)
		}
		relAfter, taskAfter, evtAfter := dbCounts(runA)
		curRun, curA1, curRelA1 := stepInfo(runA, "a1")
		_, curB1, curRelB1 := stepInfo(runA, "b1")
		_, curA2, _ := stepInfo(runA, "a2")
		_, curB2, _ := stepInfo(runA, "b2")
		if relAfter != relBefore || taskAfter != taskBefore || evtAfter != evtBefore ||
			curRun != "failed" || curA1 != "failed" || curB1 != "failed" || curA2 != "skipped" || curB2 != "skipped" ||
			curRelA1 != origRelA1 || curRelB1 != origRelB1 {
			t.Fatalf("rejected %s mutated state/DB (atomicity broken): rel %d->%d task %d->%d evt %d->%d run=%s a1=%s(%s) b1=%s(%s) a2=%s b2=%s",
				ep.path, relBefore, relAfter, taskBefore, taskAfter, evtBefore, evtAfter,
				curRun, curA1, curRelA1, curB1, curRelB1, curA2, curB2)
		}
	}

	// 1b) Selective retry of ONLY unaffected branch a1 MUST still succeed and retry ONLY failed node1 (R-04)!
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/workflows/runs/"+runA+"/actions/retry", map[string]any{"key": "a1"}, http.StatusOK, nil)
	if w := claimNode(t, h, ids[0], toks[0]); w != nil {
		t.Fatal("already-succeeded node0 must not receive retry task")
	}
	w1 := claimNode(t, h, ids[1], toks[1])
	if w1 == nil {
		t.Fatal("failed node1 should receive selective a1 retry task")
	}
	reportNode(t, h, ids[1], toks[1], w1.TaskID, w1.LeaseToken, "succeeded")
	if err := flowSvc.AdvanceFlow(ctx, h.EnvID, runA); err != nil {
		t.Fatal(err)
	}
	_, curA1, _ := stepInfo(runA, "a1")
	_, curA2, _ := stepInfo(runA, "a2")
	_, curB1, curRelB1 := stepInfo(runA, "b1")
	if curA1 != "succeeded" || curA2 != "waiting" || curB1 != "failed" || curRelB1 != origRelB1 {
		t.Fatalf("selective a1 retry unexpected states: a1=%s a2=%s b1=%s(%s)", curA1, curA2, curB1, curRelB1)
	}

	// 2) Pre-dispatch recoverable failure (release_id IS NULL): node disabled before AdvanceFlow -> fails with NULL release_id -> re-enable node -> retry succeeds!
	var preTpl struct {
		ID       string `json:"id"`
		Revision int    `json:"revision"`
	}
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/workflows/templates", map[string]any{
		"expectedRevision": 0,
		"spec": map[string]any{
			"name": "pre-dispatch-recoverable",
			"steps": []map[string]any{
				{"key": "d_pre", "kind": "deploy", "after": []string{}, "release": map[string]any{
					"name": "pre-fail", "application": "sup-app-pre",
					"artifactId": artID, "configVersionId": cfg.VersionID, "nodeIds": []string{ids[0]},
				}},
			},
		},
	}, http.StatusCreated, &preTpl)
	// Offline node0 right after template save so AdvanceFlow fails BEFORE creating any release record.
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/nodes/"+ids[0]+"/offline", nil, http.StatusOK, nil)
	runPre := startRun(preTpl.ID, preTpl.Revision)
	rsPre, ssPre, ridPre := stepInfo(runPre, "d_pre")
	if rsPre != "failed" || ssPre != "failed" || ridPre != "" {
		t.Fatalf("expected pre-dispatch failure with empty release_id, got run=%s step=%s rel=%q", rsPre, ssPre, ridPre)
	}
	// Re-enable node0, then retry -> must reset pending, create release, and succeed!
	if _, err := h.DB.ExecContext(ctx, `UPDATE node_agents SET disabled_at=NULL WHERE environment_id=$1 AND id=$2`, h.EnvID, ids[0]); err != nil {
		t.Fatal(err)
	}
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/workflows/runs/"+runPre+"/actions/retry", map[string]any{}, http.StatusOK, nil)
	if err := flowSvc.AdvanceFlow(ctx, h.EnvID, runPre); err != nil {
		t.Fatal(err)
	}
	wPre := claimNode(t, h, ids[0], toks[0])
	if wPre == nil {
		t.Fatal("expected recoverable pre-dispatch step to dispatch release on retry")
	}
	reportNode(t, h, ids[0], toks[0], wPre.TaskID, wPre.LeaseToken, "succeeded")
	if err := flowSvc.AdvanceFlow(ctx, h.EnvID, runPre); err != nil {
		t.Fatal(err)
	}
	if rs, ss, rid := stepInfo(runPre, "d_pre"); rs != "succeeded" || ss != "succeeded" || rid == "" {
		t.Fatalf("pre-dispatch retry did not recover cleanly: run=%s step=%s rel=%q", rs, ss, rid)
	}
}
