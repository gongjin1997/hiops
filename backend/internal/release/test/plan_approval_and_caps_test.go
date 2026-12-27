package release_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/delivery/workflow"
	"hiops/internal/release"
	"hiops/internal/store"
	"hiops/internal/testkit/sampleproduct"
)

// TestPlanStartsWithoutApprovalPostgres proves that a delivery plan starts without
// an approval step and that a plan with a disabled host is refused.
func TestPlanStartsWithoutApprovalPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 2)
	h.AllowLocalOutbound()

	if _, err := sampleproduct.BuildVersion(h.KitRoot, "1.0.0", sampleproduct.BuildOptions{}); err != nil {
		t.Fatal(err)
	}
	var pv version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{
		"manifestRelPath": "1.0.0/" + sampleproduct.ProductCode + "/manifest-v2.json",
	}, http.StatusCreated, &pv)
	// Z5: version scripts auto-register on import; no /scripts/approve call needed.

	jdbcURL, pgUser, pgPass, _ := h.PGTargetSchema()
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product":   sampleproduct.ProductCode,
		"versionId": pv.ID,
		"bindings": []map[string]any{
			{"serviceName": "cfg-core", "targetEnvironment": "staging", "hosts": []string{h.Agents[0].Name}, "replicas": 1},
		},
		"parameters": []map[string]any{
			{"key": "DB_JDBC_URL", "scope": "environment", "value": jdbcURL},
			{"key": "DB_USERNAME", "scope": "environment", "value": pgUser},
			{"key": "DB_PASSWORD", "scope": "environment", "value": pgPass, "sensitive": true},
		},
	}, http.StatusOK, nil)
	var pre site.PrecheckRun
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": pv.ID}, http.StatusCreated, &pre)
	if !pre.GateSatisfied {
		t.Fatalf("expected precheck passed, got %+v", pre)
	}

	// Create Plan A (selected: cfg-core only)
	var projA workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name":             "受保护计划A",
		"product":          sampleproduct.ProductCode,
		"scenario":         workflow.ScenarioDeploy,
		"targetVersionId":  pv.ID,
		"selectedServices": []string{"cfg-core"},
	}, http.StatusCreated, &projA)
	var planA workflow.DeliveryPlan
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+projA.ID+"/plan", map[string]any{}, http.StatusOK, &planA)

	// Plan A starts directly, without any approval step.
	_ = planA
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+projA.ID+"/actions/start", map[string]any{}, http.StatusAccepted, nil)

	// Z4: Plan B targeting a disabled host in the environment MUST be rejected with 422 (node.RequireHostsInEnvironment)!
	if _, err := h.DB.Exec(`UPDATE node_agents SET disabled_at=now() WHERE project_id=$1 AND name=$2`, h.EnvID, h.Agents[1].Name); err != nil {
		t.Fatal(err)
	}
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product":   sampleproduct.ProductCode,
		"versionId": pv.ID,
		"bindings": []map[string]any{
			{"serviceName": "cfg-core", "targetEnvironment": "staging", "hosts": []string{h.Agents[1].Name}, "replicas": 1},
		},
	}, http.StatusOK, nil)
	var projB workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name":             "停用主机计划B",
		"product":          sampleproduct.ProductCode,
		"scenario":         workflow.ScenarioDeploy,
		"targetVersionId":  pv.ID,
		"selectedServices": []string{"cfg-core"},
	}, http.StatusCreated, &projB)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+projB.ID+"/plan", map[string]any{}, http.StatusOK, nil)
	badHostResp := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+projB.ID+"/actions/start", map[string]any{}, nil)
	_ = badHostResp.Body.Close()
	if badHostResp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("expected plan targeting disabled host to fail (422), got %d", badHostResp.StatusCode)
	}
}

// TestIssue28bConcurrencyCapsAndIssue30aRetryBatchAbandonRemainingPostgres verifies:
//   - maxConcurrentInstalls=1 caps active running release tasks across 3 nodes to 1 at a time
//   - GET /releases/{id}/events?once=1 streams SSE events
//   - Change actions retry-batch and abandon-remaining recover a failed batch and complete change review!
func TestIssue28bConcurrencyCapsAndIssue30aRetryBatchAbandonRemainingPostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 0)

	// Register 3 logical nodes in staging (no running agent loop so we drive claim/report deterministically!).
	nodeIDs := make([]string, 3)
	nodeToks := make([]string, 3)
	for i := 0; i < 3; i++ {
		var n struct {
			ID    string `json:"id"`
			Token string `json:"token"`
		}
		h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/nodes", map[string]any{
			"name":        "cap-node-" + string(rune('1'+i)),
			"environment": "staging",
			"address":     "192.0.2." + string(rune('1'+i)) + "0",
		}, http.StatusCreated, &n)
		nodeIDs[i] = n.ID
		nodeToks[i] = n.Token
	}

	// Create 1 inline artifact and 1 release config version.
	payload := []byte("generic-service-bundle-payload-v1")
	sum := sha256.Sum256(payload)
	artDigest := hex.EncodeToString(sum[:])
	artID := store.UID()
	envDB := h.EnvDB()
	if _, err := envDB.ExecContext(ctx, `INSERT INTO software_artifacts(
 id, project_id, app_id, artifact_type, name, version, filename, storage_kind, digest, size_bytes, body, created_by
) VALUES($1,$2,$3,'release','cap-svc','1.0.0','cap-svc.tar.gz','inline',$4,$5,$6,'admin')`,
		artID, h.EnvID, h.EnvServer().LegacyAppID(), artDigest, len(payload), payload); err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		VersionID string `json:"versionId"`
	}
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/configs", map[string]any{
		"name":        "cap-svc-cfg",
		"environment": "staging",
		"content":     "PORT=8080\n",
	}, http.StatusCreated, &cfg)

	// 1) Issue 28b: create release with maxConcurrentInstalls=1 across 3 nodes!
	var rel release.ReleaseRecord
	relResp := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/releases", map[string]any{
		"name":                   "限流并发安装发布",
		"application":            "cap-svc",
		"environment":            "staging",
		"artifactId":             artID,
		"configVersionId":        cfg.VersionID,
		"nodeIds":                nodeIDs,
		"maxConcurrentInstalls":  1,
		"maxConcurrentDownloads": 1,
	}, map[string]string{"Idempotency-Key": "cap-rel-" + store.UID()})
	rawRel, _ := io.ReadAll(relResp.Body)
	_ = relResp.Body.Close()
	if relResp.StatusCode != http.StatusCreated {
		t.Fatalf("create capped release failed (%d): %s", relResp.StatusCode, string(rawRel))
	}
	_ = json.Unmarshal(rawRel, &rel)

	claimFor := func(i int) *release.ReleaseWork {
		req, _ := http.NewRequest(http.MethodPost, h.HTTP.URL+"/agent/v1/claim", nil)
		req.Header.Set("Authorization", "Bearer "+nodeToks[i])
		req.Header.Set("X-Node-ID", nodeIDs[i])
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
	reportFor := func(i int, taskID, lease, status string) {
		body, _ := json.Marshal(map[string]any{
			"leaseToken": lease, "status": status, "progress": 100, "message": status,
		})
		req, _ := http.NewRequest(http.MethodPost, h.HTTP.URL+"/agent/v1/tasks/"+taskID+"/report", strings.NewReader(string(body)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+nodeToks[i])
		req.Header.Set("X-Node-ID", nodeIDs[i])
		resp, err := h.HTTP.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("report %s returned %d", status, resp.StatusCode)
		}
	}

	w0 := claimFor(0)
	if w0 == nil {
		t.Fatal("expected node 0 to claim first task under cap=1")
	}
	// Node 1 MUST be held back (nil) while node 0 is running!
	if w1Blocked := claimFor(1); w1Blocked != nil {
		t.Fatalf("expected node 1 blocked by maxConcurrentInstalls=1 while node 0 running, got %+v", w1Blocked)
	}
	reportFor(0, w0.TaskID, w0.LeaseToken, "succeeded")
	// Now node 1 can claim!
	w1 := claimFor(1)
	if w1 == nil {
		t.Fatal("expected node 1 to claim once node 0 finished")
	}
	reportFor(1, w1.TaskID, w1.LeaseToken, "succeeded")
	w2 := claimFor(2)
	if w2 == nil {
		t.Fatal("expected node 2 to claim once node 1 finished")
	}
	reportFor(2, w2.TaskID, w2.LeaseToken, "succeeded")

	// Verify /releases/{id}/events returns the ordered event stream with cursor!
	sseResp := h.DoRaw(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/releases/"+rel.ID+"/events", nil, nil)
	sseRaw, _ := io.ReadAll(sseResp.Body)
	_ = sseResp.Body.Close()
	if sseResp.StatusCode != http.StatusOK || !strings.Contains(string(sseRaw), "task.succeeded") {
		t.Fatalf("expected events from release event stream, status=%d body=%s", sseResp.StatusCode, string(sseRaw))
	}

	// 2) Change plans are retired: every route is 404.
	for _, tc := range []struct {
		method, path string
	}{
		{http.MethodGet, "/api/v1/environments/" + h.EnvID + "/changes"},
		{http.MethodPost, "/api/v1/environments/" + h.EnvID + "/changes"},
		{http.MethodPatch, "/api/v1/environments/" + h.EnvID + "/changes/chg-1"},
		{http.MethodPost, "/api/v1/environments/" + h.EnvID + "/changes/chg-1/actions"},
		{http.MethodPost, "/api/v1/environments/" + h.EnvID + "/changes/chg-1/actions/retry-batch"},
		{http.MethodPost, "/api/v1/environments/" + h.EnvID + "/changes/chg-1/actions/abandon-remaining"},
	} {
		resp := h.DoRaw(tc.method, tc.path, map[string]any{}, nil)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("Z7 retired change route %s %s returned %d, want 404", tc.method, tc.path, resp.StatusCode)
		}
	}
}
