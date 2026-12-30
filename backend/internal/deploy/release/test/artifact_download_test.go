package release_test

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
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
	h.API("POST", base+"/config-center/files", map[string]any{"name": "settings", "content": "PORT=8080\n"}, 201, &cfg)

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
	start := func(id, dir string) agentproto.ReleaseWork {
		t.Helper()
		testkit.SeedArtifact(t, h.EnvDB(), testkit.Artifact{ID: id, Env: h.EnvID, Content: []byte("payload of " + id), Dir: dir})
		h.API("POST", base+"/releases", map[string]any{"name": id, "application": "svc-" + id, "artifactId": id, "configVersionId": cfg.VersionID, "nodeIds": []string{node.ID}}, 201, nil)
		var claimed agentproto.ClaimReply
		status, body, _ := agent("POST", "/claim", node.Token, "")
		if status != 200 || json.Unmarshal([]byte(body), &claimed) != nil || claimed.Work == nil {
			t.Fatalf("claim %s: HTTP %d %s", id, status, body)
		}
		return *claimed.Work
	}
	small := start("small", "")
	path := "/tasks/" + small.TaskID + "/artifact"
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
	if _, err := h.EnvDB().Exec(`UPDATE software_artifacts SET body=convert_to('payload of other','UTF8') WHERE id='small'`); err == nil {
		t.Fatal("changed pinned artifact")
	}
	if status, body, _ := agent("GET", path, node.Token, small.LeaseToken); status != 200 || body != "payload of small" {
		t.Fatal("pinned content changed", status)
	}
	if status, body, _ := agent("POST", "/tasks/"+small.TaskID+"/report", node.Token, "", `{"leaseToken":"`+small.LeaseToken+`","status":"failed","message":"stop"}`); status != 200 {
		t.Fatalf("report: HTTP %d %s", status, body)
	}

	dir := t.TempDir()
	large := start("large", dir)
	path = "/tasks/" + large.TaskID + "/artifact"
	if status, body, _ := agent("GET", path, node.Token, large.LeaseToken); status != 200 || body != "payload of large" {
		t.Fatalf("file on disk: HTTP %d %q", status, body)
	}
	files, err := filepath.Glob(filepath.Join(dir, "*"))
	if err != nil || len(files) != 1 {
		t.Fatal("stored file", files, err)
	}
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	for _, step := range []struct {
		state  string
		damage func() error
	}{
		{"cut short", func() error { return os.Truncate(files[0], 3) }},
		{"gone", func() error { return os.Remove(files[0]) }},
	} {
		if err := step.damage(); err != nil {
			t.Fatal(err)
		}
		status, body, header := agent("GET", path, node.Token, large.LeaseToken)
		if status != 409 || !strings.Contains(body, "制品文件无法读取或内容与发布快照不一致") || strings.Contains(body+logged.String(), dir) ||
			!strings.Contains(logged.String(), "id="+header.Get(httpx.RequestIDHeader)) {
			t.Fatalf("file %s: HTTP %d %s, log %s", step.state, status, body, logged.String())
		}
	}
}
