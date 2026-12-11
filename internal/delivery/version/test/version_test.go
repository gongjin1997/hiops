package version_test

import (
	"context"
	"database/sql"
	"encoding/base64"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"hiops/internal/app"
	"hiops/internal/delivery/kitting"
	"hiops/internal/delivery/version"
	delivwire "hiops/internal/delivery/wire"
	"hiops/internal/httpx"
	"hiops/internal/store"
	"hiops/internal/testkit"
	"hiops/internal/testkit/sampleproduct"
)

// TestMigrationV147ThreeWayPostgres verifies Migration v147 across fresh install,
// idempotent replay, and step upgrade from v146 with existing rows (开发指南 §4.4).
func TestMigrationV147ThreeWayPostgres(t *testing.T) {
	ctx := context.Background()

	// 1. Fresh install + 2. Idempotent replay.
	h := sampleproduct.NewClusterHarness(t, 0)
	if _, err := h.DB.ExecContext(ctx, version.Schema); err != nil {
		t.Fatalf("idempotent replay of v147 version.Schema failed: %v", err)
	}
	for _, tbl := range []string{
		"delivery_product_versions",
		"delivery_version_services",
		"delivery_version_params",
		"delivery_version_scripts",
		"delivery_version_artifacts",
		"delivery_version_script_approvals",
	} {
		var exists bool
		if err := h.DB.QueryRowContext(ctx, `SELECT to_regclass($1) IS NOT NULL`, tbl).Scan(&exists); err != nil || !exists {
			t.Fatalf("expected table %s after v147 migration, exists=%v err=%v", tbl, exists, err)
		}
	}

	// 3. Step upgrade from v146 with pre-existing rows via real app.New().
	upDSN := testkit.PostgresDSN(t)
	upDB, err := sql.Open("postgres", upDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer upDB.Close()

	var upTo146 []store.Migration
	for _, m := range app.SchemaMigrations() {
		if m.Version <= 146 {
			upTo146 = append(upTo146, m)
		}
	}
	tx, err := upDB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyMigrations(ctx, tx, upTo146); err != nil {
		tx.Rollback()
		t.Fatalf("apply migrations 1..146: %v", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO exec_runs(id,env_id,kind,name,status) VALUES('pre-v147-run','main','template','pre','succeeded')`); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	upSrv, err := app.New(ctx, upDB, app.Options{
		AdminPassword:  "UpgradeV147!2026",
		EnvironmentDSN: upDSN,
		Delivery:       delivwire.Options{CredentialKey: strings.Repeat("6b", 32)},
	})
	if err != nil {
		t.Fatalf("step upgrade to v147 via app.New failed: %v", err)
	}
	defer upSrv.Close()

	var maxVer int
	if err := upDB.QueryRowContext(ctx, `SELECT max(version) FROM store_schema_versions`).Scan(&maxVer); err != nil || maxVer < 147 {
		t.Fatalf("expected store_schema_versions >= 147 after upgrade, got %d err=%v", maxVer, err)
	}
	var preRun int
	if err := upDB.QueryRowContext(ctx, `SELECT count(*) FROM exec_runs WHERE id='pre-v147-run'`).Scan(&preRun); err != nil || preRun != 1 {
		t.Fatalf("expected pre-v147 exec_runs row preserved across upgrade, got %d err=%v", preRun, err)
	}
}

// TestProductVersionImportDiffSigningTamperAndBatchScriptApprovalPostgres verifies P5-16:
//   - Importing sample-erp 1.0.0 & 1.1.0 with Ed25519 signatures (Decision D3)
//   - 1-byte artifact tamper rejected immediately
//   - Configurable transfer size cap enforced (问题 28d)
//   - Version diff identifies exact 2 changed services, 1 changed script, 1 added param
//   - Import succeeds even when scripts are unapproved; upgrading 1.0.0 -> 1.1.0 reuses 3 unchanged
//     scripts automatically and only requires approving the 1 changed script (问题 36)
//   - Manifest v1 + env delivery_services imports cleanly as read-only env_local version
func TestProductVersionImportDiffSigningTamperAndBatchScriptApprovalPostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 0)

	pub, priv, err := sampleproduct.GenerateSigningKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	pubB64 := base64.StdEncoding.EncodeToString(pub)

	if _, err := sampleproduct.BuildVersion(h.KitRoot, "1.0.0", sampleproduct.BuildOptions{
		LargeArtifactBytes: 512 << 10,
		SigningKey:         priv,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := sampleproduct.BuildVersion(h.KitRoot, "1.1.0", sampleproduct.BuildOptions{
		LargeArtifactBytes: 512 << 10,
		SigningKey:         priv,
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Configurable transfer size cap (问题 28d): cap at 64 KiB -> 512 KiB artifact rejected!
	kitting.SetMaxArtifactTransferBytes(64 << 10)
	t.Cleanup(func() { kitting.SetMaxArtifactTransferBytes(kitting.DefaultMaxVerifiedArtifactBytes) })
	overCapResp := h.DoRaw(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{
		"manifestRelPath": "1.0.0/" + sampleproduct.ProductCode + "/manifest-v2.json",
		"publicKeyBase64": pubB64,
	}, map[string]string{httpx.IdempotencyKeyHeader: "pv-overcap-1"})
	_ = overCapResp.Body.Close()
	if overCapResp.StatusCode == http.StatusCreated {
		t.Fatal("expected import exceeding configurable transfer size cap to be rejected")
	}
	kitting.SetMaxArtifactTransferBytes(kitting.DefaultMaxVerifiedArtifactBytes)

	// 2. Import 1.0.0 with Ed25519 signature -> succeeds EVEN BEFORE any script is approved!
	var v100 version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{
		"manifestRelPath":  "1.0.0/" + sampleproduct.ProductCode + "/manifest-v2.json",
		"publicKeyBase64":  pubB64,
		"requireSignature": true,
	}, http.StatusCreated, &v100)
	if !v100.SignedVerified || v100.Version != "1.0.0" || len(v100.Services) != 5 || len(v100.Scripts) != 4 {
		t.Fatalf("unexpected imported v1.0.0: %+v", v100)
	}

	// Duplicate import of same immutable version rejected!
	dupResp := h.DoRaw(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{
		"manifestRelPath": "1.0.0/" + sampleproduct.ProductCode + "/manifest-v2.json",
	}, nil)
	_ = dupResp.Body.Close()
	if dupResp.StatusCode == http.StatusCreated {
		t.Fatal("expected duplicate import of immutable product version to be rejected")
	}

	// 3. 1-byte tampering on 1.1.0 artifact file MUST be rejected!
	tamperFile := filepath.Join(h.KitRoot, "1.1.0", sampleproduct.ProductCode, "auth-svc", "1.1.0", "auth-svc.conf")
	origBytes, err := os.ReadFile(tamperFile)
	if err != nil {
		t.Fatal(err)
	}
	tampered := append([]byte(nil), origBytes...)
	tampered[0] ^= 0x01 // flip 1 bit / 1 byte!
	if err := os.WriteFile(tamperFile, tampered, 0o600); err != nil {
		t.Fatal(err)
	}
	tamperResp := h.DoRaw(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{
		"manifestRelPath": "1.1.0/" + sampleproduct.ProductCode + "/manifest-v2.json",
		"publicKeyBase64": pubB64,
	}, nil)
	_ = tamperResp.Body.Close()
	if tamperResp.StatusCode == http.StatusCreated {
		t.Fatal("expected 1-byte tampered artifact import to be rejected")
	}
	// Restore genuine bytes and import 1.1.0 cleanly.
	if err := os.WriteFile(tamperFile, origBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	var v110 version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{
		"manifestRelPath":  "1.1.0/" + sampleproduct.ProductCode + "/manifest-v2.json",
		"publicKeyBase64":  pubB64,
		"requireSignature": true,
	}, http.StatusCreated, &v110)
	if !v110.SignedVerified || v110.Version != "1.1.0" {
		t.Fatalf("unexpected imported v1.1.0: %+v", v110)
	}

	// 4. Version diff API verifies exact 2 changed services (auth-svc, order-api), 1 changed script, 1 added param.
	var diff version.VersionDiff
	h.API(http.MethodGet, "/api/v1/system/product-versions/diff?from="+v100.ID+"&to="+v110.ID, nil, http.StatusOK, &diff)
	var changedSvcs []string
	for _, s := range diff.Services {
		if s.Action == "changed" {
			changedSvcs = append(changedSvcs, s.ServiceName)
		}
	}
	slices.Sort(changedSvcs)
	if !slices.Equal(changedSvcs, []string{"auth-svc", "order-api"}) {
		t.Fatalf("diff changed services = %v, want [auth-svc order-api]", changedSvcs)
	}
	var changedScripts []string
	for _, sc := range diff.Scripts {
		if sc.Action == "changed" {
			changedScripts = append(changedScripts, sc.Key)
		}
	}
	if !slices.Equal(changedScripts, []string{"order-api-deploy"}) {
		t.Fatalf("diff changed scripts = %v, want [order-api-deploy]", changedScripts)
	}
	var addedParams []string
	for _, p := range diff.Parameters {
		if p.Action == "added" {
			addedParams = append(addedParams, p.Key)
		}
	}
	if !slices.Equal(addedParams, []string{"ORDER_RATE_LIMIT"}) {
		t.Fatalf("diff added params = %v, want [ORDER_RATE_LIMIT]", addedParams)
	}

	// 5. Batch script approval & SHA-256 reuse across upgrade (问题 36):
	// Initially v1.0.0 has 4 pending scripts (import succeeded without approval, deploy gate inspects AllApproved!).
	var sc100Before version.VersionScriptsView
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/product-versions/"+v100.ID+"/scripts", nil, http.StatusOK, &sc100Before)
	if sc100Before.AllApproved || sc100Before.PendingCount != 4 {
		t.Fatalf("expected v1.0.0 to have 4 pending scripts before approval, got %+v", sc100Before)
	}
	// One-click approve v1.0.0 scripts!
	execUser := sampleproduct.CurrentOSUser(t)
	var sc100After version.VersionScriptsView
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/product-versions/"+v100.ID+"/scripts/approve", map[string]any{
		"executeUser": execUser,
		"comment":     "批量批准 1.0.0 脚本",
	}, http.StatusOK, &sc100After)
	if !sc100After.AllApproved || sc100After.ApprovedCount != 4 {
		t.Fatalf("expected all 4 v1.0.0 scripts approved, got %+v", sc100After)
	}

	// Now check v1.1.0 in the SAME environment: 3 unchanged scripts MUST auto-reuse, ONLY 1 changed script pending!
	var sc110Before version.VersionScriptsView
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/product-versions/"+v110.ID+"/scripts", nil, http.StatusOK, &sc110Before)
	if sc110Before.AllApproved || sc110Before.ReusedCount != 3 || sc110Before.PendingCount != 1 {
		t.Fatalf("expected v1.1.0 to reuse 3 unchanged scripts and have ONLY 1 pending, got %+v", sc110Before)
	}
	// Verify selective rejection works, then approve the 1 changed script -> AllApproved=true!
	var sc110Rej version.VersionScriptsView
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/product-versions/"+v110.ID+"/scripts/approve", map[string]any{
		"rejectNames": []string{"order-api-deploy"},
		"comment":     "需确认限流参数脚本",
	}, http.StatusOK, &sc110Rej)
	if sc110Rej.AllApproved || sc110Rej.RejectedCount != 1 {
		t.Fatalf("expected selective reject of order-api-deploy, got %+v", sc110Rej)
	}
	var sc110Final version.VersionScriptsView
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/product-versions/"+v110.ID+"/scripts/approve", map[string]any{
		"executeUser": execUser,
		"comment":     "复核通过 1.1.0 变更脚本",
	}, http.StatusOK, &sc110Final)
	if !sc110Final.AllApproved || sc110Final.ApprovedCount != 4 {
		t.Fatalf("expected all 4 v1.1.0 scripts approved after approving the 1 changed script, got %+v", sc110Final)
	}

	// 6. Manifest v1 (package.json) + env delivery_services imports as read-only env_local version!
	envDB := h.EnvDB()
	if _, err := envDB.ExecContext(ctx, `INSERT INTO delivery_services(id,service_name,service_level,app_id,template_match,deploy_timeout)
 VALUES('v1-svc-1','legacy-order','2',$1,'tpl-legacy',900)`, h.EnvServer().LegacyAppID()); err != nil {
		t.Fatal(err)
	}
	var envLocal version.ProductVersion
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/product-versions/import-v1", map[string]any{
		"manifestRelPath": "1.0.0/" + sampleproduct.ProductCode + "/package.json",
		"product":         "legacy-erp",
	}, http.StatusCreated, &envLocal)
	if envLocal.FormatVersion != 1 || envLocal.Scope != version.ScopeEnvLocal || envLocal.EnvID != h.EnvID || len(envLocal.Services) == 0 {
		t.Fatalf("unexpected env_local v1 import: %+v", envLocal)
	}
}

// TestVersionArtifactDirectReleaseOnRealAgentPostgres verifies Issue 28c:
// A kitted artifact imported via Product Version (storage_kind='local', zero DB body)
// can be registered into software_artifacts and directly deployed to a real hiops-agent
// via POST /api/v1/environments/{env}/releases with streaming O(1) RAM!
func TestVersionArtifactDirectReleaseOnRealAgentPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 1)
	if _, err := sampleproduct.BuildVersion(h.KitRoot, "1.0.0", sampleproduct.BuildOptions{
		LargeArtifactBytes: 2 << 20, // 2 MiB streamed binary
	}); err != nil {
		t.Fatal(err)
	}

	var pv version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{
		"manifestRelPath": "1.0.0/" + sampleproduct.ProductCode + "/manifest-v2.json",
	}, http.StatusCreated, &pv)

	var reg struct {
		Items []struct {
			ArtifactID string `json:"artifactId"`
			SourceID   string `json:"sourceId"`
			Name       string `json:"name"`
			SizeBytes  int64  `json:"sizeBytes"`
		} `json:"items"`
	}
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/product-versions/"+pv.ID+"/register-artifacts", nil, http.StatusOK, &reg)
	var reportArtID string
	for _, it := range reg.Items {
		if it.SourceID == "art-report-worker" {
			reportArtID = it.ArtifactID
			break
		}
	}
	if reportArtID == "" {
		t.Fatalf("expected art-report-worker registered in software_artifacts, got %+v", reg.Items)
	}

	var cfgResp struct {
		VersionID string `json:"versionId"`
	}
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/configs", map[string]any{
		"name":        "report-worker-cfg",
		"environment": "staging",
		"content":     "WORKER_THREADS=4\n",
	}, http.StatusCreated, &cfgResp)

	// Trigger real release using the kitted local-file artifact!
	resp := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/releases", map[string]any{
		"name":            "release-kitted-report-worker",
		"application":     "report-worker",
		"environment":     "staging",
		"artifactId":      reportArtID,
		"configVersionId": cfgResp.VersionID,
		"nodeIds":         []string{h.Agents[0].NodeID},
	}, map[string]string{httpx.IdempotencyKeyHeader: "rel-kitted-rw-1"})
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusAccepted {
		t.Fatalf("release kitted artifact failed: HTTP %d", resp.StatusCode)
	}
	// Poll release status until real hiops-agent streams & installs the kitted local artifact!
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		var list []struct {
			ID     string `json:"id"`
			Status string `json:"status"`
		}
		h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/releases", nil, http.StatusOK, &list)
		if len(list) > 0 {
			if list[0].Status == "succeeded" {
				return
			}
			if list[0].Status == "failed" {
				t.Fatalf("release of kitted artifact failed: %+v", list[0])
			}
		}
		time.Sleep(150 * time.Millisecond)
	}
	t.Fatal("timed out waiting for real hiops-agent to stream and install kitted product version artifact")
}
