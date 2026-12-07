package legacyappmodel

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestModelEC2ReportIndependentAndScoped(t *testing.T) {
	ctx := t.Context()
	db := modelDB(t)
	if _, err := db.Exec(RuntimeWorkSchema); err != nil {
		t.Fatal(err)
	}
	var authorized atomic.Bool
	authorized.Store(true)
	var count atomic.Int32
	gateway := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != "POST" || req.URL.Path != "/runtime" || req.Header.Get("appid") != "configured-report-project" ||
			req.Header.Get("userid") != "trusted-account" || req.Header.Get("appKey") != "report-key" {
			t.Error("report lost original broker, actor, or operation")
			http.Error(w, "bad scope", http.StatusForbidden)
			return
		}
		var body document
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		rows := body.objects("data")
		if len(rows) != 1 || rows[0].string("enterprise") != "configured-enterprise" || rows[0].string("host_name") != "fixture-vm" ||
			rows[0].string("master_id") != "master" || rows[0].string("host_innerip") != "192.0.2.17" || rows[0].string("status") != "true" ||
			len(rows[0]) != 13 || strings.Contains(fmt.Sprint(body), "synthetic-secret") {
			t.Error("report lost original instance envelope or exposed extra fields")
		}
		row := rows[0]
		address := "cloud-project"
		if row.string("ec2_task_id") == "report-subscribed" {
			address = "subscriber-project"
		}
		if row.string("appid") != address || row.string("task_id") != "step-"+row.string("ec2_task_id") {
			t.Error("report escaped the accepted compute or subscription scope")
		}
		count.Add(1)
		switch row.string("ec2_task_id") {
		case "report-rejected":
			_ = json.NewEncoder(w).Encode(document{"status": 409})
		case "report-lost":
			conn, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			_ = conn.Close()
		default:
			_ = json.NewEncoder(w).Encode(document{"status": "200"})
		}
	}))
	defer gateway.Close()
	settings := CloudCatalogSettings{EC2CreateKey: "create", EC2JobKey: "job", EC2DetailKey: "detail", EC2ReportKey: "report-key",
		EC2ReportAppID: "configured-report-project", EC2ReportEnterprise: "configured-enterprise"}
	base, err := WithCloudRuntime(nil, gateway.URL+"/runtime", "token-key", settings)
	if err != nil {
		t.Fatal(err)
	}
	base.cloudRuntime.client.Transport = gateway.Client().Transport
	site := newModelEC2Provider("env", "owner", base.cloudRuntime)
	const action = DeployPrefix + "/deployApp"
	s := service{db: db, provider: (*Provider)(nil).WithModelEC2Provider("env", "owner", site, false),
		credentialKey: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		authorizeCSBStack: func(_ context.Context, _ *sql.Tx, actor, route string, stable bool) (bool, error) {
			return authorized.Load() && actor == "trusted-account" && route == action && stable, nil
		}}
	seed := func(id string, mutate func(job, receipt document, step *runtimeModelEC2Step)) {
		t.Helper()
		tx, err := s.lockWrites(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		taskID, jobID := "step-"+id, "job-"+id
		job := document{"jobId": jobID, "appId": "owner", "createBy": "trusted-account", "status": "fail"}
		receipt := document{"id": id, "taskId": taskID, "modelJobId": jobID, "appId": "owner", "appid": "cloud-project", "modelBinding": site.binding,
			"executor": modelEC2Executor, "createdBy": "trusted-account", "status": "success", "providerPhase": "provisioned", "modelReportReady": true,
			"report": "false", "region": "hc_region", "securityArea": "area-a", "modeType": "minionMode", "masterId": "master", "masterIp": "192.0.2.3",
			"enterprise": "enterprise", "projectId": "internal-cloud-project-id", "account": "cloud-user", "cloudAccountId": "account-owner", "number": "1",
			"ec2List": []document{{"id": "instance-" + id, "providerPhase": "ready", "host_name": "fixture-vm", "ip_address": "192.0.2.17", "password": "synthetic-secret"}}}
		step := runtimeModelEC2Step{Spec: document{"stepType": "newCreateHedsEC2"}, ReceiptID: id, NoMinion: true}
		if mutate != nil {
			mutate(job, receipt, &step)
		}
		if step.ProfileHash == "" {
			step.ProfileHash = modelEC2ProfileHash(receipt)
		}
		for _, data := range []struct {
			family, id string
			doc        document
		}{{modelJobFamily, jobID, job}, {ec2TaskFamily, id, receipt}, {cloudAccountFamily, "account-owner", document{
			"appId": "owner", "enterprise": "enterprise", "project": "cloud-project", "account": "cloud-user",
		}}} {
			if err := saveDocument(ctx, tx, data.family, data.id, data.doc); err != nil {
				t.Fatal(err)
			}
		}
		if err := s.createRuntimeWork(ctx, tx, runtimeWork{jobID: jobID, appID: "owner", actor: "trusted-account", action: action,
			binding: "published-plan", modelEC2Binding: site.binding, modelEC2Steps: map[string]runtimeModelEC2Step{taskID: step}}); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	status := func(id, want, wantPhase string) {
		t.Helper()
		var report, phase, providerPhase, taskStatus, jobStatus string
		if err := db.QueryRow(`SELECT d.payload->>'report',coalesce(d.payload->>'modelReportPhase',''),d.payload->>'providerPhase',d.payload->>'status',j.payload->>'status'
 FROM liveops_deployment_doc d JOIN liveops_deployment_doc j ON j.family=$1 AND j.id=d.payload->>'modelJobId'
 WHERE d.family=$2 AND d.id=$3`, modelJobFamily, ec2TaskFamily, id).Scan(&report, &phase, &providerPhase, &taskStatus, &jobStatus); err != nil ||
			report != want || phase != wantPhase || providerPhase != "provisioned" || taskStatus != "success" || jobStatus != "fail" {
			t.Fatal("report changed the model or original compute outcome", id, report, phase, providerPhase, taskStatus, jobStatus, err)
		}
	}
	report := func(app, id string) {
		t.Helper()
		if err := s.reportModelEC2(ctx, app, id); err != nil {
			t.Fatal(err)
		}
	}

	seed("report-first", nil)
	batch, err := s.claimEnvironmentBatch(ctx, "owner", "env")
	if err != nil || len(batch) != 1 || batch[0].id != "report-first" || batch[0].executor != modelEC2Executor {
		t.Fatal("configured HEDS report was not claimed by environment worker", batch, err)
	}
	var workers sync.WaitGroup
	for range 6 {
		workers.Go(func() {
			if err := s.reconcileEnvironmentItem(ctx, "env", "owner", batch[0]); err != nil {
				t.Error(err)
			}
		})
	}
	workers.Wait()
	status("report-first", "true", "finished")
	if count.Load() != 1 {
		t.Fatal("workers duplicated the report")
	}
	for _, tc := range []struct{ id, phase string }{{"report-rejected", "ec2-report-rejected"}, {"report-lost", "ec2-report-unconfirmed"}} {
		seed(tc.id, nil)
		report("owner", tc.id)
		report("owner", tc.id)
		status(tc.id, "fail", tc.phase)
	}
	seed("report-dispatch-unknown", func(_ document, receipt document, _ *runtimeModelEC2Step) {
		receipt["report"], receipt["reportAttempt"], receipt["reportStartedAt"] = "dispatching", "handed-off", workerTimestamp(time.Now().Add(-2*ec2DispatchTimeout))
	})
	report("owner", "report-dispatch-unknown")
	status("report-dispatch-unknown", "fail", "ec2-report-unconfirmed")
	if count.Load() != 3 {
		t.Fatal("an unknown or rejected report was re-sent", count.Load())
	}

	seed("report-revoked", nil)
	authorized.Store(false)
	report("owner", "report-revoked")
	authorized.Store(true)
	status("report-revoked", "false", "")
	for _, tc := range []struct {
		id     string
		change func(document, document, *runtimeModelEC2Step)
	}{
		{"not-ready", func(_ document, receipt document, _ *runtimeModelEC2Step) { delete(receipt, "modelReportReady") }},
		{"wrong-binding", func(_ document, receipt document, _ *runtimeModelEC2Step) { receipt["modelBinding"] = "different" }},
		{"wrong-receipt", func(_ document, _ document, step *runtimeModelEC2Step) { step.ReceiptID = "other" }},
		{"changed-profile", func(_ document, _ document, step *runtimeModelEC2Step) { step.ProfileHash = "changed" }},
		{"partial-receipt", func(_ document, receipt document, _ *runtimeModelEC2Step) { receipt["number"] = "2" }},
	} {
		seed(tc.id, tc.change)
		report("owner", tc.id)
		status(tc.id, "false", "")
	}
	report("foreign", "report-revoked")
	withoutConfig := s
	withoutConfig.provider = nil
	if err := withoutConfig.reportModelEC2(ctx, "owner", "report-revoked"); err != nil {
		t.Fatal(err)
	}
	if batch, err := withoutConfig.claimEnvironmentBatch(ctx, "owner", "env"); err != nil || len(batch) != 0 {
		t.Fatal("unconfigured site claimed a HEDS report", err)
	}
	if count.Load() != 3 {
		t.Fatal("a revoked, unconfigured or unowned report reached the gateway", count.Load())
	}

	seed("report-subscribed", func(job, receipt document, _ *runtimeModelEC2Step) {
		for _, row := range []document{job, receipt} {
			row["subscribeId"], row["subSubscribeId"] = "subscription-top", "subscription-leaf"
		}
	})
	subscription := func(id, app, order string) {
		t.Helper()
		row, _ := json.Marshal(document{"appId": app, "subscriptionId": order, "subSubscriptionId": "subscription-leaf",
			"attributes": document{"service_project_id": "subscriber-project"}})
		if _, err := db.Exec(`INSERT INTO liveops_deployment_doc(family,id,payload) VALUES ($1,$2,$3)`, subscriptionFamily, id, row); err != nil {
			t.Fatal(err)
		}
	}
	subscription("foreign-order", "foreign", "subscription-top")
	subscription("wrong-order", "owner", "unrelated")
	report("owner", "report-subscribed")
	status("report-subscribed", "false", "")
	subscription("owned-order", "owner", "subscription-top")
	report("owner", "report-subscribed")
	status("report-subscribed", "true", "finished")
	if count.Load() != 4 {
		t.Fatal("subscription project was not resolved from its exact owned order", count.Load())
	}
}

func TestModelEC2ReportDoesNotRelaxStandaloneAgentGate(t *testing.T) {
	task := document{"ec2List": []any{map[string]any{"id": "instance", "host_name": "fixture", "ip_address": "192.0.2.55"}}}
	if _, err := standaloneEC2ReportRows(task, "enterprise", "registered-app"); err == nil {
		t.Fatal("standalone host reported without a verified node")
	}
	rows, err := ec2ReportRows(task, "enterprise", "registered-app", nil)
	if err != nil || len(rows) != 1 || rows[0].string("host_innerip") != "192.0.2.55" {
		t.Fatal("shared wire projection changed", err)
	}
}
