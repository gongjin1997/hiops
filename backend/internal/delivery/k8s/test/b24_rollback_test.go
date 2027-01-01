package k8s_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"hiops/internal/delivery/k8s"
	"hiops/internal/execution"
	"hiops/internal/testkit"
	"hiops/internal/testkit/sampleproduct"
)

// Fail the last write after v2 has changed the ConfigMap and added a Secret.
// A replacement by another owner and an accepted but incomplete DELETE must
// both leave evidence that rollback is incomplete.
func TestB24P520FailureRollbackPostgres(t *testing.T) {
	ctx := t.Context()
	fake := sampleproduct.NewKubernetes(t, "test-only")
	var mode atomic.Value
	mode.Store("")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		kind, _, _, _ := sampleproduct.ParseK8sResourceURL(r.URL.Path)
		fault := mode.Load().(string)
		if r.Method == http.MethodPost && kind == "Service" {
			fake.MutateObject("Secret", "b24-ns", "extra", func(doc map[string]any) {
				m := doc["metadata"].(map[string]any)
				if fault == "replaced" {
					m["uid"], m["resourceVersion"] = "replacement", "42"
				} else if fault == k8s.AnnotationProduct {
					m["annotations"].(map[string]any)[fault] = "other"
				} else if fault == k8s.LabelService || fault == k8s.LabelEnv {
					m["labels"].(map[string]any)[fault] = "other"
				}
			})
			http.Error(w, "apply rejected", http.StatusConflict)
			return
		}
		if r.Method == http.MethodDelete {
			if fault == "replaced" || fault == k8s.LabelService || fault == k8s.LabelEnv || fault == k8s.AnnotationProduct {
				t.Error("DELETE requested for a replacement or another owner")
			}
			if fault == "pending" {
				w.WriteHeader(http.StatusAccepted)
				return
			}
			if fault == "denied" {
				http.Error(w, "delete denied", http.StatusForbidden)
				return
			}

		}
		fake.ServeHTTP(w, r)
	}))
	defer server.Close()
	h := newRolloutHarness(t, server.URL)
	exec, _ := h.Server.Execution.Registry.Get("containerDeploy")
	dispatch := func(input json.RawMessage) execution.DispatchResult {
		t.Helper()
		res, err := exec.Dispatch(ctx, execution.DispatchRequest{EnvID: h.EnvID, RunID: "submit", StepInput: input})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	cfg, _, _ := strings.Cut(manifestV1, "---")
	broken := strings.Replace(cfg, "ver: v1", "ver: v2", 1) + `---
apiVersion: v1
kind: Secret
metadata: {name: extra}
---
apiVersion: v1
kind: Service
metadata: {name: reject}
`
	first := dispatch(rolloutInput(t, h, broken))
	if _, exists := fake.Object("Secret", "b24-ns", "extra"); !exists || !first.Done || first.Status != execution.StatusFailed || !strings.Contains(first.Message, "apply rejected") || strings.Contains(first.Message, "已自动") {
		t.Fatalf("first installation did not preserve submitted objects: %s", first.Message)
	}
	fake.DeleteObject("Secret", "b24-ns", "extra")
	if res := dispatch(rolloutInput(t, h, cfg)); !res.Done || res.Status != execution.StatusSucceeded {
		t.Fatal("cannot seed v1")
	}
	fake.MutateObject("ConfigMap", "b24-ns", "web-a-cfg", func(d map[string]any) {
		d["metadata"].(map[string]any)["annotations"].(map[string]any)["third-party"] = "keep"
	})
	input := rolloutInput(t, h, broken)
	for _, tc := range []struct{ fault, detail string }{
		{"", ""}, {"replaced", "已变化"}, {k8s.LabelEnv, "归属"}, {k8s.LabelService, "归属"}, {k8s.AnnotationProduct, "归属"}, {"denied", "delete denied"}, {"pending", "未完成"},
	} {
		mode.Store(tc.fault)
		res := dispatch(input)
		var out k8s.ApplyResult
		wantRollback := tc.detail == ""
		if !res.Done || res.Status != execution.StatusFailed || json.Unmarshal(res.Output, &out) != nil || out.RolledBack != wantRollback ||
			!strings.Contains(res.Message, "apply rejected") || !strings.Contains(res.Message, tc.detail) || strings.Contains(res.Message, "已自动") != wantRollback {
			t.Errorf("fault=%q rolledBack=%t message=%s", tc.fault, out.RolledBack, res.Message)
		}
		cm, _ := fake.Object("ConfigMap", "b24-ns", "web-a-cfg")
		if cm["data"].(map[string]any)["ver"] != "v1" || cm["metadata"].(map[string]any)["annotations"].(map[string]any)["third-party"] != "keep" {
			t.Errorf("fault=%q lost v1 or third-party annotation", tc.fault)
		}
		if _, exists := fake.Object("Secret", "b24-ns", "extra"); exists == wantRollback {
			t.Errorf("fault=%q extra exists=%t", tc.fault, exists)
		}
		fake.DeleteObject("Secret", "b24-ns", "extra")
	}
}

// A missing snapshot is expected during a first install. An unreadable
// snapshot is a rollback error, including when stopping an in-flight rollout.
func TestB24P520FailureSnapshotAndCancelPostgres(t *testing.T) {
	ctx := t.Context()
	fake := sampleproduct.NewKubernetes(t, "test-only")
	fake.SetStall(true)
	h := newRolloutHarness(t, fake.URL())
	svc := h.Server.Execution
	exec, _ := svc.Registry.Get("containerDeploy")
	input := rolloutInput(t, h, manifestV1)
	start := func() execution.Run {
		t.Helper()
		run, err := svc.CreateRun(ctx, execution.CreateRunRequest{EnvID: h.EnvID, Kind: execution.KindTemplate, Steps: []execution.StepSpec{{Key: "web-a", ExecutorType: "containerDeploy", Input: input}}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := svc.AdvanceRun(ctx, run.ID); err != nil {
			t.Fatal(err)
		}
		return run
	}
	finish := func(run execution.Run, cancel bool) execution.Target {
		t.Helper()
		if cancel {
			if _, err := svc.CancelRun(ctx, h.EnvID, run.ID, execution.ResolutionInput{Rationale: "test"}); err != nil {
				t.Fatal(err)
			}
		} else if _, err := h.DB.Exec(`UPDATE exec_targets SET receipt_json=jsonb_set(receipt_json,'{deadlineUnixMilli}','1') WHERE run_id=$1`, run.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.AdvanceRun(ctx, run.ID); err != nil {
			t.Fatal(err)
		}
		got, err := svc.GetRun(ctx, h.EnvID, run.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got.Steps[0].Targets[0]
	}
	first := finish(start(), false)
	if _, ok := fake.Object("ConfigMap", "b24-ns", "web-a-cfg"); !ok || first.Status != execution.StatusFailed || !strings.Contains(first.ErrorMessage, "首次安装") {
		t.Fatal("initial timeout lost the live object or the no-snapshot reason")
	}
	cfg, _, _ := strings.Cut(manifestV1, "---")
	previous := rolloutInput(t, h, strings.Replace(cfg, "ver: v1", "ver: old", 1))
	if res, err := exec.Dispatch(ctx, execution.DispatchRequest{EnvID: h.EnvID, RunID: "old", StepInput: previous}); err != nil || res.Status != execution.StatusSucceeded {
		t.Fatalf("seed previous snapshot: %v", err)
	}
	// 首次安装留下的 Deployment 在成功快照之外，下一次取消不能误删。
	retained := finish(start(), true)
	var kept k8s.ApplyResult
	if _, exists := fake.Object("Deployment", "b24-ns", "web-a"); !exists || retained.Status != execution.StatusCancelled ||
		json.Unmarshal(retained.Output, &kept) != nil || kept.RolledBack || !strings.Contains(retained.Attempts[0].Message, "无匹配") {
		t.Fatal("cancellation should preserve a preexisting workload outside the snapshot")
	}
	// 清理首次安装留下的对象。接下来验证本次新建的 Deployment 可以正常回退。
	fake.DeleteObject("Deployment", "b24-ns", "web-a")
	active, err := svc.GetRun(ctx, h.EnvID, start().ID)
	if err != nil {
		t.Fatal(err)
	}
	st := &active.Steps[0]
	stale := execution.CancelRequest(active.QueryRequest(st, &st.Targets[0]))
	stale.RunID = "other"
	if err := exec.Cancel(ctx, stale); err != nil {
		t.Fatal(err)
	}
	cm, _ := fake.Object("ConfigMap", "b24-ns", "web-a-cfg")
	if cm["data"].(map[string]any)["ver"] != "v1" {
		t.Error("unrelated cancellation rolled back the current service")
	}
	canceled := finish(active, true)
	// 旧消息与最初的运行、尝试和目标均一致，但该目标已经完成。
	stale.RunID = active.ID
	patches := fake.Writes()
	if err := exec.Cancel(ctx, stale); err != nil || fake.Writes() != patches {
		t.Fatalf("repeated cancellation applied another rollback: %v", err)
	}
	cm, _ = fake.Object("ConfigMap", "b24-ns", "web-a-cfg")
	var restored k8s.ApplyResult
	if canceled.Status != execution.StatusCancelled || json.Unmarshal(canceled.Output, &restored) != nil || !restored.RolledBack || cm["data"].(map[string]any)["ver"] != "old" {
		t.Fatal("stop did not settle as cancelled with the previous ConfigMap")
	}
	if _, exists := fake.Object("Deployment", "b24-ns", "web-a"); exists {
		t.Fatal("cancellation did not remove the newly created workload")
	}
	for _, cancel := range []bool{false, true} {
		run := start()
		fake.MutateObject("ConfigMap", "b24-ns", "web-a-cfg", func(d map[string]any) {
			d["metadata"].(map[string]any)["resourceVersion"] = "newer"
			d["data"].(map[string]any)["ver"] = "manual"
		})
		target := finish(run, cancel)
		var result k8s.ApplyResult
		cm, _ := fake.Object("ConfigMap", "b24-ns", "web-a-cfg")
		if json.Unmarshal(target.Output, &result) != nil || result.RolledBack || cm["data"].(map[string]any)["ver"] != "manual" ||
			!strings.Contains(target.Attempts[0].Message, "下发后已变化") {
			t.Errorf("cancel=%t overwrote a newer ConfigMap or reported a full rollback", cancel)
		}
	}
	if _, err := h.DB.Exec(`DELETE FROM delivery_k8s_applied_snapshots WHERE environment_id=$1 AND service_name='web-a'`, h.EnvID); err != nil {
		t.Fatal(err)
	}

	for _, cancel := range []bool{false, true} {
		run := start()
		if _, err := h.DB.Exec(`INSERT INTO delivery_k8s_applied_snapshots(environment_id,product,service_name,rendered_docs) VALUES($1,'rollout','web-a','{}')`, h.EnvID); err != nil {
			t.Fatal(err)
		}
		target := finish(run, cancel)
		expected := execution.StatusFailed
		if cancel {
			expected = execution.StatusCancelled
		}
		var out k8s.ApplyResult
		if target.Status != expected || json.Unmarshal(target.Output, &out) != nil || out.RolledBack ||
			!strings.Contains(target.Attempts[0].Message, "回滚失败") || !strings.Contains(target.Attempts[0].Message, "快照") {
			t.Errorf("cancel=%t status=%s rollback=%v message=%s", cancel, target.Status, out.RolledBack, target.Attempts[0].Message)
		}
		if _, err := h.DB.Exec(`DELETE FROM delivery_k8s_applied_snapshots WHERE environment_id=$1 AND service_name='web-a'`, h.EnvID); err != nil {
			t.Fatal(err)
		}
	}
	// Reject snapshot persistence after readiness. It cannot be reported as success.
	fake.SetStall(false)
	res, q, err := dispatchRollout(t, exec, h.EnvID, "no-write", input)
	if err != nil || res.Done {
		t.Fatalf("dispatch: %v", err)
	}
	if _, err := h.DB.Exec(`ALTER TABLE delivery_k8s_applied_snapshots ADD CONSTRAINT test_write_error CHECK (false)`); err != nil {
		t.Fatal(err)
	}
	ready, err := exec.Query(ctx, q)
	if err == nil || !strings.Contains(err.Error(), "test_write_error") || ready.Status == execution.StatusSucceeded {
		t.Errorf("snapshot write failure ignored: %s err=%v", ready.Status, err)
	}

	saved, err := exec.Dispatch(ctx, execution.DispatchRequest{EnvID: h.EnvID, RunID: "no-write", StepInput: previous})
	if err == nil || !strings.Contains(err.Error(), "test_write_error") || saved.Status == execution.StatusSucceeded {
		t.Errorf("synchronous snapshot write failure ignored: %s err=%v", saved.Status, err)
	}
}

// Standalone container deployments publish the rollback snapshot and live
// inventory together. The workflow has a separate inventory callback.
func TestContainerAppliedInventoryPostgres(t *testing.T) {
	ctx := t.Context()
	fake := sampleproduct.NewKubernetes(t, "test-only")
	h := newRolloutHarness(t, fake.URL())
	executor, _ := h.Server.Execution.Registry.Get("containerDeploy")
	cfg, _, _ := strings.Cut(manifestV1, "---")
	input := func(content, version string, managed bool) json.RawMessage {
		t.Helper()
		var data map[string]any
		if err := json.Unmarshal(rolloutInput(t, h, content), &data); err != nil {
			t.Fatal(err)
		}
		if _, err := h.DB.ExecContext(ctx, `WITH ver AS (
 INSERT INTO delivery_product_versions(id,product,version,manifest_sha256)VALUES('id-'||$1,'rollout',$1,'x') ON CONFLICT DO NOTHING RETURNING id)
 INSERT INTO delivery_version_services(id,version_id,service_name,deploy_mode)SELECT id,id,'web-a','container' FROM ver`, version); err != nil {
			t.Fatal(err)
		}
		data["managedByWorkflow"], data["product"], data["version"], data["versionId"] = managed, "rollout", version, "id-"+version
		raw, err := json.Marshal(data)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	immediate := input(cfg, "v1", false)
	next := input(strings.Replace(cfg, "ver: v1", "ver: v2", 1), "v2", false)
	async := input(strings.Replace(manifestV1, "ver: v1", "ver: v3", 1), "v3", false)
	run := func(t *testing.T, id string, in json.RawMessage, isAsync bool) (string, error) {
		t.Helper()
		dispatch, q, err := dispatchRollout(t, executor, h.EnvID, id, in)
		if !isAsync {
			return dispatch.Status, err
		}
		if err != nil || dispatch.Done {
			t.Fatalf("dispatch status=%s err=%v", dispatch.Status, err)
		}
		result, err := executor.Query(ctx, q)
		return result.Status, err
	}
	read := func(t *testing.T, snapshot, ledger, version string) {
		t.Helper()
		var ok bool
		if err := h.DB.QueryRowContext(ctx, `SELECT s.applied_run_id=$2 AND l.last_execution_id=$3 AND l.version=$4 AND l.version_id='id-'||$4
 AND l.product='rollout' AND l.target_kind='container' AND (s.applied_run_id<>l.last_execution_id OR l.artifact_digest=s.render_digest)
 FROM delivery_k8s_applied_snapshots s JOIN delivery_live_inventory l USING(environment_id,service_name)
 WHERE s.environment_id=$1 AND s.service_name='web-a' AND l.target_key='container:rollout/web-a'`, h.EnvID, snapshot, ledger, version).Scan(&ok); err != nil || !ok {
			t.Fatalf("snapshot=%s ledger=%s version=%s match=%t err=%v", snapshot, ledger, version, ok, err)
		}
	}
	if st, err := run(t, "first", immediate, false); err != nil || st != execution.StatusSucceeded {
		t.Fatalf("seed status=%s err=%v", st, err)
	}
	read(t, "first", "first", "v1")
	for _, tc := range []struct {
		name, table string
		in          json.RawMessage
		async       bool
	}{
		{"sync-ledger", "delivery_live_inventory", next, false},
		{"rollout-ledger", "delivery_live_inventory", async, true},
		{"sync-snapshot", "delivery_k8s_applied_snapshots", next, false},
		{"rollout-snapshot", "delivery_k8s_applied_snapshots", async, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer testkit.SkipWrite(t, h.DB, "UPDATE OR INSERT", tc.table)()
			if st, err := run(t, tc.name, tc.in, tc.async); err == nil || st == execution.StatusSucceeded {
				t.Errorf("ignored missing write: status=%s err=%v", st, err)
			}
			read(t, "first", "first", "v1")
		})
	}
	if st, err := run(t, "ready", async, true); err != nil || st != execution.StatusSucceeded {
		t.Fatalf("rollout status=%s err=%v", st, err)
	}
	read(t, "ready", "ready", "v3")
	in := input(cfg, "v4", true)
	if _, err := run(t, "managed", in, false); err == nil {
		t.Fatal("workflow deployment accepted a missing snapshot")
	}
	in = managedInput(t, in, "managed-proj")
	bindRollout(t, h, "managed", "step", in)
	if _, err := run(t, "other", in, false); err == nil {
		t.Fatal("another run accessed the workflow snapshot")
	}
	read(t, "ready", "ready", "v3")
	if st, err := run(t, "managed", in, false); err != nil || st != execution.StatusSucceeded {
		t.Fatalf("workflow status=%s err=%v", st, err)
	}
	read(t, "managed", "ready", "v3")
	// The project still has the snapshot, but this instance no longer owns it.
	if _, err := h.DB.ExecContext(ctx, `UPDATE delivery_v2_plan_items SET param_snapshot_id=NULL WHERE id='managed-proj'`); err != nil {
		t.Fatal(err)
	}
	if _, err := run(t, "managed", in, false); err == nil || !strings.Contains(err.Error(), "参数快照与本次执行的交付计划不一致") {
		t.Fatalf("missing instance binding: %v", err)
	}
	read(t, "managed", "ready", "v3")
}

func TestSharedNamespaceProductOwnershipPostgres(t *testing.T) {
	fake := sampleproduct.NewKubernetes(t, "test-only")
	var race atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPatch && race.Swap(false) {
			fake.MutateObject("ConfigMap", "b24-ns", "shared", func(doc map[string]any) {
				doc["metadata"].(map[string]any)["resourceVersion"] = "newer"
				doc["data"].(map[string]any)["value"] = "newer"
			})
		}
		fake.ServeHTTP(w, r)
	}))
	defer server.Close()
	h := newRolloutHarness(t, server.URL)
	ctx := t.Context()
	seedCatalogService(t, h, "other", "web-a", "container")
	executor, _ := h.Server.Execution.Registry.Get("containerDeploy")
	const original = `apiVersion: v1
kind: ConfigMap
metadata:
  name: shared
  resourceVersion: "wrong"
  uid: wrong
data: {value: original}
`
	const extra = `apiVersion: v1
kind: ConfigMap
metadata: {name: separate}
---
`
	deploy := func(product, version, content string) execution.DispatchResult {
		t.Helper()
		active := sampleproduct.SeedActiveManifest(t, h, h.EnvID, "web-a", version, version, content)
		raw, _ := json.Marshal(map[string]string{"product": product, "serviceName": "web-a", "manifestRevisionId": active.ID})
		result, err := executor.Dispatch(ctx, execution.DispatchRequest{EnvID: h.EnvID, RunID: "test-" + version, StepInput: raw})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	if res := deploy("rollout", "rollout", original); res.Status != execution.StatusSucceeded {
		t.Fatal(res.Message)
	}
	snap, ok, err := k8s.LoadAppliedSnapshot(ctx, h.DB, h.EnvID, "rollout", "web-a")
	if err != nil || !ok {
		t.Fatal("snapshot", err)
	}
	if m := snap.RenderedDocs[0]["metadata"].(map[string]any); m["uid"] != nil || m["resourceVersion"] != nil {
		t.Fatal("leaked old Kubernetes version into snapshot")
	}
	// 第二个对象和另一产品重名，首个新对象也不能写入。
	changed := strings.Replace(original, "value: original", "value: replacement", 1)
	if res := deploy("preview-product", "other", extra+changed); res.Status != execution.StatusFailed || !strings.Contains(res.Message, "ConfigMap/b24-ns/shared") || fake.Writes() != 1 {
		t.Fatalf("foreign write: %s (%d)", res.Message, fake.Writes())
	}
	if _, ok := fake.Object("ConfigMap", "b24-ns", "separate"); ok {
		t.Fatal("partial write before conflict")
	}
	if _, found, err := k8s.LoadAppliedSnapshot(ctx, h.DB, h.EnvID, "preview-product", "web-a"); err != nil || found {
		t.Fatalf("foreign snapshot: %v %t", err, found)
	}
	race.Store(true)
	if res := deploy("rollout", "rollout", changed); res.Status != execution.StatusFailed || !strings.Contains(res.Message, "409") {
		t.Fatalf("unconditional update: %s", res.Message)
	}
	live, _ := fake.Object("ConfigMap", "b24-ns", "shared")
	if live["data"].(map[string]any)["value"] != "newer" {
		t.Fatal("overwrote a newer resource")
	}
	if res := deploy("rollout", "rollout", changed); res.Status != execution.StatusSucceeded {
		t.Fatal("fresh read did not succeed", res.Message)
	}
	fake.MutateObject("ConfigMap", "b24-ns", "shared", func(doc map[string]any) { delete(doc["metadata"].(map[string]any), "annotations") })
	if res := deploy("rollout", "rollout", original); res.Status != execution.StatusFailed || !strings.Contains(res.Message, "归属") {
		t.Fatal("changed unowned object", res.Message)
	}
}

func TestContainerIdentityAfterRender(t *testing.T) {
	const doc = "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: app}\n"
	for _, source := range []string{doc + "---\n" + doc, strings.Replace(doc, "name: app", "name: invalid/name", 1), strings.Replace(doc, "name: app", "name: app, namespace: invalid/name", 1)} {
		if _, err := k8s.RenderManifests([]byte(source), k8s.RenderOptions{Namespace: "demo"}); err == nil {
			t.Fatal("invalid object selection passed rendering")
		}
	}
}
