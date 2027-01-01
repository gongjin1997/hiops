package lifecycle_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"hiops/internal/agentproto"
	"hiops/internal/app"
	"hiops/internal/delivery/wire"
	"hiops/internal/deploy/release"
	"hiops/internal/httpx"
	"hiops/internal/store"
	"hiops/internal/testkit"
)

func newP606Harness(t *testing.T) (*app.Server, *httptest.Server, *http.Client, func(method, path string, body any, headers map[string]string) (*http.Response, []byte), string) {
	t.Helper()
	dsn := os.Getenv(testkit.DatabaseEnv)
	if dsn == "" {
		t.Skip("requires isolated Postgres (" + testkit.DatabaseEnv + ")")
	}
	db := testkit.FreshDB(t, dsn)
	adminPass := "Accept-" + rand.Text() + "-Aa2!"
	srv, err := app.New(t.Context(), db, app.Options{Delivery: wire.Options{CredentialKey: testkit.FileKey}, DSN: dsn, AdminPassword: adminPass})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler(nil))
	t.Cleanup(ts.Close)

	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Jar: jar, Timeout: 15 * time.Second}

	doJSON := func(method, path string, body any, headers map[string]string) (*http.Response, []byte) {
		t.Helper()
		var reader io.Reader
		if body != nil {
			raw, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			reader = bytes.NewReader(raw)
		}
		req, err := http.NewRequest(method, ts.URL+path, reader)
		if err != nil {
			t.Fatal(err)
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		testkit.AttachCSRF(client, req)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		return resp, raw
	}

	resp, raw := doJSON(http.MethodPost, "/api/v1/login", map[string]string{
		"username": "admin",
		"password": adminPass,
	}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("admin login failed: %d %s", resp.StatusCode, string(raw))
	}
	return srv, ts, client, doJSON, adminPass
}

func uploadTestArtifact(t *testing.T, ts *httptest.Server, client *http.Client, envID, name, version, filename string, content []byte) string {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if err := mw.WriteField("name", name); err != nil {
		t.Fatal(err)
	}
	if err := mw.WriteField("version", version); err != nil {
		t.Fatal(err)
	}
	fw, err := mw.CreateFormFile("file", filename)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(content); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/environments/"+envID+"/artifacts", &buf)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	testkit.AttachCSRF(client, req)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("upload artifact %s@%s failed: %d %s", name, version, resp.StatusCode, string(raw))
	}
	var out struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || out.ID == "" {
		t.Fatalf("decode artifact response: %v %s", err, string(raw))
	}
	return out.ID
}

func agentClaim(t *testing.T, ts *httptest.Server, nodeID, token string) *agentproto.ReleaseWork {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, ts.URL+"/agent/v1/claim", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-Node-ID", nodeID)
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("agent claim %s failed: %d %s", nodeID, resp.StatusCode, string(raw))
	}
	var out agentproto.ClaimReply
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out.Work
}

func agentReport(t *testing.T, ts *httptest.Server, nodeID, token, taskID, lease, status string, progress int, msg string) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{
		"leaseToken": lease,
		"status":     status,
		"progress":   progress,
		"message":    msg,
	})
	req, err := http.NewRequest(http.MethodPost, ts.URL+"/agent/v1/tasks/"+taskID+"/report", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-Node-ID", nodeID)
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("agent report %s=%s failed: %d %s", taskID, status, resp.StatusCode, string(raw))
	}
}

func TestReleaseLifecycleRetryCancelRollbackAndGuardsPostgres(t *testing.T) {
	srv, ts, client, doJSON, _ := newP606Harness(t)

	type nodeCred struct {
		ID    string `json:"id"`
		Token string `json:"token"`
	}
	nodes := make([]nodeCred, 3)
	for i, name := range []string{"p606-node-a", "p606-node-b", "p606-node-c"} {
		resp, raw := doJSON(http.MethodPost, "/api/v1/environments/main/nodes", map[string]any{
			"name":    name,
			"address": "192.0.2." + strconv.Itoa(10+i),
		}, nil)
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("register node %s failed: %d %s", name, resp.StatusCode, string(raw))
		}
		if err := json.Unmarshal(raw, &nodes[i]); err != nil {
			t.Fatal(err)
		}
	}

	artV1 := uploadTestArtifact(t, ts, client, "main", "p606-svc", "1.0.0", "p606-svc-1.0.0.tar.gz", []byte("payload-v1"))
	artV2 := uploadTestArtifact(t, ts, client, "main", "p606-svc", "2.0.0", "p606-svc-2.0.0.tar.gz", []byte("payload-v2"))

	var cfgV1, cfgV2 struct {
		VersionID string `json:"versionId"`
	}
	for _, tc := range []struct {
		name    string
		content string
		dst     *struct {
			VersionID string `json:"versionId"`
		}
	}{
		{"p606-cfg-v1", "VERSION=1\n", &cfgV1},
		{"p606-cfg-v2", "VERSION=2\n", &cfgV2},
	} {
		resp, raw := doJSON(http.MethodPost, "/api/v1/environments/main/config-center/files", map[string]any{
			"name":     tc.name,
			"uploadId": testkit.ConfigUpload(t, srv.DB, "main", "initial-admin", srv.IAM.CredentialKey, tc.content),
		}, nil)
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("create config %s failed: %d %s", tc.name, resp.StatusCode, string(raw))
		}
		if err := json.Unmarshal(raw, tc.dst); err != nil {
			t.Fatal(err)
		}
	}

	// 1) Idempotent create replay (200) and conflicting intent (409).
	v1Body := map[string]any{
		"name":            "基线发布 v1",
		"application":     "p606-app",
		"artifactId":      artV1,
		"configVersionId": cfgV1.VersionID,
		"nodeIds":         []string{nodes[0].ID, nodes[1].ID},
	}
	resp, raw := doJSON(http.MethodPost, "/api/v1/environments/main/releases", v1Body, map[string]string{"Idempotency-Key": "p606-v1"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create v1 release failed: %d %s", resp.StatusCode, string(raw))
	}
	var relV1 release.ReleaseRecord
	if err := json.Unmarshal(raw, &relV1); err != nil {
		t.Fatal(err)
	}
	replayResp, replayRaw := doJSON(http.MethodPost, "/api/v1/environments/main/releases", v1Body, map[string]string{"Idempotency-Key": "p606-v1"})
	if replayResp.StatusCode != http.StatusOK {
		t.Fatalf("idempotent replay status=%d want 200: %s", replayResp.StatusCode, string(replayRaw))
	}
	var replayRel release.ReleaseRecord
	if err := json.Unmarshal(replayRaw, &replayRel); err != nil || replayRel.ID != relV1.ID {
		t.Fatalf("idempotent replay mismatch: %+v vs %s", replayRel, relV1.ID)
	}
	conflictBody := map[string]any{
		"name":            "冲突名称 v1",
		"application":     "p606-app",
		"artifactId":      artV1,
		"configVersionId": cfgV1.VersionID,
		"nodeIds":         []string{nodes[0].ID, nodes[1].ID},
	}
	conflictResp, _ := doJSON(http.MethodPost, "/api/v1/environments/main/releases", conflictBody, map[string]string{"Idempotency-Key": "p606-v1"})
	if conflictResp.StatusCode != http.StatusConflict {
		t.Fatalf("conflicting idempotency key status=%d want 409", conflictResp.StatusCode)
	}

	// Complete v1 on node-a & node-b.
	for i := 0; i < 2; i++ {
		w := agentClaim(t, ts, nodes[i].ID, nodes[i].Token)
		if w == nil {
			t.Fatalf("expected node %d to claim v1", i)
		}
		agentReport(t, ts, nodes[i].ID, nodes[i].Token, w.TaskID, w.LeaseToken, "succeeded", 100, "v1 installed")
	}

	// 2) Rollback on first release (no prior version) must return 409.
	rbFirstResp, _ := doJSON(http.MethodPost, "/api/v1/environments/main/releases/"+relV1.ID+"/rollback", map[string]any{}, map[string]string{"Idempotency-Key": "p606-rb-first"})
	if rbFirstResp.StatusCode != http.StatusConflict {
		t.Fatalf("rollback first release status=%d want 409", rbFirstResp.StatusCode)
	}

	// 3) Partial failure on v2 (node-a succeeds, node-b fails) -> retry must target ONLY node-b.
	resp, raw = doJSON(http.MethodPost, "/api/v1/environments/main/releases", map[string]any{
		"name":            "升级发布 v2 部分失败",
		"application":     "p606-app",
		"artifactId":      artV2,
		"configVersionId": cfgV2.VersionID,
		"nodeIds":         []string{nodes[0].ID, nodes[1].ID},
	}, map[string]string{"Idempotency-Key": "p606-v2-partial"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create v2 release failed: %d %s", resp.StatusCode, string(raw))
	}
	var relV2 release.ReleaseRecord
	if err := json.Unmarshal(raw, &relV2); err != nil {
		t.Fatal(err)
	}
	wA := agentClaim(t, ts, nodes[0].ID, nodes[0].Token)
	wB := agentClaim(t, ts, nodes[1].ID, nodes[1].Token)
	if wA == nil || wB == nil {
		t.Fatalf("expected both nodes to claim v2: wA=%v wB=%v", wA, wB)
	}
	agentReport(t, ts, nodes[0].ID, nodes[0].Token, wA.TaskID, wA.LeaseToken, "succeeded", 100, "node-a ok")
	agentReport(t, ts, nodes[1].ID, nodes[1].Token, wB.TaskID, wB.LeaseToken, "failed", 40, "node-b disk full")

	retryResp, retryRaw := doJSON(http.MethodPost, "/api/v1/environments/main/releases/"+relV2.ID+"/retry", map[string]any{}, map[string]string{"Idempotency-Key": "p606-retry-v2"})
	if retryResp.StatusCode != http.StatusCreated {
		t.Fatalf("retry failed release status=%d want 201: %s", retryResp.StatusCode, string(retryRaw))
	}
	var retryDetail release.ReleaseRecord
	if err := json.Unmarshal(retryRaw, &retryDetail); err != nil {
		t.Fatal(err)
	}
	if retryDetail.Operation != "retry" || retryDetail.SourceReleaseID != relV2.ID {
		t.Fatalf("unexpected retry metadata: %+v", retryDetail)
	}
	if len(retryDetail.Nodes) != 1 || retryDetail.Nodes[0].NodeID != nodes[1].ID {
		t.Fatalf("retry should target only failed node-b (%s), got %+v", nodes[1].ID, retryDetail.Nodes)
	}
	// Cancel queued retry release immediately.
	cancelQResp, cancelQRaw := doJSON(http.MethodPost, "/api/v1/environments/main/releases/"+retryDetail.ID+"/cancel", nil, nil)
	if cancelQResp.StatusCode != http.StatusOK {
		t.Fatalf("cancel queued release status=%d want 200: %s", cancelQResp.StatusCode, string(cancelQRaw))
	}
	var cancelQDetail release.ReleaseRecord
	if err := json.Unmarshal(cancelQRaw, &cancelQDetail); err != nil {
		t.Fatal(err)
	}
	if cancelQDetail.Status != "cancelled" || !cancelQDetail.CancelRequested {
		t.Fatalf("queued cancel did not mark cancelled: %+v", cancelQDetail)
	}

	// 4) Historical rollback lifecycle on node-c: v1 succeeded -> v2 succeeded -> rollback restores v1.
	for _, tc := range []struct {
		key, name, art, cfg string
		out                 *release.ReleaseRecord
	}{
		{"p606-rb-v1", "回滚基线 v1", artV1, cfgV1.VersionID, nil},
		{"p606-rb-v2", "回滚升级 v2", artV2, cfgV2.VersionID, nil},
	} {
		r, b := doJSON(http.MethodPost, "/api/v1/environments/main/releases", map[string]any{
			"name":            tc.name,
			"application":     "p606-rb",
			"artifactId":      tc.art,
			"configVersionId": tc.cfg,
			"nodeIds":         []string{nodes[2].ID},
		}, map[string]string{"Idempotency-Key": tc.key})
		if r.StatusCode != http.StatusCreated {
			t.Fatalf("create %s failed: %d %s", tc.key, r.StatusCode, string(b))
		}
		var rec release.ReleaseRecord
		if err := json.Unmarshal(b, &rec); err != nil {
			t.Fatal(err)
		}
		w := agentClaim(t, ts, nodes[2].ID, nodes[2].Token)
		if w == nil {
			t.Fatalf("node-c did not claim %s", tc.key)
		}
		agentReport(t, ts, nodes[2].ID, nodes[2].Token, w.TaskID, w.LeaseToken, "succeeded", 100, "ok")
		if tc.key == "p606-rb-v2" {
			rbResp, rbRaw := doJSON(http.MethodPost, "/api/v1/environments/main/releases/"+rec.ID+"/rollback", map[string]any{}, map[string]string{"Idempotency-Key": "p606-rb-exec"})
			if rbResp.StatusCode != http.StatusCreated {
				t.Fatalf("rollback v2->v1 failed: %d %s", rbResp.StatusCode, string(rbRaw))
			}
			var rbDetail release.ReleaseRecord
			if err := json.Unmarshal(rbRaw, &rbDetail); err != nil {
				t.Fatal(err)
			}
			if rbDetail.Operation != "rollback" || rbDetail.ArtifactID != artV1 || rbDetail.ConfigVersionID != cfgV1.VersionID || rbDetail.SourceReleaseID != rec.ID {
				t.Fatalf("unexpected rollback target: %+v", rbDetail)
			}
			wRB := agentClaim(t, ts, nodes[2].ID, nodes[2].Token)
			if wRB == nil {
				t.Fatal("node-c did not claim rollback work")
			}
			agentReport(t, ts, nodes[2].ID, nodes[2].Token, wRB.TaskID, wRB.LeaseToken, "succeeded", 100, "restored v1")
		}
	}
	// Verify node-c installation evidence now reflects restored v1 with previousArtifactId=artV2.
	nodesResp, nodesRaw := doJSON(http.MethodGet, "/api/v1/environments/main/nodes?application=p606-rb", nil, nil)
	if nodesResp.StatusCode != http.StatusOK {
		t.Fatalf("list nodes installation failed: %d %s", nodesResp.StatusCode, string(nodesRaw))
	}
	var nodeList struct {
		Items []struct {
			ID           string `json:"id"`
			Installation *struct {
				State              string `json:"state"`
				ArtifactID         string `json:"artifactId"`
				ArtifactVersion    string `json:"artifactVersion"`
				PreviousArtifactID string `json:"previousArtifactId"`
			} `json:"installation"`
		} `json:"items"`
	}
	if err := json.Unmarshal(nodesRaw, &nodeList); err != nil {
		t.Fatal(err)
	}
	foundRestored := false
	for _, item := range nodeList.Items {
		if item.ID == nodes[2].ID && item.Installation != nil {
			if item.Installation.State != "known" || item.Installation.ArtifactID != artV1 || item.Installation.ArtifactVersion != "1.0.0" || item.Installation.PreviousArtifactID != artV2 {
				t.Fatalf("unexpected restored installation evidence: %+v", item.Installation)
			}
			foundRestored = true
		}
	}
	if !foundRestored {
		t.Fatalf("node-c missing from installation listing: %s", string(nodesRaw))
	}

	// 5) Cancel in-flight release: running node stays running, queued node becomes cancelled.
	resp, raw = doJSON(http.MethodPost, "/api/v1/environments/main/releases", map[string]any{
		"name":            "在途取消验证",
		"application":     "p606-cancel",
		"artifactId":      artV1,
		"configVersionId": cfgV1.VersionID,
		"nodeIds":         []string{nodes[0].ID, nodes[1].ID},
	}, map[string]string{"Idempotency-Key": "p606-inflight"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create inflight release failed: %d %s", resp.StatusCode, string(raw))
	}
	var relInf release.ReleaseRecord
	_ = json.Unmarshal(raw, &relInf)
	wInf := agentClaim(t, ts, nodes[0].ID, nodes[0].Token)
	if wInf == nil {
		t.Fatal("node-a failed to claim inflight release")
	}
	cancelInfResp, cancelInfRaw := doJSON(http.MethodPost, "/api/v1/environments/main/releases/"+relInf.ID+"/cancel", nil, nil)
	if cancelInfResp.StatusCode != http.StatusOK {
		t.Fatalf("cancel inflight failed: %d %s", cancelInfResp.StatusCode, string(cancelInfRaw))
	}
	var infDetail release.ReleaseRecord
	_ = json.Unmarshal(cancelInfRaw, &infDetail)
	if !infDetail.CancelRequested || infDetail.Status != "running" {
		t.Fatalf("expected inflight cancelRequested=true & status=running, got %+v", infDetail)
	}
	taskState := map[string]string{}
	for _, tk := range infDetail.Nodes {
		taskState[tk.NodeID] = tk.Status
	}
	if taskState[nodes[0].ID] != "running" || taskState[nodes[1].ID] != "cancelled" {
		t.Fatalf("expected node-a=running and node-b=cancelled, got %v", taskState)
	}
	agentReport(t, ts, nodes[0].ID, nodes[0].Token, wInf.TaskID, wInf.LeaseToken, "succeeded", 100, "done")
	finalInfResp, finalInfRaw := doJSON(http.MethodGet, "/api/v1/environments/main/releases/"+relInf.ID, nil, nil)
	if finalInfResp.StatusCode != http.StatusOK {
		t.Fatalf("get final inflight failed: %d", finalInfResp.StatusCode)
	}
	var finalInf release.ReleaseRecord
	_ = json.Unmarshal(finalInfRaw, &finalInf)
	if finalInf.Status != "cancelled" {
		t.Fatalf("expected aggregate cancelled after running task finished with queued task cancelled, got %s", finalInf.Status)
	}

	// 6) Read-only viewer receives 403 on release creation, 200 on list.
	viewerPass := "Viewer-" + rand.Text() + "-Aa2!"
	uResp, uRaw := doJSON(http.MethodPost, "/api/v1/accounts", map[string]any{
		"username": "p606-viewer",
		"name":     "只读验收员",
	}, nil)
	if uResp.StatusCode != http.StatusCreated {
		t.Fatalf("create viewer account failed: %d %s", uResp.StatusCode, string(uRaw))
	}
	var viewerAccount struct {
		Account struct {
			ID string `json:"id"`
		} `json:"account"`
		TemporaryPassword string `json:"temporaryPassword"`
	}
	_ = json.Unmarshal(uRaw, &viewerAccount)
	mResp, mRaw := doJSON(http.MethodPut, "/api/v1/system/environments/main/members/"+viewerAccount.Account.ID, map[string]any{
		"level": "read",
	}, nil)
	if mResp.StatusCode != http.StatusOK && mResp.StatusCode != http.StatusCreated {
		t.Fatalf("add viewer member failed: %d %s", mResp.StatusCode, string(mRaw))
	}
	vJar, _ := cookiejar.New(nil)
	vClient := &http.Client{Jar: vJar, Timeout: 10 * time.Second}
	vReqJSON := func(method, path string, body any, headers map[string]string) int {
		t.Helper()
		var rdr io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		}
		req, _ := http.NewRequest(method, ts.URL+path, rdr)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		testkit.AttachCSRF(vClient, req)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		res, err := vClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		return res.StatusCode
	}
	if st := vReqJSON(http.MethodPost, "/api/v1/login", map[string]string{"username": "p606-viewer", "password": viewerAccount.TemporaryPassword}, nil); st != http.StatusOK {
		t.Fatalf("viewer temp login failed: %d", st)
	}
	if st := vReqJSON(http.MethodPost, "/api/v1/me/password", map[string]string{"current": viewerAccount.TemporaryPassword, "new": viewerPass}, nil); st != http.StatusOK {
		t.Fatalf("viewer activate password failed: %d", st)
	}
	if st := vReqJSON(http.MethodPost, "/api/v1/login", map[string]string{"username": "p606-viewer", "password": viewerPass}, nil); st != http.StatusOK {
		t.Fatalf("viewer login failed: %d", st)
	}
	if st := vReqJSON(http.MethodGet, "/api/v1/environments/main/deploy/records?kind=release", nil, nil); st != http.StatusOK {
		t.Fatalf("viewer list releases status=%d want 200", st)
	}
	if st := vReqJSON(http.MethodPost, "/api/v1/environments/main/releases", map[string]any{
		"name":            "只读越权发布",
		"application":     "p606-app",
		"artifactId":      artV1,
		"configVersionId": cfgV1.VersionID,
		"nodeIds":         []string{nodes[0].ID},
	}, map[string]string{"Idempotency-Key": "p606-ro-attempt"}); st != http.StatusForbidden {
		t.Fatalf("viewer create release status=%d want 403", st)
	}

	// 7) Production environment requires exact environment name confirmation (422 missing/wrong, 201 exact).
	prodEnvName := "验收生产环境"
	pEnvResp, pEnvRaw := doJSON(http.MethodPost, "/api/v1/system/environments", map[string]any{
		"name":  prodEnvName,
		"class": "production",
	}, nil)
	if pEnvResp.StatusCode != http.StatusCreated {
		t.Fatalf("create production env failed: %d %s", pEnvResp.StatusCode, string(pEnvRaw))
	}
	var prodEnv struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(pEnvRaw, &prodEnv)
	pNodeResp, pNodeRaw := doJSON(http.MethodPost, "/api/v1/environments/"+prodEnv.ID+"/nodes", map[string]any{
		"name":    "prod-node-1",
		"address": "192.0.2.99",
	}, nil)
	if pNodeResp.StatusCode != http.StatusCreated {
		t.Fatalf("create prod node failed: %d %s", pNodeResp.StatusCode, string(pNodeRaw))
	}
	var pNode nodeCred
	_ = json.Unmarshal(pNodeRaw, &pNode)
	pArt := uploadTestArtifact(t, ts, client, prodEnv.ID, "p606-prod", "1.0.0", "p606-prod.tar.gz", []byte("prod-pkg"))
	var pCfg struct {
		VersionID string `json:"versionId"`
	}
	pCfgResp, pCfgRaw := doJSON(http.MethodPost, "/api/v1/environments/"+prodEnv.ID+"/config-center/files", map[string]any{
		"name":     "p606-prod-cfg",
		"uploadId": testkit.ConfigUpload(t, srv.DB, prodEnv.ID, "initial-admin", srv.IAM.CredentialKey, "ENV=prod\n"),
	}, nil)
	if pCfgResp.StatusCode != http.StatusCreated {
		t.Fatalf("create prod cfg failed: %d %s", pCfgResp.StatusCode, string(pCfgRaw))
	}
	_ = json.Unmarshal(pCfgRaw, &pCfg)

	for _, tc := range []struct {
		key     string
		confirm string
		want    int
	}{
		{"prod-missing", "", http.StatusUnprocessableEntity},
		{"prod-wrong", "错误环境名", http.StatusUnprocessableEntity},
		{"prod-valid", prodEnvName, http.StatusCreated},
	} {
		payload := map[string]any{
			"name":            "生产确认验证-" + tc.key,
			"application":     "p606-prod",
			"artifactId":      pArt,
			"configVersionId": pCfg.VersionID,
			"nodeIds":         []string{pNode.ID},
		}
		if tc.confirm != "" {
			payload["confirmEnvironment"] = tc.confirm
		}
		r, b := doJSON(http.MethodPost, "/api/v1/environments/"+prodEnv.ID+"/releases", payload, map[string]string{"Idempotency-Key": tc.key})
		if r.StatusCode != tc.want {
			t.Fatalf("prod confirm case %s status=%d want %d: %s", tc.key, r.StatusCode, tc.want, string(b))
		}
	}
}

func TestReleaseEventsCursorResumeSSEAndIsolationPostgres(t *testing.T) {
	srv, ts, client, doJSON, _ := newP606Harness(t)

	// Create peer environment to verify cross-environment event isolation.
	peerResp, peerRaw := doJSON(http.MethodPost, "/api/v1/system/environments", map[string]any{
		"name":  "隔离对照环境",
		"class": "staging",
	}, nil)
	if peerResp.StatusCode != http.StatusCreated {
		t.Fatalf("create peer env failed: %d %s", peerResp.StatusCode, string(peerRaw))
	}
	var peerEnv struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(peerRaw, &peerEnv)

	nodeResp, nodeRaw := doJSON(http.MethodPost, "/api/v1/environments/main/nodes", map[string]any{
		"name":    "evt-node-1",
		"address": "192.0.2.55",
	}, nil)
	if nodeResp.StatusCode != http.StatusCreated {
		t.Fatalf("register node failed: %d %s", nodeResp.StatusCode, string(nodeRaw))
	}
	var node struct {
		ID    string `json:"id"`
		Token string `json:"token"`
	}
	_ = json.Unmarshal(nodeRaw, &node)

	artID := uploadTestArtifact(t, ts, client, "main", "evt-svc", "1.0.0", "evt-svc.tar.gz", []byte("evt-payload"))
	var cfg struct {
		VersionID string `json:"versionId"`
	}
	cfgResp, cfgRaw := doJSON(http.MethodPost, "/api/v1/environments/main/config-center/files", map[string]any{
		"name":     "evt-cfg",
		"uploadId": testkit.ConfigUpload(t, srv.DB, "main", "initial-admin", srv.IAM.CredentialKey, "A=1\n"),
	}, nil)
	if cfgResp.StatusCode != http.StatusCreated {
		t.Fatalf("create cfg failed: %d %s", cfgResp.StatusCode, string(cfgRaw))
	}
	_ = json.Unmarshal(cfgRaw, &cfg)

	// Release 1 with multiple progress events.
	r1Resp, r1Raw := doJSON(http.MethodPost, "/api/v1/environments/main/releases", map[string]any{
		"name":            "事件续读验证-1",
		"application":     "evt-app",
		"artifactId":      artID,
		"configVersionId": cfg.VersionID,
		"nodeIds":         []string{node.ID},
	}, map[string]string{"Idempotency-Key": "evt-rel-1"})
	if r1Resp.StatusCode != http.StatusCreated {
		t.Fatalf("create rel1 failed: %d %s", r1Resp.StatusCode, string(r1Raw))
	}
	var rel1 release.ReleaseRecord
	_ = json.Unmarshal(r1Raw, &rel1)
	w1 := agentClaim(t, ts, node.ID, node.Token)
	agentReport(t, ts, node.ID, node.Token, w1.TaskID, w1.LeaseToken, "running", 30, "downloading")
	agentReport(t, ts, node.ID, node.Token, w1.TaskID, w1.LeaseToken, "running", 70, "installing")
	agentReport(t, ts, node.ID, node.Token, w1.TaskID, w1.LeaseToken, "succeeded", 100, "done")

	// Release 2 to obtain a foreign seq outside release 1.
	r2Resp, r2Raw := doJSON(http.MethodPost, "/api/v1/environments/main/releases", map[string]any{
		"name":            "事件续读验证-2",
		"application":     "evt-app",
		"artifactId":      artID,
		"configVersionId": cfg.VersionID,
		"nodeIds":         []string{node.ID},
	}, map[string]string{"Idempotency-Key": "evt-rel-2"})
	if r2Resp.StatusCode != http.StatusCreated {
		t.Fatalf("create rel2 failed: %d %s", r2Resp.StatusCode, string(r2Raw))
	}
	var rel2 release.ReleaseRecord
	_ = json.Unmarshal(r2Raw, &rel2)

	type eventFeed struct {
		Items []struct {
			Seq  string `json:"seq"`
			Kind string `json:"kind"`
		} `json:"items"`
		Next    string `json:"next"`
		Latest  string `json:"latest"`
		HasMore bool   `json:"hasMore"`
	}
	path := "/api/v1/environments/main/releases/" + rel1.ID + "/events"
	for _, query := range []string{"after=", "after=-1", "after=1&after=2", "after=%xx", "lastEventId=1", "stream=maybe"} {
		res, _ := doJSON(http.MethodGet, path+"?"+query, nil, nil)
		if res.StatusCode != 400 {
			t.Errorf("错误的发布续读条件 %s 返回 %d", query, res.StatusCode)
		}
	}
	allResp, allRaw := doJSON(http.MethodGet, path+"?after=0", nil, nil)
	if allResp.StatusCode != http.StatusOK {
		t.Fatalf("get all events failed: %d %s", allResp.StatusCode, string(allRaw))
	}
	var allFeed eventFeed
	if err := json.Unmarshal(allRaw, &allFeed); err != nil {
		t.Fatal(err)
	}
	if len(allFeed.Items) < 5 {
		t.Fatalf("expected >=5 events on rel1, got %d", len(allFeed.Items))
	}
	last := allFeed.Items[len(allFeed.Items)-1].Seq
	if allFeed.Next != last || allFeed.Latest != last || allFeed.HasMore {
		t.Fatalf("初始事件游标有误 %s", allRaw)
	}
	idleResp, idleRaw := doJSON(http.MethodGet, path+"?after="+last, nil, nil)
	var idle eventFeed
	if err := json.Unmarshal(idleRaw, &idle); err != nil || idleResp.StatusCode != http.StatusOK || idle.Items == nil || len(idle.Items) != 0 || idle.Next != last || idle.Latest != last || idle.HasMore {
		t.Fatalf("续读到末尾应保留游标并返回空数组 %d %s", idleResp.StatusCode, idleRaw)
	}
	midIdx := len(allFeed.Items) / 2
	midSeq := allFeed.Items[midIdx].Seq
	wantTail := len(allFeed.Items) - midIdx - 1

	// Resume via ?after=<midSeq> and via Last-Event-ID: <midSeq>.
	afterResp, afterRaw := doJSON(http.MethodGet, "/api/v1/environments/main/releases/"+rel1.ID+"/events?after="+midSeq, nil, nil)
	if afterResp.StatusCode != http.StatusOK {
		t.Fatalf("events after=%s failed: %d %s", midSeq, afterResp.StatusCode, string(afterRaw))
	}
	var afterFeed eventFeed
	_ = json.Unmarshal(afterRaw, &afterFeed)
	if len(afterFeed.Items) != wantTail {
		t.Fatalf("after=%s returned %d items, want %d", midSeq, len(afterFeed.Items), wantTail)
	}
	hdrResp, hdrRaw := doJSON(http.MethodGet, "/api/v1/environments/main/releases/"+rel1.ID+"/events", nil, map[string]string{"Last-Event-ID": midSeq})
	if hdrResp.StatusCode != http.StatusOK {
		t.Fatalf("events Last-Event-ID=%s failed: %d %s", midSeq, hdrResp.StatusCode, string(hdrRaw))
	}
	var hdrFeed eventFeed
	_ = json.Unmarshal(hdrRaw, &hdrFeed)
	if len(hdrFeed.Items) != wantTail || hdrFeed.Items[0].Seq != afterFeed.Items[0].Seq {
		t.Fatalf("Last-Event-ID mismatch: %+v vs %+v", hdrFeed, afterFeed)
	}

	// Out-of-range cursor (409), invalid cursor (400), and foreign release cursor (409).
	if r, _ := doJSON(http.MethodGet, "/api/v1/environments/main/releases/"+rel1.ID+"/events?after=999999", nil, nil); r.StatusCode != http.StatusConflict {
		t.Fatalf("out-of-range after status=%d want 409", r.StatusCode)
	}
	if r, _ := doJSON(http.MethodGet, "/api/v1/environments/main/releases/"+rel1.ID+"/events?after=-1", nil, nil); r.StatusCode != http.StatusBadRequest {
		t.Fatalf("negative after status=%d want 400", r.StatusCode)
	}
	r2EvtResp, r2EvtRaw := doJSON(http.MethodGet, "/api/v1/environments/main/releases/"+rel2.ID+"/events?after=0", nil, nil)
	if r2EvtResp.StatusCode != http.StatusOK {
		t.Fatalf("get rel2 events failed: %d", r2EvtResp.StatusCode)
	}
	var r2Feed eventFeed
	_ = json.Unmarshal(r2EvtRaw, &r2Feed)
	if len(r2Feed.Items) == 0 {
		t.Fatal("expected rel2 to have queued event")
	}
	// Release 1's first seq does not belong to release 2 (and is < rel2.latest), so rel2 must reject it with 409.
	if r, b := doJSON(http.MethodGet, "/api/v1/environments/main/releases/"+rel2.ID+"/events?after="+allFeed.Items[0].Seq, nil, nil); r.StatusCode != http.StatusConflict {
		t.Fatalf("foreign seq cursor status=%d want 409: %s", r.StatusCode, string(b))
	}

	// Cross-environment isolation on events returns 404.
	if r, _ := doJSON(http.MethodGet, "/api/v1/environments/"+peerEnv.ID+"/releases/"+rel1.ID+"/events?after=0", nil, nil); r.StatusCode != http.StatusNotFound {
		t.Fatalf("cross-env release events status=%d want 404", r.StatusCode)
	}

	// Live SSE stream=1&after=<midSeq> delivers strictly seq > midSeq and exits cleanly on cancel.
	sseCtx, sseCancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer sseCancel()
	sseReq, err := http.NewRequestWithContext(sseCtx, http.MethodGet, ts.URL+"/api/v1/environments/main/releases/"+rel1.ID+"/events?stream=1&after="+midSeq, nil)
	if err != nil {
		t.Fatal(err)
	}
	sseResp, err := client.Do(sseReq)
	if err != nil {
		t.Fatal(err)
	}
	defer sseResp.Body.Close()
	if sseResp.StatusCode != http.StatusOK || !strings.HasPrefix(sseResp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("SSE headers unexpected: status=%d ct=%q", sseResp.StatusCode, sseResp.Header.Get("Content-Type"))
	}
	midNum, _ := strconv.ParseInt(midSeq, 10, 64)
	var sseIDs []int64
	scanner := bufio.NewScanner(sseResp.Body)
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "id: ") {
			idVal, err := strconv.ParseInt(strings.TrimSpace(strings.TrimPrefix(line, "id: ")), 10, 64)
			if err != nil {
				t.Fatalf("bad SSE id line %q: %v", line, err)
			}
			if idVal <= midNum {
				t.Fatalf("SSE delivered event %d <= cursor %d", idVal, midNum)
			}
			sseIDs = append(sseIDs, idVal)
			if len(sseIDs) == wantTail {
				sseCancel()
				break
			}
		}
	}
	if len(sseIDs) != wantTail {
		t.Fatalf("SSE delivered %d events, want %d (ids=%v)", len(sseIDs), wantTail, sseIDs)
	}

	// Revoked/logged-out session must be rejected on events endpoint.
	revokedReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/environments/main/releases/"+rel1.ID+"/events?after=0", nil)
	revokedReq.AddCookie(&http.Cookie{Name: httpx.SessionCookieName, Value: "revoked-" + store.UID()})
	revokedResp, err := ts.Client().Do(revokedReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = revokedResp.Body.Close()
	if revokedResp.StatusCode != http.StatusUnauthorized && revokedResp.StatusCode != http.StatusForbidden {
		t.Fatalf("revoked session status=%d want 401/403", revokedResp.StatusCode)
	}
}
