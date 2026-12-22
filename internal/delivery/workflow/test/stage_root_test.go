package workflow_test

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hiops/internal/delivery/version"
	"hiops/internal/delivery/workflow"
	"hiops/internal/testkit/sampleproduct"
)

// The node program runs as an ordinary user, who cannot create the default
// staging directory. The failure names the directory, and once the setting of
// the environment is changed, "retry failed items" continues there instead of
// failing again with the directory of the original run (主路-7).
func TestRetryFollowsChangedStageRootPostgres(t *testing.T) {
	const locked = "/sys/hiops-stage-test" // nobody, not even root, can create entries in /sys
	if _, err := os.Stat("/sys/kernel"); err != nil {
		t.Skip("no sysfs on this system")
	}
	h := sampleproduct.NewClusterHarness(t, 1)
	env := "/api/v1/environments/" + h.EnvID
	stage := func(root string) {
		t.Helper()
		if _, err := h.DB.ExecContext(t.Context(), `UPDATE env_environments SET stage_root=$2 WHERE id=$1`, h.EnvID, root); err != nil {
			t.Fatal(err)
		}
	}
	stage(locked)

	payload, script := "STAGE-ROOT-PAYLOAD\n", "#!/bin/sh\nset -eu\ngrep -q STAGE-ROOT \"${HIOPS_ARTIFACT_DIR}/worker.tar.gz\"\n"
	rel := writeManifestFixture(t, h.KitRoot, "stage-root/1.0.0", map[string]any{
		"formatVersion": 2, "product": "stage-root", "name": "暂存目录测试产品", "version": "1.0.0",
		"artifactory": []map[string]any{{
			"id": "worker-tar", "type": "package", "name": "worker.tar.gz", "service_name": "worker", "version": "1.0.0",
			"path": "/worker.tar.gz", "checksum_sha256": sha256Hex(payload), "size": len(payload),
		}},
		"services": []map[string]any{{
			"name": "worker", "app": "stage-root", "tier": "M3", "deployMode": "release", "artifactRefs": []string{"worker-tar"},
			"defaultReplicas": 1, "deployTimeoutSeconds": 60, "failurePolicy": map[string]any{"retryCount": 0},
		}},
		"scripts": []map[string]any{{
			"name": "worker-deploy", "service": "worker", "type": "shell", "path": "/deploy.sh", "sha256": sha256Hex(script),
		}},
	}, map[string]string{"/worker.tar.gz": payload, "/deploy.sh": script})
	var pv version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"manifestRelPath": rel}, http.StatusCreated, &pv)
	h.API(http.MethodPut, env+"/site/plan", map[string]any{"product": "stage-root", "versionId": pv.ID, "bindings": []map[string]any{{
		"serviceName": "worker", "targetEnvironment": "staging", "hosts": []string{h.Agents[0].Name}, "replicas": 1,
	}}}, http.StatusOK, nil)
	var proj workflow.Project
	h.API(http.MethodPost, env+"/delivery/projects", map[string]any{
		"name": "stage-root", "product": "stage-root", "scenario": workflow.ScenarioDeploy, "targetVersionId": pv.ID,
	}, http.StatusCreated, &proj)
	act := func(action string, status int) {
		t.Helper()
		h.API(http.MethodPost, env+"/delivery/projects/"+proj.ID+"/actions/"+action, map[string]any{}, status, nil)
	}
	h.API(http.MethodPost, env+"/site/prechecks", map[string]any{"versionId": pv.ID}, http.StatusCreated, nil)
	act("plan", http.StatusOK)

	refused := func(p workflow.Project) {
		t.Helper()
		if p.Status != workflow.StatusFailed || len(p.PlanItems) != 1 || !strings.Contains(p.PlanItems[0].LastError, "不能写制品暂存目录 "+locked+"。") {
			t.Fatalf("expected a failure that names %s, got status=%s items=%+v", locked, p.Status, p.PlanItems)
		}
	}
	act("start", http.StatusAccepted)
	first := waitProjectSettled(t, h, proj.ID, 45*time.Second)
	refused(first)

	// The setting did not change: the original run is retried, as before.
	act("retry", http.StatusAccepted)
	again := waitProjectSettled(t, h, proj.ID, 45*time.Second)
	refused(again)
	if again.ExecutionRunID != first.ExecutionRunID {
		t.Fatalf("an unchanged setting must reuse run %s, got %s", first.ExecutionRunID, again.ExecutionRunID)
	}

	writable := filepath.Join(t.TempDir(), "stage")
	stage(writable)
	act("retry", http.StatusAccepted)
	done := waitProjectSettled(t, h, proj.ID, 45*time.Second)
	if done.Status != workflow.StatusPendingAcceptance || done.PlanItems[0].ExecutionStatus != "succeeded" {
		t.Fatalf("expected the retry to continue in %s, got status=%s items=%+v", writable, done.Status, done.PlanItems)
	}
	if got, err := os.ReadFile(filepath.Join(writable, "stage-root/1.0.0/worker/worker.tar.gz")); err != nil || string(got) != payload {
		t.Fatalf("artifact is not in the new directory: %q %v", got, err)
	}
}
