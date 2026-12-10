package app

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"hiops/internal/approval"
	"hiops/internal/delivery"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/objectstore"
	"hiops/internal/ops"
)

// simulatedPublicWebhookTarget maps a public documentation IP (93.184.216.34:<port>) to an
// in-process httptest.Server while keeping the REAL objectstore.NewSafeOutboundClient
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
	client := objectstore.NewSafeOutboundClient(timeout, true, false)
	realDial := client.Transport.(*http.Transport).DialContext
	client.Transport.(*http.Transport).DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if addr == publicHostPort {
			return (&net.Dialer{Timeout: timeout}).DialContext(ctx, network, u.Host)
		}
		return realDial(ctx, network, addr)
	}
	return "http://" + publicHostPort, &approval.WebhookHTTPConfig{
		// Leave ValidateURL nil so REAL objectstore.CheckStrictOutboundURLPolicy always executes!
		Client: client,
	}
}

func TestApprovalCenterAllFourTypesSoDPoliciesAndNotifications(t *testing.T) {
	db := openTestDB(t)
	s, err := New(context.Background(), db, Options{
		AdminPassword: "ApprAdmin-Pass!2026",
		Delivery:      delivery.Options{CredentialKey: strings.Repeat("3c", 32)},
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
	s.approvalWebhookHTTP = whCfg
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

	opID, opCookie := provision("appr-op", iam.RoleEnvOperator)
	_, admin2 := provision("appr-admin2", iam.RoleEnvAdmin)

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
INSERT INTO change_plans(id,project_id,requester,intent_key,fingerprint,spec,state,revision)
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
	if _, err := db.Exec(`UPDATE change_plans SET state='review' WHERE id='chg-appr-1'`); err != nil {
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
INSERT INTO inventory_groups(project_id,id,tree,name) VALUES('main','bg-1','business','核心业务'),('main','rg-1','resource','生产池');
INSERT INTO inventory_models(project_id,id,name,fields) VALUES('main','mod-host','主机','[]');
INSERT INTO inventory_assets(project_id,id,model_id,name,external_key,environment,business_group,resource_group,attrs) VALUES
 ('main','asset-1','mod-host','app-node-01','ext-1','production','bg-1','rg-1','{}'),
 ('main','asset-2','mod-host','app-node-02','ext-2','production','bg-1','rg-1','{}');
INSERT INTO inventory_requests(project_id,id,asset_id,requester,purpose,state,actor,reason) VALUES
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
		worked, werr := s.ProcessPendingApprovalWebhook(context.Background())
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
		Delivery:      delivery.Options{CredentialKey: strings.Repeat("4d", 32)},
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
		worked, werr := s.ProcessPendingApprovalWebhook(ctx)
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
	s.approvalWebhookHTTP = whCfg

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
		worked, werr := s.ProcessPendingApprovalWebhook(ctx)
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
	noKeySrv.approvalWebhookHTTP = whCfg
	noKeyH := noKeySrv.Handler(nil)
	noKeyAdmin := identityCookie(identityRequest(t, noKeyH, "POST", "/api/v1/login", map[string]string{
		"username": "admin", "password": "NoKey-Pass!2026",
	}, nil, 200, nil))
	identityRequest(t, noKeyH, "PUT", "/api/v1/environments/main/approval-channels", map[string]any{
		"items": []map[string]any{{"kind": "webhook", "name": "无密钥测试", "target": publicURL + "/nokey", "enabled": true}},
	}, noKeyAdmin, 500, nil)
}
