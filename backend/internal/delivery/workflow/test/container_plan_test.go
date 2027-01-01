package workflow_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"hiops/internal/delivery/site"
	"hiops/internal/delivery/workflow"
	"hiops/internal/iam"
	"hiops/internal/store"
	"hiops/internal/testkit/sampleproduct"
)

func seedContainerProject(t *testing.T, h *sampleproduct.ClusterHarness, count int) workflow.Project {
	t.Helper()
	planExec(t, h.DB, `INSERT INTO delivery_product_versions(id,product,version,manifest_sha256)
 VALUES('container-v','container-product','1.0','sample')`)
	planExec(t, h.DB, `INSERT INTO delivery_version_services(id,version_id,service_name,position,deploy_mode,container_manifest)
 SELECT 'svc-'||n,'container-v','svc-'||n,n,'container','config.yaml' FROM generate_series(1,$1::int) n`, count)
	// 版本基线与已有修订完全相同，不能因重新生成计划而多出提议。
	planExec(t, h.DB, `WITH files AS (SELECT id,version_id,service_name,container_manifest,
 'apiVersion: v1
kind: ConfigMap
metadata: {name: config-'||position||'}
data:
  title: "${TITLE}"' AS content FROM delivery_version_services WHERE version_id='container-v')
 INSERT INTO delivery_version_files(id,version_id,service_name,kind,rel_path,sha256,content)
 SELECT id,version_id,service_name,'container_manifest',container_manifest,encode(sha256(content::bytea),'hex'),content FROM files`)
	planExec(t, h.DB, `INSERT INTO delivery_k8s_manifest_revisions(product,source_version_id,source_kind,id,environment_id,service_name,revision,status,content,content_sha256)
 SELECT 'container-product','container-v','manual',replace(service_name,'svc-','active-'),$1,service_name,1,'active',content,sha256
 FROM delivery_version_files WHERE version_id='container-v'`, h.EnvID)
	planExec(t, h.DB, `INSERT INTO delivery_site_param_values(id,environment_id,product,scope,service_name,param_key,value_text)
 VALUES('title',$1,'container-product','environment','','TITLE','initial')`, h.EnvID)
	var p workflow.Project
	h.API("POST", snapshotPath(h)+"/delivery/projects", map[string]any{
		"product": "container-product", "name": "container-inputs", "scenario": "deploy", "targetVersionId": "container-v",
	}, 201, &p)
	return p
}

func TestPlanContainerWithoutScriptLockPostgres(t *testing.T) {
	h, _ := containerPlanHarness(t)
	p := seedContainerProject(t, h, 1)
	lock, err := h.DB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback()
	if err := store.LockScripts(t.Context(), lock, h.EnvID, false); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	plan, err := h.Server.Workflows.GeneratePlan(ctx, h.EnvID, p.ID, workflow.ProjectPlanRequest{}, planOperator(iam.FirstAdminID))
	if err != nil || len(plan.Items) != 1 || plan.Items[0].RenderDigest == "" {
		t.Fatalf("container plan blocked by unrelated script writer: items=%d err=%v", len(plan.Items), err)
	}
}

func TestPlanContainerInputSnapshotPostgres(t *testing.T) {
	h, _ := containerPlanHarness(t)
	p := seedContainerProject(t, h, 3)
	planExec(t, h.DB, `UPDATE delivery_k8s_manifest_revisions SET status='pending' WHERE id='active-3'`)
	planExec(t, h.DB, `INSERT INTO delivery_k8s_manifest_revisions(product,source_version_id,source_kind,id,environment_id,service_name,revision,status,content,content_sha256)
 SELECT 'container-product','container-v','manual','pending-'||n,$1,'svc-1',n,'pending','unused','fixture' FROM generate_series(2,3) n`, h.EnvID)
	ctx, stop := context.WithTimeout(t.Context(), 35*time.Second)
	defer stop()
	generate := func() (workflow.DeliveryPlan, error) {
		return h.Server.Workflows.GeneratePlan(ctx, h.EnvID, p.ID, workflow.ProjectPlanRequest{}, planOperator(iam.FirstAdminID))
	}
	before, err := generate()
	if err != nil || len(before.Items) != 3 {
		t.Fatalf("initial container plan: items=%d err=%v", len(before.Items), err)
	}
	first, second, third := before.Items[0], before.Items[1], before.Items[2]
	if first.ManifestRevisionID != "active-1" || !strings.Contains(first.Reason, "另有 2 条") || first.PlanIssue != "" ||
		second.ManifestRevisionID != "active-2" || second.RenderDigest == "" || second.PlanIssue != "" ||
		third.RenderDigest != "" || !strings.Contains(third.PlanIssue, "先采用 1 条") {
		t.Fatal("active and pending revisions did not stay with their own services")
	}
	// The planner has read at least one revision. While it waits for
	// cluster settings, replace another revision and edit a shared value.
	edit, err := h.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer edit.Rollback()
	if _, err := edit.ExecContext(ctx, "LOCK TABLE env_integrations IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	type result struct {
		plan workflow.DeliveryPlan
		err  error
	}
	done := make(chan result, 1)
	go func() { plan, err := generate(); done <- result{plan, err} }()
	waitForLockWaiterOnTable(t, h.DB, "env_integrations", 10*time.Second)
	if _, err := edit.ExecContext(ctx, `UPDATE delivery_k8s_manifest_revisions SET status='superseded' WHERE id='active-2';
 INSERT INTO delivery_k8s_manifest_revisions(product,source_version_id,source_kind,id,environment_id,service_name,revision,status,content,content_sha256)
 SELECT 'container-product','container-v','manual','adopted-2',environment_id,service_name,2,'active',content,content_sha256 FROM delivery_k8s_manifest_revisions WHERE id='active-2';
 UPDATE delivery_site_param_values SET value_text='edited' WHERE id='title'`); err != nil {
		t.Fatal(err)
	}
	if err := edit.Commit(); err != nil {
		t.Fatal(err)
	}
	during := <-done
	if during.err != nil || during.plan.PlanDigest != before.PlanDigest {
		t.Errorf("one plan mixed two sets of container inputs: %v", during.err)
	}
	next, err := generate()
	if err != nil || len(next.Items) != 3 || next.Items[1].ManifestRevisionID != "adopted-2" || next.Items[0].RenderDigest == first.RenderDigest {
		t.Fatal("new plan did not see both committed changes")
	}
}

func TestPlanContainerParamDefaultsPostgres(t *testing.T) {
	h, _ := containerPlanHarness(t)
	p := seedContainerProject(t, h, 2)
	planExec(t, h.DB, `INSERT INTO delivery_version_params(id,version_id,param_key,scope,service_name,param_type,default_value) VALUES
 ('environment','container-v','TITLE','environment','','secret','initial'),
 ('override','container-v','TITLE','service','svc-2','secret','service-default')`)
	planExec(t, h.DB, `INSERT INTO delivery_site_param_values(id,environment_id,product,scope,service_name,param_key,value_text)
 VALUES('override',$1,'container-product','service','svc-2','TITLE','service-default')`, h.EnvID)
	generate := func() workflow.DeliveryPlan {
		t.Helper()
		plan, err := h.Server.Workflows.GeneratePlan(t.Context(), h.EnvID, p.ID, workflow.ProjectPlanRequest{}, planOperator(iam.FirstAdminID))
		if err != nil || len(plan.Items) != 2 {
			t.Fatalf("plan inputs: %v", err)
		}
		if raw, err := json.Marshal(plan); err != nil || strings.Contains(string(raw), "service-default") {
			t.Fatal("plan contained protected input")
		}
		return plan
	}
	before := generate()
	planExec(t, h.DB, `UPDATE delivery_site_param_values SET value_text='  ' WHERE product='container-product'`)
	after := generate()
	if after.PlanDigest != before.PlanDigest || after.Items[0].RenderDigest == "" || after.Items[1].RenderDigest == "" {
		t.Error("substituting the same version defaults changed the rendered plan")
	}
	planExec(t, h.DB, `UPDATE delivery_site_param_values SET value_text='sealed:unreadable',sensitive=true WHERE id='title'`)
	_, err := h.Server.Workflows.GeneratePlan(t.Context(), h.EnvID, p.ID, workflow.ProjectPlanRequest{}, planOperator(iam.FirstAdminID))
	if err == nil || strings.Contains(err.Error(), "sealed:") {
		t.Error("an unreadable site parameter should reject planning before replacing the previous plan")
	}
	frozen, err := h.Server.Workflows.GetPlan(t.Context(), h.EnvID, p.ID)
	if err != nil || frozen.PlanDigest != after.PlanDigest || len(frozen.Items) != 2 || frozen.Items[0].ID != after.Items[0].ID {
		t.Error("failed planning replaced the previous rows")
	}
	// Restoring the original site values permits admission only when the
	// frozen snapshot renders exactly the defaults shown during planning.
	planExec(t, h.DB, `UPDATE delivery_site_param_values SET value_text='  ',sensitive=false WHERE id='title'`)
	recheckContainer(t, h, p.TargetVersionID, p.ID)
	queued, err := h.Server.Workflows.StartExecution(t.Context(), h.EnvID, p.ID, planOperator(iam.FirstAdminID), workflow.ExecutionOverrides{})
	if err != nil || queued.ParamSnapshotID == "" || queued.Status != workflow.StatusRunning {
		t.Fatalf("could not reproduce the planned rendering at admission: %v", err)
	}
	snap, err := readStoredSnapshot(t.Context(), h.DB, h.Server.Workflows.CredentialKey, h.EnvID, queued.ParamSnapshotID)
	if err != nil || site.ParamsForService(snap.Plain, p.TargetVersionID, "svc-1", "container")["TITLE"] != "initial" ||
		site.ParamsForService(snap.Plain, p.TargetVersionID, "svc-2", "container")["TITLE"] != "service-default" {
		t.Fatal("execution lost the approved container parameters")
	}
	var metadata []byte
	if err := h.DB.QueryRowContext(t.Context(), "SELECT redacted_json FROM delivery_v2_param_snapshots WHERE id=$1 AND project_id=$2", queued.ParamSnapshotID, p.ID).Scan(&metadata); err != nil {
		t.Fatal(err)
	}
	var entries []site.RedactedParamEntry
	if json.Unmarshal(metadata, &entries) != nil || len(entries) != 2 {
		t.Fatal("wrong frozen entry count")
	}
	for _, e := range entries {
		if e.VersionID != p.TargetVersionID || !e.Sensitive || e.Value != "已设置" {
			t.Error("a secret default was exposed")
		}
	}
}
