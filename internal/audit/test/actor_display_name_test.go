package audit_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/testkit"
)

func TestAuditReadResolvesDisplayNamePreservingRawIdentityAndSignaturePostgres(t *testing.T) {
	ctx := context.Background()
	db := testkit.Postgres(t)
	if _, err := db.Exec(`CREATE FUNCTION deny_frozen_overwrite() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'immutable'; END $$;` + audit.UnifiedAuditSchema + audit.SignKeyIDSchema); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE iam_users(id text PRIMARY KEY, name text NOT NULL DEFAULT '', username text NOT NULL DEFAULT '')`); err != nil {
		t.Fatal(err)
	}

	signer, err := audit.ParseAuditSigner("fixture-audit-hmac-key-0123456789abcdef", false, "")
	if err != nil {
		t.Fatal(err)
	}
	audit.SetActiveAuditSigner(signer)
	t.Cleanup(func() { audit.SetActiveAuditSigner(nil) })

	uidFull := "117b8d0f406e3f0e7bdc9087388adc3b"
	uidUserOnly := "228c9e1a517f401f8ceda198499bed4c"
	uidDeleted := "339daf2b628051209dfeb2a95aacfe5d"
	if _, err := db.Exec(`INSERT INTO iam_users(id, name, username) VALUES
		($1, '运维管理员', 'ops-admin'),
		($2, '', 'fallback-user')`, uidFull, uidUserOnly); err != nil {
		t.Fatal(err)
	}

	// 1. Account event (like native_accounts.go AccountEvent -> RecordAccountEventDB):
	//    prepareEvent stores immutable actor_id in both actor_id and actor_name when meta.ActorName is empty.
	if err := audit.RecordAccountEventDB(ctx, db, uidFull, uidFull, "credential.change"); err != nil {
		t.Fatal(err)
	}
	// 2. Account event for a user with empty display name -> falls back to username.
	if err := audit.RecordAccountEventDB(ctx, db, uidUserOnly, uidUserOnly, "account.update"); err != nil {
		t.Fatal(err)
	}
	// 3. Explicit historical actor_name snapshot distinct from actor_id -> must be preserved verbatim.
	if err := audit.RecordPlatform(ctx, db, audit.Event{
		ActorID:      uidFull,
		ActorName:    "历史快照姓名",
		Action:       "system.settings.update",
		ResourceType: "settings",
		ResourceID:   "site",
		Outcome:      "success",
	}); err != nil {
		t.Fatal(err)
	}
	// 4. Deleted/unknown user -> safely falls back to actor_id without error.
	if err := audit.RecordAccountEventDB(ctx, db, uidDeleted, uidDeleted, "credential.reset"); err != nil {
		t.Fatal(err)
	}
	// 5. Environment event via RecordEnvSimple -> also falls back to iam_users.name while preserving actor_id & signature.
	if err := audit.RecordEnvSimple(ctx, db, "main", uidFull, "deploy.stack.create", "stk-01"); err != nil {
		t.Fatal(err)
	}

	// Verify stored raw rows still retain immutable actor_id and raw actor_name in DB.
	var storedActorID, storedActorName, storedSig string
	if err := db.QueryRowContext(ctx, `SELECT actor_id, actor_name, signature FROM audit_platform_logs WHERE action='credential.change'`).
		Scan(&storedActorID, &storedActorName, &storedSig); err != nil {
		t.Fatal(err)
	}
	if storedActorID != uidFull || storedActorName != uidFull || storedSig == "" {
		t.Fatalf("raw DB row altered: actor_id=%q actor_name=%q sig_len=%d", storedActorID, storedActorName, len(storedSig))
	}

	svc := audit.SearchService{
		DB: db,
		PlatformAuth: func(http.ResponseWriter, *http.Request) (httpx.Actor, bool) {
			return httpx.Actor{ID: uidFull, IsAdmin: true}, true
		},
		ProjectAuth: func(http.ResponseWriter, *http.Request, string) (httpx.Actor, bool) {
			return httpx.Actor{ID: uidFull, Role: "admin", IsAdmin: true}, true
		},
	}

	// Query platform audit logs (GET /api/v1/system/audit-logs).
	req := httptest.NewRequest(http.MethodGet, "/api/v1/system/audit-logs?limit=20", nil)
	rec := httptest.NewRecorder()
	svc.ListPlatformAuditLogs(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("ListPlatformAuditLogs HTTP %d: %s", rec.Code, rec.Body.String())
	}
	var platResp struct {
		Items []audit.UnifiedAuditEntry `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &platResp); err != nil {
		t.Fatal(err)
	}
	byAction := map[string]audit.UnifiedAuditEntry{}
	for _, it := range platResp.Items {
		byAction[it.Action] = it
	}
	for _, tc := range []struct {
		action        string
		wantActorID   string
		wantActorName string
	}{
		{"credential.change", uidFull, "运维管理员"},
		{"account.update", uidUserOnly, "fallback-user"},
		{"system.settings.update", uidFull, "历史快照姓名"},
		{"credential.reset", uidDeleted, uidDeleted},
	} {
		it, ok := byAction[tc.action]
		if !ok {
			t.Fatalf("missing platform audit action %q", tc.action)
		}
		if it.ActorID != tc.wantActorID || it.ActorName != tc.wantActorName {
			t.Fatalf("platform action %q: actorId=%q actorName=%q, want (%q, %q)", tc.action, it.ActorID, it.ActorName, tc.wantActorID, tc.wantActorName)
		}
		if !it.Verified || it.VerificationStatus != audit.VerifyStatusVerified {
			t.Fatalf("platform action %q signature verification broken: verified=%v status=%q", tc.action, it.Verified, it.VerificationStatus)
		}
	}

	// Query environment audit logs (GET /api/v1/environments/main/audit-logs).
	envReq := httptest.NewRequest(http.MethodGet, "/api/v1/environments/main/audit-logs?limit=20", nil)
	envReq.SetPathValue("project", "main")
	envRec := httptest.NewRecorder()
	svc.ListEnvAuditLogs(envRec, envReq)
	if envRec.Code != http.StatusOK {
		t.Fatalf("ListEnvAuditLogs HTTP %d: %s", envRec.Code, envRec.Body.String())
	}
	var envResp struct {
		Items []audit.UnifiedAuditEntry `json:"items"`
	}
	if err := json.Unmarshal(envRec.Body.Bytes(), &envResp); err != nil {
		t.Fatal(err)
	}
	if len(envResp.Items) != 1 {
		t.Fatalf("env audit items = %d, want 1", len(envResp.Items))
	}
	gotEnv := envResp.Items[0]
	if gotEnv.ActorID != uidFull || gotEnv.ActorName != "运维管理员" {
		t.Fatalf("env audit actorId=%q actorName=%q, want (%q, 运维管理员)", gotEnv.ActorID, gotEnv.ActorName, uidFull)
	}
	if !gotEnv.Verified || gotEnv.VerificationStatus != audit.VerifyStatusVerified {
		t.Fatalf("env audit signature verification broken: verified=%v status=%q", gotEnv.Verified, gotEnv.VerificationStatus)
	}

	// Also verify legacy operationLogs endpoint resolves u.username instead of raw 32-hex ID.
	mux := http.NewServeMux()
	audit.RegisterOperationLogs(mux, db, func(http.ResponseWriter, *http.Request, bool) (httpx.PortalViewer, bool) {
		return httpx.PortalViewer{}, true
	}, "")
	opReq := httptest.NewRequest(http.MethodGet, audit.OperationLogPath+"?pageNum=1&pageSize=20&operation=credential.change", nil)
	opRec := httptest.NewRecorder()
	mux.ServeHTTP(opRec, opReq)
	if opRec.Code != http.StatusOK {
		t.Fatalf("operationLogs HTTP %d: %s", opRec.Code, opRec.Body.String())
	}
	var opResp struct {
		List []struct {
			Username  string `json:"username"`
			CreatedBy string `json:"createdBy"`
		} `json:"list"`
	}
	if err := json.Unmarshal(opRec.Body.Bytes(), &opResp); err != nil {
		t.Fatal(err)
	}
	if len(opResp.List) != 1 || opResp.List[0].Username != "ops-admin" || opResp.List[0].CreatedBy != "ops-admin" {
		t.Fatalf("operationLogs unexpected actor resolution: body=%s parsed=%+v", opRec.Body.String(), opResp.List)
	}
}
