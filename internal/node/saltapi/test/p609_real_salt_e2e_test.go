//go:build saltintegration

package saltapi_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"hiops/internal/httpx"
	"hiops/internal/node/salt"
	"hiops/internal/node/saltjob"
	"hiops/internal/ops"
	"hiops/internal/release"
	"hiops/internal/testkit/sampleproduct"
)

//go:embed testdata/p609_real_salt_e2e.py
var p609RealSaltE2ERunner []byte

var (
	p609JIDPattern   = regexp.MustCompile(`^[0-9]{20}$`)
	p609ProofPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

const p609ApprovedBody = "[service]\nname=p609-real-salt-managed\nport=18080\nmode=strict\n"

type p609SaltConfig struct {
	BaseURL       string         `json:"baseURL"`
	Username      string         `json:"username"`
	Password      string         `json:"password"`
	Container     string         `json:"container"`
	MinionOk      string         `json:"minionOk"`
	MinionDown    string         `json:"minionDown"`
	MinionRej     string         `json:"minionRejected"`
	MinionUnreg   string         `json:"minionUnreg"`
	FileSource    string         `json:"fileSource"`
	FileDest      string         `json:"fileDest"`
	FileDigest    string         `json:"fileDigest"`
	SaltVersions  []string       `json:"saltVersions"`
	ArchiveSHA256 string         `json:"archiveSha256"`
	WireProbes    map[string]any `json:"wireProbes"`
}

type p609InspectItem struct {
	AssetID       string `json:"assetId"`
	HostName      string `json:"hostName"`
	HostIP        string `json:"hostIp"`
	Channel       string `json:"channel"`
	MasterID      int64  `json:"masterId,omitempty"`
	MasterIP      string `json:"masterIp,omitempty"`
	MinionID      string `json:"minionId,omitempty"`
	NodeID        string `json:"nodeId,omitempty"`
	Binding       string `json:"binding,omitempty"`
	BlockedReason string `json:"blockedReason,omitempty"`
	Status        string `json:"status,omitempty"`
	FileStatus    string `json:"fileStatus,omitempty"`
	Reason        string `json:"reason,omitempty"`
}

type p609InspectReply struct {
	EnvID        string            `json:"envId"`
	Total        int               `json:"total"`
	TotalNodes   int               `json:"totalNodes"`
	OnlineNodes  int               `json:"onlineNodes"`
	SaltMasters  int               `json:"saltMasters"`
	SaltBindings int               `json:"saltBindings"`
	ManagedFiles int               `json:"managedFiles"`
	Items        []p609InspectItem `json:"items"`
}

func runP609RealSaltE2E(t *testing.T) {
	t.Helper()
	archive := os.Getenv("HIOPS_TEST_SALT_3008_6_ARCHIVE")
	if archive == "" {
		t.Fatal("saltintegration requires HIOPS_TEST_SALT_3008_6_ARCHIVE pointing to the official Salt 3008.6 Linux x86-64 onedir archive")
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"-", "--archive", archive, "--test-binary", executable}
	if image := os.Getenv("HIOPS_TEST_SALT_3008_6_IMAGE"); image != "" {
		args = append(args, "--image", image)
	}
	if pgImage := os.Getenv("HIOPS_TEST_POSTGRES_IMAGE"); pgImage != "" {
		args = append(args, "--pg-image", pgImage)
	}
	child := exec.CommandContext(t.Context(), "python3", args...)
	child.Cancel = func() error { return child.Process.Signal(syscall.SIGTERM) }
	child.WaitDelay = 15 * time.Second
	child.Stdin = bytes.NewReader(p609RealSaltE2ERunner)
	output, err := child.CombinedOutput()
	if err != nil {
		t.Fatalf("P6-09 real Salt 3008.6 + PG16 E2E failed: %v\n%s", err, output)
	}
	t.Logf("P6-09 real Salt 3008.6 + PG16 E2E\n%s", output)
}

func p609DockerExec(t *testing.T, container string, args ...string) []byte {
	t.Helper()
	cmdArgs := append([]string{"--host", "unix:///var/run/docker.sock", "exec", container}, args...)
	out, err := exec.CommandContext(t.Context(), "docker", cmdArgs...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker exec %v failed: %v (%s)", args, err, string(out))
	}
	return out
}

func p609ReadContainerFile(t *testing.T, container, path string) ([]byte, string, string) {
	t.Helper()
	data := p609DockerExec(t, container, "cat", path)
	sum := sha256.Sum256(data)
	mode := strings.TrimSpace(string(p609DockerExec(t, container, "stat", "-c", "%a", path)))
	return data, hex.EncodeToString(sum[:]), mode
}

func p609LegacyJSON(t *testing.T, h *sampleproduct.ClusterHarness, method, path string, body any) (int, map[string]any) {
	t.Helper()
	resp := h.DoRaw(method, path, body, map[string]string{
		"X-HiOPS-Environment": h.EnvID,
	})
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read %s %s: %v", method, path, err)
	}
	out := map[string]any{}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("decode %s %s (HTTP %d): %v body=%s", method, path, resp.StatusCode, err, string(raw))
		}
	}
	return resp.StatusCode, out
}

func p609UploadS3File(t *testing.T, h *sampleproduct.ClusterHarness, filename string, content []byte) string {
	t.Helper()
	var buf bytes.Buffer
	form := multipart.NewWriter(&buf)
	part, err := form.CreateFormFile("file", strconv.FormatInt(time.Now().UnixMilli(), 10)+filename)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(content); err != nil {
		t.Fatal(err)
	}
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, h.HTTP.URL+httpx.LegacyPrefix+"/foundation/api/file/upLoadFileToS3", &buf)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", form.FormDataContentType())
	req.Header.Set("X-HiOPS-Environment", h.EnvID)
	req.Header.Set("originname", filename)
	req.Header.Set("version", "p609-real-salt")
	if h.AdminCookie != nil {
		req.AddCookie(h.AdminCookie)
	}
	if h.CSRFCookie != nil {
		req.AddCookie(h.CSRFCookie)
		req.Header.Set("X-CSRF-Token", h.CSRFCookie.Value)
	}
	resp, err := h.HTTP.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	if resp.StatusCode != http.StatusOK || json.Unmarshal(raw, &out) != nil || out["code"] != "200" {
		t.Fatalf("upLoadFileToS3 failed HTTP %d: %s", resp.StatusCode, string(raw))
	}
	return out["data"].(map[string]any)["id"].(string)
}

func p609ReportCMDBHost(t *testing.T, h *sampleproduct.ClusterHarness, payload map[string]any) string {
	t.Helper()
	code, out := p609LegacyJSON(t, h, http.MethodPost, httpx.LegacyPrefix+"/cmdb/api/host/report", payload)
	if code != http.StatusOK || out["status"] != float64(200) {
		t.Fatalf("cmdb host report HTTP %d: %+v", code, out)
	}
	list := out["data"].([]any)
	return list[0].(map[string]any)["id"].(string)
}

// Drive the regular job workers in this isolated harness, respecting the
// scheduler's next_attempt and the persisted job result.
func p609WaitForJob(t *testing.T, h *sampleproduct.ClusterHarness, jobID string, workers ...func(context.Context) (bool, error)) string {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	var status string
	for time.Now().Before(deadline) {
		if err := h.EnvDB().QueryRowContext(t.Context(), `SELECT status FROM ops_jobs WHERE job_oid=$1`, jobID).Scan(&status); err != nil {
			t.Fatal(err)
		}
		if status == "success" || status == "failed" || status == "error" {
			return status
		}
		for _, worker := range workers {
			if _, err := worker(t.Context()); err != nil {
				t.Fatalf("job %s: %v", jobID, err)
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("job %s timed out, last status %q", jobID, status)
	return status
}

func TestP609RealSalt30086EndToEndPostgres(t *testing.T) {
	cfgPath := os.Getenv("HIOPS_TEST_SALT_P609_CONFIG")
	if cfgPath == "" {
		runP609RealSaltE2E(t)
		return
	}
	rawCfg, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read P6-09 Salt fixture config: %v", err)
	}
	var cfg p609SaltConfig
	if err := json.Unmarshal(rawCfg, &cfg); err != nil {
		t.Fatalf("decode P6-09 Salt fixture config: %v", err)
	}
	expectedSum := sha256.Sum256([]byte(p609ApprovedBody))
	if cfg.FileDigest != hex.EncodeToString(expectedSum[:]) || !regexp.MustCompile(`^hiops-p609-salt-[0-9a-f]{12}$`).MatchString(cfg.Container) ||
		!regexp.MustCompile(`^https://127[.]0[.]0[.]1:[0-9]{1,5}$`).MatchString(cfg.BaseURL) ||
		cfg.FileSource != "salt://file/p609/app.txt" || cfg.FileDest != "/opt/hiops/files/p609/app.txt" {
		t.Fatalf("invalid P6-09 Salt fixture config: baseURL=%q digest=%q", cfg.BaseURL, cfg.FileDigest)
	}

	evidence := map[string]any{
		"generatedAt":   time.Now().UTC().Format(time.RFC3339),
		"archiveSha256": cfg.ArchiveSHA256,
		"saltVersions":  cfg.SaltVersions,
		"wireProbes":    cfg.WireProbes,
		"isolation": map[string]any{
			"readOnlyRootfs": true,
			"loopbackOnly":   true,
			"tlsVerified":    true,
		},
	}

	// =========================================================================
	// Subtest 1: Canonical /api/v1 entry observation on real Salt 3008.6
	// Records exact current behavior of POST /salt/masters + PUT /salt/bindings
	// + PUT /salt/managed-files + POST /salt/inspect + dispatch compatibility.
	// =========================================================================
	t.Run("CanonicalV1EntryObservation", func(t *testing.T) {
		h := sampleproduct.NewPreviousClusterHarness(t, 0)
		h.AllowLocalOutbound()
		envID := h.EnvID

		// Cloud metadata still rejected under strict outbound allowlist.
		badResp := h.DoRaw(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/salt/masters", envID), map[string]any{
			"endpoint": "http://169.254.169.254",
			"address":  "169.254.169.254",
			"username": "saltapi",
			"password": "Unused-Secret-123",
		}, nil)
		_ = badResp.Body.Close()
		if badResp.StatusCode != http.StatusUnprocessableEntity {
			t.Fatalf("metadata Salt master should be rejected (422), got %d", badResp.StatusCode)
		}

		// Create Salt master via canonical /api/v1/environments/{project}/salt/masters.
		createResp := h.DoRaw(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/salt/masters", envID), map[string]any{
			"endpoint": cfg.BaseURL,
			"address":  "127.0.0.1",
			"username": cfg.Username,
			"password": cfg.Password,
		}, nil)
		createRaw, _ := io.ReadAll(createResp.Body)
		_ = createResp.Body.Close()
		if createResp.StatusCode != http.StatusCreated {
			t.Fatalf("v1 create Salt master HTTP %d: %s", createResp.StatusCode, string(createRaw))
		}
		if strings.Contains(string(createRaw), cfg.Password) {
			t.Fatal("v1 create Salt master leaked password in response")
		}
		var v1Master struct {
			ID          int64  `json:"id"`
			HasPassword bool   `json:"hasPassword"`
			Status      string `json:"status"`
		}
		if err := json.Unmarshal(createRaw, &v1Master); err != nil || v1Master.ID <= 0 || !v1Master.HasPassword {
			t.Fatalf("unexpected v1 master response: %s", string(createRaw))
		}

		// Verify GET /salt/masters never leaks password.
		getResp := h.DoRaw(http.MethodGet, fmt.Sprintf("/api/v1/environments/%s/salt/masters", envID), nil, nil)
		getRaw, _ := io.ReadAll(getResp.Body)
		_ = getResp.Body.Close()
		if getResp.StatusCode != http.StatusOK || strings.Contains(string(getRaw), cfg.Password) {
			t.Fatalf("GET /salt/masters failed or leaked secret: HTTP %d", getResp.StatusCode)
		}

		// Case 1a: CMDB host without pip -> PUT /api/v1/.../salt/bindings -> inspect candidates.
		noPipAsset := p609ReportCMDBHost(t, h, map[string]any{
			"host_name":    "p609-v1-host-nopip",
			"host_innerip": "192.0.2.151",
		})
		h.API(http.MethodPut, fmt.Sprintf("/api/v1/environments/%s/salt/bindings", envID), map[string]any{
			"assetId":  noPipAsset,
			"hostName": "p609-v1-host-nopip",
			"hostIp":   "192.0.2.151",
			"masterId": v1Master.ID,
			"minionId": cfg.MinionDown,
		}, http.StatusOK, nil)

		// Case 1b: CMDB host with pip=v1Master.ID -> PUT /api/v1/.../salt/bindings -> PUT /salt/managed-files -> POST /salt/inspect check.
		withPipAsset := p609ReportCMDBHost(t, h, map[string]any{
			"host_name":    "p609-v1-host-pip",
			"host_innerip": "192.0.2.152",
			"pip":          strconv.FormatInt(v1Master.ID, 10),
		})
		var v1BindResp struct {
			BindingVersion string `json:"bindingVersion"`
		}
		h.API(http.MethodPut, fmt.Sprintf("/api/v1/environments/%s/salt/bindings", envID), map[string]any{
			"assetId":  withPipAsset,
			"hostName": "p609-v1-host-pip",
			"hostIp":   "192.0.2.152",
			"masterId": v1Master.ID,
			"minionId": cfg.MinionOk,
		}, http.StatusOK, &v1BindResp)

		var v1RuleResp struct {
			RuleVersion string `json:"ruleVersion"`
		}
		h.API(http.MethodPut, fmt.Sprintf("/api/v1/environments/%s/salt/managed-files", envID), map[string]any{
			"assetId":     withPipAsset,
			"source":      cfg.FileSource,
			"destination": cfg.FileDest,
			"sha256":      cfg.FileDigest,
		}, http.StatusOK, &v1RuleResp)

		var cand p609InspectReply
		h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/salt/inspect", envID), map[string]any{
			"mode":     "candidates",
			"channel":  "salt",
			"masterId": v1Master.ID,
		}, http.StatusOK, &cand)

		byAsset := map[string]p609InspectItem{}
		for _, item := range cand.Items {
			byAsset[item.AssetID] = item
		}
		noPipCand := byAsset[noPipAsset]
		withPipCand := byAsset[withPipAsset]
		if withPipCand.Binding == "" || withPipCand.BlockedReason != "" {
			t.Fatalf("expected with-pip v1 candidate unblocked, got %+v", withPipCand)
		}

		// Real Salt 3008.6 inspect on v1 master MUST succeed (InspectMinion handles v1=true AAD).
		var v1Check p609InspectReply
		h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/salt/inspect", envID), map[string]any{
			"mode": "check",
			"targets": []map[string]any{
				{"assetId": withPipAsset, "binding": withPipCand.Binding},
			},
		}, http.StatusOK, &v1Check)
		if len(v1Check.Items) != 1 || v1Check.Items[0].Status != "ok" || v1Check.Items[0].FileStatus != "unchecked" {
			t.Fatalf("v1 master real Salt 3008.6 inspect failed: %+v", v1Check)
		}

		// Observe legacy scanMaster + opsSalt login on v1 master (documents G-SALT-04 AAD compatibility before/after node fix).
		scanCode, _ := p609LegacyJSON(t, h, http.MethodPost, salt.MasterConfigPath+"/scanMaster", map[string]any{"ids": []int64{v1Master.ID}})
		var mastersAfterScan struct {
			Items []struct {
				ID      int64  `json:"id"`
				Running string `json:"running"`
			} `json:"items"`
		}
		h.API(http.MethodGet, fmt.Sprintf("/api/v1/environments/%s/salt/masters", envID), nil, http.StatusOK, &mastersAfterScan)
		v1RunningAfterScan := ""
		for _, m := range mastersAfterScan.Items {
			if m.ID == v1Master.ID {
				v1RunningAfterScan = m.Running
			}
		}
		loginCode, loginOut := p609LegacyJSON(t, h, http.MethodPost, saltjob.OriginalSaltAPI+"/login", map[string]any{
			"type": "salt", "hostList": []string{"p609-v1-host-pip"},
		})

		if noPipCand.Binding == "" || noPipCand.BlockedReason != "" || scanCode != http.StatusOK || v1RunningAfterScan != "ok" || loginCode != http.StatusOK || loginOut["return"] == nil {
			t.Fatalf("v1 binding, scan or login failed: blocked=%q running=%q login=%d", noPipCand.BlockedReason, v1RunningAfterScan, loginCode)
		}
		evidence["canonicalV1Observation"] = map[string]any{
			"envId":                 envID,
			"masterId":              v1Master.ID,
			"metadataBlocked422":    true,
			"noPipAssetId":          noPipAsset,
			"noPipBlockedReason":    noPipCand.BlockedReason,
			"noPipUnblocked":        noPipCand.BlockedReason == "" && noPipCand.Binding != "",
			"withPipAssetId":        withPipAsset,
			"withPipBindingVersion": v1BindResp.BindingVersion,
			"withPipRuleVersion":    v1RuleResp.RuleVersion,
			"v1InspectRealStatus":   v1Check.Items[0].Status,
			"v1ScanMasterHTTP":      scanCode,
			"v1RunningAfterScan":    v1RunningAfterScan,
			"v1OpsSaltLoginHTTP":    loginCode,
			"v1OpsSaltLoginHasRet":  loginOut["return"] != nil,
		}
		t.Logf("canonical /api/v1 observation: master=%d noPipBlocked=%q v1Inspect=%s scanRunning=%q opsSaltLoginHTTP=%d",
			v1Master.ID, noPipCand.BlockedReason, v1Check.Items[0].Status, v1RunningAfterScan, loginCode)
	})

	// =========================================================================
	// Subtest 2: Full Real Salt 3008.6 + PG16 + Real Go Agent Closed Loop
	// Covers: multi-state inspect, delivery (JID/Proof/disk bytes), ping vs
	// file check, real file drift, backup + recovery re-delivery, single-host
	// recheck (mismatch -> match), runscript, pushfile, and Go Agent boundary.
	// =========================================================================
	t.Run("FullClosedLoopDeliveryDriftBackupRecoveryAndAgentScope", func(t *testing.T) {
		h := sampleproduct.NewPreviousClusterHarness(t, 1)
		h.AllowLocalOutbound()
		envID := h.EnvID
		envDB := h.EnvDB()
		agent := h.Agents[0]

		// Report CMDB host for real enrolled Go Agent so it appears in inspection candidates.
		agentAsset := p609ReportCMDBHost(t, h, map[string]any{
			"host_name":    agent.Name,
			"host_innerip": agent.Address,
			"go_node_id":   agent.NodeID,
		})

		// Register the very same v1 master used for inspection and dispatch.
		var master struct {
			ID int64 `json:"id"`
		}
		h.API(http.MethodPost, "/api/v1/environments/"+envID+"/salt/masters", map[string]any{
			"endpoint": cfg.BaseURL, "address": "127.0.0.1", "username": cfg.Username, "password": cfg.Password,
		}, http.StatusCreated, &master)
		masterID := master.ID

		// Verify scanMaster probes real Salt 3008.6 and marks master running=online.
		scanCode, scanOut := p609LegacyJSON(t, h, http.MethodPost, salt.MasterConfigPath+"/scanMaster", map[string]any{"ids": []int64{masterID}})
		if scanCode != http.StatusOK || scanOut["status"] != "0000" {
			t.Fatalf("scanMaster HTTP %d: %+v", scanCode, scanOut)
		}
		var masterList struct {
			Items []struct {
				ID      int64  `json:"id"`
				Running string `json:"running"`
			} `json:"items"`
		}
		h.API(http.MethodGet, fmt.Sprintf("/api/v1/environments/%s/salt/masters", envID), nil, http.StatusOK, &masterList)
		masterRunning := ""
		for _, m := range masterList.Items {
			if m.ID == masterID {
				masterRunning = m.Running
			}
		}
		if masterRunning != "ok" {
			t.Fatalf("expected real Salt 3008.6 master running=ok, got %q", masterRunning)
		}

		// Register 4 Salt hosts covering real Salt states: ok, timeout, rejected, unregistered.
		type saltHostFixture struct {
			name, ip, minion, asset, bindingVersion string
		}
		registerSaltHost := func(name, ip, minion string) saltHostFixture {
			t.Helper()
			var host struct {
				ID string `json:"id"`
			}
			h.API(http.MethodPost, "/api/v1/environments/"+envID+"/hosts", map[string]any{"hostName": name, "address": ip}, http.StatusCreated, &host)
			asset := host.ID
			var binding struct {
				Version string `json:"bindingVersion"`
			}
			h.API(http.MethodPut, "/api/v1/environments/"+envID+"/salt/bindings", map[string]any{
				"assetId": asset, "hostName": name, "hostIp": ip, "masterId": masterID, "minionId": minion,
			}, http.StatusOK, &binding)
			bv := binding.Version
			if bv == "" {
				t.Fatal("missing binding version")
			}
			return saltHostFixture{name: name, ip: ip, minion: minion, asset: asset, bindingVersion: bv}
		}
		hostOk := registerSaltHost("p609-salt-host-01", "192.0.2.101", cfg.MinionOk)
		hostDown := registerSaltHost("p609-salt-host-down", "192.0.2.102", cfg.MinionDown)
		hostRej := registerSaltHost("p609-salt-host-rej", "192.0.2.103", cfg.MinionRej)
		hostUnreg := registerSaltHost("p609-salt-host-unreg", "192.0.2.104", cfg.MinionUnreg)

		// Canonical PUT /salt/managed-files: reject outside /opt/hiops/files/ (422), then register approved rule.
		badRuleResp := h.DoRaw(http.MethodPut, fmt.Sprintf("/api/v1/environments/%s/salt/managed-files", envID), map[string]any{
			"assetId":     hostOk.asset,
			"source":      "salt://file/p609/app.txt",
			"destination": "/etc/p609.conf",
			"sha256":      cfg.FileDigest,
		}, nil)
		_ = badRuleResp.Body.Close()
		if badRuleResp.StatusCode != http.StatusUnprocessableEntity {
			t.Fatalf("expected outside /opt/hiops/files/ rejected (422), got %d", badRuleResp.StatusCode)
		}
		var ruleResp struct {
			RuleVersion    string `json:"ruleVersion"`
			BindingVersion string `json:"bindingVersion"`
			MasterRevision int64  `json:"masterRevision"`
		}
		h.API(http.MethodPut, fmt.Sprintf("/api/v1/environments/%s/salt/managed-files", envID), map[string]any{
			"assetId":     hostOk.asset,
			"source":      cfg.FileSource,
			"destination": cfg.FileDest,
			"sha256":      cfg.FileDigest,
		}, http.StatusOK, &ruleResp)
		if ruleResp.RuleVersion == "" || ruleResp.BindingVersion != hostOk.bindingVersion {
			t.Fatal("expected ruleVersion from canonical PUT /salt/managed-files")
		}

		// Phase 1: Summary + Candidates + Multi-State Check (4 real Salt states + 1 real Go Agent)
		var summary p609InspectReply
		h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/salt/inspect", envID), map[string]any{}, http.StatusOK, &summary)
		if summary.TotalNodes != 1 || summary.OnlineNodes != 1 || summary.SaltMasters != 1 || summary.SaltBindings != 4 || summary.ManagedFiles != 1 {
			t.Fatalf("unexpected inspect summary: %+v", summary)
		}

		var allCand, saltCand, agentCand p609InspectReply
		h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/salt/inspect", envID), map[string]any{"mode": "candidates"}, http.StatusOK, &allCand)
		h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/salt/inspect", envID), map[string]any{
			"mode": "candidates", "channel": "salt", "masterId": masterID,
		}, http.StatusOK, &saltCand)
		h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/salt/inspect", envID), map[string]any{
			"mode": "candidates", "channel": "agent",
		}, http.StatusOK, &agentCand)
		if allCand.Total != 5 || saltCand.Total != 4 || agentCand.Total != 1 {
			t.Fatalf("unexpected candidates totals: all=%d salt=%d agent=%d", allCand.Total, saltCand.Total, agentCand.Total)
		}
		candByAsset := map[string]p609InspectItem{}
		for _, item := range allCand.Items {
			if item.BlockedReason != "" || len(item.Binding) != 64 {
				t.Fatalf("candidate unexpectedly blocked or missing binding: %+v", item)
			}
			candByAsset[item.AssetID] = item
		}

		// Standalone real Go Agent check (fast path without slow Salt I/O) -> must report ok.
		var agentSoloCheck p609InspectReply
		h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/salt/inspect", envID), map[string]any{
			"mode":    "check",
			"targets": []map[string]any{{"assetId": agentAsset, "binding": candByAsset[agentAsset].Binding}},
		}, http.StatusOK, &agentSoloCheck)
		if len(agentSoloCheck.Items) != 1 || agentSoloCheck.Items[0].Status != "ok" || agentSoloCheck.Items[0].FileStatus != "unchecked" {
			t.Fatalf("standalone real Go Agent inspect expected ok/unchecked, got %+v", agentSoloCheck)
		}

		// Multi-state check across all 4 real Salt 3008.6 hosts + 1 real Go Agent.
		var multiCheck p609InspectReply
		h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/salt/inspect", envID), map[string]any{
			"mode": "check",
			"targets": []map[string]any{
				{"assetId": hostOk.asset, "binding": candByAsset[hostOk.asset].Binding},
				{"assetId": hostDown.asset, "binding": candByAsset[hostDown.asset].Binding},
				{"assetId": hostRej.asset, "binding": candByAsset[hostRej.asset].Binding},
				{"assetId": hostUnreg.asset, "binding": candByAsset[hostUnreg.asset].Binding},
				{"assetId": agentAsset, "binding": candByAsset[agentAsset].Binding},
			},
		}, http.StatusOK, &multiCheck)
		gotMulti := map[string]p609InspectItem{}
		for _, item := range multiCheck.Items {
			gotMulti[item.AssetID] = item
			t.Logf("multi-state inspect item: host=%s channel=%s status=%q fileStatus=%q reason=%q",
				item.HostName, item.Channel, item.Status, item.FileStatus, item.Reason)
			if item.FileStatus != "unchecked" {
				t.Fatalf("ping-only inspect must keep fileStatus=unchecked for %s, got %q", item.HostName, item.FileStatus)
			}
		}
		if gotMulti[hostOk.asset].Status != "ok" {
			t.Fatalf("live Salt minion expected ok, got %+v", gotMulti[hostOk.asset])
		}
		if gotMulti[hostRej.asset].Status != "rejected" {
			t.Fatalf("rejected Salt minion expected rejected, got %+v", gotMulti[hostRej.asset])
		}
		if gotMulti[hostUnreg.asset].Status != "unregistered" {
			t.Fatalf("unregistered Salt minion expected unregistered, got %+v", gotMulti[hostUnreg.asset])
		}
		if a := gotMulti[agentAsset]; a.Channel != "agent" || a.NodeID != agent.NodeID || a.Status != "ok" || a.MasterID != 0 || a.MinionID != "" {
			t.Fatalf("Go Agent heartbeat in mixed batch: %+v", a)
		}
		if gotMulti[hostDown.asset].Status != "timeout" {
			t.Fatalf("accepted-offline Salt minion expected timeout, got %+v", gotMulti[hostDown.asset])
		}

		// Salt vs Go Agent support scope boundaries:
		// 1) File check on Agent alone -> 403
		agentFileResp := h.DoRaw(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/salt/inspect", envID), map[string]any{
			"mode":    "check",
			"targets": []map[string]any{{"assetId": agentAsset, "binding": candByAsset[agentAsset].Binding}},
			"file":    map[string]any{"path": cfg.FileDest, "sha256": "sha256:" + cfg.FileDigest},
		}, nil)
		_ = agentFileResp.Body.Close()
		if agentFileResp.StatusCode != http.StatusForbidden {
			t.Fatalf("expected Agent file check rejected (403), got %d", agentFileResp.StatusCode)
		}
		// 2) Mixed Salt + Agent batch with file check -> 403 (whole batch rejected)
		mixedFileResp := h.DoRaw(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/salt/inspect", envID), map[string]any{
			"mode": "check",
			"targets": []map[string]any{
				{"assetId": hostOk.asset, "binding": candByAsset[hostOk.asset].Binding},
				{"assetId": agentAsset, "binding": candByAsset[agentAsset].Binding},
			},
			"file": map[string]any{"path": cfg.FileDest, "sha256": "sha256:" + cfg.FileDigest},
		}, nil)
		_ = mixedFileResp.Body.Close()
		if mixedFileResp.StatusCode != http.StatusForbidden {
			t.Fatalf("expected mixed Salt+Agent file check rejected (403), got %d", mixedFileResp.StatusCode)
		}
		// 3) Go Agent /nodes/{node}/managed-files is completely separate from Salt node_salt_file_rules (Salt host returns 404).
		saltNodeMFResp := h.DoRaw(http.MethodGet, fmt.Sprintf("/api/v1/environments/%s/nodes/%s/managed-files", envID, hostOk.asset), nil, nil)
		_ = saltNodeMFResp.Body.Close()
		if saltNodeMFResp.StatusCode != http.StatusNotFound {
			t.Fatalf("expected Salt asset on Go Agent /nodes/{node}/managed-files to return 404, got %d", saltNodeMFResp.StatusCode)
		}

		// Phase 2: Pre-delivery file check (target not yet present on real Minion -> status=ok, fileStatus=mismatch).
		p609DockerExec(t, cfg.Container, "rm", "-f", cfg.FileDest)
		var preDeliveryCheck p609InspectReply
		h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/salt/inspect", envID), map[string]any{
			"mode":    "check",
			"targets": []map[string]any{{"assetId": hostOk.asset, "binding": candByAsset[hostOk.asset].Binding}},
			"file":    map[string]any{"ruleVersion": ruleResp.RuleVersion},
		}, http.StatusOK, &preDeliveryCheck)
		if len(preDeliveryCheck.Items) != 1 || preDeliveryCheck.Items[0].Status != "ok" || preDeliveryCheck.Items[0].FileStatus != "mismatch" {
			t.Fatalf("expected pre-delivery status=ok fileStatus=mismatch, got %+v", preDeliveryCheck)
		}

		// Phase 3: Real HTTP Delivery via upLoadFileToS3 + basicom/sendfile/start (replace=false, mode=0640)
		pkgID := p609UploadS3File(t, h, "app.txt", []byte(p609ApprovedBody))
		serial, noBackup, withBackup := 1, false, true
		sendIn := ops.BasicJobInput{
			Name:      "p609-initial-delivery",
			Type:      "file",
			Mode:      &serial,
			Timeout:   300,
			ApplyType: 2,
			Reference: "0",
			Servers:   []ops.BasicServer{{HostName: hostOk.name, Address: hostOk.ip}},
			Parameters: ops.BasicParameters{
				Mode:        "0640",
				Name:        "app.txt",
				Destination: cfg.FileDest,
				Replace:     &noBackup,
				Source:      "ManualUpload",
				Package:     pkgID,
			},
		}
		delCode, delOut := p609LegacyJSON(t, h, http.MethodPost, httpx.LegacyPrefix+"/foundation/api/basicom/sendfile/start", sendIn)
		if delCode != http.StatusOK || delOut["code"] != "200" {
			t.Fatalf("initial basicom/sendfile/start HTTP %d: %+v", delCode, delOut)
		}
		deliveryJobID := delOut["data"].(string)
		if st := p609WaitForJob(t, h, deliveryJobID, h.EnvServer().OpsService().ProcessFoundationSalt, h.EnvServer().NodeService().ProcessSaltFiles); st != "success" {
			t.Fatalf("initial delivery job %s ended in status=%q", deliveryJobID, st)
		}
		// Match the complete v1 grant and rule in the worker's persisted receipt.
		receipt := func(job string) (saltJob, jid, proof, state, backup string) {
			t.Helper()
			err := envDB.QueryRowContext(t.Context(), `SELECT b.salt_job, f.upstream_jid, f.upstream_proof, f.state, coalesce(b.backup_path,'')
 FROM ops_basic_targets t
 JOIN node_basic_salt_targets b ON b.target=t.id
 JOIN node_salt_file_targets f ON f.job=b.salt_job AND f.asset_id=b.asset_id
 WHERE t.job=$1 AND f.asset_id=$2 AND f.master_id=$3 AND f.minion_id=$4 AND f.grant_id=$5
 AND f.rule_version=$6 AND f.master_revision=$7 AND f.sha256=$8`,
				job, hostOk.asset, masterID, hostOk.minion, hostOk.bindingVersion, ruleResp.RuleVersion, ruleResp.MasterRevision, cfg.FileDigest).
				Scan(&saltJob, &jid, &proof, &state, &backup)
			if err != nil || state != "succeeded" || !p609JIDPattern.MatchString(jid) || !p609ProofPattern.MatchString(proof) {
				t.Fatalf("job %s missing matching Salt delivery receipt: state=%q err=%v", job, state, err)
			}
			return
		}
		deliverySaltJob, deliveryJID, deliveryProof, deliveryState, _ := receipt(deliveryJobID)
		diskBytes, diskSHA, diskMode := p609ReadContainerFile(t, cfg.Container, cfg.FileDest)
		if string(diskBytes) != p609ApprovedBody || diskSHA != cfg.FileDigest || diskMode != "640" {
			t.Fatalf("delivered Minion disk file mismatch: sha=%s mode=%s body=%q", diskSHA, diskMode, string(diskBytes))
		}

		// Phase 4: Post-delivery ping-only vs file consistency (S03 vs S04)
		var postPingOnly, postRuleMatch, postExplicitMatch p609InspectReply
		h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/salt/inspect", envID), map[string]any{
			"mode":    "check",
			"targets": []map[string]any{{"assetId": hostOk.asset, "binding": candByAsset[hostOk.asset].Binding}},
		}, http.StatusOK, &postPingOnly)
		h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/salt/inspect", envID), map[string]any{
			"mode":    "check",
			"targets": []map[string]any{{"assetId": hostOk.asset, "binding": candByAsset[hostOk.asset].Binding}},
			"file":    map[string]any{"ruleVersion": ruleResp.RuleVersion},
		}, http.StatusOK, &postRuleMatch)
		h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/salt/inspect", envID), map[string]any{
			"mode":    "check",
			"targets": []map[string]any{{"assetId": hostOk.asset, "binding": candByAsset[hostOk.asset].Binding}},
			"file":    map[string]any{"path": cfg.FileDest, "sha256": "sha256:" + cfg.FileDigest},
		}, http.StatusOK, &postExplicitMatch)
		if postPingOnly.Items[0].Status != "ok" || postPingOnly.Items[0].FileStatus != "unchecked" {
			t.Fatalf("S03 ping-only unexpected: %+v", postPingOnly)
		}
		if postRuleMatch.Items[0].Status != "ok" || postRuleMatch.Items[0].FileStatus != "match" {
			t.Fatalf("S04 ruleVersion check unexpected: %+v", postRuleMatch)
		}
		if postExplicitMatch.Items[0].Status != "ok" || postExplicitMatch.Items[0].FileStatus != "match" {
			t.Fatalf("S04 explicit path+sha256 check unexpected: %+v", postExplicitMatch)
		}

		// Phase 5: Real Managed File Drift on Minion disk (S05)
		driftedBody := p609ApprovedBody + "# drifted-by-p609-real-salt-e2e\n"
		p609DockerExec(t, cfg.Container, "sh", "-c", "printf '%s' \"$1\" > \"$2\"", "sh", driftedBody, cfg.FileDest)
		_, driftedSHA, _ := p609ReadContainerFile(t, cfg.Container, cfg.FileDest)
		if driftedSHA == cfg.FileDigest {
			t.Fatal("tamper did not change Minion file SHA-256")
		}
		var driftPingOnly, driftFileCheck p609InspectReply
		h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/salt/inspect", envID), map[string]any{
			"mode":    "check",
			"targets": []map[string]any{{"assetId": hostOk.asset, "binding": candByAsset[hostOk.asset].Binding}},
		}, http.StatusOK, &driftPingOnly)
		h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/salt/inspect", envID), map[string]any{
			"mode":    "check",
			"targets": []map[string]any{{"assetId": hostOk.asset, "binding": candByAsset[hostOk.asset].Binding}},
			"file":    map[string]any{"ruleVersion": ruleResp.RuleVersion},
		}, http.StatusOK, &driftFileCheck)
		if driftPingOnly.Items[0].Status != "ok" || driftPingOnly.Items[0].FileStatus != "unchecked" {
			t.Fatalf("S05 drift ping-only unexpected: %+v", driftPingOnly)
		}
		if driftFileCheck.Items[0].Status != "ok" || driftFileCheck.Items[0].FileStatus != "mismatch" {
			t.Fatalf("S05 drift file check did not report mismatch: %+v", driftFileCheck)
		}

		// Phase 6: Real Backup (file.copy) + Recovery Re-Delivery (S11)
		recoverIn := sendIn
		recoverIn.Name = "p609-backup-and-recovery"
		recoverIn.Parameters.Replace = &withBackup
		recCode, recOut := p609LegacyJSON(t, h, http.MethodPost, httpx.LegacyPrefix+"/foundation/api/basicom/sendfile/start", recoverIn)
		if recCode != http.StatusOK || recOut["code"] != "200" {
			t.Fatalf("recovery basicom/sendfile/start HTTP %d: %+v", recCode, recOut)
		}
		recoveryJobID := recOut["data"].(string)
		if st := p609WaitForJob(t, h, recoveryJobID, h.EnvServer().OpsService().ProcessFoundationSalt, h.EnvServer().NodeService().ProcessSaltFiles); st != "success" {
			t.Fatalf("recovery job %s ended in status=%q", recoveryJobID, st)
		}
		recoverySaltJob, recoveryJID, recoveryProof, recoveryState, backupPath := receipt(recoveryJobID)
		if recoveryJobID == deliveryJobID || recoverySaltJob == deliverySaltJob || recoveryJID == deliveryJID || backupPath == "" {
			t.Fatal("expected a distinct recovery job, JID and backup")
		}
		var backupDBState, backupDBDigest string
		if err := envDB.QueryRowContext(t.Context(), `SELECT state, source_sha256 FROM node_salt_file_backups WHERE asset_id=$1 AND version_path=$2`,
			hostOk.asset, backupPath).Scan(&backupDBState, &backupDBDigest); err != nil {
			t.Fatalf("query node_salt_file_backups: %v", err)
		}
		if backupDBState != "succeeded" || backupDBDigest != driftedSHA {
			t.Fatalf("backup DB receipt mismatch: state=%q sha=%q want %q", backupDBState, backupDBDigest, driftedSHA)
		}
		// Verify backup file & restored target file directly on real Salt 3008.6 Minion filesystem.
		backupBytes, backupDiskSHA, _ := p609ReadContainerFile(t, cfg.Container, backupPath)
		if string(backupBytes) != driftedBody || backupDiskSHA != driftedSHA {
			t.Fatalf("backup file on Minion disk did not preserve drifted bytes: sha=%s want=%s", backupDiskSHA, driftedSHA)
		}
		restoredBytes, restoredSHA, restoredMode := p609ReadContainerFile(t, cfg.Container, cfg.FileDest)
		if string(restoredBytes) != p609ApprovedBody || restoredSHA != cfg.FileDigest || restoredMode != "640" {
			t.Fatalf("restored Minion file mismatch: sha=%s mode=%s", restoredSHA, restoredMode)
		}
		// Confirm GET minionFiles recentBackups records the backup version.
		mfCode, mfOut := p609LegacyJSON(t, h, http.MethodGet, salt.SaltMinionFilesPath+"?assetId="+hostOk.asset, nil)
		if mfCode != http.StatusOK || mfOut["code"] != "200" {
			t.Fatalf("GET minionFiles HTTP %d: %+v", mfCode, mfOut)
		}
		recentBackups := mfOut["data"].(map[string]any)["recentBackups"].([]any)
		foundBackupInAPI := false
		for _, entry := range recentBackups {
			if m, ok := entry.(map[string]any); ok && m["versionPath"] == backupPath && m["state"] == "succeeded" {
				foundBackupInAPI = true
			}
		}
		if !foundBackupInAPI {
			t.Fatalf("backupPath %q not found as succeeded in recentBackups: %+v", backupPath, recentBackups)
		}

		// Phase 7: Single-Host Recheck after recovery (fileStatus transitions mismatch -> match)
		var recheckAfterRecovery p609InspectReply
		h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/salt/inspect", envID), map[string]any{
			"mode":    "check",
			"targets": []map[string]any{{"assetId": hostOk.asset, "binding": candByAsset[hostOk.asset].Binding}},
			"file":    map[string]any{"ruleVersion": ruleResp.RuleVersion},
		}, http.StatusOK, &recheckAfterRecovery)
		if len(recheckAfterRecovery.Items) != 1 || recheckAfterRecovery.Items[0].Status != "ok" || recheckAfterRecovery.Items[0].FileStatus != "match" {
			t.Fatalf("single-host recheck after recovery did not return match: %+v", recheckAfterRecovery)
		}

		// Phase 8: Real Salt Ops Workloads (runscript/start with a pre-approved fixture script + pushfile/start + downLoadMasterFile)
		envAppID := h.EnvServer().LegacyAppID()
		approvedScript := "echo ENV=$APP_ENV\n"
		if _, err := envDB.ExecContext(t.Context(), `INSERT INTO ops_scripts(id,appid,script_name,type,content,sha256,script_status,created_by,created_date,last_updated_by,last_updated_date,approved_by,approved_at)
 VALUES('p609-scr-1',$1,'p609-check','shell',$2,$3,'approved','initial-admin',now(),'initial-admin',now(),'initial-admin',now())`,
			envAppID, approvedScript, release.ReleaseHash([]byte(approvedScript))); err != nil {
			t.Fatalf("seed approved script: %v", err)
		}
		rsCode, rsOut := p609LegacyJSON(t, h, http.MethodPost, httpx.LegacyPrefix+"/foundation/api/basicom/runscript/start", map[string]any{
			"jobName": "p609-real-salt-script", "taskExeType": "script", "jobType": 0, "timeout": 120,
			"serverList": []map[string]any{{"hostName": hostOk.name, "ip1": hostOk.ip}},
			"jobParameters": map[string]any{
				"scriptType": "shell", "script": approvedScript,
				"parameter": []map[string]any{{"key": "APP_ENV", "value": "p609-isolated"}},
			},
		})
		if rsCode != http.StatusOK || rsOut["code"] != "200" {
			t.Fatalf("runscript/start HTTP %d: %+v", rsCode, rsOut)
		}
		scriptJobID := rsOut["data"].(string)
		if st := p609WaitForJob(t, h, scriptJobID, h.EnvServer().OpsService().ProcessFoundationSaltOp); st != "success" {
			t.Fatalf("runscript job %s status=%q", scriptJobID, st)
		}
		var scriptLog string
		if err := envDB.QueryRowContext(t.Context(), `SELECT l.executed_result FROM ops_tasks tk
 JOIN ops_task_logs l ON l.task_oid=tk.id AND l.status='success'
 WHERE tk.job_oid=$1`, scriptJobID).Scan(&scriptLog); err != nil || !strings.Contains(scriptLog, "ENV=p609-isolated") {
			t.Fatalf("runscript log missing ENV=p609-isolated: log=%q err=%v", scriptLog, err)
		}

		pfCode, pfOut := p609LegacyJSON(t, h, http.MethodPost, httpx.LegacyPrefix+"/foundation/api/basicom/pushfile/start", map[string]any{
			"jobName": "p609-real-salt-push", "taskExeType": "push", "jobType": 0, "timeout": 120,
			"serverList":    []map[string]any{{"hostName": hostOk.name, "ip1": hostOk.ip}},
			"jobParameters": map[string]any{"fileUrl": cfg.FileDest},
		})
		if pfCode != http.StatusOK || pfOut["code"] != "200" {
			t.Fatalf("pushfile/start HTTP %d: %+v", pfCode, pfOut)
		}
		pushJobID := pfOut["data"].(string)
		if st := p609WaitForJob(t, h, pushJobID, h.EnvServer().OpsService().ProcessFoundationSaltOp); st != "success" {
			t.Fatalf("pushfile job %s status=%q", pushJobID, st)
		}
		dlResp := h.DoRaw(http.MethodGet, httpx.LegacyPrefix+"/opsSalt/api/salt/downLoadMasterFile?hostName="+hostOk.name+"&targetFile="+cfg.FileDest, nil, map[string]string{
			"X-HiOPS-Environment": envID,
		})
		dlBytes, _ := io.ReadAll(dlResp.Body)
		_ = dlResp.Body.Close()
		if dlResp.StatusCode != http.StatusOK || string(dlBytes) != p609ApprovedBody {
			t.Fatalf("downLoadMasterFile mismatch HTTP %d len=%d", dlResp.StatusCode, len(dlBytes))
		}

		evidence["closedLoop"] = map[string]any{
			"envId":         envID,
			"masterId":      masterID,
			"masterRunning": masterRunning,
			"hosts": map[string]any{
				"saltOk": map[string]any{
					"assetId": hostOk.asset, "hostName": hostOk.name, "hostIp": hostOk.ip,
					"minionId": hostOk.minion, "bindingVersion": hostOk.bindingVersion,
					"inspectStatus": gotMulti[hostOk.asset].Status,
				},
				"saltDown": map[string]any{
					"assetId": hostDown.asset, "hostName": hostDown.name, "hostIp": hostDown.ip,
					"minionId": hostDown.minion, "bindingVersion": hostDown.bindingVersion,
					"inspectStatus": gotMulti[hostDown.asset].Status,
				},
				"saltRejected": map[string]any{
					"assetId": hostRej.asset, "hostName": hostRej.name, "hostIp": hostRej.ip,
					"minionId": hostRej.minion, "bindingVersion": hostRej.bindingVersion,
					"inspectStatus": gotMulti[hostRej.asset].Status,
				},
				"saltUnregistered": map[string]any{
					"assetId": hostUnreg.asset, "hostName": hostUnreg.name, "hostIp": hostUnreg.ip,
					"minionId": hostUnreg.minion, "bindingVersion": hostUnreg.bindingVersion,
					"inspectStatus": gotMulti[hostUnreg.asset].Status,
				},
				"goAgent": map[string]any{
					"assetId": agentAsset, "hostName": agent.Name, "hostIp": agent.Address,
					"nodeId":            agent.NodeID,
					"soloInspectStatus": agentSoloCheck.Items[0].Status,
					"mixedBatchStatus":  gotMulti[agentAsset].Status,
				},
			},
			"managedFileRule": map[string]any{
				"assetId":        hostOk.asset,
				"source":         cfg.FileSource,
				"destination":    cfg.FileDest,
				"approvedSha256": cfg.FileDigest,
				"ruleVersion":    ruleResp.RuleVersion,
				"bindingVersion": ruleResp.BindingVersion,
				"masterRevision": ruleResp.MasterRevision,
			},
			"agentScopeSeparation": map[string]any{
				"candidatesAll":               allCand.Total,
				"candidatesSalt":              saltCand.Total,
				"candidatesAgent":             agentCand.Total,
				"agentFileCheckHTTP":          agentFileResp.StatusCode,
				"mixedBatchFileCheckHTTP":     mixedFileResp.StatusCode,
				"saltOnAgentManagedFilesHTTP": saltNodeMFResp.StatusCode,
			},
			"lifecycle": map[string]any{
				"packageId": pkgID,
				"preDelivery": map[string]any{
					"status":     preDeliveryCheck.Items[0].Status,
					"fileStatus": preDeliveryCheck.Items[0].FileStatus,
				},
				"initialDelivery": map[string]any{
					"opsJobId":    deliveryJobID,
					"saltFileJob": deliverySaltJob,
					"jid":         deliveryJID,
					"proof":       deliveryProof,
					"state":       deliveryState,
					"diskSha256":  diskSHA,
					"diskMode":    diskMode,
				},
				"postDelivery": map[string]any{
					"pingOnlyStatus":      postPingOnly.Items[0].Status,
					"pingOnlyFileStatus":  postPingOnly.Items[0].FileStatus,
					"ruleCheckStatus":     postRuleMatch.Items[0].Status,
					"ruleCheckFileStatus": postRuleMatch.Items[0].FileStatus,
					"explicitFileStatus":  postExplicitMatch.Items[0].FileStatus,
				},
				"realDrift": map[string]any{
					"driftedSha256":       driftedSHA,
					"pingOnlyStatus":      driftPingOnly.Items[0].Status,
					"pingOnlyFileStatus":  driftPingOnly.Items[0].FileStatus,
					"fileCheckStatus":     driftFileCheck.Items[0].Status,
					"fileCheckFileStatus": driftFileCheck.Items[0].FileStatus,
				},
				"backupAndRecovery": map[string]any{
					"opsJobId":           recoveryJobID,
					"saltFileJob":        recoverySaltJob,
					"jid":                recoveryJID,
					"proof":              recoveryProof,
					"state":              recoveryState,
					"backupPath":         backupPath,
					"backupDbState":      backupDBState,
					"backupDbSha256":     backupDBDigest,
					"backupDiskSha256":   backupDiskSHA,
					"backupVisibleInAPI": foundBackupInAPI,
					"restoredDiskSha256": restoredSHA,
					"restoredDiskMode":   restoredMode,
				},
				"singleHostRecheck": map[string]any{
					"status":     recheckAfterRecovery.Items[0].Status,
					"fileStatus": recheckAfterRecovery.Items[0].FileStatus,
				},
				"opsWorkloads": map[string]any{
					"runscriptJobId":          scriptJobID,
					"pushfileJobId":           pushJobID,
					"downloadMasterFileMatch": true,
				},
			},
		}
		t.Logf("P6-09 full closed loop PASSED: env=%s master=%d deliverJID=%s recoverJID=%s backup=%s drift=%s->%s",
			envID, masterID, deliveryJID, recoveryJID, backupPath,
			driftFileCheck.Items[0].FileStatus, recheckAfterRecovery.Items[0].FileStatus)
	})

	t.Run("ConsoleManagedFile", func(t *testing.T) {
		evidence["consoleManagedFile"] = p609ConsoleDelivery(t, cfg)
	})

	if t.Failed() {
		return
	}
	if outPath := strings.TrimSpace(os.Getenv("HIOPS_P609_EVIDENCE_OUT")); outPath != "" {
		raw, err := json.MarshalIndent(evidence, "", "  ")
		if err != nil {
			t.Fatalf("marshal evidence: %v", err)
		}
		if err := os.WriteFile(outPath, append(raw, '\n'), 0o600); err != nil {
			t.Fatalf("write evidence %s: %v", outPath, err)
		}
	}
}
