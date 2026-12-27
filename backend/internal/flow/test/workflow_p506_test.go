package flow_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"hiops/internal/release"
	"hiops/internal/store"
	"hiops/internal/testkit/sampleproduct"
)

func claimNode(t *testing.T, h *sampleproduct.ClusterHarness, nodeID, token string) *release.ReleaseWork {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, h.HTTP.URL+"/agent/v1/claim", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-Node-ID", nodeID)
	resp, err := h.HTTP.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out struct {
		Work *release.ReleaseWork `json:"work"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return out.Work
}

func reportNode(t *testing.T, h *sampleproduct.ClusterHarness, nodeID, token, taskID, lease, status string) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"leaseToken": lease, "status": status, "progress": 100, "message": status})
	req, _ := http.NewRequest(http.MethodPost, h.HTTP.URL+"/agent/v1/tasks/"+taskID+"/report", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-Node-ID", nodeID)
	resp, err := h.HTTP.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("report %s returned %d", status, resp.StatusCode)
	}
}

// TestFlowP506BranchIsolationRetryAndDeliveryPlanPostgres verifies:
//   - ISS-03: DAG cycle detection rejects cyclic workflow templates
//   - Issue 30b: One branch failure does NOT block unrelated DAG branches; retry/resume recovers failed branch
//   - P5-06: Workflow step kind="delivery_plan" tracks a Track-2 delivery project to acceptance.
func TestFlowP506BranchIsolationRetryAndDeliveryPlanPostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 0)

	// Register 2 nodes.
	nodeIDs := make([]string, 2)
	nodeToks := make([]string, 2)
	for i := 0; i < 2; i++ {
		var n struct {
			ID    string `json:"id"`
			Token string `json:"token"`
		}
		h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/nodes", map[string]any{
			"name":    "flow-node-" + string(rune('1'+i)),
			"address": "192.0.2." + string(rune('2'+i)) + "1",
		}, http.StatusCreated, &n)
		nodeIDs[i] = n.ID
		nodeToks[i] = n.Token
	}

	// Prepare artifact + config version in staging.
	payload := []byte("flow-svc-payload-v1")
	sum := sha256.Sum256(payload)
	artID := store.UID()
	if _, err := h.EnvDB().ExecContext(ctx, `INSERT INTO software_artifacts(
 id, environment_id, app_id, artifact_type, name, version, filename, storage_kind, digest, size_bytes, body, created_by
) VALUES($1,$2,$3,'release','flow-svc','1.0.0','flow-svc.bin','inline',$4,$5,$6,'admin')`,
		artID, h.EnvID, h.EnvServer().LegacyAppID(), hex.EncodeToString(sum[:]), len(payload), payload); err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		VersionID string `json:"versionId"`
	}
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/configs", map[string]any{
		"name": "flow-cfg", "content": "MODE=ok\n",
	}, http.StatusCreated, &cfg)

	// 1) ISS-03: DAG cycle MUST be rejected!
	cycResp := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/workflows/templates", map[string]any{
		"expectedRevision": 0,
		"spec": map[string]any{
			"name": "cyclic-flow",
			"steps": []map[string]any{
				{"key": "a", "kind": "checkpoint", "after": []string{"b"}},
				{"key": "b", "kind": "checkpoint", "after": []string{"a"}},
			},
		},
	}, nil)
	_ = cycResp.Body.Close()
	if cycResp.StatusCode == http.StatusCreated {
		t.Fatal("expected cyclic workflow template to be rejected")
	}

	// 2) A host outside this environment is refused when the template is saved.
	foreignResp := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/workflows/templates", map[string]any{
		"expectedRevision": 0,
		"spec": map[string]any{
			"name": "foreign-host-flow",
			"steps": []map[string]any{
				{"key": "d1", "kind": "deploy", "after": []string{}, "release": map[string]any{
					"name": "foreign-deploy", "application": "flow-svc",
					"artifactId": artID, "configVersionId": cfg.VersionID, "nodeIds": []string{"nonexistent-foreign-node"},
				}},
			},
		},
	}, nil)
	_ = foreignResp.Body.Close()
	if foreignResp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("expected foreign host to be rejected with 422, got %d", foreignResp.StatusCode)
	}

	// 3) Issue 30b: 2 independent parallel branches (a1->a2 and b1->b2) + delivery_plan step!
	// Seed a Track-2 delivery project in running state first.
	dpID := store.UID()
	if _, err := h.DB.ExecContext(ctx, `INSERT INTO delivery_v2_projects(id, environment_id, name, product, scenario, status)
 VALUES($1,$2,'关联交付工程','sample-erp','deploy','running')`, dpID, h.EnvID); err != nil {
		t.Fatal(err)
	}

	var tpl struct {
		ID       string `json:"id"`
		Revision int    `json:"revision"`
	}
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/workflows/templates", map[string]any{
		"expectedRevision": 0,
		"spec": map[string]any{
			"name": "parallel-branch-isolation-flow",
			"steps": []map[string]any{
				{"key": "a1", "kind": "deploy", "after": []string{}, "release": map[string]any{
					"name": "branch-a1", "application": "flow-svc",
					"artifactId": artID, "configVersionId": cfg.VersionID, "nodeIds": []string{nodeIDs[0]},
				}},
				{"key": "a2", "kind": "deploy", "after": []string{"a1"}, "release": map[string]any{
					"name": "branch-a2", "application": "flow-svc",
					"artifactId": artID, "configVersionId": cfg.VersionID, "nodeIds": []string{nodeIDs[0]},
				}},
				{"key": "b1", "kind": "deploy", "after": []string{}, "release": map[string]any{
					"name": "branch-b1", "application": "flow-svc",
					"artifactId": artID, "configVersionId": cfg.VersionID, "nodeIds": []string{nodeIDs[1]},
				}},
				{"key": "b2", "kind": "deploy", "after": []string{"b1"}, "release": map[string]any{
					"name": "branch-b2", "application": "flow-svc",
					"artifactId": artID, "configVersionId": cfg.VersionID, "nodeIds": []string{nodeIDs[1]},
				}},
				{"key": "dp", "kind": "delivery_plan", "after": []string{"b2"}, "deliveryProjectId": dpID},
			},
		},
	}, http.StatusCreated, &tpl)

	var runCreated struct {
		ID string `json:"id"`
	}
	runResp := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/workflows/runs", map[string]any{
		"template": tpl.ID,
		"revision": tpl.Revision,
	}, map[string]string{"Idempotency-Key": "run-" + store.UID()})
	runRaw, _ := io.ReadAll(runResp.Body)
	_ = runResp.Body.Close()
	if runResp.StatusCode != http.StatusCreated {
		t.Fatalf("start workflow failed (%d): %s", runResp.StatusCode, string(runRaw))
	}
	_ = json.Unmarshal(runRaw, &runCreated)

	flowSvc := h.Server.FlowService()
	if err := flowSvc.AdvanceFlow(ctx, h.EnvID, runCreated.ID); err != nil {
		t.Fatalf("AdvanceFlow 1: %v", err)
	}
	// Fail a1 on node 0, succeed b1 on node 1!
	wA1 := claimNode(t, h, nodeIDs[0], nodeToks[0])
	wB1 := claimNode(t, h, nodeIDs[1], nodeToks[1])
	if wA1 == nil || wB1 == nil {
		t.Fatalf("expected both parallel roots a1 & b1 dispatched: a1=%v b1=%v", wA1, wB1)
	}
	reportNode(t, h, nodeIDs[0], nodeToks[0], wA1.TaskID, wA1.LeaseToken, "failed")
	reportNode(t, h, nodeIDs[1], nodeToks[1], wB1.TaskID, wB1.LeaseToken, "succeeded")

	// Advance: a2 MUST be skipped (depends on failed a1), while b2 MUST still launch on node 1!!
	if err := flowSvc.AdvanceFlow(ctx, h.EnvID, runCreated.ID); err != nil {
		t.Fatalf("AdvanceFlow 2: %v", err)
	}
	wB2 := claimNode(t, h, nodeIDs[1], nodeToks[1])
	if wB2 == nil {
		t.Fatal("expected independent branch b2 to STILL launch despite branch a1 failing (Issue 30b)!")
	}
	reportNode(t, h, nodeIDs[1], nodeToks[1], wB2.TaskID, wB2.LeaseToken, "succeeded")
	if err := flowSvc.AdvanceFlow(ctx, h.EnvID, runCreated.ID); err != nil {
		t.Fatalf("AdvanceFlow 3: %v", err)
	}
	// D-14: a failed delivery project can still be retried, so dp keeps waiting.
	if _, err := h.DB.ExecContext(ctx, `UPDATE delivery_v2_projects SET status='failed' WHERE id=$1`, dpID); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := flowSvc.AdvanceFlow(ctx, h.EnvID, runCreated.ID); err != nil {
			t.Fatalf("AdvanceFlow failed delivery %d: %v", i, err)
		}
	}
	var dpState, dpReason string
	var dpEvents int
	if err := h.DB.QueryRowContext(ctx, `SELECT state,reason,(SELECT count(*) FROM flow_events WHERE environment_id=$1 AND run_id=$2 AND step='dp')
 FROM flow_steps WHERE environment_id=$1 AND run_id=$2 AND key='dp'`, h.EnvID, runCreated.ID).Scan(&dpState, &dpReason, &dpEvents); err != nil {
		t.Fatal(err)
	}
	if dpState != "waiting" || !strings.Contains(dpReason, "重试或放弃") {
		t.Fatalf("failed delivery must keep the step waiting: state=%s reason=%s", dpState, dpReason)
	}
	if dpEvents != 2 {
		t.Fatalf("repeated advances must not repeat the waiting event: %d events", dpEvents)
	}
	// Accept referenced Track-2 delivery project -> dp step succeeds!
	if _, err := h.DB.ExecContext(ctx, `UPDATE delivery_v2_projects SET status='accepted' WHERE id=$1`, dpID); err != nil {
		t.Fatal(err)
	}
	if err := flowSvc.AdvanceFlow(ctx, h.EnvID, runCreated.ID); err != nil {
		t.Fatalf("AdvanceFlow 4: %v", err)
	}

	// Read run detail: b1, b2, dp MUST all be succeeded; a1=failed, a2=skipped, run=failed!
	readStates := func() (string, map[string]string) {
		var detail struct {
			Run   map[string]any   `json:"run"`
			Steps []map[string]any `json:"steps"`
		}
		h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/workflows/runs/"+runCreated.ID, nil, http.StatusOK, &detail)
		st := map[string]string{}
		for _, s := range detail.Steps {
			st[s["key"].(string)] = s["state"].(string)
		}
		return detail.Run["state"].(string), st
	}
	runState, stepStates := readStates()
	if runState != "failed" || stepStates["b1"] != "succeeded" || stepStates["b2"] != "succeeded" || stepStates["dp"] != "succeeded" || stepStates["a1"] != "failed" || stepStates["a2"] != "skipped" {
		t.Fatalf("unexpected branch isolation states: run=%s steps=%+v", runState, stepStates)
	}

	// 4) Retry from failure point via POST .../actions/retry -> ONLY a1 & a2 re-run; b1/b2/dp stay succeeded!
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/workflows/runs/"+runCreated.ID+"/actions/retry", map[string]any{
		"reason": "修复节点 0 后从失败处续跑",
	}, http.StatusOK, nil)
	var retryEvents int
	if err := h.DB.QueryRowContext(ctx, `SELECT count(*) FROM flow_events WHERE environment_id=$1 AND run_id=$2 AND action='retry'`, h.EnvID, runCreated.ID).Scan(&retryEvents); err != nil || retryEvents == 0 {
		t.Fatalf("the retry was not recorded: %d %v", retryEvents, err)
	}
	if err := flowSvc.AdvanceFlow(ctx, h.EnvID, runCreated.ID); err != nil {
		t.Fatalf("AdvanceFlow resume 1: %v", err)
	}
	wA1Retry := claimNode(t, h, nodeIDs[0], nodeToks[0])
	if wA1Retry == nil {
		t.Fatal("expected retried a1 task on node 0")
	}
	reportNode(t, h, nodeIDs[0], nodeToks[0], wA1Retry.TaskID, wA1Retry.LeaseToken, "succeeded")
	if err := flowSvc.AdvanceFlow(ctx, h.EnvID, runCreated.ID); err != nil {
		t.Fatalf("AdvanceFlow resume 2: %v", err)
	}
	wA2 := claimNode(t, h, nodeIDs[0], nodeToks[0])
	if wA2 == nil {
		t.Fatal("expected previously-skipped a2 to execute after a1 succeeded on resume")
	}
	reportNode(t, h, nodeIDs[0], nodeToks[0], wA2.TaskID, wA2.LeaseToken, "succeeded")
	if err := flowSvc.AdvanceFlow(ctx, h.EnvID, runCreated.ID); err != nil {
		t.Fatalf("AdvanceFlow resume 3: %v", err)
	}

	finalState, finalSteps := readStates()
	if finalState != "succeeded" {
		t.Fatalf("expected resumed workflow run to succeed, got run=%s steps=%+v", finalState, finalSteps)
	}
}
