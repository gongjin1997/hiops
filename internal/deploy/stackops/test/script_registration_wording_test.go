package stackops_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/stack"
)

func TestStackAndStackOpsScriptRegistrationWordingPostgres(t *testing.T) {
	ctx := context.Background()
	f := modernCommandFixture(t, 60)

	// 1. stack.SaveTemplateStackOpsTx: missing scriptId / non-existent script / non-approved script
	//    all return registration wording ("已登记"/"保存登记") without legacy "批准".
	seed(t, f.db, `ALTER TABLE ops_scripts ADD COLUMN IF NOT EXISTS created_date timestamptz DEFAULT now();
 INSERT INTO ops_scripts(id,appid,script_name,type,content,sha256,script_status,execute_user,param_rules,registry_revision)
 VALUES
   ('script-revoked','app-demo','revoked-demo','shell','echo revoked',encode(sha256('echo revoked'::bytea),'hex'),'revoked','runner','{}'::jsonb,3),
   ('script-tampered','app-demo','tampered-demo','shell','echo modified',encode(sha256('echo original'::bytea),'hex'),'approved','runner','{}'::jsonb,4)`)

	saveCases := []struct {
		name     string
		scriptID string
		wantSub  string
	}{
		{"empty_script_id", "", "已登记脚本"},
		{"missing_script", "script-missing", "新建并保存登记"},
		{"revoked_script", "script-revoked", "未处于已登记状态(revoked)"},
	}
	for _, tc := range saveCases {
		t.Run("SaveTemplateStackOps_"+tc.name, func(t *testing.T) {
			tx, err := f.db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			_, err = stack.SaveTemplateStackOpsTx(ctx, tx, "app-demo", "tpl-demo", "v1", "operator", []contract.StackOpsCommand{{
				CommandName: "restart",
				ScriptID:    tc.scriptID,
				ExecUser:    "runner",
			}}, nil)
			if err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
			msg := err.Error()
			if !strings.Contains(msg, tc.wantSub) || strings.Contains(msg, "批准") {
				t.Fatalf("case %s: got %q, want substring %q without 批准", tc.name, msg, tc.wantSub)
			}
		})
	}

	// 2. HTTP stackops/api.go:356 (legacy single-host) AND stackops/modern_command.go:127 (modern group):
	//    save valid command binding on script-demo, tamper ops_scripts.content in DB, and verify
	//    BOTH endpoints return HTTP 422 "命令绑定的脚本内容与登记时不一致，无法执行" (no "批准").
	cmdPayload := `{"templateVersion":"v1","commands":[{"commandName":"restart","scriptId":"script-demo","execUser":"runner","timeoutSeconds":60,"paramMappings":{"zone":"${envTag}","fixed":"steady","sid":"${stack.id}"}}],"statusChecks":[]}`
	f.expect(t, "PUT", cfgURL, cmdPayload, 200)

	// Tamper script-demo content without updating sha256.
	seed(t, f.db, `UPDATE ops_scripts SET content='TAMPERED_BODY' WHERE id='script-demo'`)

	// Legacy single-host endpoint -> internal/deploy/stackops/api.go:356
	wLegacy := f.send("POST", oldURL+"/commands/restart/run", `{}`)
	if wLegacy.Code != 422 {
		t.Fatalf("legacy tampered run status=%d want 422 body=%s", wLegacy.Code, wLegacy.Body.String())
	}
	if !strings.Contains(wLegacy.Body.String(), "内容与登记时不一致，无法执行") || strings.Contains(wLegacy.Body.String(), "批准") {
		t.Fatalf("legacy tampered run unexpected body=%s", wLegacy.Body.String())
	}

	// Read current modern commandBinding so binding check passes and reaches digest check (modern_command.go:127).
	modernView := f.read(t, newURL)
	binding, _ := modernView["commandBinding"].(string)
	if binding == "" {
		t.Fatalf("expected modern commandBinding, got %+v", modernView)
	}
	modernReq, _ := json.Marshal(map[string]any{"expectedBinding": binding})
	wModern := f.send("POST", modernRunURL, string(modernReq))
	if wModern.Code != 422 {
		t.Fatalf("modern tampered run status=%d want 422 body=%s", wModern.Code, wModern.Body.String())
	}
	if !strings.Contains(wModern.Body.String(), "内容与登记时不一致，无法执行") || strings.Contains(wModern.Body.String(), "批准") {
		t.Fatalf("modern tampered run unexpected body=%s", wModern.Body.String())
	}
}
