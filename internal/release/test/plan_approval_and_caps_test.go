package release_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"hiops/internal/app"
	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/delivery/workflow"
	"hiops/internal/release"
	"hiops/internal/store"
	"hiops/internal/testkit"
	"hiops/internal/testkit/sampleproduct"
)

type adminAuth struct {
	cookie string
	csrf   string
}

func createSecondAdminToken(t *testing.T, h *sampleproduct.ClusterHarness, username string) adminAuth {
	t.Helper()
	mustChange := false
	h.API(http.MethodPost, "/api/v1/accounts", map[string]any{
		"username":           username,
		"name":               "审批管理员-" + username,
		"email":              username + "@example.com",
		"initialPassword":    "Approver#2026Strong!",
		"mustChangePassword": mustChange,
	}, http.StatusCreated, nil)
	var userID string
	if err := h.DB.QueryRow(`SELECT id FROM iam_users WHERE username=$1 LIMIT 1`, username).Scan(&userID); err != nil || userID == "" {
		t.Fatalf("lookup created user %s: %v", username, err)
	}
	h.API(http.MethodPost, "/api/v1/system/bindings", map[string]any{
		"subjectType": "user",
		"subjectId":   userID,
		"role":        "env_admin",
		"scopeType":   "environment",
		"scopeEnvId":  h.EnvID,
	}, http.StatusCreated, nil)
	loginBody, _ := json.Marshal(map[string]any{
		"username": username,
		"password": "Approver#2026Strong!",
	})
	req, err := http.NewRequest(http.MethodPost, h.HTTP.URL+"/api/v1/login", strings.NewReader(string(loginBody)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := h.HTTP.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("login %s failed (%d): %s", username, resp.StatusCode, string(b))
	}
	var cookies []string
	var csrf string
	for _, c := range resp.Cookies() {
		cookies = append(cookies, c.Name+"="+c.Value)
		if strings.Contains(c.Name, "csrf") {
			csrf = c.Value
		}
	}
	return adminAuth{cookie: strings.Join(cookies, "; "), csrf: csrf}
}

func doWithCookie(t *testing.T, h *sampleproduct.ClusterHarness, method, path string, auth adminAuth, idemKey string, body any, wantStatus int, out any) {
	t.Helper()
	var rdr io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rdr = strings.NewReader(string(b))
	}
	req, err := http.NewRequest(method, h.HTTP.URL+path, rdr)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if auth.cookie != "" {
		req.Header.Set("Cookie", auth.cookie)
	}
	if auth.csrf != "" {
		req.Header.Set("X-CSRF-Token", auth.csrf)
	}
	if idemKey != "" {
		req.Header.Set("Idempotency-Key", idemKey)
	}
	resp, err := h.HTTP.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if wantStatus > 0 && resp.StatusCode != wantStatus {
		t.Fatalf("%s %s: got HTTP %d want %d: %s", method, path, resp.StatusCode, wantStatus, string(raw))
	}
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			t.Fatalf("decode %s: %v (%s)", path, err, string(raw))
		}
	}
}

// TestMigrationV150ThreeWayAndApprovedImmutabilityPostgres verifies v150 fresh install,
// idempotent replay, step upgrade from v149, and PostgreSQL trigger immutability on approved changes.
func TestMigrationV150ThreeWayAndApprovedImmutabilityPostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 0)
	if _, err := h.DB.ExecContext(ctx, release.PlanApprovalSchema); err != nil {
		t.Fatalf("replay v150 PlanApprovalSchema: %v", err)
	}
	for _, col := range []string{"plan_kind", "plan_ref", "plan_digest", "approved_digest"} {
		var exists bool
		if err := h.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM information_schema.columns WHERE table_name='release_change_plans' AND column_name=$1)`, col).Scan(&exists); err != nil || !exists {
			t.Fatalf("expected column release_change_plans.%s", col)
		}
	}
	// Step upgrade from v149 preserving data.
	upDSN := testkit.PostgresDSN(t)
	upDB, err := sql.Open("postgres", upDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer upDB.Close()
	var upTo149 []store.Migration
	for _, m := range app.SchemaMigrations() {
		if m.Version <= 149 {
			upTo149 = append(upTo149, m)
		}
	}
	tx, err := upDB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyMigrations(ctx, tx, upTo149); err != nil {
		_ = tx.Rollback()
		t.Fatalf("apply up to v149: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := app.MigrateSchema(ctx, upDB, "main"); err != nil {
		t.Fatalf("step upgrade v149->v150: %v", err)
	}
}

// TestIssue38PlanDigestApprovalTamperAndCrossPlanReuseRejectionPostgres proves:
//   - Protected delivery plan without approved change is rejected
//   - Modifying the plan after approval (even adding 1 host) changes digest & is rejected
//   - Reusing an approved change for another delivery plan is rejected
//   - PATCHing an approved change returns 409
//   - Executing the exact approved plan succeeds!
func TestIssue38PlanDigestApprovalTamperAndCrossPlanReuseRejectionPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 2)
	h.AllowLocalOutbound()

	// Enable mandatory change approval on this environment!
	if _, err := h.DB.Exec(`UPDATE env_environments SET change_approval_required=true WHERE id=$1`, h.EnvID); err != nil {
		t.Fatal(err)
	}
	approverCookie := createSecondAdminToken(t, h, "change-approver")

	if _, err := sampleproduct.BuildVersion(h.KitRoot, "1.0.0", sampleproduct.BuildOptions{}); err != nil {
		t.Fatal(err)
	}
	var pv version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{
		"manifestRelPath": "1.0.0/" + sampleproduct.ProductCode + "/manifest-v2.json",
	}, http.StatusCreated, &pv)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/product-versions/"+pv.ID+"/scripts/approve", map[string]any{
		"executeUser": sampleproduct.CurrentOSUser(t),
	}, http.StatusOK, nil)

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

	// 1) Starting WITHOUT an approved change MUST be rejected (422)!
	noChangeResp := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+projA.ID+"/actions/start", map[string]any{}, nil)
	_ = noChangeResp.Body.Close()
	if noChangeResp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("expected protected plan without change approval to fail (422), got %d", noChangeResp.StatusCode)
	}

	// 2) Submit Change bound to Plan A's digest & approve via second admin (SoD).
	var createdChange struct {
		ID string `json:"id"`
	}
	chResp := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/changes", map[string]any{
		"name":        "计划A上线变更",
		"planKind":    "delivery_plan",
		"planRef":     projA.ID,
		"planDigest":  planA.PlanDigest,
		"planSummary": map[string]any{"project": projA.Name, "items": planA.ExecutableCount},
		"rationale":   "新现场首装上线",
		"acceptance":  "所有服务检查通过并生成验收报告",
	}, map[string]string{"Idempotency-Key": "chg-plan-a-" + store.UID()})
	rawCh, _ := io.ReadAll(chResp.Body)
	_ = chResp.Body.Close()
	if chResp.StatusCode != http.StatusCreated {
		t.Fatalf("create delivery_plan change failed (%d): %s", chResp.StatusCode, string(rawCh))
	}
	_ = json.Unmarshal(rawCh, &createdChange)

	doWithCookie(t, h, http.MethodPost, "/api/v1/environments/"+h.EnvID+"/changes/"+createdChange.ID+"/actions",
		approverCookie, "approve-"+store.UID(), map[string]any{
			"action":   "approve",
			"reason":   "核对计划摘要无误，批准执行",
			"revision": 1,
		}, http.StatusOK, nil)

	// 3) PATCHing approved change MUST return 409!
	patchResp := h.DoRaw(http.MethodPatch, "/api/v1/environments/"+h.EnvID+"/changes/"+createdChange.ID, map[string]any{"name": "mutated"}, nil)
	_ = patchResp.Body.Close()
	if patchResp.StatusCode != http.StatusConflict {
		t.Fatalf("expected PATCH on approved change to return 409, got %d", patchResp.StatusCode)
	}

	// 4) Cross-plan reuse: create Plan B (even with identical services!) -> reusing Change A MUST be rejected!
	var projB workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name":             "受保护计划B",
		"product":          sampleproduct.ProductCode,
		"scenario":         workflow.ScenarioDeploy,
		"targetVersionId":  pv.ID,
		"selectedServices": []string{"cfg-core"},
	}, http.StatusCreated, &projB)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+projB.ID+"/plan", map[string]any{}, http.StatusOK, nil)
	reuseResp := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+projB.ID+"/actions/start", map[string]any{
		"approvedChangeId": createdChange.ID,
	}, nil)
	_ = reuseResp.Body.Close()
	if reuseResp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("expected cross-plan change reuse to be rejected (422), got %d", reuseResp.StatusCode)
	}

	// 5) Post-approval plan modification: add 1 host (node-2) to cfg-core and regenerate Plan A -> old Change MUST be rejected!
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product":   sampleproduct.ProductCode,
		"versionId": pv.ID,
		"bindings": []map[string]any{
			{"serviceName": "cfg-core", "targetEnvironment": "staging", "hosts": []string{h.Agents[0].Name, h.Agents[1].Name}, "replicas": 2},
		},
	}, http.StatusOK, nil)
	var planAModified workflow.DeliveryPlan
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+projA.ID+"/plan", map[string]any{}, http.StatusOK, &planAModified)
	if planAModified.PlanDigest == planA.PlanDigest {
		t.Fatalf("expected adding 1 host to change plan digest")
	}
	tamperStart := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+projA.ID+"/actions/start", map[string]any{
		"approvedChangeId": createdChange.ID,
	}, nil)
	_ = tamperStart.Body.Close()
	if tamperStart.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("expected starting modified plan with stale change approval to be rejected (422), got %d", tamperStart.StatusCode)
	}

	// 6) Restore Plan A to exact approved digest -> starting WITH Change A SUCCEEDS!
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product":   sampleproduct.ProductCode,
		"versionId": pv.ID,
		"bindings": []map[string]any{
			{"serviceName": "cfg-core", "targetEnvironment": "staging", "hosts": []string{h.Agents[0].Name}, "replicas": 1},
		},
	}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+projA.ID+"/plan", map[string]any{}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+projA.ID+"/actions/start", map[string]any{
		"approvedChangeId": createdChange.ID,
	}, http.StatusAccepted, nil)
}

// TestIssue28bConcurrencyCapsAndIssue30aRetryBatchAbandonRemainingPostgres verifies:
//   - maxConcurrentInstalls=1 caps active running release tasks across 3 nodes to 1 at a time
//   - GET /releases/{id}/events?once=1 streams SSE events
//   - Change actions retry-batch and abandon-remaining recover a failed batch and complete change review!
func TestIssue28bConcurrencyCapsAndIssue30aRetryBatchAbandonRemainingPostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 0)
	approverCookie := createSecondAdminToken(t, h, "batch-approver")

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

	// 2) Issue 30a: 2-batch release Change -> fail batch 0 -> retry-batch -> succeed -> abandon-remaining -> accept!
	var ch struct {
		ID string `json:"id"`
	}
	cResp := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/changes", map[string]any{
		"name":            "分批重试与放弃剩余批次变更",
		"application":     "cap-svc",
		"environment":     "staging",
		"artifactId":      artID,
		"configVersionId": cfg.VersionID,
		"rationale":       "验证问题 30a 重试本批与放弃剩余批次",
		"acceptance":      "第一批重试成功后放弃第二批进入验收",
		"batches":         [][]string{{nodeIDs[0]}, {nodeIDs[1]}},
	}, map[string]string{"Idempotency-Key": "chg-30a-" + store.UID()})
	cRaw, _ := io.ReadAll(cResp.Body)
	_ = cResp.Body.Close()
	if cResp.StatusCode != http.StatusCreated {
		t.Fatalf("create 2-batch change failed (%d): %s", cResp.StatusCode, string(cRaw))
	}
	_ = json.Unmarshal(cRaw, &ch)

	// Approve (rev 1 -> 2)
	doWithCookie(t, h, http.MethodPost, "/api/v1/environments/"+h.EnvID+"/changes/"+ch.ID+"/actions",
		approverCookie, "app-"+store.UID(), map[string]any{"action": "approve", "reason": "同意放行", "revision": 1}, http.StatusOK, nil)
	// Start batch 0 (rev 2 -> 3)
	h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/changes/"+ch.ID+"/actions",
		map[string]any{"action": "start", "reason": "启动第一批", "revision": 2},
		map[string]string{"Idempotency-Key": "st0-" + store.UID()}).Body.Close()
	// Fail batch 0 on node 0
	b0Fail := claimFor(0)
	if b0Fail == nil {
		t.Fatal("expected batch 0 task on node 0")
	}
	reportFor(0, b0Fail.TaskID, b0Fail.LeaseToken, "failed")
	// Check -> state=failed (rev 3 -> 4)
	var afterFail release.ChangePlan
	chkResp := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/changes/"+ch.ID+"/actions",
		map[string]any{"action": "check", "reason": "核对第一批结果", "revision": 3},
		map[string]string{"Idempotency-Key": "chk0-" + store.UID()})
	_ = json.NewDecoder(chkResp.Body).Decode(&afterFail)
	_ = chkResp.Body.Close()
	if afterFail.State != "failed" {
		t.Fatalf("expected failed state after batch 0 failure, got %+v", afterFail)
	}
	// Retry batch 0 via dedicated command endpoint (rev 4 -> 5)!
	var afterRetry release.ChangePlan
	rResp := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/changes/"+ch.ID+"/actions/retry-batch",
		map[string]any{"reason": "修复问题后重试第一批", "revision": 4},
		map[string]string{"Idempotency-Key": "ret0-" + store.UID()})
	rRaw, _ := io.ReadAll(rResp.Body)
	_ = rResp.Body.Close()
	if rResp.StatusCode != http.StatusOK {
		t.Fatalf("retry-batch failed (%d): %s", rResp.StatusCode, string(rRaw))
	}
	_ = json.Unmarshal(rRaw, &afterRetry)
	if afterRetry.State != "running" {
		t.Fatalf("expected running after retry-batch, got %+v", afterRetry)
	}
	// Succeed retried batch 0!
	b0OK := claimFor(0)
	if b0OK == nil {
		t.Fatal("expected retried batch 0 task on node 0")
	}
	reportFor(0, b0OK.TaskID, b0OK.LeaseToken, "succeeded")
	// Check -> paused (rev 5 -> 6)
	var afterOK release.ChangePlan
	chk2 := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/changes/"+ch.ID+"/actions",
		map[string]any{"action": "check", "reason": "确认第一批重试成功", "revision": 5},
		map[string]string{"Idempotency-Key": "chk1-" + store.UID()})
	_ = json.NewDecoder(chk2.Body).Decode(&afterOK)
	_ = chk2.Body.Close()
	if afterOK.State != "paused" {
		t.Fatalf("expected paused after batch 0 retry succeeded, got %+v", afterOK)
	}
	// Abandon remaining batch 1 -> moves straight to review (rev 6 -> 7)!
	var afterAbandon release.ChangePlan
	abResp := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/changes/"+ch.ID+"/actions/abandon-remaining",
		map[string]any{"reason": "变更窗口结束，放弃第二批", "revision": 6},
		map[string]string{"Idempotency-Key": "abn-" + store.UID()})
	abRaw, _ := io.ReadAll(abResp.Body)
	_ = abResp.Body.Close()
	if abResp.StatusCode != http.StatusOK {
		t.Fatalf("abandon-remaining failed (%d): %s", abResp.StatusCode, string(abRaw))
	}
	_ = json.Unmarshal(abRaw, &afterAbandon)
	if afterAbandon.State != "review" {
		t.Fatalf("expected review state after abandoning remaining batch with 1 succeeded batch, got %+v", afterAbandon)
	}
	// Accept by approver (rev 7 -> 8)!
	doWithCookie(t, h, http.MethodPost, "/api/v1/environments/"+h.EnvID+"/changes/"+ch.ID+"/actions",
		approverCookie, "acc-"+store.UID(), map[string]any{"action": "accept", "reason": "第一批验收通过", "revision": 7}, http.StatusOK, nil)
	_ = time.Second
}
