package app

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
)

func TestCMDBSaltScanAndInstallAgentShortCircuitPostgres(t *testing.T) {
	if isolateSaltTestCA(t, t.Name()) {
		return
	}
	const app = "cmdb-salt-app"
	credKey := strings.Repeat("72", 32)
	var online atomic.Bool
	online.Store(true)

	saltSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/login" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"return": []map[string]any{{"token": "cmdb-salt-tok", "expire": float64(time.Now().Add(time.Hour).Unix())}},
			})
			return
		}
		var calls []struct {
			Fun string   `json:"fun"`
			Tgt []string `json:"tgt"`
			Arg []string `json:"arg"`
		}
		if err := json.NewDecoder(r.Body).Decode(&calls); err != nil || len(calls) != 1 {
			w.WriteHeader(400)
			return
		}
		c := calls[0]
		minion := c.Tgt[0]
		switch c.Fun {
		case "test.ping":
			_ = json.NewEncoder(w).Encode(map[string]any{"return": []any{map[string]any{minion: online.Load()}}})
		case "grains.item":
			_ = json.NewEncoder(w).Encode(map[string]any{"return": []any{map[string]any{minion: map[string]any{
				"os": "Ubuntu", "osfullname": "Ubuntu", "osrelease": "24.04",
				"kernel": "Linux", "kernelrelease": "6.8.0-salt", "osarch": "x86_64",
				"num_cpus": 8, "mem_total": 16384, "host": "cmdb-salt-1", "fqdn": "cmdb-salt-1.local",
			}}}})
		case "status.diskusage":
			_ = json.NewEncoder(w).Encode(map[string]any{"return": []any{map[string]any{minion: map[string]any{
				"/": map[string]any{"total": int64(200) * 1024 * 1024 * 1024, "available": int64(120) * 1024 * 1024 * 1024},
			}}}})
		default:
			w.WriteHeader(400)
		}
	}))
	defer saltSrv.Close()

	s, h := projectionServer(t, Options{
		LegacyAppID: app,
		Delivery:    wire.Options{CredentialKey: credKey},
	})
	admin := loginProjectionUser(t, h, "admin")
	seedSaltHostFixture(t, s, credKey, saltSrv.URL, app, "cmdb-salt-asset-1", "cmdb-salt-1", "192.0.2.91", "salt-cmdb-minion-1")

	envDB := mainEnvDB(t, s)
	queryHost := func(targetDB *sql.DB, targetApp, name string) (osInfo, uname string, cpu int, mem, disk int64) {
		t.Helper()
		if err := targetDB.QueryRow(`SELECT coalesce(payload->>'os_info',''), coalesce(payload->>'uname',''),
 coalesce((payload->>'cpu')::int,0), coalesce((payload->>'memory_size')::bigint,0), coalesce((payload->>'disk_size')::bigint,0)
 FROM cmdb_instances WHERE kind='cmdb_host_t' AND payload->>'appid'=$1 AND payload->>'host_name'=$2`,
			targetApp, name).Scan(&osInfo, &uname, &cpu, &mem, &disk); err != nil {
			t.Fatal(err)
		}
		return
	}

	// 1. POST CMDB API /host/installAgent short-circuits online Salt Minion & writes inventory
	var installOut httpx.PortalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/cmdb/api/host/installAgent", httpx.PortalInput{
		"hostName": "cmdb-salt-1", "hostIp": "192.0.2.91", "masterId": 701,
	}, admin, 200, &installOut)
	if installOut["status"] != float64(200) || installOut["msg"] != "主机已纳管，无需重复安装！" {
		t.Fatalf("installAgent Salt short-circuit failed: %+v", installOut)
	}
	data := installOut["data"].(map[string]any)
	if data["transport"] != "salt" || data["minionId"] != "salt-cmdb-minion-1" || data["status"] != "online" {
		t.Fatalf("unexpected installAgent Salt payload: %+v", data)
	}
	var nodeCount int
	if err := s.DB.QueryRow(`SELECT count(*) FROM node_agents WHERE name='cmdb-salt-1'`).Scan(&nodeCount); err != nil || nodeCount != 0 {
		t.Fatalf("Salt short-circuit must not create Go Agent node row: count=%d err=%v", nodeCount, err)
	}
	osInfo, uname, cpu, mem, disk := queryHost(envDB, app, "cmdb-salt-1")
	if osInfo != "Ubuntu 24.04" || !strings.Contains(uname, "6.8.0-salt") || cpu != 8 || mem != 16384*1024*1024 || disk != 200 {
		t.Fatalf("installAgent Salt inventory mismatch: os=%q uname=%q cpu=%d mem=%d disk=%d", osInfo, uname, cpu, mem, disk)
	}

	// 2. Clear fields & verify POST CMDB API /host/report + /host/rescan + /migrationhost/push refresh Salt inventory
	clearInventory := func() {
		t.Helper()
		if _, err := envDB.Exec(`UPDATE cmdb_instances SET payload=payload - 'os_info' - 'uname' - 'cpu' - 'memory_size' - 'disk_size'
 WHERE kind='cmdb_host_t' AND id='cmdb-salt-asset-1'`); err != nil {
			t.Fatal(err)
		}
	}

	clearInventory()
	var reportOut httpx.PortalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/cmdb/api/host/report", httpx.PortalInput{
		"host_name": "cmdb-salt-1", "host_innerip": "192.0.2.91",
	}, admin, 200, &reportOut)
	if reportOut["status"] != float64(200) {
		t.Fatalf("host/report: %+v", reportOut)
	}
	osInfo, _, cpu, _, disk = queryHost(envDB, app, "cmdb-salt-1")
	if osInfo != "Ubuntu 24.04" || cpu != 8 || disk != 200 {
		t.Fatalf("host/report Salt refresh failed: os=%q cpu=%d disk=%d", osInfo, cpu, disk)
	}

	clearInventory()
	var rescanOut httpx.PortalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/cmdb/api/host/rescan", []string{"cmdb-salt-1"}, admin, 200, &rescanOut)
	if rescanOut["status"] != float64(200) {
		t.Fatalf("host/rescan: %+v", rescanOut)
	}
	osInfo, _, cpu, _, disk = queryHost(envDB, app, "cmdb-salt-1")
	if osInfo != "Ubuntu 24.04" || cpu != 8 || disk != 200 {
		t.Fatalf("host/rescan Salt refresh failed: os=%q cpu=%d disk=%d", osInfo, cpu, disk)
	}

	clearInventory()
	var pushOut httpx.PortalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/cmdb/api/migrationhost/push", httpx.PortalInput{
		"data": []httpx.PortalInput{{"host_name": "cmdb-salt-1", "host_innerip": "192.0.2.91"}},
	}, admin, 200, &pushOut)
	if pushOut["status"] != float64(200) {
		t.Fatalf("migrationhost/push: %+v", pushOut)
	}
	osInfo, _, cpu, _, disk = queryHost(envDB, app, "cmdb-salt-1")
	if osInfo != "Ubuntu 24.04" || cpu != 8 || disk != 200 {
		t.Fatalf("migrationhost/push Salt refresh failed: os=%q cpu=%d disk=%d", osInfo, cpu, disk)
	}

	// 3. POST CMDB API /transferhost copies host to authorized child environment and attaches Salt inventory
	childEnv := createProjectionEnvironment(t, h, admin, "CMDB Salt 转移目标环境")
	var transferOut httpx.PortalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/cmdb/api/transferhost", httpx.PortalInput{
		"appids": []string{childEnv},
		"hosts":  []httpx.PortalInput{{"hostName": "cmdb-salt-1", "hostInnerip": "192.0.2.91"}},
	}, admin, 200, &transferOut)
	if transferOut["status"] != float64(200) {
		t.Fatalf("transferhost: %+v", transferOut)
	}
	childScope, err := s.legacyEnvironment(t.Context(), childEnv)
	if err != nil {
		t.Fatal(err)
	}
	osInfo, uname, cpu, mem, disk = queryHost(childScope.db, childEnv, "cmdb-salt-1")
	if osInfo != "Ubuntu 24.04" || !strings.Contains(uname, "6.8.0-salt") || cpu != 8 || mem != 16384*1024*1024 || disk != 200 {
		t.Fatalf("transferhost Salt inventory in child env mismatch: os=%q uname=%q cpu=%d mem=%d disk=%d", osInfo, uname, cpu, mem, disk)
	}

	// 4. When Salt Minion goes offline, installAgent does NOT short-circuit and falls back to Go Agent enrollment
	online.Store(false)
	var offlineOut httpx.PortalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/cmdb/api/host/installAgent", httpx.PortalInput{
		"hostName": "cmdb-salt-1", "hostIp": "192.0.2.91",
	}, admin, 200, &offlineOut)
	if offlineOut["status"] == float64(200) || offlineOut["msg"] != "首次接入的可信 Go Agent 发行文件不可用" {
		t.Fatalf("offline Salt host should fall back to Go Agent enrollment handler: %+v", offlineOut)
	}
}
