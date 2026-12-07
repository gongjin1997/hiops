package legacyappmodel

import (
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestHistoricalGaussImportAcceptsOnlyBoundLogEvidence(t *testing.T) {
	db := modelDB(t)
	scope := AppDeployESImportScope{App: "local-app", SourceApps: []string{"original-app"}}
	for _, tc := range []struct{ name, intake string }{
		{"missing positive entry", strings.Replace(gaussArchive, historicalGaussLogPrefix, "请求失败", 1)},
		{"ambiguous accepted identifier", strings.Replace(gaussArchive,
			`"text":"高斯请求调用成功->accepted","time":"2025-02-02 00:00:00"}`,
			`"text":"高斯请求调用成功->accepted","time":"2025-02-02 00:00:00"},{"logType":"gaussDb","text":"高斯请求调用成功->another","time":"2025-02-02 00:00:00"}`, 1)},
		{"original actor conflict", strings.Replace(gaussArchive, `"taskId":"step","taskType"`, `"taskId":"step","createBy":"different-actor","taskType"`, 1)},
		{"original parent missing", strings.Replace(gaussArchive, `"jobId":"job","taskType"`, `"jobId":"absent","taskType"`, 1)},
		{"untrusted resource document", `{"_index":"dp_resource_t","_id":"source","_source":{"stackName":"fixture"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ImportAppDeployES(t.Context(), db, scope, strings.NewReader(tc.intake)); err == nil {
				t.Fatal("unbound acceptance evidence imported")
			}
			var n int
			if err := db.QueryRowContext(t.Context(), "SELECT count(*) FROM liveops_deployment_doc").Scan(&n); err != nil || n != 0 {
				t.Fatal("a rejected archive changed the environment", err)
			}
		})
	}
	if result, err := ImportAppDeployES(t.Context(), db, scope, strings.NewReader(gaussArchive)); err != nil || result.Imported != 3 {
		t.Fatal("eligible Gauss receipt archive was rejected", result, err)
	}
	var body, tag, accepted string
	var leaked bool
	err := db.QueryRowContext(t.Context(), `SELECT
 (SELECT payload->>'execBody' FROM liveops_deployment_doc WHERE family=$1 AND id='step'),
 (SELECT payload->>'originalGaussResourceTag' FROM liveops_deployment_doc WHERE family=$1 AND id='step'),
 (SELECT payload->>'originalGaussAcceptedId' FROM liveops_deployment_doc WHERE family=$2 AND id='log'),
 EXISTS(SELECT 1 FROM liveops_deployment_doc WHERE strpos(payload::text,'discard-marker')>0)`, taskFamily, taskLogFamily).
		Scan(&body, &tag, &accepted, &leaked)
	if err != nil || body != "{}" || tag != "fixture" || accepted != "accepted" || leaked {
		t.Fatal("Gauss import retained an unsafe field or lost its accepted identity", err)
	}
}

const gaussArchive = `{"_index":"dp_appmodel_tasklog_t","_id":"log","_source":{"taskId":"step","taskType":"gaussOp","status":"running","jid":"-","execResult":[{"logType":"exec","text":"discard-marker"},{"logType":"gaussDb","text":"高斯请求调用成功->accepted","time":"2025-02-02 00:00:00"}]}}
{"_index":"dp_appmodel_task_t","_id":"step","_source":{"jobId":"job","taskType":"gaussOp","status":"running","createBy":"original-actor","execBody":"{\"resourceTag\":\"fixture\",\"dbPass\":\"discard-marker\"}"}}
{"_index":"dp_appmodel_job_t","_id":"job","_source":{"appId":"original-app","status":"running","createBy":"original-actor"}}`

func TestHistoricalGaussConcurrentReadbackUpdatesOneAcceptedLog(t *testing.T) {
	db := modelDB(t)
	db.SetMaxOpenConns(1)
	scope := AppDeployESImportScope{App: "local-app", SourceApps: []string{"original-app"}}
	if _, err := ImportAppDeployES(t.Context(), db, scope, strings.NewReader(gaussArchive)); err != nil {
		t.Fatal(err)
	}

	arrived := make(chan bool, 2)
	resume := make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	remote := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		arrived <- err == nil && r.Method == http.MethodPost && len(body) == 0 &&
			r.Header.Get("appKey") == "detail" && r.Header.Get("id") == "accepted" &&
			r.Header.Get("appid") == "gateway-app" && r.Header.Get("userid") == "original-actor"
		select {
		case <-resume:
		case <-r.Context().Done():
			return
		}
		_, _ = io.WriteString(w, `{"metadata":{"id":"accepted","name":"fixture_original-app","status":"SUCCESS"},"detail":"discard-marker"}`)
	}))
	t.Cleanup(remote.Close)
	t.Cleanup(release)
	config, err := json.Marshal(map[string]historicalGaussConnection{"environment": {
		historicalRuntimeConnection: historicalRuntimeConnection{Endpoint: remote.URL, SourceApp: "original-app", DetailKey: "detail"}, ProviderApp: "gateway-app",
	}})
	if err != nil {
		t.Fatal(err)
	}
	readers, err := DecodeHistoricalGaussReaders(string(config))
	if err != nil {
		t.Fatal(err)
	}
	reader := readers["environment"]
	reader.runtime.client.Transport = remote.Client().Transport
	s := service{db: db, provider: (*Provider)(nil).WithHistoricalGaussReader(reader), ingressProject: "environment", ingressAppID: "local-app",
		authorizeHistoricalGauss: func(*http.Request, *sql.Tx) (bool, error) { return true, nil }}
	type outcome struct {
		reply
		err error
	}
	done := make(chan outcome, 2)
	for range 2 {
		go func() {
			r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, HistoricalGaussReceiptPath, nil)
			r.SetPathValue("project", "environment")
			r.Header.Set("appid", "local-app")
			out, err := s.reconcileImportedGauss(r, document{"taskId": "step", "jobId": "job"})
			done <- outcome{out, err}
		}()
	}
	for range 2 {
		select {
		case valid := <-arrived:
			if !valid {
				t.Fatal("detail query changed its original acceptance identity")
			}
		case <-time.After(4 * time.Second):
			t.Fatal("readback held the only database connection")
		}
	}
	release()
	for range 2 {
		select {
		case result := <-done:
			data, _ := result.Data.(document)
			if result.err != nil || result.Code != "200" || data.string("status") != "success" {
				t.Fatal("parallel readback did not share the terminal outcome", result.err)
			}
		case <-time.After(4 * time.Second):
			t.Fatal("readback did not finish")
		}
	}
	var job, task, log string
	var records int
	var leaked bool
	err = db.QueryRowContext(t.Context(), `SELECT
 (SELECT payload->>'status' FROM liveops_deployment_doc WHERE (family,id)=($1,'job')),
 (SELECT payload->>'status' FROM liveops_deployment_doc WHERE (family,id)=($2,'step')),
 (SELECT payload->>'status' FROM liveops_deployment_doc WHERE (family,id)=($3,'log')),
 (SELECT jsonb_array_length(payload->'execResult') FROM liveops_deployment_doc WHERE (family,id)=($3,'log')),
 EXISTS (SELECT 1 FROM liveops_deployment_doc WHERE strpos(payload::text,'discard-marker')>0)`, modelJobFamily, taskFamily, taskLogFamily).
		Scan(&job, &task, &log, &records, &leaked)
	if err != nil || job != "running" || task != "success" || log != "success" || records != 2 || leaked {
		t.Fatal("the terminal receipt modified unrelated state or added duplicate logs", err)
	}
}
