package legacyagent

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestHeartbeatCMDBReportQueueAndLateReceipt(t *testing.T) {
	ctx := t.Context()
	db := heartbeatTestDB(t)
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(CMDBReportSchema + `
INSERT INTO ap_router_t(id,app_id,parent_id,host_ip) VALUES(17,'scope',-1,'192.0.2.17');
INSERT INTO ap_master_t(id,app_id,router_id,host_ip) VALUES(18,'scope',17,'192.0.2.18');`); err != nil {
		t.Fatal(err)
	}
	var writes atomic.Int32
	started, release := make(chan struct{}), make(chan struct{})
	var extra atomic.Bool
	remote := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("appKey") {
		case "read-fixture":
			hosts := map[string]any{"new-host": map[string]any{"hostName": "new-host", "ip": "192.0.2.20", "routerChain": []string{"192.0.2.18:6200"}}}
			if extra.Load() {
				hosts["added-host"] = map[string]any{"hostName": "added-host", "ip": "192.0.2.21", "routerChain": []string{"192.0.2.18:6200"}}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": hosts})
		case "report-fixture":
			var host cmdbReportHost
			if json.NewDecoder(r.Body).Decode(&host) != nil || host.Name != "new-host" || host.IP != "192.0.2.20" || r.Header.Get("userid") != "local-actor" {
				t.Error("report identity changed")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if writes.Add(1) != 1 {
				t.Error("duplicate external report")
				w.WriteHeader(http.StatusConflict)
				return
			}
			close(started)
			select {
			case <-release:
			case <-time.After(8 * time.Second):
				t.Error("held a database connection across HTTPS")
				return
			}
			_, _ = w.Write([]byte(`{"status":200,"ret":0,"data":[{"appid":"scope","host_name":"new-host","host_innerip":"192.0.2.20"}]}`))
		default:
			t.Error("unregistered operation")
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	t.Cleanup(remote.Close)
	provider, err := NewHeartbeatProvider(HeartbeatProviderConfig{Project: "main", AppID: "scope", URL: remote.URL, Token: "read-only", AgentKey: "read-fixture", ReportKey: "report-fixture"})
	if err != nil {
		t.Fatal(err)
	}
	provider.client.Transport = remote.Client().Transport
	handler := heartbeatTestRegister(t, db, "main", "scope", provider)
	const refresh = Prefix + "/refresh"
	// A storage failure after inserting a directory row must also undo that
	// row, its public report receipt and the private intent.
	if _, err = db.Exec("ALTER TABLE liveops_agent_cmdb_report ADD CONSTRAINT reject_fixture CHECK(false) NOT VALID"); err != nil {
		t.Fatal(err)
	}
	heartbeatTestPost(t, handler, refresh, "201")
	assertHeartbeatCount(t, db, 0, "SELECT count(*) FROM ap_agent_t WHERE app_id='scope'")
	assertHeartbeatCount(t, db, 0, "SELECT count(*) FROM ap_operate_log_t WHERE operate_type='reportHost'")
	if _, err = db.Exec("ALTER TABLE liveops_agent_cmdb_report DROP CONSTRAINT reject_fixture"); err != nil {
		t.Fatal(err)
	}
	heartbeatTestPost(t, handler, refresh, "200")
	heartbeatTestPost(t, handler, refresh, "200")
	assertHeartbeatCount(t, db, 1, "SELECT count(*) FROM liveops_agent_cmdb_report WHERE state='queued'")
	if writes.Load() != 0 {
		t.Fatal("sent a report inside the directory transaction")
	}
	var allow atomic.Bool
	authorize := func(_ context.Context, _ *sql.Tx, actor string) (bool, error) {
		return actor == "local-actor" && allow.Load(), nil
	}
	process := func(p *HeartbeatProvider) (bool, error) {
		return DeliverAgentReport(ctx, db, "main", "scope", p, authorize, nil)
	}
	immediate := func() {
		t.Helper()
		if _, err := db.Exec("UPDATE liveops_agent_cmdb_report SET due=statement_timestamp() WHERE state IN ('queued','sending')"); err != nil {
			t.Fatal(err)
		}
	}
	mustProcess := func(p *HeartbeatProvider) {
		t.Helper()
		ok, e := process(p)
		if e != nil || !ok {
			t.Fatal("no pending report processed", e)
		}
	}
	if worked, err := process(nil); worked || err != nil {
		t.Fatal("unregistered target was claimed", err)
	}
	assertHeartbeatCount(t, db, 1, "SELECT count(*) FROM liveops_agent_cmdb_report WHERE state='queued' AND attempt IS NULL")
	unregistered := heartbeatTestRegister(t, db, "main", "scope", nil)
	logQuery := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/liveops/foundation/api/operateLog/query", strings.NewReader(`{"operateType":"reportHost"}`))
	req.Header.Set("Content-Type", "application/json")
	unregistered.ServeHTTP(logQuery, req)
	if !strings.Contains(logQuery.Body.String(), `"operateResult":"waiting-target"`) {
		t.Fatal("log query did not show the missing binding")
	}
	immediate()
	mustProcess(provider)
	assertHeartbeatCount(t, db, 1, "SELECT count(*) FROM ap_operate_log_t WHERE operate_result='waiting-permission'")
	if writes.Load() != 0 {
		t.Fatal("unowned or revoked operation sent")
	}
	allow.Store(true)
	immediate()
	result := make(chan error, 1)
	go func() { _, err := process(provider); result <- err }()
	select {
	case <-started:
	case err := <-result:
		t.Fatal("report did not reach transport", err)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out before first report")
	}
	// The independent worker has the only SQL connection available while
	// the first worker is still waiting on the remote server.
	assertHeartbeatCount(t, db, 1, "SELECT count(*) FROM liveops_agent_cmdb_report WHERE state='sending' AND attempt IS NOT NULL")
	if worked, err := process(provider); worked || err != nil {
		t.Fatal("in-flight delivery was selected", err)
	}
	immediate()
	mustProcess(provider)
	assertHeartbeatCount(t, db, 1, "SELECT count(*) FROM liveops_agent_cmdb_report WHERE state='unknown' AND http_status IS NULL")
	if worked, err := process(provider); worked || err != nil {
		t.Fatal("uncertain delivery was selected for replay", err)
	}
	if _, err := db.Exec(`CREATE SEQUENCE report_receipt_fixture;
 CREATE FUNCTION reject_first_confirmed_receipt() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN IF nextval('report_receipt_fixture')=1 THEN RAISE SQLSTATE '40001'; END IF; RETURN NEW; END $$;
 CREATE TRIGGER report_receipt_retry BEFORE UPDATE OF state ON liveops_agent_cmdb_report FOR EACH ROW
 WHEN (NEW.state='accepted') EXECUTE FUNCTION reject_first_confirmed_receipt()`); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	assertHeartbeatCount(t, db, 2, "SELECT last_value FROM report_receipt_fixture")
	var logID, refreshID int
	if err := db.QueryRow("SELECT log_id,refresh_id FROM liveops_agent_cmdb_report WHERE state='accepted' AND http_status=200").Scan(&logID, &refreshID); err != nil {
		t.Fatal("late receipt did not resolve the original attempt", err)
	}
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/liveops/foundation/api/operateLog/query", strings.NewReader(fmt.Sprintf(`{"operateLogId":%d}`, logID)))
	r.Header.Set("Content-Type", "application/json")
	handler.ServeHTTP(w, r)
	var response struct {
		Data []struct {
			RefreshID int    `json:"refreshId"`
			Result    string `json:"operateResult"`
			HTTP      int    `json:"reportHttpStatus"`
		}
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || len(response.Data) != 1 || response.Data[0].RefreshID != refreshID || response.Data[0].HTTP != 200 || response.Data[0].Result != "accepted" {
		t.Fatal("original page did not expose the scoped confirmed receipt", err)
	}
	// Changing the local identity of a different queued item suppresses the
	// now-stale captured report; a later full refresh cannot replay the first.
	extra.Store(true)
	heartbeatTestPost(t, handler, refresh, "200")
	if _, err := db.Exec("UPDATE ap_agent_t SET host_ip='192.0.2.99' WHERE host_name='added-host'"); err != nil {
		t.Fatal(err)
	}
	mustProcess(provider)
	assertHeartbeatCount(t, db, 1, "SELECT count(*) FROM ap_operate_log_t WHERE operate_result='source-changed'")
	if writes.Load() != 1 {
		t.Fatal("changed identity reached transport")
	}
}
