package saltapi_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"hiops/internal/testkit/sampleproduct"
)

func createSaltAsset(t *testing.T, h *sampleproduct.ClusterHarness, name, ip string) string {
	t.Helper()
	var row struct {
		ID string `json:"id"`
	}
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/hosts", map[string]any{"hostName": name, "address": ip}, http.StatusCreated, &row)
	if row.ID == "" {
		t.Fatal("missing host id")
	}
	return row.ID
}

func TestSaltV1AndGatewayV1P510P511Postgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 1)
	h.AllowLocalOutbound()
	envID := h.EnvID

	// 1. Salt Master registration: cloud metadata blocked by outbound guard!
	badResp := h.DoRaw(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/salt/masters", envID), map[string]any{
		"endpoint": "http://169.254.169.254",
		"address":  "169.254.169.254",
		"username": "saltapi",
		"password": "SaltPassword!2026",
	}, nil)
	_ = badResp.Body.Close()
	if badResp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("expected metadata Salt master blocked (422), got %d", badResp.StatusCode)
	}

	// Register valid allowlisted Salt Master -> password encrypted & writeOnly!
	const saltPass = "SaltMasterSecret!998"
	createResp := h.DoRaw(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/salt/masters", envID), map[string]any{
		"endpoint": "https://127.0.0.1:8000",
		"address":  "127.0.0.1",
		"username": "saltadmin",
		"password": saltPass,
	}, nil)
	rawMaster, _ := io.ReadAll(createResp.Body)
	_ = createResp.Body.Close()
	if createResp.StatusCode != http.StatusCreated || strings.Contains(string(rawMaster), saltPass) {
		t.Fatalf("create Salt master failed or leaked password (%d): %s", createResp.StatusCode, rawMaster)
	}
	var master struct {
		ID int64 `json:"id"`
	}
	_ = json.Unmarshal(rawMaster, &master)

	// 2. Minion binding CRUD on a separate asset from the Go Agent.
	asset := createSaltAsset(t, h, "salt-v1-host", "192.0.2.111")
	h.API(http.MethodPut, fmt.Sprintf("/api/v1/environments/%s/salt/bindings", envID), map[string]any{
		"assetId":  asset,
		"hostName": "salt-v1-host",
		"hostIp":   "192.0.2.111",
		"masterId": master.ID,
		"minionId": "minion-sample-1",
	}, http.StatusOK, nil)
	h.API(http.MethodGet, fmt.Sprintf("/api/v1/environments/%s/salt/bindings", envID), nil, http.StatusOK, nil)

	// 3. Managed files rule: path outside /opt/hiops/files/ MUST be rejected (422)!
	sum := sha256.Sum256([]byte("app.conf=ok\n"))
	digest := hex.EncodeToString(sum[:])
	badFile := h.DoRaw(http.MethodPut, fmt.Sprintf("/api/v1/environments/%s/salt/managed-files", envID), map[string]any{
		"assetId":     asset,
		"source":      "/etc/shadow",
		"destination": "/etc/shadow",
		"sha256":      digest,
	}, nil)
	_ = badFile.Body.Close()
	if badFile.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("expected non-/opt/hiops/files path rejected (422), got %d", badFile.StatusCode)
	}
	var fileRule struct {
		RuleVersion string `json:"ruleVersion"`
	}
	h.API(http.MethodPut, fmt.Sprintf("/api/v1/environments/%s/salt/managed-files", envID), map[string]any{
		"assetId":     asset,
		"source":      "salt://file/app.conf",
		"destination": "/opt/hiops/files/dst/app.conf",
		"sha256":      digest,
	}, http.StatusOK, &fileRule)
	if fileRule.RuleVersion == "" {
		t.Fatal("expected ruleVersion returned")
	}

	// 4. Read-only node & Salt inspection reports real online Go Agent + Salt master/bindings/managed files!
	var inspect struct {
		TotalNodes   int `json:"totalNodes"`
		OnlineNodes  int `json:"onlineNodes"`
		SaltMasters  int `json:"saltMasters"`
		SaltBindings int `json:"saltBindings"`
		ManagedFiles int `json:"managedFiles"`
	}
	h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/salt/inspect", envID), map[string]any{}, http.StatusOK, &inspect)
	if inspect.TotalNodes != 1 || inspect.OnlineNodes != 1 || inspect.SaltMasters != 1 || inspect.SaltBindings != 1 || inspect.ManagedFiles != 1 {
		t.Fatalf("unexpected inspection summary: %+v", inspect)
	}

	// 5. P5-11 Gateway / API management canonical endpoints smoke-check (rules, routers, upstreams, calls).
	for _, ep := range []string{
		fmt.Sprintf("/api/v1/environments/%s/gateway/rules", envID),
		fmt.Sprintf("/api/v1/environments/%s/gateway/routers", envID),
		fmt.Sprintf("/api/v1/environments/%s/gateway/upstreams", envID),
		fmt.Sprintf("/api/v1/environments/%s/gateway/calls", envID),
	} {
		h.API(http.MethodGet, ep, nil, http.StatusOK, nil)
	}
}
