package nodeagent

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	_ "github.com/lib/pq"
	"liveops/internal/legacyappmodel"
	"liveops/internal/platform"
)

func TestStandaloneEC2WaitsForRealAgentAndCMDB(t *testing.T) {
	dsn := os.Getenv("LIVEOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set LIVEOPS_TEST_DATABASE_URL")
	}
	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	schema := fmt.Sprintf("ec2_agent_%d", time.Now().UnixNano())
	if _, err := admin.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatal(err)
	}
	defer admin.Exec("DROP SCHEMA " + schema + " CASCADE")
	scoped := dsn + " search_path=" + schema
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		u, err := url.Parse(dsn)
		if err != nil {
			t.Fatal(err)
		}
		q := u.Query()
		q.Set("search_path", schema)
		u.RawQuery = q.Encode()
		scoped = u.String()
	}
	db, err := sql.Open("postgres", scoped)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(4)
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()

	var received atomic.Int32
	provider := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Header.Get("appkey") != "cmdb-fixture" || r.Header.Get("appid") != "cmdb-fixture-app" {
			t.Error("unexpected CMDB request scope")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var host struct {
			Data []struct {
				Name    string `json:"host_name"`
				Address string `json:"host_innerip"`
				Task    string `json:"ec2_task_id"`
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&host); err != nil || len(host.Data) != 1 || host.Data[0].Name != "fixture-vm" ||
			host.Data[0].Address != "192.0.2.8" || host.Data[0].Task != "actual-ec2" {
			t.Error("CMDB report used the wrong registered instance")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		received.Add(1)
		_, _ = w.Write([]byte(`{"code":"200","data":{"status":"200"}}`))
	}))
	defer provider.Close()
	transport := http.DefaultTransport
	http.DefaultTransport = provider.Client().Transport
	defer func() { http.DefaultTransport = transport }()
	runtime, err := legacyappmodel.WithCloudRuntime(nil, provider.URL, "fixture-token", legacyappmodel.CloudCatalogSettings{
		EC2ReportKey: "cmdb-fixture", EC2ReportAppID: "cmdb-fixture-app", EC2ReportEnterprise: "fixture",
	})
	if err != nil {
		t.Fatal(err)
	}
	conf := platform.Options{AdminPassword: "fixture-admin-password", AppDeploy: runtime}
	t.Setenv("LIVEOPS_APPDEPLOY_CLOUD_NODE_BINDINGS", `[{"environment":"main","appId":"main","instanceId":"fixture-instance","nodeId":"fixture-agent"}]`)
	control, err := platform.New(ctx, db, conf)
	if err != nil {
		t.Fatal(err)
	}
	const token = "fixture-ec2-agent-token"
	hash := sha256.Sum256([]byte(token))
	if _, err := db.Exec(`INSERT INTO nodes(id,project_id,name,environment,address,token_hash)
 VALUES('fixture-agent','main','fixture-vm','staging','192.0.2.8',$1)`, hex.EncodeToString(hash[:])); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO liveops_deployment_doc(family,id,payload)
 SELECT 'dp_ec2task','actual-ec2',
 '{"appId":"main","appid":"fixture-cloud","region":"fixture-region","securityArea":"fixture-area","id":"actual-ec2","executor":"cloud-runtime","status":"running","providerPhase":"provisioned","managedLifecycle":true,"report":"false","ec2List":[{"id":"fixture-instance","providerPhase":"ready","ip_address":"192.0.2.8","host_name":"fixture-vm"}]}'::jsonb
 || jsonb_build_object('createdBy',id) FROM users WHERE username='admin'`); err != nil {
		t.Fatal(err)
	}
	httpServer := httptest.NewServer(control.Handler(nil))
	defer httpServer.Close()

	bind, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer bind.Close()
	socket, err := bind.File()
	if err != nil {
		t.Fatal(err)
	}
	defer socket.Close()
	f := filepath.Join(t.TempDir(), "state")
	if err := os.WriteFile(f, []byte("ready"), 0600); err != nil {
		t.Fatal(err)
	}
	unit := &isolatedUnit{listener: socket, config: f}
	defer unit.kill()
	agent, err := newAgent(Options{ServerURL: httpServer.URL, NodeID: "fixture-agent", Token: token, Root: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	policy := servicePolicy{Application: "main", Environment: "staging", Unit: "isolated.service", HealthURL: "http://" + bind.Addr().String() + "/readyz", RestartSeconds: 8, HealthSeconds: 2}
	agent.services = map[serviceKey]servicePolicy{policy.key(): policy}
	agent.units = systemdController{run: func(ctx context.Context, args ...string) ([]byte, error) {
		if len(args) >= 4 && args[3] == "start" {
			args[3] = "restart" // isolatedUnit starts the fixture subprocess here.
		}
		return unit.run(ctx, args...)
	}}
	advance := func() {
		t.Helper()
		if _, err := db.Exec(`UPDATE liveops_deployment_doc SET payload=payload-'workerCheckedAt' WHERE family='dp_ec2task' AND id='actual-ec2'`); err != nil {
			t.Fatal(err)
		}
		if err := control.ReconcileLegacyAppDeploy(ctx); err != nil {
			t.Fatal(err)
		}
	}
	advance()
	if received.Load() != 0 || unit.child != nil {
		t.Fatal("queued start represented as a receipt")
	}
	if err := agent.serveLifecycleOnce(ctx); err != nil {
		t.Fatal(err)
	}
	advance()
	if unit.child == nil || unit.restarts != 1 || received.Load() != 0 {
		t.Fatalf("unexpected start/readiness order: child=%t starts=%d reports=%d", unit.child != nil, unit.restarts, received.Load())
	}
	advance() // The first receipt advances the phase. The next pass leases status.
	if err := agent.serveLifecycleOnce(ctx); err != nil {
		t.Fatal(err)
	}
	advance()
	advance()
	var status, report string
	if err := db.QueryRow(`SELECT payload->>'status',payload->>'report' FROM liveops_deployment_doc WHERE family='dp_ec2task' AND id='actual-ec2'`).Scan(&status, &report); err != nil ||
		status != "success" || report != "true" || received.Load() != 1 || unit.restarts != 1 {
		t.Fatal("actual agent results and CMDB acknowledgement did not converge", status, report, received.Load(), err)
	}
}
