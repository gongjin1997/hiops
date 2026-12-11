package app_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"github.com/lib/pq"
	"hiops/internal/approval"
	auditpkg "hiops/internal/audit"
	"hiops/internal/cmdb"
	"hiops/internal/configcenter"

	"hiops/internal/httpx"

	"hiops/internal/cmdb/host"
	"hiops/internal/delivery/wire"
	"hiops/internal/iam/perm"
	"hiops/internal/ops"
	"hiops/internal/outbound"
	"hiops/internal/software"
	"hiops/internal/store"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

// --- from approval_center_test.go ---
// simulatedPublicWebhookTarget maps a public documentation IP (93.184.216.34:<port>) to an
// in-process httptest.Server while keeping the REAL outbound.NewSafeOutboundClient
// (real CheckRedirect blocking redirects and real SafeOutboundDialContext for all other IPs).
func simulatedPublicWebhookTarget(t *testing.T, srv *httptest.Server, timeout time.Duration) (string, *approval.WebhookHTTPConfig) {
	t.Helper()
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	_, port, err := net.SplitHostPort(u.Host)
	if err != nil {
		t.Fatal(err)
	}
	publicHostPort := net.JoinHostPort("93.184.216.34", port)
	client := outbound.NewSafeOutboundClient(timeout, true, false)
	realDial := client.Transport.(*http.Transport).DialContext
	client.Transport.(*http.Transport).DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if addr == publicHostPort {
			return (&net.Dialer{Timeout: timeout}).DialContext(ctx, network, u.Host)
		}
		return realDial(ctx, network, addr)
	}
	return "http://" + publicHostPort, &approval.WebhookHTTPConfig{
		// Leave ValidateURL nil so REAL outbound.CheckStrictOutboundURLPolicy always executes!
		Client: client,
	}
}

func TestApprovalCenterAllFourTypesSoDPoliciesAndNotifications(t *testing.T) {
	db := openTestDB(t)
	s, err := New(context.Background(), db, Options{
		AdminPassword: "ApprAdmin-Pass!2026",
		Delivery:      wire.Options{CredentialKey: strings.Repeat("3c", 32)},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Local webhook receiver verifying 方案 5.7 HMAC-SHA256 signatures on async deliveries.
	const webhookSecret = "approval-center-hmac-secret-2026"
	var whMu sync.Mutex
	var whEvents []map[string]any
	var whSigOK int
	whSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		validSig := httpx.VerifyHiopsHMACSHA256(r, body, webhookSecret)
		var payload map[string]any
		_ = json.Unmarshal(body, &payload)
		whMu.Lock()
		whEvents = append(whEvents, payload)
		if validSig {
			whSigOK++
		}
		whMu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer whSrv.Close()

	publicURL, whCfg := simulatedPublicWebhookTarget(t, whSrv, 3*time.Second)
	s.SetApprovalWebhookHTTP(whCfg)
	h := s.Handler(nil)

	admin1 := identityCookie(identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
		"username": "admin", "password": "ApprAdmin-Pass!2026",
	}, nil, 200, nil))

	provision := func(user, role string) (string, *http.Cookie) {
		var created struct {
			Account struct{ ID string }
		}
		identityRequest(t, h, "POST", "/api/v1/accounts", map[string]any{
			"username": user, "name": user, "initialPassword": "ApprUser!2026", "mustChangePassword": false,
		}, admin1, 201, &created)
		identityRequest(t, h, "POST", "/api/v1/environments/main/bindings", map[string]any{
			"subjectType": "user", "subjectId": created.Account.ID, "role": role, "scopeType": "environment",
		}, admin1, 201, nil)
		c := identityCookie(identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
			"username": user, "password": "ApprUser!2026",
		}, nil, 200, nil))
		return created.Account.ID, c
	}

	opID, opCookie := provision("appr-op", perm.RoleEnvOperator)
	_, admin2 := provision("appr-admin2", perm.RoleEnvAdmin)

	// Configure webhook notification channel & high-risk approval policy for command.run & stack.command.
	var saveChannelsResp struct {
		Items []approval.ApprovalChannelView `json:"items"`
	}
	identityRequest(t, h, "PUT", "/api/v1/environments/main/approval-channels", map[string]any{
		"items": []map[string]any{
			{"kind": "in_app", "name": "站内待办", "enabled": true},
			{"kind": "webhook", "name": "测试通知钩子", "target": publicURL + "/hook?src=hiops", "secret": webhookSecret, "enabled": true},
		},
	}, admin1, 200, &saveChannelsResp)
	for _, ch := range saveChannelsResp.Items {
		if ch.Secret != "" {
			t.Fatalf("webhook channel secret must never be echoed in response: %+v", ch)
		}
		if ch.Kind == "webhook" && !ch.HasSecret {
			t.Fatalf("expected hasSecret=true for webhook channel: %+v", ch)
		}
	}

	var policiesResp struct {
		Items []approval.ApprovalPolicyView `json:"items"`
	}
	identityRequest(t, h, "GET", "/api/v1/environments/main/approval-policies", nil, admin1, 200, &policiesResp)
	if len(policiesResp.Items) != 6 {
		t.Fatalf("expected 6 high-risk approval policies, got %d", len(policiesResp.Items))
	}
	identityRequest(t, h, "PUT", "/api/v1/environments/main/approval-policies/command.run", map[string]any{
		"enabled": true, "ttlHours": 12,
	}, admin1, 200, nil)

	// =========================================================================
	// 1. High-risk operations: submit, approve, consume once, reject, revoke!
	// =========================================================================
	var risk1 struct {
		ID string `json:"id"`
	}
	identityRequest(t, h, "POST", "/api/v1/environments/main/approvals/operation-risk", map[string]any{
		"operation": "command.run", "resource": "host-prod-01", "reason": "紧急排查重启服务",
	}, opCookie, 201, &risk1)

	// Summary shows 1 pending for admin2, 0 for op (SoD!), and myPending=1 for op.
	var sumAdmin, sumOp struct {
		PendingForMe int            `json:"pendingForMe"`
		MyPending    int            `json:"myPending"`
		ByType       map[string]int `json:"byType"`
	}
	identityRequest(t, h, "GET", "/api/v1/environments/main/approvals/summary", nil, admin2, 200, &sumAdmin)
	identityRequest(t, h, "GET", "/api/v1/environments/main/approvals/summary", nil, opCookie, 200, &sumOp)
	if sumAdmin.PendingForMe != 1 || sumOp.PendingForMe != 0 || sumOp.MyPending != 1 {
		t.Fatalf("unexpected summaries: admin=%+v op=%+v", sumAdmin, sumOp)
	}
	// Empty reason rejected (422).
	identityRequest(t, h, "POST", "/api/v1/environments/main/approvals/operation_risk/"+risk1.ID+"/decision", map[string]any{
		"action": "approve", "reason": "   ",
	}, admin2, 422, nil)
	// Self-approval by requester rejected (403).
	var riskSelf struct{ ID string }
	identityRequest(t, h, "POST", "/api/v1/environments/main/approvals/operation-risk", map[string]any{
		"operation": "command.run", "resource": "host-prod-02", "reason": "管理员自申自批检验",
	}, admin1, 201, &riskSelf)
	identityRequest(t, h, "POST", "/api/v1/environments/main/approvals/operation_risk/"+riskSelf.ID+"/decision", map[string]any{
		"action": "approve", "reason": "尝试自批",
	}, admin1, 403, nil)
	// Applicant revokes own pending high-risk request!
	identityRequest(t, h, "POST", "/api/v1/environments/main/approvals/operation_risk/"+riskSelf.ID+"/decision", map[string]any{
		"action": "revoke", "reason": "取消本次执行",
	}, admin1, 200, nil)

	// Peer admin2 approves risk1 -> one-time consumption succeeds ONCE, second attempt fails!
	identityRequest(t, h, "POST", "/api/v1/environments/main/approvals/operation_risk/"+risk1.ID+"/decision", map[string]any{
		"action": "approve", "reason": "已核对变更窗口，批准执行",
	}, admin2, 200, nil)
	tx, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	consumedID, err := approval.CheckAndConsumeHighRiskOrderTx(context.Background(), tx, "main", opID, "command.run", "host-prod-01", risk1.ID)
	if err != nil || consumedID != risk1.ID {
		tx.Rollback()
		t.Fatalf("first high-risk consumption failed: id=%q err=%v", consumedID, err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	tx2, _ := db.BeginTx(context.Background(), nil)
	if _, err := approval.CheckAndConsumeHighRiskOrderTx(context.Background(), tx2, "main", opID, "command.run", "host-prod-01", risk1.ID); err == nil {
		tx2.Rollback()
		t.Fatal("expected second consumption of same high-risk order to fail")
	}
	tx2.Rollback()

	// Reject a high-risk order + revoke an approved unconsumed order
	var riskReject, riskRevoke struct{ ID string }
	identityRequest(t, h, "POST", "/api/v1/environments/main/approvals/operation-risk", map[string]any{
		"operation": "stack.command", "resource": "stack-1", "reason": "待驳回测试",
	}, opCookie, 201, &riskReject)
	identityRequest(t, h, "POST", "/api/v1/environments/main/approvals/operation_risk/"+riskReject.ID+"/decision", map[string]any{
		"action": "reject", "reason": "未在维护窗口内",
	}, admin2, 200, nil)

	identityRequest(t, h, "POST", "/api/v1/environments/main/approvals/operation-risk", map[string]any{
		"operation": "template.script", "resource": "tpl-1", "reason": "批准后撤销测试",
	}, opCookie, 201, &riskRevoke)
	identityRequest(t, h, "POST", "/api/v1/environments/main/approvals/operation_risk/"+riskRevoke.ID+"/decision", map[string]any{
		"action": "approve", "reason": "批准",
	}, admin2, 200, nil)
	identityRequest(t, h, "POST", "/api/v1/environments/main/approvals/operation_risk/"+riskRevoke.ID+"/decision", map[string]any{
		"action": "revoke", "reason": "发现异常撤销授权",
	}, admin2, 200, nil)

	// =========================================================================
	// 2. Changes: approve, reject, and accept (with SoD)!
	// =========================================================================
	if _, err := db.Exec(`
INSERT INTO release_change_plans(id,project_id,requester,intent_key,fingerprint,spec,state,revision)
VALUES
 ('chg-appr-1','main','initial-admin','ik-1','fp-1','{"name":"生产变更一","application":"order","environment":"production","rationale":"发布新版本"}','submitted',1),
 ('chg-appr-2','main','initial-admin','ik-2','fp-2','{"name":"生产变更二","application":"order","environment":"production","rationale":"待驳回"}','submitted',1)`); err != nil {
		t.Fatal(err)
	}
	identityRequest(t, h, "POST", "/api/v1/environments/main/approvals/change/chg-appr-1/decision", map[string]any{
		"action": "approve", "reason": "自批", "revision": 1,
	}, admin1, 403, nil)
	identityRequest(t, h, "POST", "/api/v1/environments/main/approvals/change/chg-appr-1/decision", map[string]any{
		"action": "approve", "reason": "方案核验通过", "revision": 1,
	}, admin2, 200, nil)
	identityRequest(t, h, "POST", "/api/v1/environments/main/approvals/change/chg-appr-2/decision", map[string]any{
		"action": "reject", "reason": "缺少回滚预案", "revision": 1,
	}, admin2, 200, nil)
	if _, err := db.Exec(`UPDATE release_change_plans SET state='review' WHERE id='chg-appr-1'`); err != nil {
		t.Fatal(err)
	}
	identityRequest(t, h, "POST", "/api/v1/environments/main/approvals/change/chg-appr-1/decision", map[string]any{
		"action": "accept", "reason": "自行验收",
	}, admin1, 403, nil)
	identityRequest(t, h, "POST", "/api/v1/environments/main/approvals/change/chg-appr-1/decision", map[string]any{
		"action": "accept", "reason": "拨测与指标正常，验收通过",
	}, admin2, 200, nil)

	// =========================================================================
	// 3. Workflow checkpoints: approve & reject (with SoD)!
	// =========================================================================
	if _, err := db.Exec(`
INSERT INTO flow_templates(project_id,id,name,revision) VALUES('main','ft-1','生产发布编排',1);
INSERT INTO flow_versions(project_id,template,revision,spec) VALUES('main','ft-1',1,'{"name":"生产发布编排","steps":[{"key":"gate1","kind":"checkpoint"}]}');
INSERT INTO flow_runs(project_id,id,template,revision,owner_id,state,intent_key,fingerprint) VALUES
 ('main','run-1','ft-1',1,'initial-admin','running','fik-1','ffp-1'),
 ('main','run-2','ft-1',1,'initial-admin','running','fik-2','ffp-2');
INSERT INTO flow_steps(project_id,run_id,key,kind,state,reason) VALUES
 ('main','run-1','gate1','checkpoint','waiting','等待人工放行'),
 ('main','run-2','gate1','checkpoint','waiting','等待人工放行');`); err != nil {
		t.Fatal(err)
	}
	identityRequest(t, h, "POST", "/api/v1/environments/main/approvals/checkpoint/run-1:gate1/decision", map[string]any{
		"action": "approve", "reason": "自批检查点",
	}, admin1, 403, nil)
	identityRequest(t, h, "POST", "/api/v1/environments/main/approvals/checkpoint/run-1:gate1/decision", map[string]any{
		"action": "approve", "reason": "灰度正常，放行检查点",
	}, admin2, 200, nil)
	identityRequest(t, h, "POST", "/api/v1/environments/main/approvals/checkpoint/run-2:gate1/decision", map[string]any{
		"action": "reject", "reason": "告警未恢复，驳回放行",
	}, admin2, 200, nil)

	// =========================================================================
	// 4. Resource requests: approve, reject, and revoke (with SoD)!
	// =========================================================================
	if _, err := db.Exec(`
INSERT INTO cmdb_inventory_groups(project_id,id,tree,name) VALUES('main','bg-1','business','核心业务'),('main','rg-1','resource','生产池');
INSERT INTO cmdb_inventory_models(project_id,id,name,fields) VALUES('main','mod-host','主机','[]');
INSERT INTO cmdb_inventory_assets(project_id,id,model_id,name,external_key,environment,business_group,resource_group,attrs) VALUES
 ('main','asset-1','mod-host','app-node-01','ext-1','production','bg-1','rg-1','{}'),
 ('main','asset-2','mod-host','app-node-02','ext-2','production','bg-1','rg-1','{}');
INSERT INTO approval_resource_requests(project_id,id,asset_id,requester,purpose,state,actor,reason) VALUES
 ('main','req-1','asset-1','initial-admin','扩容使用','requested','initial-admin','扩容使用'),
 ('main','req-2','asset-2','initial-admin','测试申请','requested','initial-admin','测试申请');`); err != nil {
		t.Fatal(err)
	}
	identityRequest(t, h, "POST", "/api/v1/environments/main/approvals/resource_request/req-1/decision", map[string]any{
		"action": "approve", "reason": "自批资源",
	}, admin1, 403, nil)
	identityRequest(t, h, "POST", "/api/v1/environments/main/approvals/resource_request/req-1/decision", map[string]any{
		"action": "approve", "reason": "批准分配",
	}, admin2, 200, nil)
	identityRequest(t, h, "POST", "/api/v1/environments/main/approvals/resource_request/req-2/decision", map[string]any{
		"action": "reject", "reason": "预算未批",
	}, admin2, 200, nil)

	// =========================================================================
	// 5. Unified query & in-app/async signed webhook notifications check!
	// =========================================================================
	var doneResp struct {
		Items        []approval.ApprovalItem `json:"items"`
		PendingCount int                     `json:"pendingCount"`
	}
	identityRequest(t, h, "GET", "/api/v1/environments/main/approvals?tab=done", nil, admin2, 200, &doneResp)
	typesSeen := map[string]bool{}
	for _, it := range doneResp.Items {
		typesSeen[it.Type] = true
	}
	for _, wantType := range []string{approval.ApprovalTypeRisk, approval.ApprovalTypeChange, approval.ApprovalTypeCheckpoint, approval.ApprovalTypeResourceRequest} {
		if !typesSeen[wantType] {
			t.Fatalf("unified approvals list missing type %s: %+v", wantType, doneResp.Items)
		}
	}

	var notifs struct {
		Items []approval.ApprovalNotificationView `json:"items"`
	}
	identityRequest(t, h, "GET", "/api/v1/environments/main/approvals/notifications?unread=true", nil, opCookie, 200, &notifs)
	if len(notifs.Items) == 0 {
		t.Fatal("expected requester to receive in-app approval decision notifications")
	}
	identityRequest(t, h, "POST", "/api/v1/environments/main/approvals/notifications/"+notifs.Items[0].ID+"/read", nil, opCookie, 200, nil)

	// Before the background worker runs, zero webhooks should have been sent synchronously.
	whMu.Lock()
	syncCount := len(whEvents)
	whMu.Unlock()
	if syncCount != 0 {
		t.Fatalf("expected zero synchronous webhook calls during approval HTTP handlers, got %d", syncCount)
	}

	// Drain queued webhook deliveries via the async worker.
	for i := 0; i < 64; i++ {
		worked, werr := s.ApprovalService().ProcessPendingWebhookDelivery(context.Background())
		if werr != nil {
			t.Fatalf("ProcessPendingApprovalWebhook failed: %v", werr)
		}
		if !worked {
			break
		}
	}
	whMu.Lock()
	whCount := len(whEvents)
	sigCount := whSigOK
	whMu.Unlock()
	if whCount == 0 || sigCount != whCount {
		t.Fatalf("expected all async webhooks delivered with valid HMAC-SHA256 signatures, events=%d sigOK=%d", whCount, sigCount)
	}
	var deliveries struct {
		Items []approval.WebhookDeliveryView `json:"items"`
	}
	identityRequest(t, h, "GET", "/api/v1/environments/main/approval-channels/deliveries?status=delivered", nil, admin1, 200, &deliveries)
	if len(deliveries.Items) != whCount {
		t.Fatalf("expected %d delivered records in approval_webhook_deliveries, got %d", whCount, len(deliveries.Items))
	}
}

func TestApprovalWebhookSSRFRedirectAsyncRetryAndHMAC(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	s, err := New(ctx, db, Options{
		AdminPassword: "ApprSSRF-Pass!2026",
		Delivery:      wire.Options{CredentialKey: strings.Repeat("4d", 32)},
	})
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler(nil)
	admin := identityCookie(identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
		"username": "admin", "password": "ApprSSRF-Pass!2026",
	}, nil, 200, nil))

	// 1. Save-time SSRF protection (production strict policy): loopback, metadata, and private IPs MUST be rejected!
	for _, blockedURL := range []string{
		"http://127.0.0.1:8080/hook",
		"http://[::1]:8080/hook",
		"http://169.254.169.254/latest/meta-data/",
		"http://10.0.0.12/internal-hook",
		"http://192.168.1.10/hook",
		"file:///etc/passwd",
	} {
		identityRequest(t, h, "PUT", "/api/v1/environments/main/approval-channels", map[string]any{
			"items": []map[string]any{
				{"kind": "webhook", "name": "blocked", "target": blockedURL, "enabled": true},
			},
		}, admin, 422, nil)
	}

	// 2. Send-time SSRF protection: even if loopback/metadata rows exist directly in DB,
	// the async worker MUST reject them at send time and record the failure!
	if _, err := db.ExecContext(ctx, `
INSERT INTO approval_webhook_deliveries
 (id, project_id, channel_id, approval_type, approval_id, event, target_url, payload, status, attempts, max_attempts, next_attempt_at)
VALUES
 ('awhd-ssrf-loop', 'main', 'ch-ssrf', 'operation_risk', 'ord-1', 'approval.submitted', 'http://127.0.0.1:1/hook', '{}'::jsonb, 'pending', 0, 5, now()),
 ('awhd-ssrf-meta', 'main', 'ch-ssrf', 'operation_risk', 'ord-2', 'approval.submitted', 'http://169.254.169.254/latest/meta-data/', '{}'::jsonb, 'pending', 0, 5, now())`); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		worked, werr := s.ApprovalService().ProcessPendingWebhookDelivery(ctx)
		if werr != nil || !worked {
			t.Fatalf("expected worker to process SSRF-blocked row %d: worked=%v err=%v", i, worked, werr)
		}
	}
	for _, id := range []string{"awhd-ssrf-loop", "awhd-ssrf-meta"} {
		var status, lastErr string
		var attempts int
		if err := db.QueryRowContext(ctx, `SELECT status, attempts, last_error FROM approval_webhook_deliveries WHERE id=$1`, id).
			Scan(&status, &attempts, &lastErr); err != nil {
			t.Fatal(err)
		}
		if status != approval.WebhookDeliveryPending || attempts != 1 || !strings.Contains(lastErr, "出站安全策略") {
			t.Fatalf("expected send-time SSRF rejection recorded for %s: status=%s attempts=%d err=%q", id, status, attempts, lastErr)
		}
	}
	// Clear those two rows so subsequent worker calls process our redirect & hanging tests cleanly.
	if _, err := db.ExecContext(ctx, `DELETE FROM approval_webhook_deliveries WHERE id IN ('awhd-ssrf-loop','awhd-ssrf-meta')`); err != nil {
		t.Fatal(err)
	}

	// 3. Redirect-to-private AND hanging-target behavior with REAL CheckRedirect + async retry!
	hangRelease := make(chan struct{})
	defer close(hangRelease)
	internalHit := false
	internalSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		internalHit = true
		w.WriteHeader(http.StatusOK)
	}))
	defer internalSrv.Close()

	testSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redirect-private":
			http.Redirect(w, r, "http://10.0.0.5/secret", http.StatusFound)
		case "/redirect-loopback":
			http.Redirect(w, r, internalSrv.URL+"/secret", http.StatusFound)
		case "/hang":
			select {
			case <-hangRelease:
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
			}
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer testSrv.Close()

	publicURL, whCfg := simulatedPublicWebhookTarget(t, testSrv, 250*time.Millisecond)
	s.SetApprovalWebhookHTTP(whCfg)

	var saveAutoResp struct {
		Items []approval.ApprovalChannelView `json:"items"`
	}
	identityRequest(t, h, "PUT", "/api/v1/environments/main/approval-channels", map[string]any{
		"items": []map[string]any{
			{"id": "ch-redir-priv", "kind": "webhook", "name": "跳转内网", "target": publicURL + "/redirect-private?access_token=top-secret-1", "enabled": true},
			{"id": "ch-redir-loop", "kind": "webhook", "name": "跳转回环", "target": publicURL + "/redirect-loopback?access_token=top-secret-2", "enabled": true},
			{"id": "ch-hang", "kind": "webhook", "name": "挂起目标", "target": publicURL + "/hang?access_token=top-secret-3", "enabled": true},
		},
	}, admin, 200, &saveAutoResp)
	// Audit §4.1a: auto-generated webhook secrets are displayed ONCE on initial creation.
	for _, ch := range saveAutoResp.Items {
		if !ch.HasSecret || ch.Secret != "" || len(ch.GeneratedSecret) != 64 {
			t.Fatalf("expected one-time 64-hex generatedSecret on auto-created webhook channel: %+v", ch)
		}
	}
	// Subsequent GET must NEVER expose secret or generatedSecret.
	var listAdminResp struct {
		Items []approval.ApprovalChannelView `json:"items"`
	}
	identityRequest(t, h, "GET", "/api/v1/environments/main/approval-channels", nil, admin, 200, &listAdminResp)
	for _, ch := range listAdminResp.Items {
		if ch.Secret != "" || ch.GeneratedSecret != "" {
			t.Fatalf("GET /approval-channels leaked secret: %+v", ch)
		}
		if !strings.Contains(ch.Target, "access_token=") {
			t.Fatalf("env_admin should see full unmasked webhook target URL, got %+v", ch)
		}
	}
	// Subsequent PUT without rotating secret preserves existing secret and does NOT emit generatedSecret.
	var reSaveResp struct {
		Items []approval.ApprovalChannelView `json:"items"`
	}
	identityRequest(t, h, "PUT", "/api/v1/environments/main/approval-channels", map[string]any{
		"items": []map[string]any{
			{"id": "ch-redir-priv", "kind": "webhook", "name": "跳转内网", "target": publicURL + "/redirect-private?access_token=top-secret-1", "enabled": true},
			{"id": "ch-redir-loop", "kind": "webhook", "name": "跳转回环", "target": publicURL + "/redirect-loopback?access_token=top-secret-2", "enabled": true},
			{"id": "ch-hang", "kind": "webhook", "name": "挂起目标", "target": publicURL + "/hang?access_token=top-secret-3", "enabled": true},
		},
	}, admin, 200, &reSaveResp)
	for _, ch := range reSaveResp.Items {
		if ch.GeneratedSecret != "" || ch.Secret != "" || !ch.HasSecret {
			t.Fatalf("re-saving existing webhook channel must preserve secret without re-echoing: %+v", ch)
		}
	}

	// Submit approval — MUST return immediately despite hanging webhook target!
	start := time.Now()
	var created struct{ ID string }
	identityRequest(t, h, "POST", "/api/v1/environments/main/approvals/operation-risk", map[string]any{
		"operation": "command.run", "resource": "host-async-01", "reason": "验证异步与重定向拦截",
	}, admin, 201, &created)
	if elapsed := time.Since(start); elapsed > 1*time.Second {
		t.Fatalf("approval submit must not block on hanging webhook, took %v", elapsed)
	}

	// Process all 3 queued deliveries asynchronously.
	for i := 0; i < 3; i++ {
		worked, werr := s.ApprovalService().ProcessPendingWebhookDelivery(ctx)
		if werr != nil || !worked {
			t.Fatalf("expected worker to process delivery %d: worked=%v err=%v", i, worked, werr)
		}
	}
	if internalHit {
		t.Fatal("redirect to loopback/internal target MUST NOT be followed")
	}

	var deliveriesResp struct {
		Items []approval.WebhookDeliveryView `json:"items"`
	}
	identityRequest(t, h, "GET", "/api/v1/environments/main/approval-channels/deliveries", nil, admin, 200, &deliveriesResp)
	if len(deliveriesResp.Items) != 3 {
		t.Fatalf("expected 3 delivery records, got %d", len(deliveriesResp.Items))
	}
	for _, d := range deliveriesResp.Items {
		if d.Status != approval.WebhookDeliveryPending || d.Attempts != 1 || d.LastError == "" {
			t.Fatalf("expected failed delivery scheduled for backoff retry: %+v", d)
		}
		if !d.NextAttemptAt.After(time.Now().Add(2 * time.Second)) {
			t.Fatalf("expected nextAttemptAt backed off into future: %+v", d)
		}
		if (d.ChannelID == "ch-redir-priv" || d.ChannelID == "ch-redir-loop") && !strings.Contains(d.LastError, "重定向") {
			t.Fatalf("expected redirect rejection error for %s, got %q", d.ChannelID, d.LastError)
		}
		if !strings.Contains(d.TargetURL, "access_token=") {
			t.Fatalf("env_admin should see full delivery targetUrl, got %q", d.TargetURL)
		}
	}

	// Audit §4.1b: read-only roles (env_viewer / env_operator without env.policy:write) MUST see masked URLs (query stripped).
	viewer := grantProjectionUser(t, h, admin, "main", "wh-mask-viewer", "viewer")
	viewerCookie := loginProjectionUser(t, h, viewer.Username)
	var viewerChannels struct {
		Items []approval.ApprovalChannelView `json:"items"`
	}
	identityRequest(t, h, "GET", "/api/v1/environments/main/approval-channels", nil, viewerCookie, 200, &viewerChannels)
	for _, ch := range viewerChannels.Items {
		if strings.Contains(ch.Target, "access_token") || strings.Contains(ch.Target, "?") {
			t.Fatalf("env_viewer leaked webhook token query in channel target: %q", ch.Target)
		}
		if !strings.HasPrefix(ch.Target, publicURL+"/") {
			t.Fatalf("masked webhook channel target lost scheme/host/path: %q", ch.Target)
		}
	}
	var viewerDeliveries struct {
		Items []approval.WebhookDeliveryView `json:"items"`
	}
	identityRequest(t, h, "GET", "/api/v1/environments/main/approval-channels/deliveries", nil, viewerCookie, 200, &viewerDeliveries)
	if len(viewerDeliveries.Items) != 3 {
		t.Fatalf("expected 3 viewer delivery records, got %d", len(viewerDeliveries.Items))
	}
	for _, d := range viewerDeliveries.Items {
		if strings.Contains(d.TargetURL, "access_token") || strings.Contains(d.TargetURL, "?") {
			t.Fatalf("env_viewer leaked webhook token query in delivery targetUrl: %q", d.TargetURL)
		}
		if !strings.HasPrefix(d.TargetURL, publicURL+"/") {
			t.Fatalf("masked webhook delivery targetUrl lost scheme/host/path: %q", d.TargetURL)
		}
	}

	// Issue 11: Empty CredentialKey MUST fail explicitly (never generate ephemeral master keys).
	if _, err := ops.EnsureNodeScriptSigningKey(ctx, db, "", "main", "missing-node"); err == nil || !strings.Contains(err.Error(), "HIOPS_SECURITY_CREDENTIAL_KEY_FILE") {
		t.Fatalf("expected EnsureNodeScriptSigningKey with empty CredentialKey to fail explicitly, got %v", err)
	}
	noKeySrv, err := New(ctx, openTestDB(t), Options{AdminPassword: "NoKey-Pass!2026"})
	if err != nil {
		t.Fatal(err)
	}
	noKeySrv.SetApprovalWebhookHTTP(whCfg)
	noKeyH := noKeySrv.Handler(nil)
	noKeyAdmin := identityCookie(identityRequest(t, noKeyH, "POST", "/api/v1/login", map[string]string{
		"username": "admin", "password": "NoKey-Pass!2026",
	}, nil, 200, nil))
	identityRequest(t, noKeyH, "PUT", "/api/v1/environments/main/approval-channels", map[string]any{
		"items": []map[string]any{{"kind": "webhook", "name": "无密钥测试", "target": publicURL + "/nokey", "enabled": true}},
	}, noKeyAdmin, 500, nil)
}

// --- from audit_consolidation_test.go ---
func TestAuditConsolidationCrossDomainSigningSearchAndMigration(t *testing.T) {
	ctx := context.Background()
	db := environmentTestDB(t)

	signer, err := auditpkg.ParseAuditSigner("p405-audit-hmac-secret-key-0123456789", false, "")
	if err != nil {
		t.Fatal(err)
	}
	auditpkg.SetActiveAuditSigner(signer)
	t.Cleanup(func() { auditpkg.SetActiveAuditSigner(nil) })

	s, err := New(ctx, db, Options{AdminPassword: testEnvironmentPassword})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	rawH := s.Handler(nil)
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Content-Type") == "" {
			r.Header.Set("Content-Type", "application/json")
		}
		if r.RemoteAddr == "" {
			r.RemoteAddr = "198.51.100.42:54321"
		}
		rawH.ServeHTTP(w, r)
	})

	startTime := time.Now().UTC().Add(-2 * time.Second)

	// 1. Platform writes: failed login, successful login, custom role creation, PAT creation, platform operation log.
	identityRequest(t, h, "POST", "/api/v1/login", map[string]any{
		"username": "admin", "password": "Wrong-Password-999!",
	}, nil, 401, nil)
	admin := loginProjectionUser(t, h, "admin")

	var createdRole map[string]any
	identityRequest(t, h, "POST", "/api/v1/system/roles", map[string]any{
		"code": "audit_test_role", "name": "审计测试角色", "scopeType": "environment",
		"permissions": []string{"audit.log:read"},
	}, admin, 201, &createdRole)

	var createdPAT map[string]any
	identityRequest(t, h, "POST", "/api/v1/me/tokens", map[string]any{
		"name": "p405-audit-pat", "expiresInDays": 30,
	}, admin, 201, &createdPAT)

	identityRequest(t, h, "POST", auditpkg.OperationLogPath+"/add", map[string]any{
		"operation": "config_export",
		"method":    "ExportController.run",
		"params":    `{"env":"main","password":"super-secret-value"}`,
		"ip":        "198.51.100.42",
	}, admin, 200, nil)

	// 2. Environment writes across CMDB, software release records, dictionary, region rules, approval policy.
	var hostResp host.HostAssetView
	identityRequest(t, h, "POST", "/api/v1/environments/main/hosts", map[string]any{
		"hostName": "audit-web-01", "address": "10.77.1.10",
	}, admin, 201, &hostResp)

	identityRequest(t, h, "POST", cmdb.Prefix+"/host", map[string]any{
		"host_name": "audit-legacy-02", "host_innerip": "10.77.1.11",
	}, admin, 200, nil)

	identityRequest(t, h, "POST", software.RecordPrefix, map[string]any{
		"appName":       "订单中心",
		"appid":         "main",
		"microService":  "order-api",
		"versionNo":     "v2.1.0",
		"changeContent": "生产灰度发布",
		"fourNumber":    "CHG-2026-001",
		"changeApp":     "hiops-release",
		"implementor":   "a123456",
		"releaseTime":   "2026-06-01 10:00:00",
		"releaseStatus": 1,
	}, admin, 200, nil)

	identityRequest(t, h, "POST", configcenter.DictionaryPath, map[string]any{
		"dicName": "灰度状态", "dicCode": "release_stage_canary", "dicParentCode": "0", "dicOrderNum": 1,
	}, admin, 200, nil)

	identityRequest(t, h, "POST", "/api/v1/environments/main/region-rules", map[string]any{
		"name": "审计区域规则", "priority": 50, "cidrs": []string{"10.77.0.0/16"}, "targetRegion": "cn-audit-1",
	}, admin, 201, nil)

	identityRequest(t, h, "PUT", "/api/v1/environments/main/approval-policies/command.run", map[string]any{
		"enabled": true, "ttlHours": 24,
	}, admin, 200, nil)

	endTime := time.Now().UTC().Add(2 * time.Second)

	type auditSearchResp struct {
		Items   []auditpkg.UnifiedAuditEntry `json:"items"`
		HasMore bool                         `json:"hasMore"`
		Total   int64                        `json:"total"`
	}

	// 3. Verify platform audit search filters (actor, action, outcome, resourceType, time range) & HMAC verification.
	var platAll auditSearchResp
	identityRequest(t, h, "GET", "/api/v1/system/audit-logs?from="+url.QueryEscape(startTime.Format(time.RFC3339))+"&to="+url.QueryEscape(endTime.Format(time.RFC3339)), nil, admin, 200, &platAll)
	if len(platAll.Items) < 4 {
		t.Fatalf("expected >=4 platform audit logs, got %d (%+v)", len(platAll.Items), platAll.Items)
	}
	for _, entry := range platAll.Items {
		if entry.SignAlgorithm != "HmacSHA256" || entry.Signature == "" || !entry.Verified {
			t.Fatalf("expected valid HmacSHA256 verified platform audit entry, got %+v", entry)
		}
		if entry.Action != "environment.create" && entry.RequestID == "" {
			t.Fatalf("expected requestId on HTTP-triggered platform audit entry, got %+v", entry)
		}
	}

	var failedLogins auditSearchResp
	identityRequest(t, h, "GET", "/api/v1/system/audit-logs?action=auth.login&outcome=failure&actor=admin", nil, admin, 200, &failedLogins)
	if len(failedLogins.Items) != 1 || failedLogins.Items[0].Outcome != "failure" {
		t.Fatalf("expected 1 failed login audit record, got %+v", failedLogins.Items)
	}

	var roleLogs auditSearchResp
	identityRequest(t, h, "GET", "/api/v1/system/audit-logs?resourceType=role&action=system.role.create&object=audit_test_role", nil, admin, 200, &roleLogs)
	if len(roleLogs.Items) != 1 || !roleLogs.Items[0].Verified {
		t.Fatalf("expected 1 platform role creation audit record, got %+v", roleLogs.Items)
	}

	var opLogs auditSearchResp
	identityRequest(t, h, "GET", "/api/v1/system/audit-logs?resourceType=oplog&action=config_export", nil, admin, 200, &opLogs)
	if len(opLogs.Items) != 1 {
		t.Fatalf("expected 1 platform oplog audit entry, got %+v", opLogs.Items)
	}
	if paramsStr, _ := opLogs.Items[0].Detail["params"].(string); containsAll(paramsStr, "super-secret-value") {
		t.Fatalf("sensitive password was not redacted in audit_platform_logs detail: %q", paramsStr)
	}

	// 4. Verify environment audit search filters across CMDB, software release, dictionary, region rule, approval policy.
	var envAll auditSearchResp
	identityRequest(t, h, "GET", "/api/v1/environments/main/audit-logs?from="+url.QueryEscape(startTime.Format(time.RFC3339))+"&to="+url.QueryEscape(endTime.Format(time.RFC3339)), nil, admin, 200, &envAll)
	if len(envAll.Items) < 5 {
		t.Fatalf("expected >=5 environment audit logs, got %d (%+v)", len(envAll.Items), envAll.Items)
	}
	for _, entry := range envAll.Items {
		if entry.SignAlgorithm != "HmacSHA256" || entry.Signature == "" || !entry.Verified {
			t.Fatalf("expected valid HmacSHA256 verified env audit entry, got %+v", entry)
		}
	}

	var swLogs auditSearchResp
	identityRequest(t, h, "GET", "/api/v1/environments/main/audit-logs?resourceType=software.release&object=order-api", nil, admin, 200, &swLogs)
	if len(swLogs.Items) != 1 || swLogs.Items[0].Action != "software.release.create" {
		t.Fatalf("expected 1 software release audit record, got %+v", swLogs.Items)
	}

	var cmdbLogs auditSearchResp
	identityRequest(t, h, "GET", "/api/v1/environments/main/audit-logs?resourceType=cmdb&action=cmdb.host.create&object="+url.QueryEscape(hostResp.ID), nil, admin, 200, &cmdbLogs)
	if len(cmdbLogs.Items) != 1 {
		t.Fatalf("expected 1 cmdb.host.create audit record for %s, got %+v", hostResp.ID, cmdbLogs.Items)
	}

	// Future time window returns empty cleanly.
	future := time.Now().UTC().Add(time.Hour).Format(time.RFC3339)
	var emptyWin auditSearchResp
	identityRequest(t, h, "GET", "/api/v1/environments/main/audit-logs?from="+url.QueryEscape(future), nil, admin, 200, &emptyWin)
	if len(emptyWin.Items) != 0 || emptyWin.Total != 0 {
		t.Fatalf("expected empty future window, got %+v", emptyWin)
	}

	// 5. Verify tamper detection, SHA256 unsigned classification under HMAC, & DB immutability triggers.
	tampered := envAll.Items[0]
	tampered.ResourceID = "tampered-target"
	if auditpkg.VerifyEntry("environment", tampered) || auditpkg.VerifyEntryStatus("environment", tampered) != auditpkg.VerifyStatusInvalid {
		t.Fatalf("expected VerifyEntryStatus to detect tampered resourceId as invalid, got %q", auditpkg.VerifyEntryStatus("environment", tampered))
	}
	if platAll.Items[0].VerificationStatus != auditpkg.VerifyStatusVerified {
		t.Fatalf("expected valid HMAC entry status=verified, got %+v", platAll.Items[0])
	}
	// Insert a forged SHA256 record whose plain SHA-256 digest matches its canonical fields while HMAC is configured.
	forgedAt := time.Now().UTC().Truncate(time.Microsecond)
	forgedCanon := auditpkg.CanonicalAuditPayload("platform", "", forgedAt, "user", "attacker", "forged.sha256.test", "auth", "fake-1", "success", "127.0.0.1", "req-forged", []byte("{}"))
	auditpkg.SetActiveAuditSigner(nil)
	forgedSig, forgedAlg := auditpkg.SignCanonical(forgedCanon)
	auditpkg.SetActiveAuditSigner(signer)
	if forgedAlg != "SHA256" {
		t.Fatalf("expected fallback SHA256 alg without signer, got %q", forgedAlg)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO audit_platform_logs(
 occurred_at, actor_type, actor_id, actor_name, action, resource_type, resource_id, outcome, source_ip, request_id, detail, signature, sign_algorithm
) VALUES($1,'user','attacker','attacker','forged.sha256.test','auth','fake-1','success','127.0.0.1','req-forged','{}'::jsonb,$2,'SHA256')`,
		forgedAt, forgedSig); err != nil {
		t.Fatal(err)
	}
	var forgedSearch auditSearchResp
	identityRequest(t, h, "GET", "/api/v1/system/audit-logs?action=forged.sha256.test", nil, admin, 200, &forgedSearch)
	if len(forgedSearch.Items) != 1 || forgedSearch.Items[0].Verified || forgedSearch.Items[0].VerificationStatus != auditpkg.VerifyStatusUnsigned {
		t.Fatalf("expected SHA256 record under HMAC to report verified=false status=unsigned, got %+v", forgedSearch.Items)
	}

	if _, err := db.Exec(`DELETE FROM audit_platform_logs WHERE id=$1`, platAll.Items[0].ID); err == nil {
		t.Fatal("expected audit_platform_logs DELETE to be blocked by immutability trigger")
	}
	if _, err := db.Exec(`UPDATE audit_env_events SET action='forged' WHERE id=$1`, envAll.Items[0].ID); err == nil {
		t.Fatal("expected audit_env_events UPDATE to be blocked by immutability trigger")
	}

	// 5b. Verify security settings enforce >= 180-day audit retention (reject 90, accept 180),
	// and monthly partition retention drops expired months (>180 days) while writing signed
	// platform audit records (partition, rangeFrom, rangeTo, rowCount, digest), preserving
	// recent rows and keeping row-level UPDATE/DELETE immutability triggers enforced.
	identityRequest(t, h, "PUT", "/api/v1/system/settings/security", map[string]any{
		"auditRetentionDays": 90,
	}, admin, 422, nil)
	var secView struct {
		AuditRetentionDays int `json:"auditRetentionDays"`
	}
	identityRequest(t, h, "PUT", "/api/v1/system/settings/security", map[string]any{
		"auditRetentionDays": 180,
	}, admin, 200, &secView)
	if secView.AuditRetentionDays != 180 {
		t.Fatalf("expected auditRetentionDays=180, got %+v", secView)
	}
	if _, err := auditpkg.PurgeExpiredAuditPartitions(ctx, db, 90, time.Now().UTC()); err == nil {
		t.Fatal("expected PurgeExpiredAuditPartitions to reject retentionDays=90 (< 180)")
	}

	oldMonth := time.Now().UTC().AddDate(0, -8, 0).Truncate(time.Microsecond)
	if err := auditpkg.RecordPlatform(ctx, db, auditpkg.Event{
		OccurredAt:   oldMonth,
		ActorID:      "initial-admin",
		Action:       "audit.retention.expired_platform",
		ResourceType: "platform",
		ResourceID:   "expired-plat-1",
		Outcome:      "success",
	}); err != nil {
		t.Fatal(err)
	}
	if err := auditpkg.RecordEnv(ctx, db, auditpkg.Event{
		OccurredAt:   oldMonth,
		ProjectID:    "main",
		ActorID:      "initial-admin",
		Action:       "audit.retention.expired_env",
		ResourceType: "cmdb",
		ResourceID:   "expired-env-1",
		Outcome:      "success",
	}); err != nil {
		t.Fatal(err)
	}
	var oldPlatBefore, oldEnvBefore int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM audit_platform_logs WHERE action='audit.retention.expired_platform'`).Scan(&oldPlatBefore); err != nil || oldPlatBefore != 1 {
		t.Fatalf("expected 1 old platform audit row before purge, got %d err=%v", oldPlatBefore, err)
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM audit_env_events WHERE action='audit.retention.expired_env'`).Scan(&oldEnvBefore); err != nil || oldEnvBefore != 1 {
		t.Fatalf("expected 1 old env audit row before purge, got %d err=%v", oldEnvBefore, err)
	}
	purgeRes, err := auditpkg.PurgeExpiredAuditPartitions(ctx, db, 180, time.Now().UTC())
	if err != nil {
		t.Fatalf("PurgeExpiredAuditPartitions failed: %v", err)
	}
	if len(purgeRes.DroppedPartitions) < 2 || len(purgeRes.Records) != len(purgeRes.DroppedPartitions) {
		t.Fatalf("expected >=2 expired monthly partitions dropped with audit records, got %+v", purgeRes)
	}
	// Every dropped partition must have left a signed platform audit record with matching row count & digest.
	for _, rec := range purgeRes.Records {
		if rec.Digest == "" || rec.RangeFrom.IsZero() || !rec.RangeTo.After(rec.RangeFrom) {
			t.Fatalf("incomplete purged partition record: %+v", rec)
		}
		var purgeSearch auditSearchResp
		identityRequest(t, h, "GET", "/api/v1/system/audit-logs?action=audit.partition.purge&object="+url.QueryEscape(rec.Partition), nil, admin, 200, &purgeSearch)
		if len(purgeSearch.Items) != 1 || !purgeSearch.Items[0].Verified {
			t.Fatalf("expected 1 verified audit.partition.purge record for %s, got %+v", rec.Partition, purgeSearch.Items)
		}
		gotCount, _ := purgeSearch.Items[0].Detail["rowCount"].(float64)
		gotDigest, _ := purgeSearch.Items[0].Detail["digest"].(string)
		if int64(gotCount) != rec.RowCount || gotDigest != rec.Digest {
			t.Fatalf("purge audit detail mismatch for %s: got count=%v digest=%q want count=%d digest=%q",
				rec.Partition, gotCount, gotDigest, rec.RowCount, rec.Digest)
		}
	}
	var oldPlatAfter, oldEnvAfter, recentPlatAfter, recentEnvAfter int
	_ = db.QueryRowContext(ctx, `SELECT count(*) FROM audit_platform_logs WHERE action='audit.retention.expired_platform'`).Scan(&oldPlatAfter)
	_ = db.QueryRowContext(ctx, `SELECT count(*) FROM audit_env_events WHERE action='audit.retention.expired_env'`).Scan(&oldEnvAfter)
	_ = db.QueryRowContext(ctx, `SELECT count(*) FROM audit_platform_logs WHERE id=$1`, platAll.Items[0].ID).Scan(&recentPlatAfter)
	_ = db.QueryRowContext(ctx, `SELECT count(*) FROM audit_env_events WHERE id=$1`, envAll.Items[0].ID).Scan(&recentEnvAfter)
	if oldPlatAfter != 0 || oldEnvAfter != 0 {
		t.Fatalf("expected expired audit rows removed via partition drop, got plat=%d env=%d", oldPlatAfter, oldEnvAfter)
	}
	if recentPlatAfter != 1 || recentEnvAfter != 1 {
		t.Fatalf("expected non-expired recent audit rows intact, got plat=%d env=%d", recentPlatAfter, recentEnvAfter)
	}
	// Row-level DELETE and UPDATE remain strictly blocked after partition purge.
	if _, err := db.Exec(`DELETE FROM audit_platform_logs WHERE id=$1`, platAll.Items[0].ID); err == nil {
		t.Fatal("expected single-row DELETE on partitioned audit_platform_logs to remain blocked")
	}
	if _, err := db.Exec(`UPDATE audit_env_events SET action='forged2' WHERE id=$1`, envAll.Items[0].ID); err == nil {
		t.Fatal("expected single-row UPDATE on partitioned audit_env_events to remain blocked")
	}

	// 6. Verify RBAC permissions: env_auditor can read env audit logs; env_viewer cannot.
	viewer := grantProjectionUser(t, h, admin, "main", "audit-viewer-p405", "viewer")
	viewerCookie := loginProjectionUser(t, h, viewer.Username)
	identityRequest(t, h, "GET", "/api/v1/environments/main/audit-logs", nil, viewerCookie, 403, nil)
	identityRequest(t, h, "GET", "/api/v1/system/audit-logs", nil, viewerCookie, 403, nil)

	// 7. Verify idempotent historical migration from all 5 legacy sources on a real pre-P4-12 (v133) DB,
	// then upgrade v133 -> latest (v134/v135) and assert retired legacy tables are dropped with data preserved.
	legacyDB := environmentTestDB(t)
	tx133, err := legacyDB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var upTo133 []schemaMigration
	for _, m := range schemaMigrations() {
		if m.Version <= 133 {
			upTo133 = append(upTo133, m)
		}
	}
	if err := store.ApplyMigrations(ctx, tx133, upTo133); err != nil {
		_ = tx133.Rollback()
		t.Fatal(err)
	}
	if err := tx133.Commit(); err != nil {
		t.Fatal(err)
	}
	var adminHash string
	if err := db.QueryRow(`SELECT password_hash FROM iam_users WHERE id='initial-admin'`).Scan(&adminHash); err != nil {
		t.Fatal(err)
	}
	if _, err := legacyDB.Exec(`INSERT INTO projects(id,name) VALUES('main','默认环境'),('sec-env','次要环境') ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	var legacyBase string
	if err := legacyDB.QueryRow(`SELECT current_schema()`).Scan(&legacyBase); err != nil {
		t.Fatal(err)
	}
	wantMainNS := environmentNamespace(legacyBase, "main")
	legacySecNS := store.LegacyEnvSchemaPrefix + store.TokenDigest(legacyBase + "\x00sec-env")[:32]
	wantSecNS := environmentNamespace(legacyBase, "sec-env")
	t.Cleanup(func() {
		for _, ns := range []string{wantMainNS, legacySecNS, wantSecNS} {
			_, _ = legacyDB.Exec("DROP SCHEMA IF EXISTS " + pq.QuoteIdentifier(ns) + " CASCADE")
		}
	})
	txSec, err := legacyDB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := txSec.ExecContext(ctx, "CREATE SCHEMA "+pq.QuoteIdentifier(legacySecNS)); err != nil {
		_ = txSec.Rollback()
		t.Fatal(err)
	}
	if err := store.WithEnvironmentTables(ctx, txSec, legacySecNS, func() error {
		for _, m := range upTo133 {
			if !m.PerEnvironment {
				continue
			}
			if _, err := txSec.ExecContext(ctx, m.DDL); err != nil {
				return fmt.Errorf("seed sec-env v%d: %w", m.Version, err)
			}
		}
		_, err := txSec.ExecContext(ctx, `INSERT INTO legacy_cmdb_documents(kind,id,payload)
 VALUES('cmdb_host_t','sec-h-v137','{"id":"sec-h-v137","appid":"sec-env","host_name":"sec-host","host_innerip":"192.0.2.88"}')`)
		return err
	}); err != nil {
		_ = txSec.Rollback()
		t.Fatal(err)
	}
	if _, err := txSec.ExecContext(ctx, `INSERT INTO `+store.LegacyTablePrefix+`environment_storage(environment_id,namespace,schema_version) VALUES('sec-env',$1,133)`, legacySecNS); err != nil {
		_ = txSec.Rollback()
		t.Fatal(err)
	}
	if err := txSec.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, err := legacyDB.Exec(`INSERT INTO users(id,username,name,password_hash,is_admin) VALUES('initial-admin','admin','初始管理员',$1,true) ON CONFLICT DO NOTHING`, adminHash); err != nil {
		t.Fatal(err)
	}
	if _, err := legacyDB.Exec(`
INSERT INTO memberships(project_id,user_id,role) VALUES('main','initial-admin','admin') ON CONFLICT DO NOTHING;
INSERT INTO sys_operationlog_t(username,operation,method,params,ip,created_by) VALUES('legacy-op','old_export','OldCtrl.export','{"token":"secret123"}','10.0.0.1','legacy-op');
INSERT INTO account_events(actor,subject,action) VALUES('initial-admin','initial-admin','legacy.account.check');
INSERT INTO audit_events(project_id,actor,action,target) VALUES('main','initial-admin','legacy.env.action','legacy-obj-1');
INSERT INTO legacy_cmdb_documents(kind,id,payload) VALUES('cmdb_log','legacy-cmdb-log-1','{"id":"legacy-cmdb-log-1","w3Account":"initial-admin","operationType":"POST","methodName":"saveHost","resourcePath":"` + cmdb.Prefix + `/host","status":"success","createdDate":"2026-01-02 03:04:05"}');
INSERT INTO ops_softversion_release_operarecord_t(id,appid,micro_service,version_no,release_status,implementor,change_content,status_update_time) VALUES('legacy-sw-rec-1','main','billing-svc','v1.0.9',1,'a123456','历史发布记录','2026-01-03 04:05:06+00');
INSERT INTO inventory_history(project_id,object_id,actor,action,reason,revision) VALUES('main','legacy-inv-1','initial-admin','asset.create','历史资产',1);
INSERT INTO external_identities(issuer,subject,user_id) VALUES('https://legacy-sso.invalid','sub-1','initial-admin');
`); err != nil {
		t.Fatal(err)
	}
	runMig := func() *auditpkg.AuditMigrationReport {
		t.Helper()
		tx, err := legacyDB.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		rep, err := auditpkg.MigrateLegacyAuditsTx(ctx, tx, tx, "main")
		if err != nil {
			_ = tx.Rollback()
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		return rep
	}
	m1 := runMig()
	if m1.PlatformOpLogsMigrated < 1 || m1.AccountEventsMigrated < 1 || m1.EnvAuditEventsMigrated < 1 ||
		m1.CMDBLogsMigrated < 1 || m1.SoftwareRecsMigrated < 1 {
		t.Fatalf("expected all 5 legacy audit sources migrated, got %+v", m1)
	}
	m2 := runMig()
	if m2.PlatformOpLogsMigrated != 0 || m2.AccountEventsMigrated != 0 || m2.EnvAuditEventsMigrated != 0 ||
		m2.CMDBLogsMigrated != 0 || m2.SoftwareRecsMigrated != 0 {
		t.Fatalf("expected second audit migration run to be idempotent, got %+v", m2)
	}
	// Seed one extra unmigrated row in each legacy table plus all 12 CMDB document kinds to verify
	// v134/v135/v137 SQL migrations capture stragglers and split CMDB cleanly before drop.
	if _, err := legacyDB.Exec(`
INSERT INTO audit_events(project_id,actor,action,target) VALUES('main','initial-admin','v134.straggler.env','obj-straggler');
INSERT INTO sys_operationlog_t(username,operation,method,params,ip,created_by) VALUES('legacy-op','v134_straggler','Straggler.run','{}','10.0.0.2','legacy-op');
INSERT INTO ops_softversion_release_operarecord_t(id,appid,micro_service,version_no,release_status,implementor,change_content,status_update_time) VALUES('legacy-sw-rec-2','main','order-svc','v2.0.0',1,'a123456','补充记录','2026-01-04 04:05:06+00');
INSERT INTO legacy_cmdb_documents(kind,id,payload) VALUES
 ('cmdb_log','legacy-cmdb-log-2','{"id":"legacy-cmdb-log-2","opsAppid":"main","w3Account":"initial-admin","operationType":"PUT","methodName":"updateHost","resourcePath":"` + cmdb.Prefix + `/host","status":"success","createdDate":"2026-01-05 06:07:08","data":"secret-body","ipAddress":"10.0.0.9"}'),
 ('model','m-v137','{"id":"m-v137","uniqueId":"m_v137","appid":"main"}'),
 ('modelgroup','mg-v137','{"id":"mg-v137","uniqueId":"g_v137","appid":"main"}'),
 ('modelcolumns','mc-v137','{"id":"mc-v137","uniqueId":"m_v137","propertyId":"p1","appid":"main"}'),
 ('association','at-v137','{"id":"at-v137","appId":"main","asstId":"runs"}'),
 ('modelassociation','ma-v137','{"id":"ma-v137","appId":"main","srcModel":"m_v137","destModel":"m_host"}'),
 ('businessmodel','tl-v137','{"id":"tl-v137","appId":"main","objId":"m_biz"}'),
 ('cmdb_biz_group_t','tn-v137','{"id":"tn-v137","appid":"main","name":"node1"}'),
 ('cmdb_dynamic_group_t','dg-v137','{"id":"dg-v137","appid":"main","name":"dyn1"}'),
 ('cmdb_process_t','pr-v137','{"id":"pr-v137","appid":"main","name":"proc1"}'),
 ('cmdb_host_process_t','hp-v137','{"id":"hp-v137","appid":"main","host_name":"h1","process_id":"pr-v137"}'),
 ('cmdb_system_user_t','ac-v137','{"id":"ac-v137","appid":"main","name":"ops"}'),
 ('cmdb_system_user_host_t','ah-v137','{"id":"ah-v137","appid":"main","host_name":"h1"}'),
 ('cmdb_host_t','h-v137','{"id":"h-v137","appid":"main","host_name":"h1","host_innerip":"192.0.2.99"}'),
 ('` + store.LegacyTablePrefix + `node_asset_inventory','inv-v137','{"id":"inv-v137","appid":"main","registeredName":"h1"}');
INSERT INTO ` + store.LegacyTablePrefix + `deployment_doc(family,id,payload) VALUES
 ('dp_appmodel_t','tpl-v138','{"amId":"tpl-v138","appId":"main","amName":"t1","amVersion":"1.0"}'),
 ('dp_appmodel_new_t','tplv-v138','{"id":"tplv-v138","appId":"main","version":"v1"}'),
 ('dp_appmodelgroup_t','rg-v138','{"id":"rg-v138","appId":"main","groupName":"g1"}'),
 ('dp_appmodelgroup_new_t','rgv-v138','{"id":"rgv-v138","appId":"main","version":"v1"}'),
 ('dp_appmodel_job_t','st-v138','{"jobId":"st-v138","appId":"main","status":"success"}'),
 ('dp_appmodelgroupjob_t','rgs-v138','{"id":"rgs-v138","appId":"main","status":"success"}'),
 ('dp_appmodel_task_t','tk-v138','{"id":"tk-v138","appId":"main","jobId":"st-v138"}'),
 ('dp_appmodel_tasklog_t','tl-v138','{"id":"tl-v138","appId":"main","taskId":"tk-v138"}'),
 ('dp_stack_group_t','sg-v138','{"id":"sg-v138","appId":"main","groupName":"sg1"}'),
 ('dp_stack_data_t','se-v138','{"id":"se-v138","appId":"main","groupId":"sg-v138"}'),
 ('` + store.LegacyTablePrefix + `stack_config_work','cw-v138','{"id":"cw-v138","appId":"main","state":"done"}');
INSERT INTO ` + store.LegacyTablePrefix + `appmodel_runtime_work(job_id,app_id,actor,binding,action,sealed_inputs)
 VALUES('st-v138','main','initial-admin','b1','deploy','\x01'::bytea);
INSERT INTO ` + store.LegacyTablePrefix + `operation_risk_policies(project_id,operation,enabled,updated_by)
 VALUES('main','ops.basic.sendfile',true,'initial-admin') ON CONFLICT DO NOTHING;
UPDATE ` + store.LegacyTablePrefix + `account_directory SET department='基础运维部',description='系统管理员' WHERE user_id='initial-admin';
INSERT INTO project_apps(project_id,slug,name,restricted) VALUES('main','v140-app','V140应用',true) ON CONFLICT DO NOTHING;
INSERT INTO app_deploy_grants(project_id,application,user_id) VALUES('main','v140-app','initial-admin') ON CONFLICT DO NOTHING;
INSERT INTO ` + store.LegacyTableObjectStoreConfig + `(id,name,host,cache_path,access_keyid,secret_accesskey,created_by)
 VALUES('store-v139','源存储','https://store.example.invalid','/tmp','\x01'::bytea,'\x02'::bytea,'initial-admin') ON CONFLICT DO NOTHING;
INSERT INTO ops_project_category_t(projectcode,name,` + store.LegacyColSourceStore + `,` + store.LegacyColTargetStore + `)
 VALUES('cat-v139','分类V139','store-v139','store-v139') ON CONFLICT DO NOTHING;
`); err != nil {
		t.Fatal(err)
	}
	legacySrv, err := New(ctx, legacyDB, Options{AdminPassword: testEnvironmentPassword})
	if err != nil {
		t.Fatalf("upgrade v133 -> latest failed: %v", err)
	}
	defer legacySrv.Close()
	legacyH := legacySrv.Handler(nil)
	legacyAdmin := loginProjectionUser(t, legacyH, "admin")

	// All retired legacy audit, dead historical, pre-split, and merged tables must be dropped after v134..v141.
	for _, retired := range []string{
		"audit_events", "sys_operationlog_t", "account_events", "inventory_history",
		"external_identities", "legacy_portal_identity_key", store.LegacyTablePrefix + "menu_i18n",
		"ops_softversion_release_operarecord_t", "application_architecture_t",
		"foundation_notify_message", "project_service_config", "project_service_config_history",
		"project_service_parameter", "project_third_party_dltask", "hiops_sql_versions",
		"legacy_cmdb_documents", "legacy_config_center_docs", store.LegacyTablePrefix + "deployment_doc",
		store.LegacyTablePrefix + "operation_risk_policies", store.LegacyTablePrefix + "account_directory",
		"app_deploy_grants", "relay_schema_versions",
	} {
		var exists bool
		if err := legacyDB.QueryRow(`SELECT to_regclass($1) IS NOT NULL`, retired).Scan(&exists); err != nil || exists {
			t.Fatalf("expected retired table %s to be dropped, exists=%v err=%v", retired, exists, err)
		}
	}
	// Assert ZERO tables/views/indexes/sequences/functions/triggers with legacy prefixes or _t suffix remain in control schema.
	var legacyObjCount int
	if err := legacyDB.QueryRow(`SELECT
 (SELECT count(*) FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
  WHERE n.nspname=current_schema() AND NOT c.relispartition
    AND (c.relname ~ '^(` + store.LegacyTablePrefix + `|legacy_|relay_)' OR c.relname ~ '_t$'))
 + (SELECT count(*) FROM pg_proc p JOIN pg_namespace n ON n.oid=p.pronamespace
    WHERE n.nspname=current_schema() AND p.proname ~ '^(` + store.LegacyTablePrefix + `|legacy_|relay_)')
 + (SELECT count(*) FROM pg_trigger t JOIN pg_class c ON c.oid=t.tgrelid JOIN pg_namespace n ON n.oid=c.relnamespace
    WHERE n.nspname=current_schema() AND NOT t.tgisinternal AND NOT c.relispartition
      AND t.tgname ~ '^(` + store.LegacyTablePrefix + `|legacy_|relay_)')`).Scan(&legacyObjCount); err != nil || legacyObjCount != 0 {
		t.Fatalf("expected 0 remaining legacy DB objects after v141, got %d err=%v", legacyObjCount, err)
	}

	// (a) Verify control schema contains ZERO of the 94 per-env tables and ZERO of the 8 per-env functions
	//     on BOTH the fresh-install DB and the v133->v141 step-upgraded DB.
	perEnvTables := []string{
		"cmdb_account_hosts", "cmdb_accounts", "cmdb_association_types", "cmdb_associations",
		"cmdb_dynamic_groups", "cmdb_instances", "cmdb_inventory_snapshots", "cmdb_model_columns",
		"cmdb_model_groups", "cmdb_models", "cmdb_processes", "cmdb_topology_levels", "cmdb_topology_nodes",
		"config_client_credits", "config_client_keys", "config_dictionaries", "config_file_revisions",
		"config_files", "config_item_histories", "config_items", "config_label_groups", "config_labels",
		"config_master_data", "config_monitor_views",
		"delivery_artifact_rules", "delivery_artifact_rulesets", "delivery_cert_parameters",
		"delivery_engineering_items", "delivery_engineering_runs", "delivery_engineering_schedules",
		"delivery_manual_parts", "delivery_manual_uploads", "delivery_object_stores",
		"delivery_package_items", "delivery_package_versions", "delivery_package_works",
		"delivery_parameter_import_works", "delivery_parameter_imports", "delivery_parameter_versions",
		"delivery_project_categories", "delivery_project_progresses", "delivery_project_schedules",
		"delivery_projects", "delivery_service_histories", "delivery_service_logs",
		"delivery_service_specifications", "delivery_services", "delivery_snapshot_keys",
		"delivery_specification_histories", "delivery_template_works", "delivery_third_party_packages",
		"deploy_run_group_stacks", "deploy_run_group_versions", "deploy_run_groups", "deploy_runtime_works",
		"deploy_stack_config_works", "deploy_stack_entries", "deploy_stack_groups", "deploy_stack_logs",
		"deploy_stack_tasks", "deploy_stacks", "deploy_template_stack_checks", "deploy_template_stack_commands",
		"deploy_template_versions", "deploy_templates",
		"env_api_call_rules",
		"gateway_calls", "gateway_rate_counters", "gateway_rules", "gateway_upstreams",
		"node_basic_salt_ops", "node_basic_salt_targets", "node_salt_file_backups", "node_salt_file_jobs",
		"node_salt_file_rules", "node_salt_file_targets", "node_salt_masters", "node_salt_minion_bindings",
		"node_salt_op_jobs", "node_salt_op_targets",
		"ops_basic_jobs", "ops_basic_targets", "ops_job_logs", "ops_jobs", "ops_node_script_sync",
		"ops_script_registry_meta", "ops_scripts", "ops_task_hosts", "ops_task_logs", "ops_tasks",
		"software_artifacts", "software_transfer_batches", "software_transfer_chunks", "software_transfer_files",
	}
	perEnvFuncs := []string{
		"clean_manual_artifact_upload",
		"deny_immutable_release_artifact",
		"hiops_bridge_parameter_import",
		"hiops_deny_config_history_overwrite",
		"hiops_deny_config_revision_update",
		"hiops_engineering_keep_active",
		"hiops_refresh_parameter_import_heads",
		"ops_script_reset_approval",
	}
	assertControlClean := func(label string, targetDB *sql.DB) {
		t.Helper()
		var leftoverTables, leftoverFuncs int
		if err := targetDB.QueryRow(`SELECT
 (SELECT count(*) FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
  WHERE n.nspname=current_schema() AND c.relkind IN ('r','p') AND c.relname = ANY($1)),
 (SELECT count(*) FROM pg_proc p JOIN pg_namespace n ON n.oid=p.pronamespace
  WHERE n.nspname=current_schema() AND p.proname = ANY($2))`,
			pq.Array(perEnvTables), pq.Array(perEnvFuncs)).Scan(&leftoverTables, &leftoverFuncs); err != nil || leftoverTables != 0 || leftoverFuncs != 0 {
			t.Fatalf("%s control schema still contains per-env objects: tables=%d funcs=%d err=%v", label, leftoverTables, leftoverFuncs, err)
		}
	}
	assertControlClean("fresh-install", db)
	assertControlClean("step-upgrade-v133-to-v141", legacyDB)

	// (b) Verify main moved into env_<hash> in env_storages with all 94 tables and 8 functions intact.
	var mainNS string
	var mainVer int
	if err := legacyDB.QueryRow(`SELECT namespace, schema_version FROM env_storages WHERE environment_id='main'`).Scan(&mainNS, &mainVer); err != nil ||
		mainNS != wantMainNS || !strings.HasPrefix(mainNS, store.EnvSchemaPrefix) || mainVer < 141 {
		t.Fatalf("expected main migrated to %s (v>=141), got ns=%q ver=%d err=%v", wantMainNS, mainNS, mainVer, err)
	}
	var movedTables, movedFuncs int
	if err := legacyDB.QueryRow(`SELECT
 (SELECT count(*) FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
  WHERE n.nspname=$1 AND c.relkind IN ('r','p') AND c.relname = ANY($2)),
 (SELECT count(*) FROM pg_proc p JOIN pg_namespace n ON n.oid=p.pronamespace
  WHERE n.nspname=$1 AND p.proname = ANY($3))`,
		mainNS, pq.Array(perEnvTables), pq.Array(perEnvFuncs)).Scan(&movedTables, &movedFuncs); err != nil || movedTables != len(perEnvTables) || movedFuncs != len(perEnvFuncs) {
		t.Fatalf("expected all %d per-env tables and %d functions in main schema %s, got tables=%d funcs=%d err=%v",
			len(perEnvTables), len(perEnvFuncs), mainNS, movedTables, movedFuncs, err)
	}

	// (c) Verify secondary legacy-prefixed schema was renamed to env_<hash> and upgraded cleanly.
	var secNS string
	var secVer int
	if err := legacyDB.QueryRow(`SELECT namespace, schema_version FROM env_storages WHERE environment_id='sec-env'`).Scan(&secNS, &secVer); err != nil ||
		secNS != wantSecNS || !strings.HasPrefix(secNS, store.EnvSchemaPrefix) || secVer < 141 {
		t.Fatalf("expected sec-env renamed to %s (v>=141), got ns=%q ver=%d err=%v", wantSecNS, secNS, secVer, err)
	}
	var oldSecExists, newSecExists bool
	if err := legacyDB.QueryRow(`SELECT
 EXISTS(SELECT 1 FROM pg_namespace WHERE nspname=$1),
 EXISTS(SELECT 1 FROM pg_namespace WHERE nspname=$2)`, legacySecNS, wantSecNS).Scan(&oldSecExists, &newSecExists); err != nil || oldSecExists || !newSecExists {
		t.Fatalf("expected legacy secondary schema %s renamed to %s: oldExists=%v newExists=%v err=%v", legacySecNS, wantSecNS, oldSecExists, newSecExists, err)
	}
	secEnvDB, err := legacySrv.OpenEnvironmentDB(ctx, "sec-env")
	if err != nil {
		t.Fatal(err)
	}
	var secHostName string
	if err := secEnvDB.QueryRow(`SELECT payload->>'host_name' FROM cmdb_instances WHERE kind='cmdb_host_t' AND id='sec-h-v137'`).Scan(&secHostName); err != nil || secHostName != "sec-host" {
		t.Fatalf("secondary env host did not survive schema rename + v137 split: got %q err=%v", secHostName, err)
	}

	// Verify migrated records (including v134/v135/v137 stragglers, inventory_history, external_identities, and all 12 CMDB tables) survived intact in main's env_<hash> schema.
	var migSW auditSearchResp
	identityRequest(t, legacyH, "GET", "/api/v1/environments/main/audit-logs?object=billing-svc:v1.0.9", nil, legacyAdmin, 200, &migSW)
	if len(migSW.Items) != 1 || !migSW.Items[0].Verified {
		t.Fatalf("expected migrated verified billing-svc record, got %+v", migSW.Items)
	}
	var migCMDB auditSearchResp
	identityRequest(t, legacyH, "GET", "/api/v1/environments/main/audit-logs?action=cmdb.saveHost", nil, legacyAdmin, 200, &migCMDB)
	if len(migCMDB.Items) != 1 || !migCMDB.Items[0].Verified {
		t.Fatalf("expected migrated verified cmdb.saveHost record, got %+v", migCMDB.Items)
	}
	legacyMainDB := mainEnvDB(t, legacySrv)
	var stragglerCheck bool
	if err := legacyMainDB.QueryRow(`SELECT
 EXISTS(SELECT 1 FROM audit_env_events WHERE project_id='main' AND action='v134.straggler.env' AND resource_id='obj-straggler')
 AND EXISTS(SELECT 1 FROM audit_env_events WHERE project_id='main' AND resource_id='legacy-inv-1')
 AND EXISTS(SELECT 1 FROM audit_env_events WHERE project_id='main' AND resource_id='order-svc:v2.0.0')
 AND EXISTS(SELECT 1 FROM audit_env_events WHERE project_id='main' AND legacy_ref='cmdb_log:legacy-cmdb-log-2' AND NOT (detail ? 'data') AND NOT (detail ? 'ipAddress'))
 AND EXISTS(SELECT 1 FROM audit_platform_logs WHERE action='oplog.v134_straggler')
 AND EXISTS(SELECT 1 FROM iam_user_identities WHERE provider_id='https://legacy-sso.invalid' AND external_subject='sub-1')
 AND EXISTS(SELECT 1 FROM cmdb_models WHERE id='m-v137')
 AND EXISTS(SELECT 1 FROM cmdb_model_groups WHERE id='mg-v137')
 AND EXISTS(SELECT 1 FROM cmdb_model_columns WHERE id='mc-v137')
 AND EXISTS(SELECT 1 FROM cmdb_association_types WHERE id='at-v137')
 AND EXISTS(SELECT 1 FROM cmdb_associations WHERE id='ma-v137')
 AND EXISTS(SELECT 1 FROM cmdb_topology_levels WHERE id='tl-v137')
 AND EXISTS(SELECT 1 FROM cmdb_topology_nodes WHERE id='tn-v137')
 AND EXISTS(SELECT 1 FROM cmdb_dynamic_groups WHERE id='dg-v137')
 AND EXISTS(SELECT 1 FROM cmdb_processes WHERE kind='cmdb_process_t' AND id='pr-v137')
 AND EXISTS(SELECT 1 FROM cmdb_processes WHERE kind='cmdb_host_process_t' AND id='hp-v137')
 AND EXISTS(SELECT 1 FROM cmdb_accounts WHERE id='ac-v137')
 AND EXISTS(SELECT 1 FROM cmdb_account_hosts WHERE id='ah-v137')
 AND EXISTS(SELECT 1 FROM cmdb_instances WHERE kind='cmdb_host_t' AND id='h-v137')
 AND EXISTS(SELECT 1 FROM cmdb_instances WHERE kind='node_asset_inventory' AND id='inv-v137')
 AND EXISTS(SELECT 1 FROM deploy_templates WHERE family='dp_appmodel_t' AND id='tpl-v138')
 AND EXISTS(SELECT 1 FROM deploy_template_versions WHERE id='tplv-v138')
 AND EXISTS(SELECT 1 FROM deploy_run_groups WHERE family='dp_appmodelgroup_t' AND id='rg-v138')
 AND EXISTS(SELECT 1 FROM deploy_run_group_versions WHERE id='rgv-v138')
 AND EXISTS(SELECT 1 FROM deploy_stacks WHERE family='dp_appmodel_job_t' AND id='st-v138')
 AND EXISTS(SELECT 1 FROM deploy_run_group_stacks WHERE id='rgs-v138')
 AND EXISTS(SELECT 1 FROM deploy_stack_tasks WHERE family='dp_appmodel_task_t' AND id='tk-v138')
 AND EXISTS(SELECT 1 FROM deploy_stack_logs WHERE family='dp_appmodel_tasklog_t' AND id='tl-v138')
 AND EXISTS(SELECT 1 FROM deploy_stack_groups WHERE id='sg-v138')
 AND EXISTS(SELECT 1 FROM deploy_stack_entries WHERE id='se-v138')
 AND EXISTS(SELECT 1 FROM deploy_stack_config_works WHERE id='cw-v138')
 AND EXISTS(SELECT 1 FROM deploy_runtime_works WHERE job_id='st-v138')
 AND EXISTS(SELECT 1 FROM pg_constraint WHERE conname='deploy_runtime_works_stack_fkey')
 AND EXISTS(SELECT 1 FROM approval_policies WHERE project_id='main' AND operation='file.dispatch' AND enabled)
 AND EXISTS(SELECT 1 FROM iam_users WHERE id='initial-admin' AND account_number>0 AND department='基础运维部' AND description='系统管理员')
 AND EXISTS(SELECT 1 FROM iam_bindings WHERE scope_type='application' AND scope_env_id='main' AND scope_id='v140-app' AND subject_id='initial-admin')
 AND EXISTS(SELECT 1 FROM delivery_project_categories WHERE projectcode='cat-v139' AND source_store='store-v139' AND target_store='store-v139')
 AND EXISTS(SELECT 1 FROM store_schema_versions WHERE version=141)`).Scan(&stragglerCheck); err != nil || !stragglerCheck {
		t.Fatalf("v134..v141 straggler/split/rename preservation check failed: %v", err)
	}

	// (d) Verify idempotent replay of v141 DDL on BOTH fresh-install DB and step-upgraded DB.
	var v141DDL string
	for _, m := range schemaMigrations() {
		if m.Version == 141 {
			v141DDL = m.DDL
			break
		}
	}
	if v141DDL == "" {
		t.Fatal("missing migration v141")
	}
	for label, targetDB := range map[string]*sql.DB{"fresh-install": db, "step-upgrade": legacyDB} {
		rTx, err := targetDB.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := rTx.ExecContext(ctx, v141DDL); err != nil {
			_ = rTx.Rollback()
			t.Fatalf("idempotent replay of v141 on %s failed: %v", label, err)
		}
		if err := rTx.Commit(); err != nil {
			t.Fatal(err)
		}
		assertControlClean(label+"-after-v141-replay", targetDB)
	}
	var afterReplayHost string
	if err := legacyMainDB.QueryRow(`SELECT payload->>'host_name' FROM cmdb_instances WHERE kind='cmdb_host_t' AND id='h-v137'`).Scan(&afterReplayHost); err != nil || afterReplayHost != "h1" {
		t.Fatalf("v141 replay lost main env data: got %q err=%v", afterReplayHost, err)
	}
	if err := secEnvDB.QueryRow(`SELECT payload->>'host_name' FROM cmdb_instances WHERE kind='cmdb_host_t' AND id='sec-h-v137'`).Scan(&secHostName); err != nil || secHostName != "sec-host" {
		t.Fatalf("v141 replay lost secondary env data: got %q err=%v", secHostName, err)
	}
}

// TestAuditMigrationV124ToLatestPreservesDataAndTriggers verifies Issue 13:
// upgrading a real v124 database containing multi-month platform & environment audit data
// through v125 (monthly partitioning) to the latest schema preserves all rows and IDs,
// keeps sequence nextval strictly above max(id), preserves row-level immutability triggers,
// and succeeds idempotently on subsequent migration replay.
func TestAuditMigrationV124ToLatestPreservesDataAndTriggers(t *testing.T) {
	ctx := t.Context()
	db := environmentTestDB(t)

	allMigs := schemaMigrations()
	var upTo124 []schemaMigration
	for _, m := range allMigs {
		if m.Version <= 124 {
			upTo124 = append(upTo124, m)
		}
	}
	tx124, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyMigrations(ctx, tx124, upTo124); err != nil {
		_ = tx124.Rollback()
		t.Fatalf("apply migrations up to v124: %v", err)
	}
	if err := tx124.Commit(); err != nil {
		t.Fatal(err)
	}

	// Confirm tables are still regular (non-partitioned) at v124.
	var platKind, envKind string
	if err := db.QueryRowContext(ctx, `SELECT
 (SELECT relkind::text FROM pg_class WHERE oid = to_regclass('audit_platform_logs')),
 (SELECT relkind::text FROM pg_class WHERE oid = to_regclass('audit_env_events'))`).Scan(&platKind, &envKind); err != nil {
		t.Fatal(err)
	}
	if platKind != "r" || envKind != "r" {
		t.Fatalf("expected regular tables at v124, got platform=%q env=%q", platKind, envKind)
	}
	if err := auditpkg.RefreshPartitionState(ctx, db); err != nil {
		t.Fatal(err)
	}

	// Seed multi-month audit rows at v124 (including historical months > 12 months ago).
	now := time.Now().UTC().Truncate(time.Microsecond)
	months := []time.Time{
		now.AddDate(-1, -4, 0),
		now.AddDate(0, -3, 0),
		now,
	}
	for i, ts := range months {
		if err := auditpkg.RecordPlatform(ctx, db, auditpkg.Event{
			OccurredAt:   ts,
			ActorID:      "v124-admin",
			Action:       "v124.upgrade.platform",
			ResourceType: "platform",
			ResourceID:   fmt.Sprintf("plat-%d", i),
			Outcome:      "success",
		}); err != nil {
			t.Fatalf("insert v124 platform audit %d: %v", i, err)
		}
		if err := auditpkg.RecordEnv(ctx, db, auditpkg.Event{
			OccurredAt:   ts,
			ProjectID:    "main",
			ActorID:      "v124-admin",
			Action:       "v124.upgrade.env",
			ResourceType: "deploy",
			ResourceID:   fmt.Sprintf("env-%d", i),
			Outcome:      "success",
		}); err != nil {
			t.Fatalf("insert v124 env audit %d: %v", i, err)
		}
	}

	var maxPlatBefore, maxEnvBefore int64
	if err := db.QueryRowContext(ctx, `SELECT max(id) FROM audit_platform_logs`).Scan(&maxPlatBefore); err != nil || maxPlatBefore < 3 {
		t.Fatalf("unexpected v124 platform max(id)=%d err=%v", maxPlatBefore, err)
	}
	if err := db.QueryRowContext(ctx, `SELECT max(id) FROM audit_env_events`).Scan(&maxEnvBefore); err != nil || maxEnvBefore < 3 {
		t.Fatalf("unexpected v124 env max(id)=%d err=%v", maxEnvBefore, err)
	}

	// Upgrade v124 -> latest via real app.New startup path.
	s, err := New(ctx, db, Options{AdminPassword: testEnvironmentPassword})
	if err != nil {
		t.Fatalf("upgrade from v124 to latest failed: %v", err)
	}
	defer closeProjectionScopes(s)

	// Verify tables are now partitioned and all v124 rows + original IDs are intact.
	if err := db.QueryRowContext(ctx, `SELECT
 (SELECT relkind::text FROM pg_class WHERE oid = to_regclass('audit_platform_logs')),
 (SELECT relkind::text FROM pg_class WHERE oid = to_regclass('audit_env_events'))`).Scan(&platKind, &envKind); err != nil {
		t.Fatal(err)
	}
	if platKind != "p" || envKind != "p" {
		t.Fatalf("expected partitioned tables after upgrade, got platform=%q env=%q", platKind, envKind)
	}
	var platCount, envCount int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM audit_platform_logs WHERE action='v124.upgrade.platform'`).Scan(&platCount); err != nil || platCount != 3 {
		t.Fatalf("expected 3 preserved v124 platform audit rows, got %d err=%v", platCount, err)
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM audit_env_events WHERE action='v124.upgrade.env'`).Scan(&envCount); err != nil || envCount != 3 {
		t.Fatalf("expected 3 preserved v124 env audit rows, got %d err=%v", envCount, err)
	}

	// Verify sequence values advance strictly beyond max(id) on new inserts.
	if err := auditpkg.RecordPlatform(ctx, db, auditpkg.Event{
		ActorID:      "v125-admin",
		Action:       "v125.post_upgrade.platform",
		ResourceType: "platform",
		ResourceID:   "post-plat",
		Outcome:      "success",
	}); err != nil {
		t.Fatalf("post-upgrade platform insert failed: %v", err)
	}
	if err := auditpkg.RecordEnv(ctx, db, auditpkg.Event{
		ProjectID:    "main",
		ActorID:      "v125-admin",
		Action:       "v125.post_upgrade.env",
		ResourceType: "deploy",
		ResourceID:   "post-env",
		Outcome:      "success",
	}); err != nil {
		t.Fatalf("post-upgrade env insert failed: %v", err)
	}
	var newPlatID, newEnvID int64
	if err := db.QueryRowContext(ctx, `SELECT id FROM audit_platform_logs WHERE action='v125.post_upgrade.platform'`).Scan(&newPlatID); err != nil || newPlatID <= maxPlatBefore {
		t.Fatalf("expected post-upgrade platform id > %d, got %d err=%v", maxPlatBefore, newPlatID, err)
	}
	if err := db.QueryRowContext(ctx, `SELECT id FROM audit_env_events WHERE action='v125.post_upgrade.env'`).Scan(&newEnvID); err != nil || newEnvID <= maxEnvBefore {
		t.Fatalf("expected post-upgrade env id > %d, got %d err=%v", maxEnvBefore, newEnvID, err)
	}

	// Verify immutability triggers remain enforced on migrated and newly inserted rows.
	if _, err := db.ExecContext(ctx, `UPDATE audit_platform_logs SET action='tampered' WHERE id=$1`, maxPlatBefore); err == nil {
		t.Fatal("expected UPDATE on migrated audit_platform_logs row to be blocked by trigger")
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM audit_platform_logs WHERE id=$1`, newPlatID); err == nil {
		t.Fatal("expected DELETE on post-upgrade audit_platform_logs row to be blocked by trigger")
	}
	if _, err := db.ExecContext(ctx, `UPDATE audit_env_events SET action='tampered' WHERE id=$1`, maxEnvBefore); err == nil {
		t.Fatal("expected UPDATE on migrated audit_env_events row to be blocked by trigger")
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM audit_env_events WHERE id=$1`, newEnvID); err == nil {
		t.Fatal("expected DELETE on post-upgrade audit_env_events row to be blocked by trigger")
	}

	// Verify re-running migrations on the upgraded database is an idempotent no-op.
	txReplay, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := applySchema(ctx, txReplay); err != nil {
		_ = txReplay.Rollback()
		t.Fatalf("idempotent schema replay failed: %v", err)
	}
	if err := txReplay.Commit(); err != nil {
		t.Fatal(err)
	}
}
