package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"hiops/internal/approval"
	"hiops/internal/iam"
)

func TestApprovalCenterAllFourTypesSoDPoliciesAndNotifications(t *testing.T) {
	db := openTestDB(t)
	s, err := New(context.Background(), db, Options{AdminPassword: "ApprAdmin-Pass!2026"})
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler(nil)

	// Local webhook receiver to verify optional webhook notifications (方案 6.11).
	var whMu sync.Mutex
	var whEvents []map[string]any
	whSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]any
		_ = json.NewDecoder(r.Body).Decode(&payload)
		whMu.Lock()
		whEvents = append(whEvents, payload)
		whMu.Unlock()
		w.WriteHeader(200)
	}))
	defer whSrv.Close()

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
	identityRequest(t, h, "PUT", "/api/v1/environments/main/approval-channels", map[string]any{
		"items": []map[string]any{
			{"kind": "in_app", "name": "站内待办", "enabled": true},
			{"kind": "webhook", "name": "测试通知钩子", "target": whSrv.URL, "enabled": true},
		},
	}, admin1, 200, nil)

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
	// Self-approval blocked (403), peer admin2 approves chg-appr-1 and rejects chg-appr-2.
	identityRequest(t, h, "POST", "/api/v1/environments/main/approvals/change/chg-appr-1/decision", map[string]any{
		"action": "approve", "reason": "自批", "revision": 1,
	}, admin1, 403, nil)
	identityRequest(t, h, "POST", "/api/v1/environments/main/approvals/change/chg-appr-1/decision", map[string]any{
		"action": "approve", "reason": "方案核验通过", "revision": 1,
	}, admin2, 200, nil)
	identityRequest(t, h, "POST", "/api/v1/environments/main/approvals/change/chg-appr-2/decision", map[string]any{
		"action": "reject", "reason": "缺少回滚预案", "revision": 1,
	}, admin2, 200, nil)
	// Transition chg-appr-1 to 'review' -> applicant cannot accept (403), peer admin2 accepts (200)!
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
	// 5. Unified query & in-app/webhook notifications check!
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

	whMu.Lock()
	whCount := len(whEvents)
	whMu.Unlock()
	if whCount == 0 {
		t.Fatal("expected webhook notification channel to receive approval events")
	}
}
