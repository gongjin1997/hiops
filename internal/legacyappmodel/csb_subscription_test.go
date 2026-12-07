package legacyappmodel

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func reportFixture(t *testing.T) *csbNativeFixture {
	t.Helper()
	f := newCSBNativeFixture(t)
	f.s.authorizeCSBStack = func(_ context.Context, _ *sql.Tx, actor, action string, _ bool) (bool, error) {
		return actor == "local" && action != "", nil
	}
	binding := subscriptionIngressBinding{Project: "env", AppID: "app", Actor: "local", Scope: csbSubscriptionScope, Service: "catalog"}
	f.s.provider.serviceIngress = []subscriptionIngressBinding{binding}
	f.reader.reports = map[string]*csbReportTarget{"catalog": {binding: "fixed-target", site: "https://reports.example.test/runtime", appID: "report-app", accountID: "issuer-account", key: "result"}}
	tx, err := f.s.db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	acct := document{"appId": "app", "id": "issuer-account", "project": "report-app", "enterprise": "enterprise", "account": "resource-owner", "credentialMode": "manual", "useCommission": "false", "sealedSecret": "fixture-only"}
	if err := saveDocument(t.Context(), tx, cloudAccountFamily, "issuer-account", acct); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	f.spec["orderId"] = "external-subject"
	f.spec["subscription"] = map[string]any{"type": "subscription", "trace": "synthetic-external-field", "attributes": map[string]any{
		"subscription_id": "root", "sub_subscription_id": "leaf", "resource_hrns": []any{map[string]any{"hrn": "synthetic-retained-field"}}}}
	if _, err := f.s.createCSBOrder(f.request, f.spec); err == nil {
		t.Fatal("ordinary session attached a foreign subscription")
	}
	f.request = f.request.WithContext(context.WithValue(f.request.Context(), subscriptionIdentityKey{}, binding))
	reply, err := f.s.createCSBOrder(f.request, f.spec)
	if err != nil {
		t.Fatal(err)
	}
	f.id = reply.Fields.string("stackId")
	f.task = resourceNetworkID("csb-create-ec2-v1", f.id)
	return f
}

func rejectAndPrepareCSBReport(t *testing.T, f *csbNativeFixture) *csbTerminalReport {
	t.Helper()
	call := f.advance(f.item())
	if call == nil {
		t.Fatal("no original compute handoff")
	}
	if err := f.s.finishNativeCSBWrite(t.Context(), f.reader, "app", *call, csbWriteResult{status: "rejected"}); err != nil {
		t.Fatal(err)
	}
	report, _, err := f.s.prepareCSBReport(t.Context(), "app", f.item())
	if err != nil || report == nil {
		t.Fatal("no terminal report", err)
	}
	return report
}

func TestCSBSubscriptionImmutableResultAndAccountScope(t *testing.T) {
	f := reportFixture(t)
	ctx := t.Context()
	report := rejectAndPrepareCSBReport(t, f)
	payload, err := decodeDocument(report.payload)
	if err != nil {
		t.Fatal(err)
	}
	item := payload.objects("data")[0]
	attrs := objectField(item, "attributes")
	hrns := attrs.objects("resource_hrns")
	if item.string("trace") != "synthetic-external-field" || attrs.string("status") != "2" || attrs.string("details") != "liveops deploy fail!" ||
		len(hrns) != 1 || hrns[0].string("resource_id") != f.id || hrns[0].string("hrn") != "synthetic-retained-field" {
		t.Fatal("original result shape or attribution missing")
	}
	stored := f.stored(resourceTaskFamily, report.task)
	execBody := objectField(stored, "execBody")
	raw, _ := json.Marshal(stored)
	if strings.Contains(string(raw), "synthetic-") || execBody.string("payload") == "" || execBody.string("subscription") == "" {
		t.Fatal("clear source or report on disk")
	}
	if _, err := f.s.openCSBReport("app", "foreign-order", "catalog", "terminal", execBody.string("payload")); err == nil {
		t.Fatal("opened another order's report")
	}
	next, _, err := f.s.prepareCSBReport(ctx, "app", f.item())
	if err != nil || next == nil || next.key != report.key || string(next.payload) != string(report.payload) {
		t.Fatal("changed terminal snapshot on re-claim", err)
	}
	if _, err := f.s.db.Exec(`UPDATE liveops_deployment_doc SET payload=jsonb_set(payload,'{account}','"different-owner"'::jsonb) WHERE family=$1 AND id='issuer-account'`, cloudAccountFamily); err != nil {
		t.Fatal(err)
	}
	if sent, err := f.s.startCSBReport(ctx, next); err != nil || sent {
		t.Fatal("new account reused prior token/subject", err)
	}
	if prepared, _, err := f.s.prepareCSBReport(ctx, "app", f.item()); err != nil || prepared != nil {
		t.Fatal("accepted replaced cloud account", err)
	}
}

func TestCSBSubscriptionSendGraceAndLateReceipt(t *testing.T) {
	f := reportFixture(t)
	ctx := t.Context()
	report := rejectAndPrepareCSBReport(t, f)
	if ok, err := f.s.startCSBReport(ctx, report); err != nil || !ok {
		t.Fatal("missing initial send", err)
	}
	if _, err := f.s.db.Exec(`UPDATE liveops_deployment_doc SET payload=jsonb_set(payload,'{csbReportSentAt}',to_jsonb($3::text)) WHERE family=$1 AND id=$2`, resourceOrderFamily, f.id, workerTimestamp(time.Now().Add(-time.Minute))); err != nil {
		t.Fatal(err)
	}
	if next, _, err := f.s.prepareCSBReport(ctx, "app", f.item()); next != nil || err != nil {
		t.Fatal("ambiguous send issued another call", err)
	}
	if f.stored(resourceOrderFamily, f.id).string("subscriptionReportStatus") != "unconfirmed" {
		t.Fatal("lost original handoff")
	}
	if err := f.s.finishCSBReport(ctx, report, "confirmed", 200); err != nil {
		t.Fatal(err)
	}
	o := f.stored(resourceOrderFamily, f.id)
	if o.string("subscriptionReportStatus") != "confirmed" || o.string("status") != "fail" || f.stored(resourceTaskFamily, report.task).string("reportAttempts") != "1" {
		t.Fatal("original late ack changed delivery or fulfillment identity")
	}
	if err := f.s.finishCSBReport(ctx, report, "rejected", 409); err != nil {
		t.Fatal(err)
	}
	if f.stored(resourceOrderFamily, f.id).string("subscriptionReportStatus") != "confirmed" {
		t.Fatal("duplicate late result replaced confirmation")
	}
}

func TestCSBSubscriptionVerifiesOriginalTerminalStep(t *testing.T) {
	f := reportFixture(t)
	_ = rejectAndPrepareCSBReport(t, f)
	if _, err := f.s.db.Exec(`UPDATE liveops_deployment_doc SET payload=jsonb_set(payload,'{status}','"running"'::jsonb) WHERE family=$1 AND id=$2`, resourceTaskFamily, f.task); err != nil {
		t.Fatal(err)
	}
	if call, _, err := f.s.prepareCSBReport(t.Context(), "app", f.item()); err != nil || call != nil {
		t.Fatal("inconsistent native summary led to external callback", err)
	}
}

func TestCSBSubscriptionTerminalDeliverySurvivesRemovingComputeWrites(t *testing.T) {
	f := reportFixture(t)
	original := rejectAndPrepareCSBReport(t, f)
	f.reader.writeScope = ""
	resumed, _, err := f.s.prepareCSBReport(t.Context(), "app", f.item())
	if err != nil || resumed == nil || resumed.key != original.key || string(resumed.payload) != string(original.payload) {
		t.Fatal("changing compute to read-only lost the separately bound terminal delivery", err)
	}
	f.reader.connection.ProviderApp = "unrelated-cloud"
	if later, _, err := f.s.prepareCSBReport(t.Context(), "app", f.item()); err != nil || later != nil {
		t.Fatal("an unrelated physical compute scope adopted a terminal report", err)
	}
}

func TestCSBSubscriptionAckEchoesAndHTTPContract(t *testing.T) {
	call := csbTerminalReport{root: "root", leaf: "leaf", key: "same-key", outcome: "success"}
	for _, row := range []struct{ raw, want string }{
		{"", "confirmed"}, {"OK", "confirmed"}, {`{"success":true,"data":{"subscriptionId":"root","sub_subscription_id":"leaf"}}`, "confirmed"},
		{`{"success":false}`, "rejected"}, {`{"code":202}`, "unconfirmed"},
		{`{"success":false,"data":[{"attributes":{"subSubscriptionId":"another"}}]}`, "unconfirmed"},
		{`{"success":true,"result":{"status":"2","sub_subscription_id":"leaf"}}`, "unconfirmed"},
		{`{"code":200,"errors":[]}`, "confirmed"}, {`{"success":true, "success":false}`, "unconfirmed"}, {"invalid", "unconfirmed"},
	} {
		if got := call.classifyCSBReceipt([]byte(row.raw)); got != row.want {
			t.Errorf("receipt %q = %q want %q", row.raw, got, row.want)
		}
	}
}

func TestCSBSubscriptionDroppedKeepAliveWriteIsNotReplayed(t *testing.T) {
	var posts atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, "ready")
			return
		}
		_, _ = io.Copy(io.Discard, r.Body)
		posts.Add(1)
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			conn.Close()
		}
	}))
	defer server.Close()
	client := server.Client()
	resp, err := client.Get(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	call := csbTerminalReport{actor: "actor", key: "key", root: "root", leaf: "leaf", payload: []byte(`{"data":[]}`),
		target: &csbReportTarget{key: "publish", appID: "app", cloud: &CloudRuntime{endpoint: server.URL, client: client}}}
	var reused atomic.Bool
	ctx := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) {
		if info.Reused {
			reused.Store(true)
		}
	}})
	status, code := call.send(ctx, "token-fixture")
	if !reused.Load() || posts.Load() != 1 || status != "unconfirmed" || code != 0 {
		t.Fatal("HTTP transport replayed or confirmed an ambiguous handoff", reused.Load(), posts.Load(), status, code)
	}
}

func TestCSBReportSourceAliasesAndWaitStates(t *testing.T) {
	for _, item := range []document{
		{"type": "subscription", "attributes": map[string]any{"subId": "a", "subscription_id": "b", "childSubId": "leaf"}},
		{"type": "subscription", "attributes": map[string]any{"subId": "a", "childSubId": "leaf", "resourceHrns": []any{"invalid"}}},
		{"type": "subscription", "attributes": map[string]any{"subId": "a", "childSubId": "leaf", "resourceHrns": []any{}, "resource_hrns": []any{}}},
	} {
		if _, err := parseCSBSubscription(item); err == nil {
			t.Fatal("ambiguous subscription accepted", item)
		}
	}
	sub, err := parseCSBSubscription(document{"type": "subscription", "attributes": map[string]any{"subId": "a", "childSubId": "b", "resourceHrns": []any{map[string]any{"name": "original"}}}})
	if err != nil {
		t.Fatal(err)
	}
	body, _ := buildCSBReportBody(sub, document{"stackName": "stack", "id": "owned"}, true, time.UnixMilli(3123))
	raw, err := decodeDocument(body)
	if err != nil {
		t.Fatal(err)
	}
	attr := objectField(raw.objects("data")[0], "attributes")
	if attr.string("subscription_id") != "a" || attr.string("sub_subscription_id") != "b" || attr.string("status") != "1" || attr.objects("resource_hrns")[0].string("time") != "3123" {
		t.Fatal("invalid original shapes")
	}
	if csbReportOutcome(document{"status": "stop", "providerPhase": csbFinished}) != "" || csbReportOutcome(document{"status": "fail", "providerPhase": csbSaveUnknown}) != "" {
		t.Fatal("reported a temporary or unknown outcome")
	}
}

func TestCSBReportHistoryOnlyRetainsHTTPObservation(t *testing.T) {
	template := func(stepStatus, legacy, raw string) document {
		return document{"taskId": "task", "opsId": "order", "taskType": csbReportKind, "status": stepStatus, "execBody": map[string]any{"pasStr": legacy},
			"execResult": map[string]any{"data": raw}}
	}
	for _, case_ := range []struct {
		v     document
		value string
	}{
		{template("success", "opaque-old-sealed", `{"code":"200","data":{"success":false,"detail":"private-previous-response"}}`), "200"},
		{template("running", "opaque-old-sealed", `{"code":"200"}`), ""},
		{template("success", "", `{"code":"200"}`), ""},
		{template("success", "opaque-old-sealed", `{"code":"201"}`), ""},
	} {
		result, err := projectESImportDocument(esImportKey{resourceTaskFamily, "task"}, case_.v)
		if err != nil || result.string(historicalReportHTTPStatus) != case_.value {
			t.Fatal("incorrect historical observation", err, result)
		}
		raw, _ := json.Marshal(result)
		if strings.Contains(string(raw), "opaque-old-sealed") || strings.Contains(string(raw), "private-previous-response") || result["subscriptionReportStatus"] != nil {
			t.Fatal("raw or native receipt leaked into history")
		}
	}
}
