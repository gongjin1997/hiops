package platform

import (
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"liveops/internal/legacyappmodel"
)

func TestCSBHistoricalOrderHTTPReconcile(t *testing.T) {
	const oldApp = "old-base-app"
	var rootCalls, childCalls atomic.Int32
	var rootResponse atomic.Int32
	provider := func(app string, calls *atomic.Int32, response func() string) *httptest.Server {
		return httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			calls.Add(1)
			if r.Method != http.MethodPost || r.RequestURI != "/detail" || string(body) != "{}" ||
				r.Header.Get("appKey") != "detail-"+app || r.Header.Get("appid") != app ||
				r.Header.Get("csb-token") != "test-token-"+app || r.Header.Get("id") != "accepted-csb-number" {
				t.Error("invalid CSB detail request")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if rootResponse.Load() == 4 && app == "runtime-root" {
				w.Header().Set("Location", "/unexpected")
				w.WriteHeader(http.StatusTemporaryRedirect)
				return
			}
			_, _ = io.WriteString(w, response())
		}))
	}
	rootTLS := provider("runtime-root", &rootCalls, func() string {
		switch rootResponse.Load() {
		case 1:
			return `{"success":true,"result":{"status":"doing"}}`
		case 2:
			return `{"success":false,"detail":"private-reject-text"}`
		default:
			return `{"success":true,"result":{"status":"complete","content":{"outputs":{"node":{"root-key":"private-node-credential","ip_address":"192.0.2.99"}}}}}`
		}
	})
	defer rootTLS.Close()
	childTLS := provider("runtime-child", &childCalls, func() string { return `{"success":true,"result":{"status":"complete"}}` })
	defer childTLS.Close()

	certs := x509.NewCertPool()
	certs.AddCert(rootTLS.Certificate())
	certs.AddCert(childTLS.Certificate())
	previousTransport := http.DefaultTransport
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: certs}}
	http.DefaultTransport = transport
	t.Cleanup(func() {
		http.DefaultTransport = previousTransport
		transport.CloseIdleConnections()
	})

	readers := func(id, app, endpoint string) map[string]*legacyappmodel.CSBOrderReader {
		content, _ := json.Marshal(map[string]any{id: map[string]string{
			"sourceApp": oldApp, "providerApp": app, "endpoint": endpoint + "/detail",
			"detailKey": "detail-" + app, "token": "test-token-" + app,
		}})
		cfg, err := legacyappmodel.DecodeCSBOrderReaders(string(content))
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	options := Options{LegacyAppID: "installed-app", CSBOrderReaders: readers("main", "runtime-root", rootTLS.URL)}
	server, h := projectionServer(t, options)
	admin := loginProjectionUser(t, h, "admin")
	child := createProjectionEnvironment(t, h, admin, "CSB 隔离")
	for id, reader := range readers(child, "runtime-child", childTLS.URL) {
		options.CSBOrderReaders[id] = reader
	}
	scope, err := server.legacyEnvironment(t.Context(), child)
	if err != nil {
		t.Fatal(err)
	}

	const data = `{"_index":"op_service_t","_id":"same-order","_source":{"id":"same-order","appId":"old-base-app","status":"running"}}
{"_index":"op_service_task_t","_id":"same-task","_source":{"taskId":"same-task","opsId":"same-order","taskType":"createEC2","status":"running","timeOut":"120","execBody":{"pasStr":"private-historical-payload"},"execResult":{"data":"{\"success\":true,\"result\":\"accepted-csb-number\",\"detail\":\"private-provider-receipt\"}"}}}
`
	for _, entry := range []struct {
		db  *sql.DB
		app string
	}{{server.DB, "installed-app"}, {scope.db, child}} {
		result, err := legacyappmodel.ImportAppDeployES(t.Context(), entry.db, legacyappmodel.AppDeployESImportScope{
			App: entry.app, SourceApps: []string{oldApp},
		}, strings.NewReader(data))
		if err != nil || result.Imported != 2 {
			t.Fatalf("import did not load historical order: %+v %v", result, err)
		}
	}
	run := func(s *Server) {
		t.Helper()
		if err := s.ReconcileLegacyAppDeploy(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	selectEnv := func(cookie *http.Cookie, env string) {
		t.Helper()
		identityRequest(t, h, "POST", testNativeAPI+"/session/environment", map[string]string{"environmentId": env}, cookie, 200, nil)
	}
	modify := func(cookie *http.Cookie, status, want string) {
		t.Helper()
		// The original route takes only stackId and newStatus. Extra caller
		// inputs may not replace a signed-in actor, endpoint, or receipt.
		var result struct{ Code string }
		identityRequest(t, h, "POST", legacyappmodel.ResourceStackPrefix+"/modifyStatckStatus",
			map[string]string{"stackId": "same-order", "newStatus": status, "providerJobId": "forged-order", "endpoint": "https://unrelated.invalid"},
			cookie, 200, &result)
		if result.Code != want {
			t.Fatalf("modify %s got %q, want %q", status, result.Code, want)
		}
	}
	check := func(status, detail, task string, outputs int) {
		t.Helper()
		var result struct {
			Code string
			Data []struct {
				Status, ProviderStatus string
				Tasks                  []struct {
					Status         string
					CSBOutputCount int
				}
			}
		}
		out := identityRequest(t, h, "POST", legacyappmodel.ResourceStackPrefix+"/queryService",
			map[string]string{"operation": "querytask", "id": "same-order"}, admin, 200, &result)
		if strings.Contains(out.Body.String(), "private-") || result.Code != "200" || len(result.Data) != 1 {
			t.Fatal("query exposed private data or lost the original record")
		}
		order := result.Data[0]
		if order.Status != status || order.ProviderStatus != detail || len(order.Tasks) != 1 ||
			order.Tasks[0].Status != task || order.Tasks[0].CSBOutputCount != outputs {
			t.Fatalf("query state = %+v, wanted %s/%s/%s/%d", order, status, detail, task, outputs)
		}
	}
	sweep := func(s *Server) {
		t.Helper()
		// Move the persisted lease past its retry delay without using sleep.
		_, err := s.DB.Exec(`UPDATE liveops_deployment_doc SET payload=payload - 'workerCheckedAt' WHERE family='op_service_t' AND id='same-order'`)
		if err != nil {
			t.Fatal(err)
		}
		run(s)
	}
	run(server)
	run(scope.server)
	if rootCalls.Load()+childCalls.Load() != 0 {
		t.Fatal("unapproved history contacted a provider")
	}
	operator := grantProjectionUser(t, h, admin, "main", "csb-fixture-operator", "operator")
	operatorCookie := loginProjectionUser(t, h, operator.Username)
	selectEnv(operatorCookie, "main")
	modify(operatorCookie, "running", "201")
	selectEnv(admin, "main")
	modify(admin, "running", "200")
	modify(admin, "running", "200")
	check("running", "accepted", "running", 0)
	if rootCalls.Load()+childCalls.Load() != 0 {
		t.Fatal("interactive request made a CSB call")
	}

	rootResponse.Store(4)
	run(server)
	check("running", "unconfirmed", "running", 0)
	run(server)
	if rootCalls.Load() != 1 {
		t.Fatal("redirect or duplicate lease triggered a call")
	}
	rootResponse.Store(1)
	sweep(server)
	check("running", "doing", "running", 0)
	rootResponse.Store(2)
	sweep(server)
	check("fail", "rejected", "fail", 0)
	modify(admin, "running", "200")
	modify(admin, "stop", "200")

	// Reopen the app worker against the same database to demonstrate recovery
	// with no surviving request, goroutine, or persisted credentials.
	restartOptions := options
	restartOptions.AdminPassword = testEnvironmentPassword
	restarted, err := New(t.Context(), server.DB, restartOptions)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	rootResponse.Store(3)
	run(restarted)
	check("stop", "complete", "success", 1)
	modify(admin, "running", "200")
	check("running", "complete", "success", 1)
	sweep(restarted)
	if rootCalls.Load() != 4 || childCalls.Load() != 0 {
		t.Fatalf("provider counts after restart %d/%d, expected 4/0", rootCalls.Load(), childCalls.Load())
	}

	selectEnv(admin, child)
	check("running", "", "running", 0)
	modify(admin, "running", "200")
	run(scope.server)
	check("running", "complete", "success", 0)
	if rootCalls.Load() != 4 || childCalls.Load() != 1 {
		t.Fatalf("environment did not use its own fixed provider: %d/%d", rootCalls.Load(), childCalls.Load())
	}
}
