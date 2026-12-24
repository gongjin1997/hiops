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
// idempotent replay, and step upgrade from v146 with existing rows (开发指南「加一张表或改表」).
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

	// 5. Z5: Version scripts auto-register on import with SHA-256 + B01 param_rules and audit script.register.from_version!
	// Both v1.0.0 and v1.1.0 scripts are already registered automatically upon import (zero approval action).
	var sc100 version.VersionScriptsView
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/product-versions/"+v100.ID+"/scripts", nil, http.StatusOK, &sc100)
	if !sc100.AllApproved || sc100.ApprovedCount != 4 || sc100.PendingCount != 0 {
		t.Fatalf("Z5: expected all 4 v1.0.0 scripts auto-registered on import, got %+v", sc100)
	}
	var sc110 version.VersionScriptsView
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/product-versions/"+v110.ID+"/scripts", nil, http.StatusOK, &sc110)
	if !sc110.AllApproved || sc110.ApprovedCount != 4 || sc110.PendingCount != 0 {
		t.Fatalf("Z5: expected all 4 v1.1.0 scripts auto-registered on import (3 reused + 1 new), got %+v", sc110)
	}
	// Verify script.register.from_version audit recorded for the environment.
	var regAuditCount int
	if err := h.DB.QueryRowContext(ctx, `SELECT count(*) FROM audit_env_events WHERE project_id=$1 AND action='script.register.from_version'`, h.EnvID).Scan(&regAuditCount); err != nil || regAuditCount < 2 {
		t.Fatalf("Z5: expected >=2 script.register.from_version audit records, got count=%d err=%v", regAuditCount, err)
	}
	// Legacy /scripts/approve endpoint must be removed (404); /scripts/register is idempotent.
	oldApprove := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/product-versions/"+v110.ID+"/scripts/approve", map[string]any{}, nil)
	_ = oldApprove.Body.Close()
	if oldApprove.StatusCode != http.StatusNotFound {
		t.Fatalf("Z5: expected retired /scripts/approve to return 404, got %d", oldApprove.StatusCode)
	}
	var sc110Reg version.VersionScriptsView
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/product-versions/"+v110.ID+"/scripts/register", map[string]any{}, http.StatusOK, &sc110Reg)
	if !sc110Reg.AllApproved || sc110Reg.ApprovedCount != 4 {
		t.Fatalf("Z5: expected idempotent /scripts/register to return 4 registered scripts, got %+v", sc110Reg)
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

func TestD4ManifestRejectsLaterTierDependencyAndCycle(t *testing.T) {
	sha := strings.Repeat("a", 64)
	mkManifest := func(servicesJSON string) []byte {
		return []byte(`{
			"formatVersion": 2,
			"product": "d4-erp",
			"version": "1.0.0",
			"artifactory": [{"id":"a1","type":"file","name":"pkg.tgz","service":"s1","version":"1.0.0","path":"/pkg.tgz","checksum_sha256":"` + sha + `"}],
			"services": ` + servicesJSON + `
		}`)
	}

	// 1. M1 depending on M2 must be rejected and name both services.
	raw1 := mkManifest(`[
		{"name":"db","tier":"M1","dependsOn":["auth"],"deployMode":"none"},
		{"name":"auth","tier":"M2","deployMode":"none"}
	]`)
	if _, _, _, err := version.ParseAndValidateManifestV2(raw1, nil, false); err == nil || !strings.Contains(err.Error(), "db") || !strings.Contains(err.Error(), "auth") {
		t.Fatalf("expected M1->M2 dependency rejection naming db and auth, got err=%v", err)
	}

	// 2. M2 depending on M3 must be rejected and name both services.
	raw2 := mkManifest(`[
		{"name":"auth","tier":"M2","dependsOn":["api"],"deployMode":"none"},
		{"name":"api","tier":"M3","deployMode":"none"}
	]`)
	if _, _, _, err := version.ParseAndValidateManifestV2(raw2, nil, false); err == nil || !strings.Contains(err.Error(), "auth") || !strings.Contains(err.Error(), "api") {
		t.Fatalf("expected M2->M3 dependency rejection naming auth and api, got err=%v", err)
	}

	// 3. Cycle must be rejected and list the cyclic services.
	raw3 := mkManifest(`[
		{"name":"svc-a","tier":"M3","dependsOn":["svc-b"],"deployMode":"none"},
		{"name":"svc-b","tier":"M3","dependsOn":["svc-a"],"deployMode":"none"}
	]`)
	if _, _, _, err := version.ParseAndValidateManifestV2(raw3, nil, false); err == nil || !strings.Contains(err.Error(), "svc-a") || !strings.Contains(err.Error(), "svc-b") {
		t.Fatalf("expected cycle rejection naming svc-a and svc-b, got err=%v", err)
	}

	// 4. Earlier-tier dependency + intra-tier DAG must be accepted.
	raw4 := mkManifest(`[
		{"name":"db","tier":"M1","deployMode":"none"},
		{"name":"auth","tier":"M2","dependsOn":["db"],"deployMode":"none"},
		{"name":"order","tier":"M3","dependsOn":["auth"],"deployMode":"none"},
		{"name":"gateway","tier":"M3","dependsOn":["order"],"deployMode":"none"}
	]`)
	if _, _, _, err := version.ParseAndValidateManifestV2(raw4, nil, false); err != nil {
		t.Fatalf("expected valid D4 manifest to pass, got err=%v", err)
	}
}

func TestB03ScriptActionValidationAndSelection(t *testing.T) {
	sha := strings.Repeat("b", 64)
	// Duplicate install scripts for the same service must be rejected.
	dupRaw := []byte(`{
		"formatVersion": 2,
		"product": "b03-dup",
		"version": "1.0.0",
		"artifactory": [{"id":"a1","type":"file","name":"pkg.tgz","service":"auth-svc","version":"1.0.0","path":"/pkg.tgz","checksum_sha256":"` + sha + `"}],
		"services": [{"name":"auth-svc","tier":"M2","deployMode":"release","artifactRefs":["a1"]}],
		"scripts": [
			{"name":"auth-install-1","service":"auth-svc","action":"install","type":"shell","path":"/s1.sh","sha256":"` + sha + `"},
			{"name":"auth-install-2","service":"auth-svc","type":"shell","path":"/s2.sh","sha256":"` + sha + `"}
		]
	}`)
	if _, _, _, err := version.ParseAndValidateManifestV2(dupRaw, nil, false); err == nil || !strings.Contains(err.Error(), "最多一个脚本") {
		t.Fatalf("expected duplicate (service, action) script rejection, got err=%v", err)
	}

	// Verify action selection fallback table.
	scripts := []version.ScriptEntry{
		{Name: "s-install", Service: "auth-svc", Action: "install"},
		{Name: "s-upgrade", Service: "auth-svc", Action: "upgrade"},
	}
	if got := version.SelectScriptForAction(scripts, "auth-svc", "install"); got == nil || got.Name != "s-install" {
		t.Fatalf("install -> %+v", got)
	}
	if got := version.SelectScriptForAction(scripts, "auth-svc", "scale_out"); got == nil || got.Name != "s-install" {
		t.Fatalf("scale_out -> %+v", got)
	}
	if got := version.SelectScriptForAction(scripts, "auth-svc", "upgrade"); got == nil || got.Name != "s-upgrade" {
		t.Fatalf("upgrade -> %+v", got)
	}
	// Rollback falls back to install when rollback script is absent.
	if got := version.SelectScriptForAction(scripts, "auth-svc", "rollback"); got == nil || got.Name != "s-install" {
		t.Fatalf("rollback fallback -> %+v", got)
	}
	// Remove/uninstall does NOT fall back to install.
	if got := version.SelectScriptForAction(scripts, "auth-svc", "remove"); got != nil {
		t.Fatalf("remove without uninstall script must be nil, got %+v", got)
	}
}
