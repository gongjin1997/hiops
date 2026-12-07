package legacyappmodel

import (
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestHistoricalDNSImportKeepsOnlyAcceptedIdentity(t *testing.T) {
	for _, tc := range []struct{ name, kind, state, body, want string }{
		{"accepted", historicalDNSTaskType, "running", `{"deployId":"accepted","password":"discard"}`, "accepted"},
		{"stopped", historicalDNSTaskType, "stop", `{"deployId":"accepted"}`, ""},
		{"other task", "createCloudELB", "running", `{"deployId":"accepted"}`, ""},
		{"ambiguous", historicalDNSTaskType, "running", `{"deployId":"first","deployId":"second"}`, ""},
		{"invalid id", historicalDNSTaskType, "running", `{"deployId":"remote/id"}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			key := esImportKey{taskFamily, "fixture-step"}
			doc, err := projectESImportDocument(key, document{"status": tc.state, "taskType": tc.kind, "execBody": tc.body})
			if err != nil || doc.string("execBody") != "{}" || doc.string(historicalDNSDeployID) != tc.want {
				t.Fatal("unexpected archived DNS projection", err)
			}
		})
	}
}

func TestHistoricalDNSConcurrentReceiptsWriteOneLog(t *testing.T) {
	db := modelDB(t)
	db.SetMaxOpenConns(1)
	const archive = `{"_index":"dp_appmodel_job_t","_id":"job","_source":{"jobId":"job","appId":"original-app","status":"running"}}
{"_index":"dp_appmodel_task_t","_id":"step","_source":{"taskId":"step","jobId":"job","appId":"original-app","status":"running","taskType":"createCloudDns","createBy":"original-actor","execBody":"{\"deployId\":\"accepted\"}"}}`
	scope := AppDeployESImportScope{App: "local-app", SourceApps: []string{"original-app"}}
	if _, err := ImportAppDeployES(t.Context(), db, scope, strings.NewReader(archive)); err != nil {
		t.Fatal(err)
	}
	arrivals := make(chan bool, 2)
	release := make(chan struct{})
	remote := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		arrivals <- err == nil && r.Method == http.MethodPost && string(body) == "{}" &&
			r.Header.Get("id") == "accepted" && r.Header.Get("appid") == "original-app" && r.Header.Get("userid") == "original-actor"
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		_, _ = io.WriteString(w, `{"metadata":{"status":"success","id":"accepted"},"num":{"totalNum":"1","successNum":"1"},"success":{"record":{}}}`)
	}))
	t.Cleanup(remote.Close)
	t.Cleanup(func() { close(release) })
	raw, err := json.Marshal(map[string]historicalRuntimeConnection{
		"environment": {Endpoint: remote.URL, SourceApp: "original-app", DetailKey: "read-key"},
	})
	if err != nil {
		t.Fatal(err)
	}
	readers, err := DecodeHistoricalDNSReaders(string(raw))
	if err != nil {
		t.Fatal(err)
	}
	reader := readers["environment"]
	reader.client.Transport = remote.Client().Transport
	s := service{db: db, provider: (*Provider)(nil).WithHistoricalDNSReader(reader),
		ingressProject: "environment", ingressAppID: "local-app",
		authorizeHistoricalDNS: func(*http.Request, *sql.Tx) (bool, error) { return true, nil }}
	type outcome struct {
		reply
		err error
	}
	completed := make(chan outcome, 2)
	for range 2 {
		go func() {
			r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, HistoricalDNSReceiptPath, nil)
			r.Header.Set("appid", "local-app")
			r.SetPathValue("project", "environment")
			out, err := s.reconcileImportedDNS(r, document{"jobId": "job", "taskId": "step"})
			completed <- outcome{out, err}
		}()
	}
	for range 2 {
		select {
		case correct := <-arrivals:
			if !correct {
				t.Fatal("detail request changed the original accepted identity")
			}
		case <-time.After(4 * time.Second):
			t.Fatal("the second receipt read stalled behind an open transaction")
		}
	}
	// The handler can return an ordinary database read while both TLS replies wait.
	var count int
	if err := db.QueryRowContext(t.Context(), "SELECT count(*) FROM liveops_deployment_doc").Scan(&count); err != nil || count != 2 {
		t.Fatal("archive was unavailable during both detail reads", err)
	}
	for range 2 {
		release <- struct{}{}
	}
	for range 2 {
		select {
		case out := <-completed:
			if out.err != nil || out.Code != "200" || out.Data != (historicalDNSResult{Status: "success", ConfirmedResources: 1}) {
				t.Fatal("concurrent receipt did not return the persisted terminal result", out.err)
			}
		case <-time.After(4 * time.Second):
			t.Fatal("terminal DNS receipt did not commit")
		}
	}
	if err := db.QueryRowContext(t.Context(), "SELECT count(*) FROM liveops_deployment_doc WHERE family=$1", taskLogFamily).Scan(&count); err != nil || count != 1 {
		t.Fatal("terminal DNS receipt did not write exactly one log", err)
	}
}
