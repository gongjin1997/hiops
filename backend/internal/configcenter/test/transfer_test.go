package configcenter_test

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hiops/internal/artifact"
	"hiops/internal/configcenter"
	"hiops/internal/store"
	"hiops/internal/testkit"
	"hiops/internal/testkit/sampleproduct"
)

func TestConfigTransferPostgres(t *testing.T) {
	checkConfigTransfer(t, false)
}

func TestConfigTransferMinIOAgentPostgres(t *testing.T) {
	if os.Getenv("HIOPS_TEST_MINIO_ENDPOINT") == "" {
		t.Skip("requires versioned MinIO test bucket")
	}
	checkConfigTransfer(t, true)
}

func checkConfigTransfer(t *testing.T, remote bool) {
	t.Helper()
	h := sampleproduct.NewClusterHarness(t, 0)
	if remote {
		h.UseArtifactMinIO()
	}
	prefix := "/api/v1/environments/" + h.EnvID
	route := prefix + "/config-center/files"
	const app = "orders"
	if _, err := h.DB.Exec(`INSERT INTO env_apps(environment_id,slug,name) VALUES($1,$2,'Orders')`, h.EnvID, app); err != nil {
		t.Fatal(err)
	}
	// Split a UTF-8 character in the JSON writer and at both encrypted block boundaries.
	const block = artifact.BlockBytes
	first := strings.Repeat("a", (64<<10)-1) + "订单"
	settings := first + strings.Repeat("b", block-1-len(first)) + "新" + strings.Repeat("c", block-4) + "版本\n# \"\\ <&>\t\r\n"
	type fields = map[string]any
	var v1, v2, v3 configcenter.ConfigFileRevision
	h.API("POST", route, fields{"name": "orders.conf", "application": app, "uploadId": h.UploadConfig(settings)}, 201, &v1)
	if v1.SizeBytes != int64(len(settings)) || v1.SHA256 != store.SHA256Hex([]byte(settings)) || v1.Version != 1 {
		t.Fatal("revision metadata mismatch")
	}
	var empty configcenter.ConfigFileRevision
	h.API("POST", route, fields{"name": "z.conf", "application": app, "uploadId": h.UploadConfig("")}, 201, &empty)
	path := route + "/" + v1.ID
	h.API("PUT", path, fields{"expectedVersion": 1, "restoreVersionId": empty.VersionID}, 422, nil)
	h.API("PUT", path, fields{"expectedVersion": 1, "uploadId": h.UploadConfig("changed")}, 200, &v2)
	h.API("PUT", path, fields{"expectedVersion": 2, "restoreVersionId": v1.VersionID}, 200, &v3)
	if v3.Version != 3 || v3.VersionID == v1.VersionID || v3.SHA256 != v1.SHA256 {
		t.Fatal("incorrect restore")
	}
	for _, tc := range []struct {
		revision configcenter.ConfigFileRevision
		want     string
	}{{v1, settings}, {v2, "changed"}, {empty, ""}} {
		resp := h.DoRaw("GET", route+"/"+tc.revision.ID+"/content?versionId="+tc.revision.VersionID, nil, nil)
		data, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || resp.StatusCode != 200 || string(data) != tc.want || resp.ContentLength != tc.revision.SizeBytes || resp.Header.Get("Cache-Control") != "no-store" {
			t.Fatal("revision changed", err, resp.StatusCode, resp.ContentLength)
		}
	}
	resp := h.DoRaw("GET", path+"/content?versionId="+v3.VersionID, nil, map[string]string{"Range": "bytes=4194302-4194307"})
	raw, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil || resp.StatusCode != 206 || string(raw) != settings[block-2:block+4] {
		t.Fatal("bad range", err, resp.StatusCode)
	}
	resp = h.DoRaw("GET", route+"/fetch?group="+app, nil, nil)
	var response struct {
		Environment, Group string
		Items              []struct {
			Name, Content string
			Version       int
		}
	}
	err = json.NewDecoder(resp.Body).Decode(&response)
	resp.Body.Close()
	if err != nil || resp.StatusCode != 200 || resp.Header.Get("Cache-Control") != "no-store" || response.Environment != h.EnvID || response.Group != app || len(response.Items) != 2 || response.Items[0].Version != 3 || response.Items[0].Content != settings || response.Items[1].Name != "z.conf" || response.Items[1].Content != "" {
		t.Fatal("group stream mismatch", err, resp.StatusCode)
	}
	if !remote {
		return
	}
	var remoteFiles int
	if err := h.DB.QueryRow(`SELECT count(DISTINCT f.id) FROM artifact_files f JOIN config_file_revisions r ON r.artifact_id=f.id AND r.environment_id=f.scope WHERE r.file_id=$1 AND f.store_id IS NOT NULL AND f.wrapped_key IS NOT NULL`, v1.ID).Scan(&remoteFiles); err != nil || remoteFiles != 2 {
		t.Fatal("expected two encrypted files for three revisions", remoteFiles, err)
	}
	h.StartRealAgents(1)
	var pkg struct{ ID string }
	upload := testkit.UploadFile(t, prefix+"/artifacts/uploads", []byte("orders"), h.DoRaw)
	h.API("POST", prefix+"/artifacts/register", fields{"name": "orders", "version": "1.0", "filename": "orders.jar", "uploadId": upload}, 201, &pkg)
	for _, tc := range []struct{ name, id, want string }{{"original", v1.VersionID, settings}, {"empty", empty.VersionID, ""}, {"restored", v3.VersionID, settings}} {
		h.ReleaseArtifact(tc.name, app, pkg.ID, tc.id, h.Agents[0].NodeID)
		data, err := os.ReadFile(filepath.Join(h.Agents[0].RootDir, app, "current", "config"))
		if err != nil || string(data) != tc.want {
			t.Fatal("real node configuration mismatch", tc.name, len(data), err)
		}
	}
	t.Logf("private configuration bytes=%d revisions=3 MinIO files=%d agent installs=3", len(settings), remoteFiles)
}
