package app_test

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"hiops/internal/deploy/api/sqlfiles"
	"hiops/internal/deploy/contract"
	"hiops/internal/execution"
	"hiops/internal/testkit/sampleproduct"
)

// The standard cluster fixture mounts a kit directory. Leave the environment's
// native store enabled here so the upload, import and SQL picker share real rows.
func TestSystemDeliveryImportAndDispatchPostgres(t *testing.T) {
	s, handler := projectionServer(t, Options{})
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	admin := loginProjectionUser(t, handler, "admin")
	env := createProjectionEnvironment(t, handler, admin, "交付文件验收")
	h := &sampleproduct.ClusterHarness{T: t, DB: s.DB, Server: s, HTTP: server, AdminCookie: admin,
		EnvID: env, AgentBinary: sampleproduct.BuildAgentBinary(t)}
	h.API("POST", "/api/v1/session/environment", map[string]string{"environmentId": env}, 200, nil)
	appID := h.EnvServer().LegacyAppID()
	library := "/api/v1/system/environments/" + env + "/delivery-files/content?key="
	business := "/api/v1/environments/" + env
	file := func(key, raw, match string) ([]byte, string) {
		t.Helper()
		path := library + url.QueryEscape(key)
		req, err := http.NewRequestWithContext(t.Context(), "PUT", server.URL+path, bytes.NewBufferString(raw))
		if err != nil {
			t.Fatal(err)
		}
		req.AddCookie(admin)
		req.Header.Set("Content-Type", "application/octet-stream")
		if match == "" {
			req.Header.Set("If-None-Match", "*")
		} else {
			req.Header.Set("If-Match", match)
		}
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 204 {
			t.Fatalf("upload status %d", resp.StatusCode)
		}
		read := h.DoRaw("GET", path, nil, nil)
		defer read.Body.Close()
		data, err := io.ReadAll(read.Body)
		sum := fmt.Sprintf("%x", sha256.Sum256([]byte(raw)))
		if err != nil || read.StatusCode != 200 || string(data) != raw || read.Header.Get("ETag") != `"`+sum+`"` {
			t.Fatalf("file %s did not round trip", key)
		}
		return data, sum
	}
	key := appID + "/sample.json"
	file(key, `{"amId":"p615-check","amName":"隔离模板","amType":"app","amVersion":"1","steps":[{"stepType":"startStep","stepName":"开始"}]}`, "")
	var imported struct{ Code string }
	h.API("POST", contract.FilePrefix+"/upLoadAppModel/json", map[string]string{"bucket": "delivery", "jsonPath": key}, 200, &imported)
	var count int
	if imported.Code != "200" {
		t.Fatalf("import code %s", imported.Code)
	}
	if err := h.EnvDB().QueryRowContext(t.Context(), `SELECT count(*) FROM deploy_templates WHERE payload->>'amName'='隔离模板' AND payload->>'appId'=$1`, appID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("imported templates %d, error %v", count, err)
	}
	const sqlKey = "sample/review.sql"
	selectSQL := func(sum string) string {
		t.Helper()
		var page sqlfiles.SQLFileCandidates
		h.API("GET", business+"/deploy/sql-files/candidates", nil, 200, &page)
		if len(page.Items) != 1 || page.Items[0].Path != sqlKey || page.Items[0].SHA256 != sum {
			t.Fatal("SQL selector returned stale or unrelated data")
		}
		return page.Items[0].SQLFile
	}
	_, first := file(sqlKey, "-- 第一版\n", "")
	ref := selectSQL(first)
	data, latest := file(sqlKey, "-- 第二版，分发后只校验文件\n", `"`+first+`"`)
	if first == latest || selectSQL(latest) != ref || ref != "s3://delivery/"+sqlKey {
		t.Fatal("logical reference or replacement digest mismatch")
	}

	// Send the verified download through the existing text dispatch API. No SQL
	// runs, and the real test agent maps its exchange prefix into t.TempDir().
	h.StartRealAgents(1)
	var run execution.Run
	h.API("POST", business+"/ops/file-dispatch", map[string]any{
		"hosts": h.AgentNames(), "path": "/opt/hiops/files/review.sql", "content": string(data), "mode": 0600,
	}, 202, &run)
	service := s.ExecutionService()
	deadline := time.Now().Add(25 * time.Second)
	for time.Now().Before(deadline) {
		_, _ = service.AdvanceRun(t.Context(), run.ID)
		result, err := service.GetRun(t.Context(), env, run.ID)
		if err != nil {
			t.Fatal(err)
		}
		if execution.IsTerminalStatus(result.Status) {
			if result.Status != execution.StatusSucceeded {
				t.Fatalf("file dispatch status %s", result.Status)
			}
			agent := h.Agents[0]
			got, err := os.ReadFile(filepath.Join(agent.ExchangeDir, appID, agent.Environment, "review.sql"))
			if err != nil || !bytes.Equal(got, data) {
				t.Fatal("agent did not receive the selected bytes")
			}
			return
		}
		time.Sleep(150 * time.Millisecond)
	}
	t.Fatal("file dispatch did not finish")
}
