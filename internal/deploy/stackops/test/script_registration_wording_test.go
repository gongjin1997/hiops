package stackops_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/stack"
	"hiops/internal/exec"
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

	// 2. stack/deploy.go -> resolveApprovedScriptTx (stack/ops.go:515,524,532):
	//    empty / revoked / tampered script content through legacy stack deploy endpoint.
	base := contract.NewService(f.db, nil, nil, contract.StorageSources{
		ParameterEnvironment: "main",
		ParameterApp:         "app-demo",
		StackCommandExec: contract.StackCommandBackend{
			Queue: func(context.Context, *sql.Tx, contract.StackCommandRequest) (exec.Receipt, error) {
				t.Fatal("rejected script must not be queued")
				return exec.Receipt{}, nil
			},
		},
	})
	legacyMux := http.NewServeMux()
	stack.New(base).RegisterStacks(legacyMux, func(h http.Handler) http.Handler { return h })
	seed(t, f.db, `CREATE TABLE IF NOT EXISTS deploy_stack_logs(id text,family text,payload jsonb,PRIMARY KEY(family,id));
        CREATE TABLE IF NOT EXISTS deploy_stack_config_works(id text,payload jsonb);
        INSERT INTO deploy_stack_entries VALUES
          ('stack-leg-empty','{"stackId":"stack-leg-empty","appId":"app-demo","hostName":"host-1","hostIp":"192.0.2.1","runUser":"runner","command":[{"type":"script","name":"empty","script":""}]}'),
          ('stack-leg-revoked','{"stackId":"stack-leg-revoked","appId":"app-demo","hostName":"host-1","hostIp":"192.0.2.1","runUser":"runner","command":[{"type":"script","name":"rev","script":"echo revoked"}]}'),
          ('stack-leg-tampered','{"stackId":"stack-leg-tampered","appId":"app-demo","hostName":"host-1","hostIp":"192.0.2.1","runUser":"runner","command":[{"type":"script","name":"tam","script":"echo modified"}]}')`)
	deployCases := []struct {
		name    string
		stackID string
		cmd     string
		wantSub string
	}{
		{"empty_script", "stack-leg-empty", "empty", "未指定要执行的已登记脚本"},
		{"revoked_script", "stack-leg-revoked", "rev", "未处于已登记状态，已禁止执行"},
		{"tampered_script", "stack-leg-tampered", "tam", "内容与登记时不一致，已禁止执行"},
	}
	for _, tc := range deployCases {
		t.Run("LegacyStackDeploy_"+tc.name, func(t *testing.T) {
			raw, _ := json.Marshal(map[string]string{"exceType": tc.cmd, "stackId": tc.stackID})
			r := httptest.NewRequest(http.MethodPost, contract.StackStatusDeployPath, strings.NewReader(string(raw)))
			r.Header.Set("appid", "app-demo")
			r.Header.Set("userid", "operator")
			w := httptest.NewRecorder()
			legacyMux.ServeHTTP(w, r)
			body := w.Body.String()
			if !strings.Contains(body, tc.wantSub) || strings.Contains(body, "批准") {
				t.Fatalf("case %s: status=%d body=%s, want substring %q without 批准", tc.name, w.Code, body, tc.wantSub)
			}
		})
	}

	// 3. HTTP stackops/api.go:356 (legacy single-host) AND stackops/modern_command.go:127 (modern group):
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
