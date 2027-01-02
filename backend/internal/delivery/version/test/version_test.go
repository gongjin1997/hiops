package version_test

import (
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"hiops/internal/delivery/version"
	"hiops/internal/deploy/release"
	"hiops/internal/store"
	"hiops/internal/testkit"
	"hiops/internal/testkit/sampleproduct"
)

// TestProductVersionImportDiffSigningTamperAndBatchScriptApprovalPostgres verifies P5-16:
//   - Importing sample-erp 1.0.0 & 1.1.0 with Ed25519 signatures (Decision D3)
//   - 1-byte artifact tamper rejected immediately
//   - Version diff identifies exact 2 changed services, 1 changed script, 1 added param
//   - Explicit script registration reuses unchanged scripts in the same environment.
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

	// 2. Import 1.0.0 with Ed25519 signature -> succeeds EVEN BEFORE any script is approved!
	var v100 version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{
		"sourcePath":       "1.0.0/" + sampleproduct.ProductCode + "/manifest-v2.json",
		"publicKeyBase64":  pubB64,
		"requireSignature": true,
	}, http.StatusCreated, &v100)
	if !v100.SignedVerified || v100.Version != "1.0.0" || len(v100.Services) != 5 || len(v100.Scripts) != 4 {
		t.Fatalf("unexpected imported v1.0.0: %+v", v100)
	}

	// Duplicate import of same immutable version rejected!
	dupResp := h.DoRaw(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{
		"sourcePath": "1.0.0/" + sampleproduct.ProductCode + "/manifest-v2.json",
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
		"sourcePath":      "1.1.0/" + sampleproduct.ProductCode + "/manifest-v2.json",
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
		"sourcePath":       "1.1.0/" + sampleproduct.ProductCode + "/manifest-v2.json",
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

	// Environment enrollment is explicit and reuses the unchanged scripts.
	assertNoRegistration(t, h, v100)
	assertNoRegistration(t, h, v110)
	for i, pv := range []version.ProductVersion{v100, v110} {
		var scripts version.VersionScriptsView
		h.API(http.MethodPost, n06Scripts(h.EnvID, pv.ID)+"/register", nil, http.StatusOK, &scripts)
		if !scripts.AllApproved || scripts.ApprovedCount != 4 || scripts.PendingCount != 0 || scripts.ReusedCount != i*3 {
			t.Fatalf("unexpected script registration for %s: %+v", pv.Version, scripts)
		}
	}
	// Verify script.register.from_version audit recorded for the environment.
	var regAuditCount int
	if err := h.DB.QueryRowContext(ctx, `SELECT count(*) FROM audit_env_events WHERE environment_id=$1 AND action='script.register.from_version'`, h.EnvID).Scan(&regAuditCount); err != nil || regAuditCount < 2 {
		t.Fatalf("Z5: expected >=2 script.register.from_version audit records, got count=%d err=%v", regAuditCount, err)
	}
	var sc110Reg version.VersionScriptsView
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/product-versions/"+v110.ID+"/scripts/register", map[string]any{}, http.StatusOK, &sc110Reg)
	if !sc110Reg.AllApproved || sc110Reg.ApprovedCount != 4 {
		t.Fatalf("Z5: expected idempotent /scripts/register to return 4 registered scripts, got %+v", sc110Reg)
	}
}

// TestVersionArtifactDirectReleaseOnRealAgentPostgres verifies Issue 28c:
// A kitted artifact imported via Product Version
// can be registered into software_artifacts and directly deployed to a real hiops-agent
// via POST /api/v1/environments/{environment}/releases with streaming O(1) RAM!
func TestVersionArtifactDirectReleaseOnRealAgentPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 1)
	if _, err := sampleproduct.BuildVersion(h.KitRoot, "1.0.0", sampleproduct.BuildOptions{
		LargeArtifactBytes: 2 << 20, // 2 MiB streamed binary
	}); err != nil {
		t.Fatal(err)
	}

	var pv version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{
		"sourcePath": "1.0.0/" + sampleproduct.ProductCode + "/manifest-v2.json",
	}, http.StatusCreated, &pv)

	var reg version.RegisteredArtifacts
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

	base := "/api/v1/environments/" + h.EnvID + "/artifacts"
	var catalog release.CatalogArtifactList
	h.API(http.MethodGet, base, nil, 200, &catalog)
	i := slices.IndexFunc(catalog.Items, func(a release.CatalogArtifact) bool { return a.ID == reportArtID })
	if i < 0 || !catalog.Items[i].FromVersion || catalog.Items[i].CreatedBy == "" {
		t.Fatal("registered artifact missing from environment catalog")
	}
	download := h.DoRaw(http.MethodGet, base+"/"+reportArtID+"/download", nil, nil)
	content, err := io.ReadAll(download.Body)
	download.Body.Close()
	if err != nil || download.StatusCode != 200 || int64(len(content)) != catalog.Items[i].Size || store.SHA256Hex(content) != catalog.Items[i].SHA256 {
		t.Fatal("download did not match registered package")
	}
	h.API(http.MethodGet, "/api/v1/environments/main/artifacts/"+reportArtID+"/download", nil, 404, nil)

	var cfgResp struct {
		VersionID string `json:"versionId"`
	}
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/config-center/files", map[string]any{
		"name":     "report-worker-cfg",
		"uploadId": h.UploadConfig("WORKER_THREADS=4\n"),
	}, http.StatusCreated, &cfgResp)

	h.ReleaseArtifact("release-kitted-report-worker", "report-worker", reportArtID, cfgResp.VersionID, h.Agents[0].NodeID)
}

func TestD4ManifestRejectsLaterTierDependencyAndCycle(t *testing.T) {
	sha := strings.Repeat("a", 64)
	mkManifest := func(servicesJSON string) []byte {
		return []byte(`{
			"formatVersion": 2,
			"product": "d4-erp",
			"version": "1.0.0",
			"artifactory": [{"id":"a1","type":"file","name":"pkg.tgz","service_name":"s1","version":"1.0.0","path":"pkg.tgz","checksum_sha256":"` + sha + `"}],
			"services": ` + servicesJSON + `
		}`)
	}

	for _, deps := range []string{"missing", "db"} {
		raw := mkManifest(`[{"name":"db","dependsOn":["` + deps + `"],"deployMode":"none"}]`)
		if _, _, _, err := version.ParseAndValidateManifest(raw, nil, false); err == nil || !strings.Contains(err.Error(), deps) {
			t.Fatalf("unresolved dependency %q: %v", deps, err)
		}
	}
	// 1. M1 depending on M2 must be rejected and name both services.
	raw1 := mkManifest(`[
		{"name":"db","tier":"M1","dependsOn":["auth"],"deployMode":"none"},
		{"name":"auth","tier":"M2","deployMode":"none"}
	]`)
	if _, _, _, err := version.ParseAndValidateManifest(raw1, nil, false); err == nil || !strings.Contains(err.Error(), "db") || !strings.Contains(err.Error(), "auth") {
		t.Fatalf("expected M1->M2 dependency rejection naming db and auth, got err=%v", err)
	}

	// 2. M2 depending on M3 must be rejected and name both services.
	raw2 := mkManifest(`[
		{"name":"auth","tier":"M2","dependsOn":["api"],"deployMode":"none"},
		{"name":"api","tier":"M3","deployMode":"none"}
	]`)
	if _, _, _, err := version.ParseAndValidateManifest(raw2, nil, false); err == nil || !strings.Contains(err.Error(), "auth") || !strings.Contains(err.Error(), "api") {
		t.Fatalf("expected M2->M3 dependency rejection naming auth and api, got err=%v", err)
	}

	// 3. Cycle must be rejected and list the cyclic services.
	raw3 := mkManifest(`[
		{"name":"svc-a","tier":"M3","dependsOn":["svc-b"],"deployMode":"none"},
		{"name":"svc-b","tier":"M3","dependsOn":["svc-a"],"deployMode":"none"}
	]`)
	if _, _, _, err := version.ParseAndValidateManifest(raw3, nil, false); err == nil || !strings.Contains(err.Error(), "svc-a") || !strings.Contains(err.Error(), "svc-b") {
		t.Fatalf("expected cycle rejection naming svc-a and svc-b, got err=%v", err)
	}

	// 4. Earlier-tier dependency + intra-tier DAG must be accepted.
	raw4 := mkManifest(`[
		{"name":"db","tier":"M1","deployMode":"none"},
		{"name":"auth","tier":"M2","dependsOn":["db"],"deployMode":"none"},
		{"name":"order","tier":"M3","dependsOn":["auth"],"deployMode":"none"},
		{"name":"gateway","tier":"M3","dependsOn":[" order ","","order"],"deployMode":"none"}
	]`)
	if m, _, _, err := version.ParseAndValidateManifest(raw4, nil, false); err != nil {
		t.Fatalf("expected valid D4 manifest to pass, got err=%v", err)
	} else if got := m.Services[3].DependsOn; !slices.Equal(got, []string{"order"}) {
		t.Fatalf("validation and execution must see the same dependencies, got %q", got)
	}
}

func TestB03ScriptActionValidationAndSelection(t *testing.T) {
	sha := strings.Repeat("b", 64)
	// Duplicate install scripts for the same service must be rejected.
	dupRaw := []byte(`{
		"formatVersion": 2,
		"product": "b03-dup",
		"version": "1.0.0",
		"artifactory": [{"id":"a1","type":"file","name":"pkg.tgz","service_name":"auth-svc","version":"1.0.0","path":"pkg.tgz","checksum_sha256":"` + sha + `"}],
		"services": [{"name":"auth-svc","tier":"M2","deployMode":"host","artifactRefs":["a1"]}],
		"scripts": [
			{"name":"auth-install-1","service":"auth-svc","action":"install","type":"shell","path":"s1.sh","sha256":"` + sha + `"},
			{"name":"auth-install-2","service":"auth-svc","type":"shell","path":"s2.sh","sha256":"` + sha + `"}
		]
	}`)
	if _, _, _, err := version.ParseAndValidateManifest(dupRaw, nil, false); err == nil || !strings.Contains(err.Error(), "最多一个脚本") {
		t.Fatalf("expected duplicate (service, action) script rejection, got err=%v", err)
	}

	// Verify action selection fallback table.
	scripts := []version.ScriptEntry{
		{Name: "s-install", Service: "auth-svc", Action: "install"},
		{Name: "s-upgrade", Service: "auth-svc", Action: "upgrade"},
	}
	pv := version.ProductVersion{Scripts: scripts}
	for _, tc := range []struct{ action, name string }{
		{"install", "s-install"}, {"scale_out", "s-install"}, {"upgrade", "s-upgrade"}, {"rollback", "s-install"},
		{"remove", ""}, {"skip", ""}, {"check", ""}, {"", ""}, {"unknown", ""},
	} {
		got := pv.ScriptForPlan("auth-svc", tc.action)
		if tc.name == "" && got != nil || tc.name != "" && (got == nil || got.Name != tc.name) {
			t.Errorf("动作 %q 匹配到 %+v，应为 %q", tc.action, got, tc.name)
		}
	}
	entries := append(scripts, version.ScriptEntry{Name: "s-remove", Service: "auth-svc", Action: "uninstall"},
		version.ScriptEntry{Name: "s-rollback", Service: "auth-svc", Action: "rollback"},
		version.ScriptEntry{Name: "other", Service: "other", Action: "install"})
	full := version.ProductVersion{Scripts: entries}
	if full.ScriptForPlan("auth-svc", "remove") != &entries[2] || full.ScriptForPlan("auth-svc", "rollback") != &entries[3] ||
		full.ScriptForPlan("other", "upgrade") != &entries[4] || full.ScriptForPlan("unknown", "install") != nil {
		t.Fatal("不同服务、动作或版本的脚本不能混用")
	}
	if version.PlanScriptAction("rollback") != "rollback" || version.PlanScriptAction("remove") != "uninstall" {
		t.Fatal("执行时业务动作不能被脚本选取规则覆盖")
	}
}

func TestScriptForPlanOrderPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedVisibleVersions(t, h)
	execVersionFixture(t, h.DB, `INSERT INTO delivery_version_scripts(id, version_id, script_name, service_name, script_type, action, file_id, sha256) VALUES
 ('z1','local','install-z','z','shell','install',$1,(SELECT sha256 FROM artifact_files WHERE id=$1)),
 ('h1','local','install-h','主机','shell','install',$1,(SELECT sha256 FROM artifact_files WHERE id=$1)),
 ('a1','local','install-a','a','shell','install',$1,(SELECT sha256 FROM artifact_files WHERE id=$1)),
 ('x1','local','install-X','X','shell','install',$1,(SELECT sha256 FROM artifact_files WHERE id=$1)),
 ('h2','local','remove-h','主机','shell','uninstall',$1,(SELECT sha256 FROM artifact_files WHERE id=$1)),
 ('x2','local','upgrade-X','X','shell','upgrade',$1,(SELECT sha256 FROM artifact_files WHERE id=$1)),
 ('a2','other','remove-a','a','shell','uninstall',$1,(SELECT sha256 FROM artifact_files WHERE id=$1)),
 ('g1','local','general','','shell','install',$1,(SELECT sha256 FROM artifact_files WHERE id=$1))`, testkit.ScriptFile(t, h.DB, "", "echo ok"))
	all, err := h.Server.Versions.RequireVersions(t.Context(), "local", "other")
	if err != nil {
		t.Fatal(err)
	}
	pv := all["local"]
	for i, sc := range pv.Scripts {
		if i > 0 && pv.Scripts[i-1].Service > sc.Service {
			t.Fatal("服务没有按字节序读取")
		}
	}
	for _, tc := range []struct{ service, action, want string }{
		{"X", "upgrade", "upgrade-X"}, {"X", "install", "install-X"},
		{"a", "upgrade", "install-a"}, {"z", "scale_out", "install-z"},
		{"主机", "rollback", "install-h"}, {"主机", "remove", "remove-h"},
	} {
		if got := pv.ScriptForPlan(tc.service, tc.action); got == nil || got.Name != tc.want {
			t.Errorf("%s %s 应选 %s，得到 %+v", tc.service, tc.action, tc.want, got)
		}
	}
	if pv.ScriptForPlan("a", "remove") != nil || pv.ScriptForPlan("", "install") != nil || all["other"].ScriptForPlan("a", "rollback") != nil {
		t.Error("不得借用其他版本、未绑定服务或卸载脚本")
	}
}

func TestServiceOrderMergedVersions(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		for _, invalid := range [][]version.ServiceSpec{
			{{Name: "a", Tier: "M3", DependsOn: []string{"b"}}, {Name: "b", Tier: "M3", DependsOn: []string{"a"}}},
			{{Name: "a", Tier: "M2"}, {Name: "a", Tier: "M1"}},
			{{Name: "a", Tier: "1"}},
			{{Name: "a", Tier: "M1", DependsOn: []string{"b"}}, {Name: "b", Tier: "M2"}},
		} {
			if got, err := version.OrderServices(invalid, reverse); err == nil || len(got) > 0 {
				t.Errorf("invalid merged plan, reverse=%v: returned %d services: %v", reverse, len(got), err)
			}
		}
		// 现场调测可以只涉及清单中的一部分服务。
		partial := []version.ServiceSpec{{Name: "job", Tier: "M3", DependsOn: []string{"outside"}}, {Name: "api", Tier: "M3"}}
		got, err := version.OrderServices(partial, reverse)
		if err != nil || len(got) != 2 || got[0].Name != "api" || partial[0].Name != "job" {
			t.Errorf("order of independent services (reverse=%v): %v", reverse, err)
		}
	}
}

func TestVersionSourceDocumentsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	// The first block ends after $PORT. The second ends midway through a
	// braced variable and the last variable is terminated only by EOF.
	script := "#" + strings.Repeat("x", (4<<20)-6) + "$PORT_NAME "
	script += strings.Repeat("x", (8<<20)-len(script)-5) + "${REGION} 'PY_ONLY' $LAST"
	var params []map[string]string
	for _, name := range []string{"PORT", "PORT_NAME", "REGION", "PY_ONLY", "LAST"} {
		params = append(params, map[string]string{"key": name, "type": "string", "scope": "environment"})
	}
	yaml := "#" + strings.Repeat("a", 8<<20) + "\napiVersion: v1\nkind: ConfigMap\nmetadata: {name: demo}\n"
	rel := sampleproduct.WriteManifest(t, h.KitRoot, "demo", map[string]any{
		"formatVersion": 2, "product": "demo", "version": "v1",
		"services":   []map[string]any{{"name": "web", "containerManifest": "web.yaml"}},
		"parameters": params,
		"scripts": []map[string]string{
			{"name": "install", "service": "web", "type": "shell", "path": "start.sh", "sha256": sampleproduct.Checksum(script)},
			{"name": "patch", "service": "web", "action": "upgrade", "type": "python", "path": "start.sh", "sha256": sampleproduct.Checksum(script)},
		},
	}, map[string]string{"web.yaml": yaml, "start.sh": script})
	path := filepath.Join(h.KitRoot, rel)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	raw := strings.Repeat(" ", 8<<20) + string(data)
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	var pv version.ProductVersion
	h.API(http.MethodPost, n06System+"/import", map[string]any{"sourcePath": rel}, 201, &pv)
	if len(pv.Scripts) != 2 || pv.Scripts[0].SHA256 != sampleproduct.Checksum(script) || pv.ManifestSHA256 != sampleproduct.Checksum(raw) || len(pv.Files) != 1 || pv.Files[0].SizeBytes != int64(len(yaml)) || pv.Files[0].SHA256 != sampleproduct.Checksum(yaml) {
		t.Fatal("large manifest or YAML changed during import")
	}
	var valid bool
	if err := h.DB.QueryRow(`SELECT count(*)=2 AND count(DISTINCT file_id)=1 AND bool_and(
  referenced_params=CASE script_type WHEN 'shell' THEN ARRAY['LAST','PORT_NAME','REGION']
  ELSE ARRAY['LAST','PORT_NAME','PY_ONLY','REGION'] END)
  FROM delivery_version_scripts WHERE version_id=$1`, pv.ID).Scan(&valid); err != nil || !valid {
		t.Fatal("cross-part references or shared source changed", err)
	}
}
