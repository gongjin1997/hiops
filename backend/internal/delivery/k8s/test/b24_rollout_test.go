package k8s_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"hiops/internal/delivery/k8s"
	"hiops/internal/delivery/site"
	"hiops/internal/delivery/workflow"
	"hiops/internal/deploy/step"
	"hiops/internal/execution"
	"hiops/internal/testkit"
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

	rev := sampleproduct.SeedActiveManifest(t, h, h.EnvID, "web-a", "rollout", "rollout", content)
	raw, err := json.Marshal(map[string]any{"product": "rollout", "serviceName": "web-a", "manifestRevisionId": rev.ID, "rolloutTimeoutSeconds": 3})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// Standalone template steps carry no project snapshot. Workflow tests bind
// an actual sealed snapshot and plan before the first dispatch.
func managedInput(t *testing.T, raw json.RawMessage, project string) json.RawMessage {
	t.Helper()
	data := map[string]any{"versionId": "rollout", "version": "rollout"}
	if err := json.Unmarshal(raw, &data); err != nil {
		t.Fatal(err)
	}
	data["managedByWorkflow"], data["paramSnapshotId"] = true, project
	input, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	return input
}

func bindRollout(t *testing.T, h *sampleproduct.ClusterHarness, run, step string, input json.RawMessage) {
	t.Helper()
	var in struct {
		ParamSnapshotID, VersionID, Version, ManifestRevisionID string
		Replicas                                                int
		Spec                                                    json.RawMessage
	}
	in.Spec = json.RawMessage(`{}`)
	if err := json.Unmarshal(input, &in); err != nil {
		t.Fatal(err)
	}
	project := in.ParamSnapshotID
	enc, digest, err := site.SealSnapshotValues(h.Server.Sites.CredentialKey, project, map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := h.DB.ExecContext(t.Context(), q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO delivery_v2_projects(id,environment_id,name,product,scenario,status,execution_run_id,param_snapshot_id)
 VALUES($1,$2,'rollout','rollout','deploy','running',$3,$1)`, project, h.EnvID, run)
	exec(`INSERT INTO delivery_v2_param_snapshots(id,project_id,digest,values_enc) VALUES($1,$1,$2,$3)`, project, digest, enc)
	exec(`INSERT INTO delivery_v2_plan_items(id,project_id,environment_id,service_name,target_key,target_kind,action,execution_id,execution_step_id,to_version_id,to_version,manifest_revision_id,replicas,spec,param_snapshot_id)
 VALUES($1,$1,$2,'web-a','container:rollout/web-a','container','install',$3,$4,$5,$6,$7,$8,$9,$1)`, project, h.EnvID, run, step, in.VersionID, in.Version, in.ManifestRevisionID, max(in.Replicas, 1), in.Spec)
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
	if _, err := h.DB.ExecContext(t.Context(), `INSERT INTO delivery_product_versions(id,product,version,manifest_sha256) VALUES('rollout','rollout','rollout','x');
 INSERT INTO delivery_version_services(id,version_id,service_name,deploy_mode) VALUES('rollout','rollout','web-a','container')`); err != nil {
		t.Fatal(err)
	}
	h.AllowLocalOutbound()
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/integrations/k8s_cluster", map[string]any{
		"enabled": true, "config": map[string]any{"apiServer": serverURL, "namespace": "b24-ns"},
		"credentials": map[string]any{"bearerToken": "test-only"},
	}, http.StatusOK, nil)
	return h
}

func TestContainerRolloutLimitPostgres(t *testing.T) {
	cluster := sampleproduct.NewKubernetes(t, "test-only")
	h := newRolloutHarness(t, cluster.URL())
	executor, ok := h.Server.Execution.Registry.Get("containerDeploy")
	if !ok {
		t.Fatal("missing containerDeploy")
	}
	var input step.ContainerDeploy
	if err := json.Unmarshal(rolloutInput(t, h, manifestV1), &input); err != nil {
		t.Fatal(err)
	}
	check := func(run string, service, want int) {
		t.Helper()
		input.RolloutTimeoutSeconds = service
		raw, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now().UnixMilli()
		result, q, err := dispatchRollout(t, executor, h.EnvID, run, raw)
		if err != nil || result.Done {
			t.Fatalf("%s: dispatch done=%v err=%v", run, result.Done, err)
		}
		var receipt struct {
			Deadline int64 `json:"deadlineUnixMilli"`
		}
		if err := json.Unmarshal(q.Receipt, &receipt); err != nil {
			t.Fatal(err)
		}
		issued := receipt.Deadline - int64(want)*1000
		if issued < start || issued > time.Now().UnixMilli() {
			t.Errorf("%s: want %d seconds from dispatch, got %d ms from start", run, want, receipt.Deadline-start)
		}
	}
	check("omitted", 0, 600)
	set := func(limit, status int) {
		t.Helper()
		h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/integrations/k8s_cluster", map[string]any{
			"enabled": true, "config": map[string]any{"apiServer": cluster.URL(), "namespace": "b24-ns", "rolloutTimeoutSeconds": limit},
		}, status, nil)
	}
	set(30, http.StatusOK)
	check("cluster", 0, 30)
	check("short-step", 3, 3)
	check("product-default", 600, 30)
	set(15, http.StatusOK)
	check("redispatch", 600, 15)
	set(-1, http.StatusUnprocessableEntity)
	set(86401, http.StatusUnprocessableEntity)
	check("unchanged", 0, 15)
}

// The kernel starts its timer before Dispatch. Kubernetes starts its rollout
// timer after the last PATCH. Advance each deadline separately, without sleeps.
func TestB24P520RolloutDeadlinePostgres(t *testing.T) {
	ctx := t.Context()
	fake := sampleproduct.NewKubernetes(t, "test-only")
	h := newRolloutHarness(t, fake.URL())
	svc := h.Server.Execution
	executor, ok := svc.Registry.Get("containerDeploy")
	if !ok {
		t.Fatal("missing containerDeploy")
	}
	first, q, err := dispatchRollout(t, executor, h.EnvID, "previous", rolloutInput(t, h, manifestV1))
	if err != nil || first.Done {
		t.Fatalf("first dispatch: done=%v err=%v", first.Done, err)
	}
	checkOtherRollout(t, executor, q)
	ready, err := executor.Query(ctx, q)
	if err != nil || ready.Status != execution.StatusSucceeded {
		t.Fatalf("first rollout: %s err=%v", ready.Status, err)
	}
	previous, ok, err := k8s.LoadAppliedSnapshot(ctx, h.DB, h.EnvID, "rollout", "web-a")
	if err != nil || !ok || previous.AppliedRunID != "previous" || len(previous.RenderedDocs) != 2 {
		t.Fatalf("missing previous snapshot: %v", err)
	}

	probe := &observedRollout{StepExecutor: executor}
	svc.Registry.MustRegister(probe)
	fake.SetStallName("web-a", true)
	v2 := strings.Replace(manifestV1, "ver: v1", "ver: v2", 1) + "---\napiVersion: v1\nkind: Secret\nmetadata: {name: web-a-extra-v2}\n"
	run, err := svc.CreateRun(ctx, execution.CreateRunRequest{EnvID: h.EnvID, Kind: execution.KindDeliveryPlan, SourceRef: "proj",
		Steps: []execution.StepSpec{{Key: "web-a", ExecutorType: "containerDeploy", Input: managedInput(t, rolloutInput(t, h, v2), "proj"), Policy: execution.StepPolicy{TimeoutSeconds: 3}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	bindRollout(t, h, run.ID, run.Steps[0].ID, run.Steps[0].Input)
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
		p, err := h.Server.Workflows.GetProject(ctx, h.EnvID, "proj")
		if err != nil || len(p.PlanItems) != 1 {
			t.Fatalf("read project: %v", err)
		}
		return p
	}
	checkObjects := func(version string, extra bool) {
		t.Helper()
		cm, ok := fake.Object("ConfigMap", "b24-ns", "web-a-cfg")
		if !ok || cm["data"].(map[string]any)["ver"] != version {
			t.Errorf("expected config %s", version)
		}
		if _, ok := fake.Object("Secret", "b24-ns", "web-a-extra-v2"); ok != extra {
			t.Errorf("expected extra secret present=%v", extra)
		}
		snap, ok, err := k8s.LoadAppliedSnapshot(ctx, h.DB, h.EnvID, "rollout", "web-a")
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
		if err := h.Server.Workflows.SyncActiveProjects(ctx, h.EnvID); err != nil {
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
	receipt := json.RawMessage(`{"envId":"env","product":"rollout","serviceName":"svc","runId":"run","managedByWorkflow":true,
        "targetId":"t","attemptNo":1,"revisionId":"rv","renderDigest":"digest","submitted":[{"key":"Deployment/ns/svc","definition":"submitted"}],
        "deadlineUnixMilli":1,"workloads":[{"kind":"Deployment","name":"svc","namespace":"ns"}],
        "renderedDocs":[{"kind":"Deployment","metadata":{"name":"svc","namespace":"ns"}}]}`)
	makeRun := func() execution.Run {
		target := execution.Target{
			ID: "t", TargetKey: "container:rollout/svc", Status: execution.StatusUnconfirmed, TargetKind: execution.TargetContainer, ServiceName: "svc",
			ExternalRef: "k8s:env:svc:digest", Receipt: receipt, AttemptCount: 1,
			Attempts: []execution.Attempt{{AttemptNo: 1, ExternalRef: "k8s:env:svc:digest", Status: execution.StatusRunning}},
		}
		step := execution.Step{ExecutorType: "containerDeploy", Status: execution.StatusUnconfirmed, Targets: []execution.Target{target},
			Input: json.RawMessage(`{"product":"rollout","serviceName":"svc","manifestRevisionId":"rv","managedByWorkflow":true}`)}
		return execution.Run{ID: "run", EnvID: "env", Status: execution.StatusUnconfirmed, Steps: []execution.Step{step}}
	}
	if !k8s.HasPendingRollout(makeRun()) {
		t.Fatal("expired receipt still needs a terminal Query")
	}
	waiting := makeRun()
	waiting.Steps[0].Targets[0].Attempts[0].Status = execution.StatusUnconfirmed
	if !k8s.HasPendingRollout(waiting) {
		t.Fatal("open attempt with intact rollout receipt must survive a kernel restart")
	}
	for name, change := range map[string]func(*execution.Run){
		"another target": func(r *execution.Run) { r.Steps[0].Targets[0].ID = "old" },
		"old receipt": func(r *execution.Run) {
			target := &r.Steps[0].Targets[0]
			target.AttemptCount++
			target.Attempts[0].AttemptNo++
		},
		"other revision": func(r *execution.Run) {
			r.Steps[0].Input = json.RawMessage(`{"product":"rollout","serviceName":"svc","manifestRevisionId":"other","managedByWorkflow":true}`)
		},
		"other reference": func(r *execution.Run) {
			target := &r.Steps[0].Targets[0]
			target.ExternalRef = "old"
			target.Attempts[0].ExternalRef = "old"
		},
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

// A successful PATCH followed by a failed storage write must be recoverable
// through Query. Sending the manifest again is a second external action.
func TestContainerSnapshotRetryWithoutReapplyPostgres(t *testing.T) {
	for _, kind := range []string{execution.KindTemplate, execution.KindDeliveryPlan} {
		t.Run(kind, func(t *testing.T) {
			ctx := t.Context()
			fake := sampleproduct.NewKubernetes(t, "test-only")
			h := newRolloutHarness(t, fake.URL())
			svc := h.Server.Execution
			cfg, _, _ := strings.Cut(manifestV1, "---")
			patches := fake.Writes
			managed := kind == execution.KindDeliveryPlan
			var in map[string]any
			if err := json.Unmarshal(rolloutInput(t, h, cfg), &in); err != nil {
				t.Fatal(err)
			}
			in["managedByWorkflow"], in["product"], in["replicas"], in["spec"] = managed, "rollout", 3, map[string]string{"setting": "a"}
			input, err := json.Marshal(in)
			if err != nil {
				t.Fatal(err)
			}
			project := ""
			if managed {
				project = "snapshot-retry"
				input = managedInput(t, input, project)
			}
			run, err := svc.CreateRun(ctx, execution.CreateRunRequest{EnvID: h.EnvID, Kind: kind, SourceRef: project, Steps: []execution.StepSpec{{Key: "web-a", ExecutorType: "containerDeploy", Input: input, Policy: execution.StepPolicy{RetryCount: 2}}}})
			if err != nil {
				t.Fatal(err)
			}
			if managed {
				bindRollout(t, h, run.ID, run.Steps[0].ID, input)
			}
			restore := testkit.SkipWrite(t, h.DB, "UPDATE OR INSERT", "delivery_k8s_applied_snapshots")
			read := func() execution.Run {
				t.Helper()
				got, err := svc.GetRun(ctx, h.EnvID, run.ID)
				if err != nil {
					t.Fatal(err)
				}
				return got
			}
			before := patches()
			_, err = svc.AdvanceRun(ctx, run.ID)
			restore()
			if err != nil {
				t.Fatal(err)
			}
			waiting := read()
			tgt := waiting.Steps[0].Targets[0]
			if waiting.Status != execution.StatusUnconfirmed || tgt.Status != execution.StatusUnconfirmed || tgt.ExternalRef == "" || tgt.FinishedAt != nil || k8s.HasPendingRollout(waiting) != managed {
				t.Fatalf("pending run=%s target=%s ref=%q pollable=%t", waiting.Status, tgt.Status, tgt.ExternalRef, k8s.HasPendingRollout(waiting))
			}
			if managed {
				if err := h.Server.Workflows.SyncExecution(ctx, h.EnvID, project); err != nil {
					t.Fatal(err)
				}
				var status string
				if err := h.DB.QueryRowContext(ctx, "SELECT status FROM delivery_v2_projects WHERE id=$1", project).Scan(&status); err != nil || status != workflow.StatusRunning {
					t.Fatalf("pending project=%s err=%v", status, err)
				}
			}
			// Drop all in-memory state before polling. A receipt with a different
			// owner or a different frozen revision must not update the snapshot.
			executor := &k8s.ContainerDeployExecutor{DB: h.DB, SiteService: h.Server.Sites}
			reg := execution.NewRegistry()
			reg.MustRegister(executor)
			wf := h.Server.Workflows
			svc = execution.NewService(execution.Options{DB: h.DB, Registry: reg, OnTargetsTerminal: wf.ApplyTargetResultsTx, OnRunTerminal: wf.ApplyRunTerminalTx})
			checkOtherRollout(t, executor, waiting.QueryRequest(&waiting.Steps[0], &tgt))
			if _, found, err := k8s.LoadAppliedSnapshot(ctx, h.DB, h.EnvID, "rollout", "web-a"); err != nil || found {
				t.Fatalf("unexpected snapshot before recovery: %t %v", found, err)
			}
			for range 2 {
				if _, err := svc.AdvanceRun(ctx, run.ID); err != nil {
					t.Fatal(err)
				}
			}
			after := read()
			tgt = after.Steps[0].Targets[0]
			var ok bool
			if err := h.DB.QueryRowContext(ctx, `SELECT s.applied_run_id=$2 AND i.last_execution_id=$2 AND s.render_digest=i.artifact_digest AND i.running_replicas=3
 AND (NOT $3 OR i.param_snapshot_digest=(SELECT digest FROM delivery_v2_param_snapshots WHERE id='snapshot-retry')) AND i.running_spec='{"setting":"a"}'
 FROM delivery_k8s_applied_snapshots s JOIN delivery_live_inventory i USING(environment_id,service_name)
 WHERE s.environment_id=$1 AND s.service_name='web-a'`, h.EnvID, run.ID, managed).Scan(&ok); err != nil || !ok {
				t.Fatalf("recovered=%t err=%v", ok, err)
			}
			if after.Status != execution.StatusSucceeded || tgt.AttemptCount != 1 || len(tgt.Attempts) != 1 || patches()-before != 1 {
				t.Fatalf("status=%s attempts=%d patches=%d", after.Status, tgt.AttemptCount, patches()-before)
			}
		})
	}
}

func dispatchRollout(t *testing.T, e execution.StepExecutor, env, id string, input json.RawMessage) (execution.DispatchResult, execution.QueryRequest, error) {
	t.Helper()
	targets, err := e.ExpandTargets(t.Context(), execution.ExpandRequest{EnvID: env, StepInput: input})
	if err != nil || len(targets) != 1 {
		t.Fatalf("rollout target: %v", err)
	}
	req := execution.DispatchRequest{EnvID: env, RunID: id, StepInput: input, TargetID: "t-" + id, TargetKind: targets[0].Kind, TargetKey: targets[0].Key, AttemptNo: 1}
	res, err := e.Dispatch(t.Context(), req)
	return res, execution.QueryRequest{EnvID: env, RunID: id, StepInput: input, TargetID: req.TargetID, TargetKind: req.TargetKind,
		TargetKey: req.TargetKey, AttemptNo: 1, ExternalRef: res.ExternalRef, Receipt: res.Receipt}, err
}

func checkOtherRollout(t *testing.T, e execution.StepExecutor, req execution.QueryRequest) {
	t.Helper()
	for field, change := range map[string]func(*execution.QueryRequest){
		"environment": func(q *execution.QueryRequest) { q.EnvID = "other" },
		"run":         func(q *execution.QueryRequest) { q.RunID = "other" },
		"target":      func(q *execution.QueryRequest) { q.TargetID = "other" },
		"attempt":     func(q *execution.QueryRequest) { q.AttemptNo++ },
		"service":     func(q *execution.QueryRequest) { q.TargetKey = "container:other" },
		"reference":   func(q *execution.QueryRequest) { q.ExternalRef = "other" },
		"revision": func(q *execution.QueryRequest) {
			q.StepInput = json.RawMessage(`{"product":"rollout","serviceName":"web-a","manifestRevisionId":"other"}`)
		},
	} {
		q := req
		change(&q)
		if res, err := e.Query(t.Context(), q); err != nil || res.Done || res.Status != execution.StatusUnconfirmed {
			t.Errorf("mismatched %s settled: %s err=%v", field, res.Status, err)
		}
	}
}
