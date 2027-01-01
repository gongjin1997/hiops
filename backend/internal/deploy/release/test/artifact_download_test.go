package release_test

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"testing"

	"hiops/internal/agentproto"
	"hiops/internal/httpx"
	"hiops/internal/testkit"
	"hiops/internal/testkit/sampleproduct"
)

// A node downloads the file of its running task, wherever the platform keeps it. A file that is
// gone or changed is refused, and neither the reply nor the log names the path.
func TestNodeDownloadsItsArtifactPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base := "/api/v1/environments/" + h.EnvID
	var node struct{ ID, Token string }
	h.API("POST", base+"/nodes", map[string]any{"name": "node", "address": "192.0.2.10"}, 201, &node)
	var cfg struct{ VersionID string }
	h.API("POST", base+"/config-center/files", map[string]any{"name": "settings", "uploadId": h.UploadConfig("PORT=8080\n")}, 201, &cfg)

	agent := func(method, path, token, lease string, report ...string) (int, string, http.Header) {
		t.Helper()
		req, err := http.NewRequest(method, h.HTTP.URL+"/agent/v1"+path, strings.NewReader(strings.Join(report, "")))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("X-Node-ID", node.ID)
		req.Header.Set("X-Lease-Token", lease)
		if len(report) > 0 {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := h.HTTP.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, string(body), resp.Header
	}
	start := func(id string) agentproto.ReleaseWork {
		t.Helper()
		testkit.SeedArtifact(t, h.DB, testkit.Artifact{ID: id, Env: h.EnvID, Content: []byte("payload of " + id)})
		h.API("POST", base+"/releases", map[string]any{"name": id, "application": "svc-" + id, "artifactId": id, "configVersionId": cfg.VersionID, "nodeIds": []string{node.ID}}, 201, nil)
		var claimed agentproto.ClaimReply
		status, body, _ := agent("POST", "/claim", node.Token, "")
		if status != 200 || json.Unmarshal([]byte(body), &claimed) != nil || claimed.Work == nil {
			t.Fatalf("claim %s: HTTP %d %s", id, status, body)
		}
		return *claimed.Work
	}
	small := start("small")
	path := "/tasks/" + small.TaskID + "/artifact"
	configPath := "/tasks/" + small.TaskID + agentproto.TaskConfig
	if status, body, header := agent("GET", configPath, node.Token, small.LeaseToken); status != 200 || body != "PORT=8080\n" || small.ConfigSize != int64(len(body)) || header.Get("Cache-Control") != "no-store" {
		t.Fatal("config file or claim metadata changed", status)
	}
	if status, _, _ := agent("GET", configPath, node.Token, strings.Repeat("b", 64)); status != 409 {
		t.Fatal("config sent to wrong lease", status)
	}
	if status, body, header := agent("GET", path, node.Token, small.LeaseToken); status != 200 || body != "payload of small" || header.Get("Cache-Control") != "no-store" {
		t.Fatalf("file in the database: HTTP %d %q", status, body)
	}
	if status, body, _ := agent("GET", path, node.Token, "short"); status != 409 || !strings.Contains(body, "租约无效") {
		t.Fatalf("invalid lease: HTTP %d %s", status, body)
	}
	if status, body, _ := agent("GET", path, "wrong", small.LeaseToken); status != 401 || !strings.Contains(body, "节点身份无效") {
		t.Fatalf("invalid node: HTTP %d %s", status, body)
	}
	// A pinned release cannot be changed even when the new bytes fit the old size.
	if _, err := h.DB.Exec(`UPDATE software_artifacts SET file_id='another' WHERE id='small'`); err == nil {
		t.Fatal("changed pinned artifact")
	}
	if status, body, _ := agent("GET", path, node.Token, small.LeaseToken); status != 200 || body != "payload of small" {
		t.Fatal("pinned content changed", status)
	}
	if status, body, _ := agent("POST", "/tasks/"+small.TaskID+"/report", node.Token, "", `{"leaseToken":"`+small.LeaseToken+`","status":"failed","message":"stop"}`); status != 200 {
		t.Fatalf("report: HTTP %d %s", status, body)
	}

	if status, _, _ := agent("GET", configPath, node.Token, small.LeaseToken); status != 409 {
		t.Fatal("config sent after task ended", status)
	}
	large := start("large")
	path = "/tasks/" + large.TaskID + "/artifact"
	if status, body, _ := agent("GET", path, node.Token, large.LeaseToken); status != 200 || body != "payload of large" {
		t.Fatalf("second manifest: HTTP %d %q", status, body)
	}
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	for _, damage := range []string{`UPDATE artifact_blocks SET body=decode(repeat('00',size_bytes),'hex') WHERE sha256=(SELECT sha256 FROM artifact_parts WHERE file_id=(SELECT file_id FROM software_artifacts WHERE id='large'))`, `DELETE FROM artifact_parts WHERE file_id=(SELECT file_id FROM software_artifacts WHERE id='large')`} {
		if _, err := h.DB.Exec(damage); err != nil {
			t.Fatal(err)
		}
		status, body, header := agent("GET", path, node.Token, large.LeaseToken)
		if status != 409 || !strings.Contains(body, "ARTIFACT_INTEGRITY") || strings.Contains(body+logged.String(), "artifact_blocks") ||
			!strings.Contains(logged.String(), "id="+header.Get(httpx.RequestIDHeader)) {
			t.Fatalf("file %s: HTTP %d %s, log %s", damage, status, body, logged.String())
		}
	}
}
