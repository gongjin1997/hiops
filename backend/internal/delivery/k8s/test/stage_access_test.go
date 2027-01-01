package k8s_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hiops/internal/agentproto"
	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/delivery/workflow"
	"hiops/internal/testkit/sampleproduct"
)

func TestHostStageAccessPostgres(t *testing.T) {
	type obj = map[string]any
	h := sampleproduct.NewClusterHarness(t, 1)
	api := "/api/v1/environments/" + h.EnvID
	config := "/api/v1/system/environments/" + h.EnvID
	const source = "probe/1.0.0"
	sampleproduct.WriteKitFiles(t, h.KitRoot, source, map[string]string{
		"api/app.jar":    "probe-content",
		"api/install.sh": "test -f \"$HIOPS_ARTIFACT_DIR/app.jar\"\n",
	})
	var v version.ProductVersion
	h.API("POST", "/api/v1/system/product-versions/import", version.ImportRequest{SourcePath: source}, 201, &v)
	h.API("PUT", api+"/site/plan", site.SavePlanRequest{Product: v.Product, VersionID: v.ID, Bindings: []site.ServiceBinding{
		{ServiceName: "api", TargetKind: "host", Hosts: h.AgentNames(), Replicas: 1, Port: 21237},
	}}, 200, nil)

	var env struct {
		Revision  int
		StageRoot string
	}
	h.API("GET", config, nil, 200, &env)
	host := h.AgentNames()[0]
	setRoot := func(root string, writable bool) {
		t.Helper()
		h.API("PATCH", config, obj{"stageRoot": root, "revision": env.Revision}, 200, &env)
		if env.StageRoot != root {
			t.Fatal("incorrect stage root")
		}
		deadline := time.Now().Add(20 * time.Second)
		for {
			var report string
			err := h.DB.QueryRow(`SELECT coalesce(reported_stage_access,'') FROM node_agents WHERE environment_id=$1 AND name=$2`, h.EnvID, host).Scan(&report)
			if err != nil {
				t.Fatal(err)
			}
			if report == agentproto.StageAccess(root, writable) {
				return
			}
			if time.Now().After(deadline) {
				t.Fatal("no matching stage report", writable, report)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	check := func(writable bool) {
		t.Helper()
		var run site.PrecheckRun
		h.API("POST", api+"/site/prechecks", obj{"versionId": v.ID}, 201, &run)
		for _, row := range run.Items {
			if row.Category != "artifact_stage" {
				continue
			}
			if run.GateSatisfied != writable || row.TargetHost != host || row.ServiceName != "api" || row.Waivable ||
				writable && row.Status != site.PrecheckPassed || !writable && row.Status != site.PrecheckFailed || strings.Contains(row.Message, env.StageRoot) {
				t.Fatalf("wrong stage precheck: %+v", run)
			}
			return
		}
		t.Fatal("missing stage precheck")
	}
	valid := func(want bool) {
		t.Helper()
		tx, err := h.DB.BeginTx(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		_, issues := h.Server.Sites.ApprovedPrecheckParams(t.Context(), tx, h.EnvID, v.ID, site.PrecheckScope{})
		if want && len(issues) != 0 || !want && (len(issues) != 1 || issues[0].Code != "precheck_stale") {
			t.Fatal("approval after root change", issues)
		}
	}
	base := t.TempDir()
	root := filepath.Join(base, "missing", "stage")
	setRoot(root, true)
	check(true)
	if _, err := os.Stat(filepath.Dir(root)); !os.IsNotExist(err) {
		t.Fatal("probe created a directory")
	}
	valid(true)
	setRoot(filepath.Join(base, "other"), true)
	valid(false)
	check(true)
	file := filepath.Join(base, "not-dir")
	if err := os.WriteFile(file, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	setRoot(filepath.Join(file, "stage"), false)
	valid(false)
	check(false)
	if b, err := os.ReadFile(file); err != nil || string(b) != "keep" {
		t.Fatal("probe changed an existing file")
	}
	setRoot(root, true)
	check(true)
	valid(true)
}

// 重试仍用上次冻结的产品参数，但制品必须送到本次预检过的目录。
func TestHostStageChangeBeforeRetryPostgres(t *testing.T) {
	type obj = map[string]any
	h := sampleproduct.NewClusterHarness(t, 1)
	env := "/api/v1/environments/" + h.EnvID
	cfg := "/api/v1/system/environments/" + h.EnvID
	const source = "retry-stage/1.0.0"
	root := filepath.Join(t.TempDir(), "fixed")
	script := fmt.Sprintf("set -eu\ntest \"$HIOPS_ARTIFACT_DIR\" = %q\ntest -f \"$HIOPS_ARTIFACT_DIR/app.jar\"\n", filepath.Join(root, source, "api"))
	sampleproduct.WriteKitFiles(t, h.KitRoot, source, map[string]string{"api/app.jar": "ready", "api/install.sh": script})
	var v version.ProductVersion
	h.API("POST", "/api/v1/system/product-versions/import", version.ImportRequest{SourcePath: source}, 201, &v)
	var p workflow.Project
	h.API("POST", env+"/delivery/projects", obj{"name": "更换暂存目录", "product": v.Product, "scenario": workflow.ScenarioDeploy, "targetVersionId": v.ID}, 201, &p)
	project := env + "/delivery/projects/" + p.ID
	h.API("PUT", env+"/site/plan", site.SavePlanRequest{Product: v.Product, VersionID: v.ID, ProjectID: p.ID, Bindings: []site.ServiceBinding{
		{ServiceName: "api", TargetKind: "host", Hosts: h.AgentNames(), Replicas: 1, Port: 21446},
	}}, 200, nil)
	h.API("POST", project+"/plan", obj{}, 200, nil)
	issue := func(action, want string) workflow.Project {
		t.Helper()
		var report site.PrecheckRun
		h.API("POST", env+"/site/prechecks", obj{"versionId": v.ID, "projectId": p.ID}, 201, &report)
		if !report.GateSatisfied {
			t.Fatal("precheck", report.Items)
		}
		var attempt workflow.Project
		h.API("POST", project+"/actions/"+action, obj{}, 202, &attempt)
		result := advanceUntilProjectSettled(t, h, h.EnvID, p.ID, 45*time.Second)
		if result["status"] != want {
			t.Fatalf("%s status %v, want %s", action, result["status"], want)
		}
		return attempt
	}
	first := issue("start", workflow.StatusFailed)
	var before struct{ Revision int }
	h.API("GET", cfg, nil, 200, &before)
	h.API("PATCH", cfg, obj{"revision": before.Revision, "stageRoot": root}, 200, nil)
	h.API("POST", project+"/actions/retry", obj{}, 422, nil)
	next := issue("retry", workflow.StatusPendingAcceptance)
	if next.ExecutionRunID == first.ExecutionRunID || next.ParamSnapshotID == "" || next.ParamSnapshotID != first.ParamSnapshotID {
		t.Fatal("retry must stage in a new run with the same frozen parameters")
	}
}
