package stackops_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/stack"
	"hiops/internal/testkit"
)

func TestStackAndStackOpsScriptRegistrationWordingPostgres(t *testing.T) {
	ctx := context.Background()
	f := commandFixture(t, 60)

	// 1. stack.SaveTemplateStackOpsTx: missing scriptId / non-existent script / non-approved script
	//    all return registration wording ("已登记"/"保存登记") without legacy "批准".
	seed(t, f.db, `ALTER TABLE ops_scripts ADD COLUMN IF NOT EXISTS created_date timestamptz DEFAULT now();`)
	seed(t, f.db, `INSERT INTO ops_scripts(environment_id,id,script_name,type,file_id,sha256,script_status,execute_user,param_rules,registry_revision)
 VALUES
   ('main','script-revoked','revoked-demo','shell',$1,encode(sha256('echo revoked'::bytea),'hex'),'revoked','runner','{}'::jsonb,3),
   ('main','script-tampered','tampered-demo','shell',$2,encode(sha256('echo original'::bytea),'hex'),'approved','runner','{}'::jsonb,4)`, testkit.ScriptFile(t, f.db, "main", "echo revoked"), testkit.ScriptFile(t, f.db, "main", "echo modified"))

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
			current, err := stack.GetTemplateStackOpsTx(ctx, tx, "main", "tpl-demo", "v1")
			if err != nil {
				t.Fatal(err)
			}
			_, err = stack.SaveTemplateStackOpsTx(ctx, tx, "main", "operator", contract.StackOpsConfig{Revision: current.Revision, TemplateID: "tpl-demo", TemplateVersion: "v1", Commands: []contract.StackOpsCommand{{
				CommandName: "restart",
				ScriptID:    tc.scriptID,
			}}})
			if err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
			msg := err.Error()
			if !strings.Contains(msg, tc.wantSub) || strings.Contains(msg, "批准") {
				t.Fatalf("case %s: got %q, want substring %q without 批准", tc.name, msg, tc.wantSub)
			}
		})
	}

	// 2. Save a valid command binding on script-demo, tamper ops_scripts.content in the database and
	//    verify the run returns HTTP 422 "命令绑定的脚本内容与登记时不一致，无法执行" (no "批准").
	cmdPayload := `{"commands":[{"commandName":"restart","scriptId":"script-demo","execUser":"runner","timeoutSeconds":60,"paramMappings":{"zone":"${envTag}","fixed":"steady","sid":"${stackId}"}}],"statusChecks":[]}`
	f.expect(t, "PUT", cfgURL, cmdPayload, 200)

	// Tamper script-demo content without updating sha256.
	seed(t, f.db, `UPDATE ops_scripts SET file_id=$1 WHERE id='script-demo'`, testkit.ScriptFile(t, f.db, "main", "TAMPERED_BODY"))

	// Send the current commandBinding so the binding check passes and the digest check is reached.
	view := f.read(t, newURL)
	binding, _ := view["commandBinding"].(string)
	if binding == "" {
		t.Fatalf("expected commandBinding, got %+v", view)
	}
	body, _ := json.Marshal(map[string]any{"expectedBinding": binding})
	w := f.send("POST", runURL, string(body))
	if w.Code != 422 {
		t.Fatalf("tampered run status=%d want 422 body=%s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "内容与登记时不一致，无法执行") || strings.Contains(w.Body.String(), "批准") {
		t.Fatalf("tampered run unexpected body=%s", w.Body.String())
	}
}
