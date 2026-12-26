package k8s_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"hiops/internal/delivery/k8s"
	"hiops/internal/delivery/workflow"
	"hiops/internal/execution"
	"hiops/internal/testkit/sampleproduct"
)

const manifestV1 = `apiVersion: v1
kind: ConfigMap
metadata: {name: web-a-cfg}
data: {ver: v1}
---
apiVersion: apps/v1
kind: Deployment
metadata: {name: web-a}
spec:
  replicas: 1
  template:
    spec:
      containers: [{name: web-a, image: web-a:1}]
`

func rolloutInput(t *testing.T, h *sampleproduct.ClusterHarness, content string) json.RawMessage {
	t.Helper()
	rev, err := k8s.CreateManualRevision(t.Context(), h.DB, h.EnvID, "web-a", content, "", "tester")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(map[string]any{"serviceName": "web-a", "manifestRevisionId": rev.ID, "rolloutTimeoutSeconds": 3, "managedByWorkflow": true})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

type observedRollout struct {
	execution.StepExecutor
	results []execution.QueryResult
}

func (e *observedRollout) Query(ctx context.Context, req execution.QueryRequest) (execution.QueryResult, error) {
	res, err := e.StepExecutor.Query(ctx, req)
	e.results = append(e.results, res)
	return res, err
}

func newRolloutHarness(t *testing.T, serverURL string) *sampleproduct.ClusterHarness {
	t.Helper()
	h := sampleproduct.NewClusterHarness(t, 0)
	// Manual revisions require an existing container service in this environment.
	seedCatalogService(t, h, "rollout", "web-a", "container", h.EnvID)
	h.AllowLocalOutbound()
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/integrations/k8s_cluster", map[string]any{
		"enabled": true, "config": map[string]any{"apiServer": serverURL, "namespace": "b24-ns"},
		"credentials": map[string]any{"bearerToken": "test-only"},
	}, http.StatusOK, nil)
	return h
}

// The kernel starts its timer before Dispatch. Kubernetes starts its rollout
// timer after the last PATCH. Advance each deadline separately, without sleeps.
func TestB24P520RolloutDeadlinePostgres(t *testing.T) {
	ctx := t.Context()
	fake := newFakeK8sServer("test-only")
	defer fake.close()
	h := newRolloutHarness(t, fake.srv.URL)
	svc := h.Server.ExecutionService()
	executor, ok := svc.Registry.Get("containerDeploy")
	if !ok {
		t.Fatal("missing containerDeploy")
	}
	first, err := executor.Dispatch(ctx, execution.DispatchRequest{RunID: "previous", EnvID: h.EnvID, StepInput: rolloutInput(t, h, manifestV1)})
	if err != nil || first.Done {
		t.Fatalf("first dispatch: done=%v err=%v", first.Done, err)
	}
	ready, err := executor.Query(ctx, execution.QueryRequest{EnvID: h.EnvID, RunID: "previous", Receipt: first.Receipt})
	if err != nil || ready.Status != execution.StatusSucceeded {
		t.Fatalf("first rollout: %s err=%v", ready.Status, err)
	}
	previous, ok, err := k8s.LoadAppliedSnapshot(ctx, h.DB, h.EnvID, "web-a")
	if err != nil || !ok || previous.AppliedRunID != "previous" || len(previous.RenderedDocs) != 2 {
		t.Fatalf("missing previous snapshot: %v", err)
	}

	probe := &observedRollout{StepExecutor: executor}
	svc.Registry.MustRegister(probe)
	fake.setStallName("web-a", true)
	v2 := strings.Replace(manifestV1, "ver: v1", "ver: v2", 1) + "---\napiVersion: v1\nkind: Secret\nmetadata: {name: web-a-extra-v2}\n"
	run, err := svc.CreateRun(ctx, execution.CreateRunRequest{EnvID: h.EnvID, Kind: execution.KindDeliveryPlan, SourceRef: "proj",
		Steps: []execution.StepSpec{{Key: "web-a", ExecutorType: "containerDeploy", Input: rolloutInput(t, h, v2), Policy: execution.StepPolicy{TimeoutSeconds: 3}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = h.DB.Exec(`INSERT INTO delivery_v2_projects(id,env_id,name,product,scenario,status,execution_run_id)
        VALUES('proj',$1,'rollout','demo','deploy','running',$2)`, h.EnvID, run.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = h.DB.Exec(`INSERT INTO delivery_v2_plan_items(id,project_id,env_id,service_name,target_key,target_kind,action,execution_id,execution_step_id)
        VALUES('item','proj',$1,'web-a','container:web-a','container','upgrade',$2,$3)`, h.EnvID, run.ID, run.Steps[0].ID); err != nil {
		t.Fatal(err)
	}
	advance := func() execution.Target {
		t.Helper()
		if _, err := svc.AdvanceRun(ctx, run.ID); err != nil {
			t.Fatal(err)
		}
		run, err = svc.GetRun(ctx, h.EnvID, run.ID)
		if err != nil {
			t.Fatal(err)
		}
		return run.Steps[0].Targets[0]
	}
	project := func() workflow.Project {
		t.Helper()
		p, err := h.Server.WorkflowService().GetProject(ctx, h.EnvID, "proj")
		if err != nil || len(p.PlanItems) != 1 {
			t.Fatalf("read project: %v", err)
		}
		return p
	}
	checkObjects := func(version string, extra bool) {
		t.Helper()
		cm, ok := fake.currentObject("ConfigMap", "b24-ns", "web-a-cfg")
		if !ok || cm["data"].(map[string]any)["ver"] != version {
			t.Errorf("expected config %s", version)
		}
		if _, ok := fake.currentObject("Secret", "b24-ns", "web-a-extra-v2"); ok != extra {
			t.Errorf("expected extra secret present=%v", extra)
		}
		snap, ok, err := k8s.LoadAppliedSnapshot(ctx, h.DB, h.EnvID, "web-a")
		if err != nil || !ok || snap.RevisionID != previous.RevisionID || snap.RenderDigest != previous.RenderDigest || !snap.UpdatedAt.Equal(previous.UpdatedAt) {
			t.Errorf("previous snapshot changed: %v", err)
		}
	}

	target := advance()
	var receipt struct{ DeadlineUnixMilli int64 }
	if target.Deadline == nil || target.StartedAt == nil || target.Deadline.Sub(*target.StartedAt) != 3*time.Second || json.Unmarshal(target.Receipt, &receipt) != nil || receipt.DeadlineUnixMilli <= time.Now().UnixMilli() {
		t.Fatal("missing rollout deadlines")
	}
	t.Logf("dispatch start=%s target deadline=%s receipt deadline=%s", target.StartedAt.UTC(), target.Deadline.UTC(), time.UnixMilli(receipt.DeadlineUnixMilli).UTC())
	if _, err = h.DB.Exec(`UPDATE exec_targets SET deadline=clock_timestamp()-interval '1 second' WHERE id=$1`, target.ID); err != nil {
		t.Fatal(err)
	}
	target = advance()
	if len(probe.results) != 1 || probe.results[0].Done || probe.results[0].Status != execution.StatusRunning || receipt.DeadlineUnixMilli <= time.Now().UnixMilli() {
		t.Fatal("expected a pending Query before the rollout deadline")
	}
	mid := project()
	t.Logf("%s Query done=false target=%s step=%s run=%s project=%s item=%s attempt=%s error=%s", time.Now().UTC(), target.Status, run.Steps[0].Status, run.Status, mid.Status, mid.PlanItems[0].ExecutionStatus, target.Attempts[0].Status, target.ErrorMessage)
	if target.Status != execution.StatusUnconfirmed || run.Steps[0].Status != execution.StatusUnconfirmed || run.Status != execution.StatusUnconfirmed || target.FinishedAt != nil || run.FinishedAt != nil || target.Attempts[0].Status != execution.StatusRunning || mid.PlanItems[0].ExecutionStatus != execution.StatusUnconfirmed {
		t.Fatal("kernel or item finalized before the receipt deadline")
	}
	if mid.Status != workflow.StatusRunning {
		t.Errorf("project=%s while Query is pending and v2 is still deployed", mid.Status)
	}
	checkObjects("v2", true)

	if _, err = h.DB.Exec(`UPDATE exec_targets SET receipt_json=jsonb_set(receipt_json,'{deadlineUnixMilli}','1') WHERE id=$1`, target.ID); err != nil {
		t.Fatal(err)
	}
	// Even after expiry the scheduler and API must wait for Query to actually
	// apply v1 and remove the new object. Reads must not invoke the executor.
	syncProject := func() workflow.Project {
		t.Helper()
		if _, err := h.Server.WorkflowService().SyncActiveProjects(ctx, h.EnvID); err != nil {
			t.Fatal(err)
		}
		return project()
	}
	if p := syncProject(); p.Status != workflow.StatusRunning || len(probe.results) != 1 {
		t.Errorf("before rollback project=%s queries=%d", p.Status, len(probe.results))
	}
	checkObjects("v2", true)
	target = advance()
	end := project()
	var out k8s.ApplyResult
	t.Logf("%s target=%s step=%s run=%s project=%s item=%s error=%s", time.Now().UTC(), target.Status, run.Steps[0].Status, run.Status, end.Status, end.PlanItems[0].ExecutionStatus, target.ErrorMessage)
	if len(probe.results) != 2 || !probe.results[1].Done || target.Status != execution.StatusFailed || target.FinishedAt == nil ||
		target.Attempts[0].Status != execution.StatusFailed || run.Steps[0].Status != execution.StatusFailed || run.Status != execution.StatusFailed ||
		run.FinishedAt == nil || end.Status != workflow.StatusFailed || end.PlanItems[0].ExecutionStatus != execution.StatusFailed ||
		!strings.Contains(target.ErrorMessage, "滚动发布超时未就绪") || json.Unmarshal(target.Output, &out) != nil || !out.RolledBack {
		t.Fatal("rollout did not fail with full rollback")
	}
	advance()
	if p := syncProject(); p.PlanItems[0].LastError != target.ErrorMessage || len(probe.results) != 2 {
		t.Error("repeated synchronization lost the rollback error or repeated Query")
	}
	checkObjects("v1", false)
}

// Only the current, queryable attempt can defer a project's transition to failed.
func TestB24P520GuardPendingRollout(t *testing.T) {
	now := time.Now()
	receipt := json.RawMessage(`{"envId":"env","serviceName":"svc","runId":"run","managedByWorkflow":true,
        "deadlineUnixMilli":1,"workloads":[{"kind":"Deployment","name":"svc","namespace":"ns"}],
        "renderedDocs":[{"kind":"Deployment","metadata":{"name":"svc","namespace":"ns"}}]}`)
	makeRun := func() execution.Run {
		target := execution.Target{
			Status: execution.StatusUnconfirmed, TargetKind: execution.TargetContainer, ServiceName: "svc",
			ExternalRef: "k8s:env:svc:digest", Receipt: receipt, AttemptCount: 1,
			Attempts: []execution.Attempt{{AttemptNo: 1, ExternalRef: "k8s:env:svc:digest", Status: execution.StatusRunning}},
		}
		step := execution.Step{ExecutorType: "containerDeploy", Status: execution.StatusUnconfirmed, Targets: []execution.Target{target}}
		return execution.Run{ID: "run", EnvID: "env", Status: execution.StatusUnconfirmed, Steps: []execution.Step{step}}
	}
	if !k8s.HasPendingRollout(makeRun()) {
		t.Fatal("expired receipt still needs a terminal Query")
	}
	legacy := makeRun()
	legacy.Steps[0].Targets[0].Attempts[0].Status = execution.StatusUnconfirmed
	if !k8s.HasPendingRollout(legacy) {
		t.Fatal("open attempt with intact rollout receipt must survive a kernel restart")
	}
	for name, change := range map[string]func(*execution.Run){
		"terminal attempt": func(r *execution.Run) { r.Steps[0].Targets[0].Attempts[0].Status = execution.StatusFailed },
		"different job":    func(r *execution.Run) { r.Steps[0].Targets[0].Attempts[0].ExternalRef = "other" },
		"not a workload":   func(r *execution.Run) { r.Steps[0].Targets[0].TargetKind = execution.TargetHost },
		"lost reference":   func(r *execution.Run) { r.Steps[0].Targets[0].ExternalRef = "" },
		"invalid receipt":  func(r *execution.Run) { r.Steps[0].Targets[0].Receipt = json.RawMessage("{}") },
		"cancelled": func(r *execution.Run) {
			r.Steps[0].Targets[0].Receipt = json.RawMessage(strings.Replace(string(receipt), "{", `{"canceled":true,`, 1))
		},
		"finished":            func(r *execution.Run) { r.Steps[0].Targets[0].Attempts[0].FinishedAt = &now },
		"other attempt":       func(r *execution.Run) { r.Steps[0].Targets[0].AttemptCount++ },
		"other environment":   func(r *execution.Run) { r.EnvID = "other" },
		"other service":       func(r *execution.Run) { r.Steps[0].Targets[0].ServiceName = "other" },
		"other executor":      func(r *execution.Run) { r.Steps[0].ExecutorType = "script" },
		"manual intervention": func(r *execution.Run) { r.Status = execution.StatusManualIntervention },
		"failed":              func(r *execution.Run) { r.Status = execution.StatusFailed },
	} {
		run := makeRun()
		change(&run)
		if k8s.HasPendingRollout(run) {
			t.Errorf("%s was treated as a pending rollout", name)
		}
	}
}
