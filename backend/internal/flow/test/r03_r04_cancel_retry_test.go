package flow_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"testing"

	"hiops/internal/flow"
	"hiops/internal/store"
	"hiops/internal/testkit/sampleproduct"
)

func newTwoNodeFlow(t *testing.T) (*sampleproduct.ClusterHarness, []string, []string, flow.FlowRunStartRequest) {
	t.Helper()
	ctx := t.Context()
	h := sampleproduct.NewClusterHarness(t, 0)
	ids := make([]string, 2)
	toks := make([]string, 2)
	for i := range ids {
		var n struct {
			ID    string `json:"id"`
			Token string `json:"token"`
		}
		h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/nodes", map[string]any{
			"name": "r04-node-" + string(rune('1'+i)), "address": "192.0.2." + string(rune('5'+i)) + "1",
		}, http.StatusCreated, &n)
		ids[i], toks[i] = n.ID, n.Token
	}
	payload := []byte("r04-payload")
	sum := sha256.Sum256(payload)
	artID := store.UID()
	if _, err := h.EnvDB().ExecContext(ctx, `INSERT INTO software_artifacts(
 id, environment_id, artifact_type, name, version, filename, storage_kind, digest, size_bytes, body, created_by
) VALUES($1,$2,'release','r04-svc','1.0.0','r04-svc.bin','inline',$3,$4,$5,'admin')`,
		artID, h.EnvID, hex.EncodeToString(sum[:]), len(payload), payload); err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		VersionID string `json:"versionId"`
	}
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/configs", map[string]any{"name": "r04-cfg", "content": "A=1\n"}, http.StatusCreated, &cfg)
	var tpl struct {
		ID       string `json:"id"`
		Revision int    `json:"revision"`
	}
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/workflows/templates", map[string]any{
		"expectedRevision": 0,
		"spec": map[string]any{"name": "r04-flow", "steps": []map[string]any{
			{"key": "d1", "kind": "deploy", "after": []string{}, "release": map[string]any{
				"name": "r04-deploy", "application": "r04-svc",
				"artifactId": artID, "configVersionId": cfg.VersionID, "nodeIds": ids,
			}},
		}},
	}, http.StatusCreated, &tpl)
	return h, ids, toks, flow.FlowRunStartRequest{Template: tpl.ID, Revision: tpl.Revision}
}

func TestManualFlowBindingsUseTargetSetPostgres(t *testing.T) {
	h, ids, _, in := newTwoNodeFlow(t)
	submit := func(key string, req flow.FlowRunStartRequest, want int) string {
		t.Helper()
		resp := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/workflows/runs", req, map[string]string{"Idempotency-Key": key})
		defer resp.Body.Close()
		if resp.StatusCode != want {
			body, _ := io.ReadAll(resp.Body)
			t.Fatalf("%s got %d, want %d: %s", key, resp.StatusCode, want, body)
		}
		if want >= 400 {
			return ""
		}
		var result struct{ ID string }
		if err := json.NewDecoder(resp.Body).Decode(&result); err != nil || result.ID == "" {
			t.Fatalf("missing run id: %v", err)
		}
		return result.ID
	}
	in.Bindings = map[string]flow.FlowScheduleBinding{"d1": {NodeIDs: []string{ids[1], ids[0]}}}
	original := submit("two-nodes", in, 201)
	in.Bindings["d1"] = flow.FlowScheduleBinding{NodeIDs: ids}
	if again := submit("two-nodes", in, 200); again != original {
		t.Fatal("different order created another workflow")
	}
	in.Bindings["d1"] = flow.FlowScheduleBinding{NodeIDs: []string{" " + ids[0] + " ", ids[1], ids[0]}}
	if again := submit("two-nodes", in, 200); again != original {
		t.Fatal("retried intent created another workflow")
	}
	in.Bindings["d1"] = flow.FlowScheduleBinding{NodeIDs: ids[:1]}
	submit("two-nodes", in, 409)
	in.Bindings["d1"] = flow.FlowScheduleBinding{}
	submit("empty", in, 422)
	in.Bindings = map[string]flow.FlowScheduleBinding{"missing": {NodeIDs: ids}}
	submit("other-step", in, 422)
	var count int
	if err := h.DB.QueryRowContext(t.Context(), `SELECT count(*) FROM flow_runs WHERE environment_id=$1 AND template=$2`, h.EnvID, in.Template).Scan(&count); err != nil || count != 1 {
		t.Fatalf("created %d runs, want exactly one: %v", count, err)
	}
}

// R-03: cancelling a workflow cancels the release its deploy step has in flight.
// R-04: retrying a workflow re-sends only the nodes that failed.
func TestFlowCancelStopsReleaseAndRetryOnlyFailedNodesPostgres(t *testing.T) {
	ctx := context.Background()
	h, ids, toks, request := newTwoNodeFlow(t)
	flowSvc := h.Server.FlowService()
	start := func() string {
		resp := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/workflows/runs", request,
			map[string]string{"Idempotency-Key": "run-" + store.UID()})
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("start workflow (%d): %s", resp.StatusCode, raw)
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
	state := func(run string) (string, string, string) {
		var runState, stepState, rel string
		if err := h.DB.QueryRowContext(ctx, `SELECT r.state,s.state,COALESCE(s.release_id,'') FROM flow_runs r JOIN flow_steps s ON s.run_id=r.id AND s.environment_id=r.environment_id
 WHERE r.environment_id=$1 AND r.id=$2 AND s.key='d1'`, h.EnvID, run).Scan(&runState, &stepState, &rel); err != nil {
			t.Fatal(err)
		}
		return runState, stepState, rel
	}

	// R-04: node 1 succeeds, node 2 fails; the retry only goes to node 2.
	run := start()
	w1, w2 := claimNode(t, h, ids[0], toks[0]), claimNode(t, h, ids[1], toks[1])
	if w1 == nil || w2 == nil {
		t.Fatal("both nodes should get the first release")
	}
	reportNode(t, h, ids[0], toks[0], w1.TaskID, w1.LeaseToken, "succeeded")
	reportNode(t, h, ids[1], toks[1], w2.TaskID, w2.LeaseToken, "failed")
	if err := flowSvc.AdvanceFlow(ctx, h.EnvID, run); err != nil {
		t.Fatal(err)
	}
	if rs, ss, _ := state(run); rs != "failed" || ss != "failed" {
		t.Fatalf("after a failed node: run=%s step=%s", rs, ss)
	}
	_, _, firstRelease := state(run)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/workflows/runs/"+run+"/actions/retry", map[string]any{}, http.StatusOK, nil) // F-13: no reason needed
	rs, ss, retryRelease := state(run)
	if rs != "running" || ss != "running" || retryRelease == "" || retryRelease == firstRelease {
		t.Fatalf("retry should start a new release on the step: run=%s step=%s release=%s", rs, ss, retryRelease)
	}
	var targets int
	var operation, source string
	if err := h.DB.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM release_tasks WHERE release_id=r.id), r.operation, COALESCE(r.source_release_id,'')
 FROM release_records r WHERE r.id=$1`, retryRelease).Scan(&targets, &operation, &source); err != nil {
		t.Fatal(err)
	}
	if targets != 1 || operation != "retry" || source != firstRelease {
		t.Fatalf("retry release = %d targets, %s from %q; want 1 retry from %s", targets, operation, source, firstRelease)
	}
	if w := claimNode(t, h, ids[0], toks[0]); w != nil {
		t.Fatal("the node that already succeeded must not get the retry")
	}
	w2 = claimNode(t, h, ids[1], toks[1])
	if w2 == nil {
		t.Fatal("the failed node should get the retry")
	}
	// 第二次重试会替换步骤上一次的发布编号。前两次失败仍属于这次编排。
	reportNode(t, h, ids[1], toks[1], w2.TaskID, w2.LeaseToken, "failed")
	if err := flowSvc.AdvanceFlow(ctx, h.EnvID, run); err != nil {
		t.Fatal(err)
	}
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/workflows/runs/"+run+"/actions/retry", map[string]any{}, http.StatusOK, nil)
	if claimNode(t, h, ids[0], toks[0]) != nil {
		t.Fatal("successful node got another retry")
	}
	w2 = claimNode(t, h, ids[1], toks[1])
	if w2 == nil {
		t.Fatal("missing second retry")
	}
	reportNode(t, h, ids[1], toks[1], w2.TaskID, w2.LeaseToken, "succeeded")
	if err := flowSvc.AdvanceFlow(ctx, h.EnvID, run); err != nil {
		t.Fatal(err)
	}
	if rs, ss, _ := state(run); rs != "succeeded" || ss != "succeeded" {
		t.Fatalf("after the retry: run=%s step=%s", rs, ss)
	}
	var page struct {
		Total int
		Items []struct{ ID, Type string }
	}
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/executions", nil, http.StatusOK, &page)
	if page.Total != 1 || len(page.Items) != 1 || page.Items[0].ID != run || page.Items[0].Type != "workflow_run" {
		t.Errorf("one workflow with two retries must count once: %+v", page)
	}

	// R-03: cancel while the release is still queued; the release is cancelled and the run ends cancelled.
	run = start()
	_, _, rel := state(run)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/workflows/runs/"+run+"/actions/cancel", map[string]any{"reason": "不发了"}, http.StatusOK, nil)
	var relStatus string
	var cancelRequested bool
	if err := h.DB.QueryRowContext(ctx, `SELECT status,cancel_requested FROM release_records WHERE id=$1`, rel).Scan(&relStatus, &cancelRequested); err != nil {
		t.Fatal(err)
	}
	if !cancelRequested || relStatus != "cancelled" {
		t.Fatalf("cancelling the workflow should cancel its queued release: status=%s cancelRequested=%v", relStatus, cancelRequested)
	}
	if w := claimNode(t, h, ids[0], toks[0]); w != nil {
		t.Fatal("a node must not receive work from a cancelled workflow")
	}
	if err := flowSvc.AdvanceFlow(ctx, h.EnvID, run); err != nil {
		t.Fatal(err)
	}
	if rs, ss, _ := state(run); rs != "cancelled" || ss != "skipped" {
		t.Fatalf("after cancel: run=%s step=%s, want cancelled/skipped", rs, ss)
	}
	// A step cancelled after dispatch has elapsed time, unlike a branch
	// skipped before dispatch. The last step must end before its run.
	var ordered bool
	if err := h.DB.QueryRowContext(ctx, `SELECT coalesce(
 r.created_at<=s.started_at AND s.started_at<=s.ended_at AND s.ended_at<=r.ended_at, false)
 FROM flow_runs r JOIN flow_steps s ON (s.environment_id,s.run_id)=(r.environment_id,r.id)
 WHERE r.environment_id=$1 AND r.id=$2 AND s.key='d1'`, h.EnvID, run).Scan(&ordered); err != nil || !ordered {
		t.Fatalf("dispatched step lost its timing on cancellation: ordered=%v err=%v", ordered, err)
	}
}
