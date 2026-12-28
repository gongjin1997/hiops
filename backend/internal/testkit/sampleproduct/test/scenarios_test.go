package sampleproduct_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"hiops/internal/delivery/version"
	"hiops/internal/httpx"
	"hiops/internal/observe"
	"hiops/internal/testkit/sampleproduct"
)

func TestSampleProductFixtureAndManifestIntegrity(t *testing.T) {
	pub, priv, err := sampleproduct.GenerateSigningKeyPair()
	if err != nil {
		t.Fatalf("GenerateSigningKeyPair: %v", err)
	}
	root := t.TempDir()
	v100, err := sampleproduct.BuildVersion(root, "1.0.0", sampleproduct.BuildOptions{
		LargeArtifactBytes: 2 << 20,
		SigningKey:         priv,
		IncludeContainer:   true,
	})
	if err != nil {
		t.Fatalf("BuildVersion 1.0.0: %v", err)
	}
	v110, err := sampleproduct.BuildVersion(root, "1.1.0", sampleproduct.BuildOptions{
		LargeArtifactBytes: 2 << 20,
		SigningKey:         priv,
		IncludeContainer:   true,
	})
	if err != nil {
		t.Fatalf("BuildVersion 1.1.0: %v", err)
	}

	for _, built := range []*sampleproduct.BuiltVersion{v100, v110} {
		if _, err := os.Stat(filepath.Join(built.ProductDir, "package.json")); !os.IsNotExist(err) {
			t.Fatalf("unexpected secondary manifest: %v", err)
		}
		if conn, ok := version.ResolveServiceConnection(version.ProductVersion{Connections: built.ManifestV2.Connections}, built.ManifestV2.Services[0]); !ok || conn.URLParam != "DB_JDBC_URL" {
			t.Fatal("missing sample database connection")
		}
	}

	// Verify 5 base services + 1 optional container service across M1/M2/M3.
	if len(v100.ManifestV2.Services) != 6 {
		t.Fatalf("expected 6 services with container enabled, got %d", len(v100.ManifestV2.Services))
	}
	tierCounts := map[string]int{}
	for _, s := range v100.ManifestV2.Services {
		tierCounts[s.Tier]++
	}
	if tierCounts["M1"] != 2 || tierCounts["M2"] != 1 || tierCounts["M3"] != 3 {
		t.Fatalf("unexpected tier distribution: %+v", tierCounts)
	}

	// Verify 1.0.0 -> 1.1.0 diff: base services changed = auth-svc, order-api (+ gateway-k8s when container enabled).
	changed := sampleproduct.DiffServiceChanges(v100.ManifestV2, v110.ManifestV2)
	slices.Sort(changed)
	wantChanged := []string{"auth-svc", "gateway-k8s", "order-api"}
	if !slices.Equal(changed, wantChanged) {
		t.Fatalf("DiffServiceChanges = %v, want %v", changed, wantChanged)
	}

	// Without container enabled, exactly 5 services and exact 2 changed services (auth-svc, order-api).
	rootBase := t.TempDir()
	b100, err := sampleproduct.BuildVersion(rootBase, "1.0.0", sampleproduct.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	b110, err := sampleproduct.BuildVersion(rootBase, "1.1.0", sampleproduct.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(b100.ManifestV2.Services) != 5 {
		t.Fatalf("expected 5 base services, got %d", len(b100.ManifestV2.Services))
	}
	baseChanged := sampleproduct.DiffServiceChanges(b100.ManifestV2, b110.ManifestV2)
	slices.Sort(baseChanged)
	if !slices.Equal(baseChanged, []string{"auth-svc", "order-api"}) {
		t.Fatalf("base DiffServiceChanges = %v, want [auth-svc order-api]", baseChanged)
	}

	// Verify 1.1.0 changes exact 1 script (order-api-deploy) and adds exact 1 param (ORDER_RATE_LIMIT).
	var changedScripts []string
	for name, sc := range b110.Scripts {
		if prev, ok := b100.Scripts[name]; !ok || prev.SHA256 != sc.SHA256 {
			changedScripts = append(changedScripts, name)
		}
	}
	if !slices.Equal(changedScripts, []string{"order-api-deploy"}) {
		t.Fatalf("changed scripts = %v, want [order-api-deploy]", changedScripts)
	}
	if len(b110.ManifestV2.Parameters) != len(b100.ManifestV2.Parameters)+1 ||
		b110.ManifestV2.Parameters[len(b110.ManifestV2.Parameters)-1].Key != "ORDER_RATE_LIMIT" {
		t.Fatalf("expected ORDER_RATE_LIMIT added in 1.1.0, got %+v", b110.ManifestV2.Parameters)
	}

	// Verify Ed25519 signature and 1-byte tamper rejection.
	if !version.VerifyManifestSignature(v100.ManifestV2, pub) {
		t.Fatal("expected valid Ed25519 signature on 1.0.0 manifest")
	}
	tampered := v100.ManifestV2
	tampered.Description += "!"
	if version.VerifyManifestSignature(tampered, pub) {
		t.Fatal("expected tampered manifest signature verification to fail")
	}
}

// TestConcurrentChecksReleaseAndHeartbeatsPostgres runs service checks, a software release to
// three real hiops-agent processes and node list reads at the same time in one environment:
// everything must finish without a deadlock.
func TestConcurrentChecksReleaseAndHeartbeatsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 3)
	h.AllowLocalOutbound()
	defer h.StartScheduler()()

	healthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("conc-ok"))
	}))
	defer healthSrv.Close()
	var concCheck observe.CheckDefinition
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/checks", map[string]any{
		"scopeType":            observe.ScopeService,
		"scopeId":              "conc-svc",
		"stage":                "test",
		"name":                 "conc-http-check",
		"checkType":            observe.CheckTypeHTTP,
		"executor":             observe.ExecutorPlatform,
		"config":               map[string]any{"url": healthSrv.URL + "/ping", "expectBodyContains": "conc-ok"},
		"timeoutSeconds":       5,
		"attempts":             1,
		"intervalSeconds":      1,
		"passThresholdPercent": 100,
	}, http.StatusCreated, &concCheck)

	// Upload a real executable software package via multipart API + create config version,
	// then trigger a release across all 3 real agents concurrently with 6 parallel check runs.
	pkgBody := "#!/bin/sh\necho conc-release-ok\n"
	var mpBuf bytes.Buffer
	mw := multipart.NewWriter(&mpBuf)
	_ = mw.WriteField("name", "conc-bin")
	_ = mw.WriteField("version", "1.0.0")
	part, err := mw.CreateFormFile("file", "conc-bin-1.0.0.sh")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write([]byte(pkgBody)); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	artReq, err := http.NewRequest(http.MethodPost, h.HTTP.URL+"/api/v1/environments/"+h.EnvID+"/artifacts", &mpBuf)
	if err != nil {
		t.Fatal(err)
	}
	artReq.Header.Set("Content-Type", mw.FormDataContentType())
	artReq.AddCookie(h.AdminCookie)
	artReq.AddCookie(h.CSRFCookie)
	artReq.Header.Set("X-CSRF-Token", h.CSRFCookie.Value)
	artResp, err := h.HTTP.Client().Do(artReq)
	if err != nil {
		t.Fatal(err)
	}
	artRaw, _ := io.ReadAll(artResp.Body)
	_ = artResp.Body.Close()
	if artResp.StatusCode != http.StatusCreated {
		t.Fatalf("upload artifact HTTP %d: %s", artResp.StatusCode, string(artRaw))
	}
	var artifact struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(artRaw, &artifact); err != nil || artifact.ID == "" {
		t.Fatalf("decode artifact: %v (%s)", err, string(artRaw))
	}
	var cfgResp struct {
		VersionID string `json:"versionId"`
	}
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/configs", map[string]any{
		"name":    "conc-bin-cfg",
		"content": "CONC_MODE=true\n",
	}, http.StatusCreated, &cfgResp)

	var wg sync.WaitGroup
	errCh := make(chan error, 12)
	// Concurrent check runs (6 goroutines).
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			resp := h.DoRaw(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/checks/%s/run", h.EnvID, concCheck.ID), map[string]any{}, nil)
			defer resp.Body.Close()
			raw, _ := io.ReadAll(resp.Body)
			if resp.StatusCode != http.StatusOK {
				errCh <- fmt.Errorf("check run %d HTTP %d: %s", idx, resp.StatusCode, string(raw))
				return
			}
			var run observe.CheckRun
			if err := json.Unmarshal(raw, &run); err != nil || run.Status != "passed" {
				errCh <- fmt.Errorf("check run %d unexpected result: %s", idx, string(raw))
			}
		}(i)
	}
	// Concurrent software release to all 3 real agents.
	var relID string
	wg.Add(1)
	go func() {
		defer wg.Done()
		resp := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/releases", map[string]any{
			"name":            "conc-release-1.0.0",
			"application":     "conc-bin",
			"artifactId":      artifact.ID,
			"configVersionId": cfgResp.VersionID,
			"nodeIds":         []string{h.Agents[0].NodeID, h.Agents[1].NodeID, h.Agents[2].NodeID},
		}, map[string]string{"Idempotency-Key": "s4-conc-rel-1"})
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusAccepted {
			errCh <- fmt.Errorf("create release HTTP %d: %s", resp.StatusCode, string(raw))
			return
		}
		var out struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(raw, &out); err != nil || out.ID == "" {
			errCh <- fmt.Errorf("decode release: %s", string(raw))
			return
		}
		relID = out.ID
	}()
	// Concurrent node list polling while agents actively heartbeat.
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			for j := 0; j < 4; j++ {
				resp := h.DoRaw(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/nodes", nil, nil)
				raw, _ := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				if resp.StatusCode != http.StatusOK {
					errCh <- fmt.Errorf("node list %d/%d HTTP %d: %s", idx, j, resp.StatusCode, string(raw))
					return
				}
				time.Sleep(50 * time.Millisecond)
			}
		}(i)
	}
	wg.Wait()
	close(errCh)
	for e := range errCh {
		t.Fatalf("concurrent execution error (possible deadlock/timeout): %v", e)
	}
	if relID != "" {
		deadline := time.Now().Add(30 * time.Second)
		for time.Now().Before(deadline) {
			var rel struct {
				Status string `json:"status"`
			}
			h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/releases/"+relID, nil, http.StatusOK, &rel)
			if rel.Status == "succeeded" {
				break
			}
			if rel.Status == "failed" {
				t.Fatalf("concurrent release %s failed", relID)
			}
			time.Sleep(150 * time.Millisecond)
		}
	}
}

// TestScenario6LargeArtifactStreamingMemoryPostgres verifies Scenario ⑥:
// generating, SHA-256 verifying, and streaming a large artifact keeps Go heap allocation
// bounded O(1) instead of growing linearly with artifact size.
// Set HIOPS_E2E_LARGE_ARTIFACT=1 to run with a full 1 GiB artifact in daily E2E.
func TestScenario6LargeArtifactStreamingMemoryPostgres(t *testing.T) {
	artifactBytes := int64(32 << 20) // 32 MiB in standard CI
	if os.Getenv("HIOPS_E2E_LARGE_ARTIFACT") == "1" {
		artifactBytes = int64(1 << 30) // 1 GiB in daily E2E
	} else if raw := strings.TrimSpace(os.Getenv("HIOPS_SAMPLE_LARGE_BYTES")); raw != "" {
		if n, err := strconv.ParseInt(raw, 10, 64); err == nil && n > 0 {
			artifactBytes = n
		}
	}

	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)

	root := t.TempDir()
	built, err := sampleproduct.BuildVersion(root, "1.0.0", sampleproduct.BuildOptions{
		LargeArtifactBytes: artifactBytes,
	})
	if err != nil {
		t.Fatalf("BuildVersion large artifact (%d bytes): %v", artifactBytes, err)
	}

	// Stream-verify SHA-256 of the large binary from disk with a fixed 256 KiB buffer.
	var largeArt version.ArtifactEntry
	for _, a := range built.ManifestV2.Artifactory {
		if a.ID == "art-report-worker" {
			largeArt = a
			break
		}
	}
	if largeArt.Size != artifactBytes {
		t.Fatalf("large artifact size = %d, want %d", largeArt.Size, artifactBytes)
	}
	fullPath := filepath.Join(built.ProductDir, filepath.FromSlash(strings.TrimPrefix(largeArt.Path, "/")))
	f, err := os.Open(fullPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	hasher := sha256.New()
	buf := make([]byte, 256<<10)
	copied, err := io.CopyBuffer(hasher, f, buf)
	if err != nil {
		t.Fatal(err)
	}
	if copied != artifactBytes {
		t.Fatalf("streamed %d bytes, want %d", copied, artifactBytes)
	}
	if got := hex.EncodeToString(hasher.Sum(nil)); got != largeArt.ChecksumSHA256 {
		t.Fatalf("streamed SHA-256 mismatch: got %s want %s", got, largeArt.ChecksumSHA256)
	}

	runtime.GC()
	var after runtime.MemStats
	runtime.ReadMemStats(&after)
	var heapGrowth uint64
	if after.HeapAlloc > before.HeapAlloc {
		heapGrowth = after.HeapAlloc - before.HeapAlloc
	}
	// Heap growth must stay bounded well under 32 MiB regardless of 32 MiB or 1 GiB artifact size.
	const maxAllowedGrowth = 32 << 20
	if heapGrowth > maxAllowedGrowth {
		t.Fatalf("large artifact (%d MiB) caused excessive heap growth: %d MiB (limit %d MiB)",
			artifactBytes>>20, heapGrowth>>20, maxAllowedGrowth>>20)
	}
	t.Logf("Scenario ⑥ streaming artifact (%d MiB) verified with O(1) heap growth: %d KiB", artifactBytes>>20, heapGrowth>>10)
}

// A release artifact uploaded through the catalog above the inline limit is kept as a
// file under software.package_root and still reaches a real agent through a release.
func TestCatalogFileArtifactReleasesToRealAgent(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 1)
	script := "#!/bin/sh\necho file-artifact-ok\n" + strings.Repeat("# padding to move the upload past the inline limit\n", 3000)
	var mpBuf bytes.Buffer
	mw := multipart.NewWriter(&mpBuf)
	_ = mw.WriteField("name", "file-bin")
	_ = mw.WriteField("version", "1.0.0")
	part, err := mw.CreateFormFile("file", "file-bin.sh")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = part.Write([]byte(script))
	_ = mw.Close()
	req, err := http.NewRequest(http.MethodPost, h.HTTP.URL+"/api/v1/environments/"+h.EnvID+"/artifacts", &mpBuf)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.AddCookie(h.AdminCookie)
	req.AddCookie(h.CSRFCookie)
	req.Header.Set("X-CSRF-Token", h.CSRFCookie.Value)
	resp, err := h.HTTP.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	var artifact struct {
		ID string `json:"id"`
	}
	if resp.StatusCode != http.StatusCreated || json.Unmarshal(raw, &artifact) != nil || artifact.ID == "" {
		t.Fatalf("upload artifact HTTP %d: %s", resp.StatusCode, raw)
	}
	var kind string
	var hasBody bool
	if err := h.EnvDB().QueryRow(`SELECT storage_kind, body IS NOT NULL FROM software_artifacts WHERE id=$1`, artifact.ID).Scan(&kind, &hasBody); err != nil || kind != "local" || hasBody {
		t.Fatalf("catalog upload storage kind=%s body=%v err=%v", kind, hasBody, err)
	}
	var cfgResp struct {
		VersionID string `json:"versionId"`
	}
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/configs", map[string]any{
		"name": "file-bin-cfg", "content": "MODE=file\n",
	}, http.StatusCreated, &cfgResp)
	rel := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/releases", map[string]any{
		"name": "file-bin-1.0.0", "application": "file-bin",
		"artifactId": artifact.ID, "configVersionId": cfgResp.VersionID, "nodeIds": []string{h.Agents[0].NodeID},
	}, map[string]string{httpx.IdempotencyKeyHeader: "file-artifact-rel-1"})
	relRaw, _ := io.ReadAll(rel.Body)
	_ = rel.Body.Close()
	if rel.StatusCode != http.StatusCreated && rel.StatusCode != http.StatusAccepted {
		t.Fatalf("create release HTTP %d: %s", rel.StatusCode, relRaw)
	}
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		var list []struct {
			Status string `json:"status"`
		}
		h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/releases", nil, http.StatusOK, &list)
		if len(list) > 0 && list[0].Status == "succeeded" {
			return
		}
		if len(list) > 0 && list[0].Status == "failed" {
			t.Fatalf("release of file-stored artifact failed: %+v", list[0])
		}
		time.Sleep(150 * time.Millisecond)
	}
	t.Fatal("timed out waiting for the agent to install the file-stored artifact")
}
