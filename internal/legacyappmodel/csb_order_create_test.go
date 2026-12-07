package legacyappmodel

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type csbNativeFixture struct {
	t       *testing.T
	s       service
	reader  *CSBOrderReader
	id      string
	task    string
	request *http.Request
	spec    document
}

func newCSBNativeFixture(t *testing.T) *csbNativeFixture {
	t.Helper()
	db := modelDB(t)
	if _, err := db.Exec(ELBCreateReceiptSchema); err != nil {
		t.Fatal(err)
	}
	readers, err := DecodeCSBOrderReaders(`{"env":{"endpoint":"https://cloud.example.test/order","sourceApp":"old","providerApp":"external","detailKey":"read","token":"fixture","saveKey":"save","executeKey":"execute"}}`)
	if err != nil {
		t.Fatal(err)
	}
	s := service{db: db, provider: (*Provider)(nil).WithCSBOrderReader(readers["env"]), credentialKey: strings.Repeat("ac", 32), parameterEnvironment: "env",
		authorizeCSBStack: func(_ context.Context, _ *sql.Tx, actor, action string, stable bool) (bool, error) {
			return actor == "local" && action == CSBOrderPath && stable, nil
		}}
	r := httptest.NewRequest(http.MethodPost, CSBOrderPath, nil)
	r.Header.Set("appid", "app")
	r.Header.Set("userid", "local")
	in := document{"orderId": "client-order", "template": "stack", "version": "1", "macNum": "2", "macAliasName": "node", "rootPwd": "private-test-value"}
	out, err := s.createCSBOrder(r, in)
	if err != nil {
		t.Fatal(err)
	}
	id := out.Fields.string("stackId")
	return &csbNativeFixture{t, s, readers["env"], id, resourceNetworkID("csb-create-ec2-v1", id), r, in}
}

func (f *csbNativeFixture) item() environmentWork {
	f.t.Helper()
	at := workerTimestamp(time.Now())
	if _, err := f.s.db.Exec(`UPDATE liveops_deployment_doc SET payload=jsonb_set(payload,'{workerCheckedAt}',to_jsonb($3::text)) WHERE family=$1 AND id=$2`, resourceOrderFamily, f.id, at); err != nil {
		f.t.Fatal(err)
	}
	return environmentWork{id: f.id, actor: "local", claimAt: at}
}

func (f *csbNativeFixture) advance(item environmentWork) *csbOrderCall {
	f.t.Helper()
	call, err := f.s.prepareNativeCSB(f.t.Context(), f.reader, "app", item)
	if err != nil {
		f.t.Fatal(err)
	}
	return call
}

func (f *csbNativeFixture) stored(family, id string) document {
	f.t.Helper()
	var raw []byte
	if err := f.s.db.QueryRow("SELECT payload FROM liveops_deployment_doc WHERE family=$1 AND id=$2", family, id).Scan(&raw); err != nil {
		f.t.Fatal(err)
	}
	d, err := decodeDocument(raw)
	if err != nil {
		f.t.Fatal(err)
	}
	return d
}

func TestCSBOrderAdmissionPrivateIdentityAndFrozenSpec(t *testing.T) {
	f := newCSBNativeFixture(t)
	f.spec["macNum"] = json.Number("2")
	out, err := f.s.createCSBOrder(f.request, f.spec)
	if err != nil || out.Fields.string("stackId") != f.id {
		t.Fatalf("same intent changed identity: %v", err)
	}
	f.spec["rootPwd"] = "different-private-value"
	if _, err := f.s.createCSBOrder(f.request, f.spec); err == nil {
		t.Fatal("same ID accepted a different password")
	}
	if _, err := readCSBOrderSpec(document{"orderId": "one", "template": "t", "version": "v", "macNum": true, "macAliasName": "x"}); err == nil {
		t.Fatal("accepted boolean host count")
	}
	order := f.stored(resourceOrderFamily, f.id)
	step := f.stored(resourceTaskFamily, f.task)
	raw, _ := json.Marshal([]document{order, step})
	if strings.Contains(string(raw), "private-test-value") || objectField(step, "execBody").string("sealedCredential") == "" {
		t.Fatal("credentials not sealed at admission")
	}
	order["template"] = "changed"
	if _, err := f.s.csbSaveBody("app", order, step); err == nil {
		t.Fatal("accepted a changed stored template")
	}
	order["template"] = "stack"
	if _, err := f.s.csbSaveBody("foreign", order, step); err == nil {
		t.Fatal("opened another application's order credential")
	}
	body, err := f.s.csbSaveBody("app", order, step)
	if err != nil || !strings.Contains(string(body), "private-test-value") {
		t.Fatal("failed to open the accepted spec")
	}
}

func TestCSBOrderGraceAndOriginalLateReceipt(t *testing.T) {
	f := newCSBNativeFixture(t)
	ctx := t.Context()
	first := f.advance(f.item())
	if first == nil || first.phase != csbSaveSending {
		t.Fatal("expected a save handoff")
	}
	if call := f.advance(f.item()); call != nil {
		t.Fatal("repeated in-flight save")
	}
	age := func() {
		if _, err := f.s.db.Exec(`UPDATE liveops_deployment_doc SET payload=jsonb_set(payload,'{csbAttemptAt}',to_jsonb($3::text)) WHERE family=$1 AND id=$2`, resourceOrderFamily, f.id, workerTimestamp(time.Now().Add(-time.Minute))); err != nil {
			t.Fatal(err)
		}
		if f.advance(f.item()) != nil {
			t.Fatal("expired handoff issued another write")
		}
	}
	age()
	if f.stored(resourceOrderFamily, f.id).string("providerPhase") != csbSaveUnknown {
		t.Fatal("lost save not marked unconfirmed")
	}
	if err := f.s.finishNativeCSBWrite(ctx, f.reader, "app", *first, csbWriteResult{status: "accepted", receipt: "original-number"}); err != nil {
		t.Fatal(err)
	}
	next := f.advance(f.item())
	if next == nil || next.phase != csbExecuteSending || next.receipt != "original-number" {
		t.Fatal("failed to recover the original, delayed acceptance")
	}
	age()
	detail := f.advance(f.item())
	if detail == nil || detail.phase != csbExecuteUnknown || detail.receipt != "original-number" {
		t.Fatal("uncertain execute did not yield an owned read")
	}
	if err := f.s.finishNativeCSBWrite(ctx, f.reader, "app", *next, csbWriteResult{status: "accepted"}); err != nil {
		t.Fatal(err)
	}
	step := f.stored(resourceTaskFamily, f.task)
	if step.string("csbSaveStatus") != "accepted" || step.string("csbExecuteStatus") != "accepted" || objectField(step, "execBody").string("sealedCredential") != "" {
		t.Fatal("late execute receipt changed the save receipt or retained a credential")
	}
}

func TestCSBOrderOwnsSupplierNumberAcrossLocalApplications(t *testing.T) {
	f := newCSBNativeFixture(t)
	tx, err := f.s.db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	first := f.s.csbOwner("app", f.id, f.task)
	ok, err := claimCSBNumber(t.Context(), tx, f.reader, first, "shared")
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	copy := *f.reader
	copy.connection.SourceApp = "other-source"
	copy.scope = "different-local-binding"
	ok, err = claimCSBNumber(t.Context(), tx, &copy, f.s.csbOwner("other", f.id, f.task), "shared")
	if err != nil || ok {
		t.Fatal("another local application adopted a shared supplier order", err)
	}
	ok, err = csbOwnsNumber(t.Context(), tx, &copy, first, "shared")
	if err != nil || !ok {
		t.Fatal("lost original owner", err)
	}
	same := time.Now()
	a, err := reserveCSBStackName(t.Context(), tx, f.reader, first, same)
	if err != nil {
		t.Fatal(err)
	}
	b, err := reserveCSBStackName(t.Context(), tx, &copy, "other", same)
	if err != nil || a == b {
		t.Fatal("same site reused its millisecond name", err)
	}
}

func TestCSBOrderOutputsRequireOwnedCompleteNodeSet(t *testing.T) {
	outputs := document{"vm-a": map[string]any{"host-name": "node-a", "ip": "192.0.2.1", "root-key": "sensitive-do-not-persist"},
		"vm-b": map[string]any{"hostname": "node-b", "ip_address": "192.0.2.2", "id": "explicit-b"}}
	nodes := csbNodeOutputs("known", outputs)
	b, _ := json.Marshal(nodes)
	if len(nodes) != 2 || nodes[1].Instance != "explicit-b" || strings.Contains(string(b), "sensitive") {
		t.Fatal("clean node projection")
	}
	other := csbNodeOutputs("other", outputs)
	if nodes[0].Instance == other[0].Instance {
		t.Fatal("host-only identity is not bound to receipt")
	}
	outputs["vm-b"].(map[string]any)["host-name"] = "foreign"
	if csbNodeOutputs("known", outputs) != nil {
		t.Fatal("contradictory supplied host accepted")
	}
	delete(outputs["vm-b"].(map[string]any), "host-name")
	outputs["vm-b"].(map[string]any)["ip_address"] = "192.0.2.1"
	if csbNodeOutputs("known", outputs) != nil {
		t.Fatal("two outputs for the same address accepted")
	}
}

func TestCSBOrderNodeTimeoutPreservesAcceptedCompute(t *testing.T) {
	f := newCSBNativeFixture(t)
	ctx := t.Context()
	save := f.advance(f.item())
	if save == nil {
		t.Fatal("no save")
	}
	if err := f.s.finishNativeCSBWrite(ctx, f.reader, "app", *save, csbWriteResult{"accepted", "owned"}); err != nil {
		t.Fatal(err)
	}
	execute := f.advance(f.item())
	if execute == nil {
		t.Fatal("no execute")
	}
	if err := f.s.finishNativeCSBWrite(ctx, f.reader, "app", *execute, csbWriteResult{status: "accepted"}); err != nil {
		t.Fatal(err)
	}
	item := f.item()
	call := f.advance(item)
	if call == nil {
		t.Fatal("no detail")
	}
	if err := f.s.finishNativeCSBDetail(ctx, f.reader, "app", item, *call, csbOrderResult{status: "complete", outputs: 1}); err != nil {
		t.Fatal(err)
	}
	nodeStart := workerTimestamp(time.Now().Add(-time.Hour))
	if _, err := f.s.db.Exec(`UPDATE liveops_deployment_doc SET payload=jsonb_set(payload,'{csbNodeStartedAt}',to_jsonb($3::text)) WHERE family=$1 AND id=$2`, resourceOrderFamily, f.id, nodeStart); err != nil {
		t.Fatal(err)
	}
	if f.advance(f.item()) != nil {
		t.Fatal("expired incomplete hosts dispatched work")
	}
	order := f.stored(resourceOrderFamily, f.id)
	if order.string("providerPhase") != "csb-node-timeout" || order.string("providerJobId") != "owned" || f.stored(resourceTaskFamily, f.task).string("status") != "success" {
		t.Fatal("missing host metadata erased an accepted computation")
	}
}

func TestCSBOrderListUsesEnvironmentAndKeyset(t *testing.T) {
	f := newCSBNativeFixture(t)
	f.s.authorizeCSBStack = func(_ context.Context, _ *sql.Tx, actor, action string, _ bool) (bool, error) {
		return actor == "local" && action == CSBOrderPath, nil
	}
	for _, key := range []string{"order-two", "order-three"} {
		f.spec["orderId"] = key
		if _, err := f.s.createCSBOrder(f.request, f.spec); err != nil {
			t.Fatal(err)
		}
	}
	f.request.Header.Set("appid", "foreign")
	f.spec["orderId"] = "foreign-order"
	if _, err := f.s.createCSBOrder(f.request, f.spec); err != nil {
		t.Fatal(err)
	}
	f.request.Header.Set("appid", "app")
	f.request.URL.RawQuery = "limit=2"
	first, err := f.s.csbOrderPage(f.request)
	if err != nil {
		t.Fatal(err)
	}
	list := first["orders"].([]document)
	if len(list) != 2 || list[0].string("orderId") != "order-three" || list[1].string("orderId") != "order-two" ||
		first["canCreate"] != true || first["canControl"] != false || first["configured"] != true {
		t.Fatal("incorrect environment page or actions")
	}
	cursor := first.string("nextCursor")
	if cursor == "" {
		t.Fatal("missing next page")
	}
	f.request.URL.RawQuery = "limit=2&before=" + cursor
	f.request.Header.Set("userid", "viewer")
	next, err := f.s.csbOrderPage(f.request)
	if err != nil {
		t.Fatal(err)
	}
	rest := next["orders"].([]document)
	if len(rest) != 1 || rest[0].string("orderId") != "client-order" || next.string("nextCursor") != "" || next["canCreate"] != false || next["canControl"] != false {
		t.Fatal("keyset or viewer actions incorrect")
	}
	raw, _ := json.Marshal(append(list, rest...))
	if strings.Contains(string(raw), "foreign") || strings.Contains(string(raw), "rootPwd") || strings.Contains(string(raw), "execBody") {
		t.Fatal("list disclosed a private or foreign field")
	}
	for _, q := range []string{"limit=0", "before=text", "before=2&before=1", "limit=1&limit=2"} {
		f.request.URL.RawQuery = q
		if _, err := f.s.csbOrderPage(f.request); err == nil {
			t.Fatal("invalid cursor accepted", q)
		}
	}
}

func TestCSBOrderSiteAliasesAndWriteRegistration(t *testing.T) {
	template := "https://Example.test:443/order"
	base := map[string]string{"endpoint": template, "method": "POST", "sourceApp": "source", "providerApp": "runtime", "detailKey": "detail", "token": "credential", "saveKey": "save", "executeKey": "execute"}
	decode := func() (map[string]*CSBOrderReader, error) {
		raw, _ := json.Marshal(map[string]any{"env": base})
		return DecodeCSBOrderReaders(string(raw))
	}
	registered, err := decode()
	if err != nil {
		t.Fatal(err)
	}
	base["endpoint"] = "https://example.test/order"
	other, err := decode()
	if err != nil {
		t.Fatal(err)
	}
	if csbResourceKey(registered["env"], "order", "one") != csbResourceKey(other["env"], "order", "one") {
		t.Fatal("canonical aliases could claim the same supplier order twice")
	}
	delete(base, "executeKey")
	if _, err := decode(); err == nil {
		t.Fatal("one write key accepted")
	}
	delete(base, "saveKey")
	readers, err := decode()
	if err != nil || readers["env"].writeScope != "" {
		t.Fatal("old read-only registration unexpectedly enabled writes")
	}
}
