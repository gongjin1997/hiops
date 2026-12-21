package previous_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"hiops/internal/agentproto"
	"hiops/internal/app"
	"hiops/internal/audit"
	"hiops/internal/delivery/wire"
	"hiops/internal/iam"
	"hiops/internal/migrate/previous"
	"hiops/internal/store"
)

func TestUpgradePreservesInstalledExecutableServicePostgres(t *testing.T) {
	ctx := t.Context()
	db, dsn := createIsolatedDatabase(t, "hiops_svc_upg")
	loadSanitizedBaselineSQL(t, db)

	const (
		credKey    = "7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b"
		nodeID     = "p802-node-01"
		nodeName   = "p802-prod-node-01"
		nodeAddr   = "192.0.2.77"
		nodeToken  = "p802-preupgrade-node-token-0123456789abcdef"
		appSlug    = "p802svc"
		envSlug    = "staging"
		artifactID = "p802-art-01"
		configID   = "p802-cfgset-01"
		cfgVerID   = "p802-cfgver-01"
		releaseID  = "p802-rel-01"
		taskID     = "p802-task-01"
	)
	payload := []byte("\x7fELF-p802-preupgrade-executable-fixture")
	artSum := sha256.Sum256(payload)
	artSHA := hex.EncodeToString(artSum[:])
	cfgContent := "listen=127.0.0.1:18901\nmode=production\n"
	cfgSum := sha256.Sum256([]byte(cfgContent))
	cfgSHA := hex.EncodeToString(cfgSum[:])
	tokenHash := store.TokenDigest(nodeToken)

	// Record unseeded baseline count before adding the pre-upgrade executable fixture.
	var unseededExecCount int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM public.relay_releases WHERE package_format IN ('executable','elasticsearch-tar')`).Scan(&unseededExecCount); err != nil {
		t.Fatalf("count unseeded executable releases: %v", err)
	}
	if unseededExecCount != 0 {
		t.Fatalf("expected sanitized baseline to have 0 executable releases, got %d", unseededExecCount)
	}

	// Seed pre-upgrade node + executable release + succeeded task + active installation in main.
	seedStmts := []struct {
		query string
		args  []any
	}{
		{
			`INSERT INTO public.nodes(id, project_id, name, environment, address, token_hash, last_seen)
VALUES ($1, 'main', $2, $3, $4, $5, now())`,
			[]any{nodeID, nodeName, envSlug, nodeAddr, tokenHash},
		},
		{
			`INSERT INTO public.artifacts(id, project_id, name, version, filename, sha256, body)
VALUES ($1, 'main', $2, '1.0.0', 'program', $3, $4)`,
			[]any{artifactID, appSlug, artSHA, payload},
		},
		{
			`INSERT INTO public.config_sets(id, project_id, name, environment, current_version)
VALUES ($1, 'main', $2, $3, 1)`,
			[]any{configID, appSlug, envSlug},
		},
		{
			`INSERT INTO public.config_versions(id, project_id, config_id, name, version, content, environment)
VALUES ($1, 'main', $2, $3, 1, $4, $5)`,
			[]any{cfgVerID, configID, appSlug, cfgContent, envSlug},
		},
		{
			`INSERT INTO public.relay_releases(id, project_id, name, application, environment,
 artifact_id, artifact_name, artifact_version, artifact_filename, artifact_sha256, artifact_size,
 config_version_id, config_content, config_sha256, status, operation, requested_by, package_format)
VALUES ($1, 'main', 'p802-preupgrade-deploy', $2, $3,
 $4, $2, '1.0.0', 'program', $5, $6,
 $7, $8, $9, 'succeeded', 'deploy', 'sample_admin', 'executable')`,
			[]any{releaseID, appSlug, envSlug, artifactID, artSHA, len(payload), cfgVerID, cfgContent, cfgSHA},
		},
		{
			`INSERT INTO public.relay_release_tasks(id, release_id, node_id, node_name, status, attempt, progress, message, result_uncertain)
VALUES ($1, $2, $3, $4, 'succeeded', 1, 100, 'pre-upgrade installed', false)`,
			[]any{taskID, releaseID, nodeID, nodeName},
		},
		{
			`INSERT INTO public.relay_release_installations(node_id, application, environment, release_id, task_id, queue_seq)
SELECT $1, $2, $3, $4, $5, queue_seq FROM public.relay_release_tasks WHERE id=$5`,
			[]any{nodeID, appSlug, envSlug, releaseID, taskID},
		},
	}
	for i, st := range seedStmts {
		if _, err := db.ExecContext(ctx, st.query, st.args...); err != nil {
			t.Fatalf("seed pre-upgrade executable installation step %d: %v", i, err)
		}
	}

	auditSigner, err := audit.ParseAuditSigner(strings.Repeat("3c", 32), false, "")
	if err != nil {
		t.Fatal(err)
	}
	audit.SetActiveAuditSigner(auditSigner)
	t.Cleanup(func() { audit.SetActiveAuditSigner(nil) })

	rep, err := previous.Run(ctx, db, previous.Options{
		BackupDir:      t.TempDir(),
		InstalledEnv:   "main",
		InstalledAppID: "hiops",
		CredentialKey:  credKey,
	})
	if err != nil || !rep.Verification.Passed {
		t.Fatalf("upgrade failed: err=%v verification=%+v", err, rep.Verification)
	}

	// Boot upgraded server and verify /api/v1/environments/main/host-services & full lifecycle actions.
	srv, err := app.New(ctx, db, app.Options{
		EnvironmentDSN: dsn,
		Delivery:       wire.Options{CredentialKey: credKey},
		AdminPassword:  "UpgradedAdmin!2026",
		AuditSigner:    auditSigner,
	})
	if err != nil {
		t.Fatalf("app.New failed: %v", err)
	}
	defer srv.Close()

	ts := httptest.NewServer(srv.Handler(nil))
	defer ts.Close()
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}

	var resetPass string
	if _, err := iam.AdminResetPassword(ctx, db, "sample_admin", func(pw string) error {
		resetPass = pw
		return nil
	}); err != nil {
		t.Fatalf("AdminResetPassword: %v", err)
	}
	postJSON := func(path string, body any, headers map[string]string) *http.Response {
		t.Helper()
		raw, _ := json.Marshal(body)
		req, err := http.NewRequest(http.MethodPost, ts.URL+path, strings.NewReader(string(raw)))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	uParsed, _ := url.Parse(ts.URL)
	csrf := func() string {
		for _, c := range jar.Cookies(uParsed) {
			if c.Name == "hiops_csrf" {
				return c.Value
			}
		}
		return ""
	}

	r := postJSON("/api/v1/login", map[string]string{"username": "sample_admin", "password": resetPass}, nil)
	r.Body.Close()
	if r.StatusCode != http.StatusOK {
		t.Fatalf("initial login status=%d", r.StatusCode)
	}
	const newPass = "UpgradedNodes-Pass!2026"
	r = postJSON("/api/v1/me/password", map[string]string{"current": resetPass, "new": newPass}, map[string]string{"X-CSRF-Token": csrf()})
	r.Body.Close()
	if r.StatusCode != http.StatusOK {
		t.Fatalf("password change status=%d", r.StatusCode)
	}
	r = postJSON("/api/v1/login", map[string]string{"username": "sample_admin", "password": newPass}, nil)
	r.Body.Close()
	if r.StatusCode != http.StatusOK {
		t.Fatalf("re-login status=%d", r.StatusCode)
	}

	// 1. Query pre-upgrade deployed service via /api/v1/environments/main/host-services.
	listResp, err := client.Get(ts.URL + "/api/v1/environments/main/host-services")
	if err != nil {
		t.Fatal(err)
	}
	defer listResp.Body.Close()
	if listResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /host-services status=%d", listResp.StatusCode)
	}
	var svcList struct {
		Items []struct {
			NodeID        string `json:"nodeId"`
			Application   string `json:"application"`
			Environment   string `json:"environment"`
			ReleaseID     string `json:"releaseId"`
			TaskID        string `json:"taskId"`
			PackageFormat string `json:"packageFormat"`
			Version       string `json:"version"`
		} `json:"items"`
	}
	if err := json.NewDecoder(listResp.Body).Decode(&svcList); err != nil {
		t.Fatal(err)
	}
	if len(svcList.Items) != 1 || svcList.Items[0].NodeID != nodeID || svcList.Items[0].Application != appSlug ||
		svcList.Items[0].ReleaseID != releaseID || svcList.Items[0].TaskID != taskID || svcList.Items[0].PackageFormat != "executable" {
		t.Fatalf("unexpected pre-upgrade installed services after upgrade: %+v", svcList.Items)
	}

	// 2. Submit status -> stop -> start -> restart and confirm pre-upgrade node token claims & reports all four.
	agentClient := &http.Client{}
	for idx, tc := range []struct {
		action, state, health string
	}{
		{"status", "active", agentproto.HealthHealthy},
		{"stop", "inactive", agentproto.HealthNotRunning},
		{"start", "active", agentproto.HealthHealthy},
		{"restart", "active", agentproto.HealthHealthy},
	} {
		opResp := postJSON(fmt.Sprintf("/api/v1/environments/main/host-services/%s/operations", nodeID), map[string]string{
			"application": appSlug,
			"releaseId":   releaseID,
			"taskId":      taskID,
			"action":      tc.action,
		}, map[string]string{
			"X-CSRF-Token":    csrf(),
			"Idempotency-Key": fmt.Sprintf("p802-op-%d-%s", idx, tc.action),
		})
		var queued struct {
			ID string `json:"id"`
		}
		if opResp.StatusCode != http.StatusAccepted || json.NewDecoder(opResp.Body).Decode(&queued) != nil || queued.ID == "" {
			opResp.Body.Close()
			t.Fatalf("queue %s failed status=%d id=%q", tc.action, opResp.StatusCode, queued.ID)
		}
		opResp.Body.Close()

		claimReq, _ := http.NewRequest(http.MethodPost, ts.URL+agentproto.InstalledServicesClaimPath, nil)
		claimReq.Header.Set("Authorization", "Bearer "+nodeToken)
		claimReq.Header.Set("X-Node-ID", nodeID)
		claimResp, err := agentClient.Do(claimReq)
		if err != nil {
			t.Fatal(err)
		}
		var claimed struct {
			Work *agentproto.LifecycleWork `json:"work"`
		}
		if claimResp.StatusCode != http.StatusOK || json.NewDecoder(claimResp.Body).Decode(&claimed) != nil || claimed.Work == nil {
			claimResp.Body.Close()
			t.Fatalf("agent claim %s failed status=%d", tc.action, claimResp.StatusCode)
		}
		claimResp.Body.Close()
		work := *claimed.Work
		if work.ID != queued.ID || work.Action != tc.action || work.Installed == nil || work.Installed.TaskID != taskID || work.Installed.ArtifactSHA256 != artSHA {
			t.Fatalf("claimed work mismatch: %+v", work)
		}

		resPayload, _ := json.Marshal(agentproto.LifecycleResult{
			Lease:   work.Lease,
			State:   tc.state,
			Success: true,
			Health:  tc.health,
		})
		repReq, _ := http.NewRequest(http.MethodPost, ts.URL+agentproto.LifecycleResultPath+work.ID, strings.NewReader(string(resPayload)))
		repReq.Header.Set("Content-Type", "application/json")
		repReq.Header.Set("Authorization", "Bearer "+nodeToken)
		repReq.Header.Set("X-Node-ID", nodeID)
		repResp, err := agentClient.Do(repReq)
		if err != nil {
			t.Fatal(err)
		}
		repResp.Body.Close()
		if repResp.StatusCode != http.StatusNoContent && repResp.StatusCode != http.StatusOK {
			t.Fatalf("agent report %s failed status=%d", tc.action, repResp.StatusCode)
		}
	}

	// 3. Verify operation history records all 4 succeeded operations.
	histResp, err := client.Get(fmt.Sprintf("%s/api/v1/environments/main/host-services/%s/operations?application=%s", ts.URL, nodeID, appSlug))
	if err != nil {
		t.Fatal(err)
	}
	defer histResp.Body.Close()
	if histResp.StatusCode != http.StatusOK {
		t.Fatalf("GET operations history status=%d", histResp.StatusCode)
	}
	var hist struct {
		Items []struct {
			Action string `json:"action"`
			Status string `json:"status"`
			State  string `json:"state"`
			Health string `json:"health"`
		} `json:"items"`
	}
	if err := json.NewDecoder(histResp.Body).Decode(&hist); err != nil {
		t.Fatal(err)
	}
	if len(hist.Items) != 4 {
		t.Fatalf("expected 4 operations in history, got %d: %+v", len(hist.Items), hist.Items)
	}
	for _, it := range hist.Items {
		if it.Status != "succeeded" {
			t.Fatalf("expected succeeded operation, got %+v", it)
		}
	}
}
