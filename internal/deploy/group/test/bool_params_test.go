package group_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"hiops/internal/configcenter"
	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/model"
	"hiops/internal/deploy/runconfig"
)

func TestModelParameterMatchesBooleanStrictness(t *testing.T) {
	decl := contract.Document{"name": "skipInit", "type": "boolean"}
	declAlias := contract.Document{"name": "skipInit", "type": "bool"}

	for _, valid := range []contract.Document{
		{"type": "boolean", "value": false},
		{"type": "boolean", "value": true},
		{"type": "bool", "value": false},
		{"type": "boolean", "value": "false"},
		{"type": "boolean", "value": "true"},
	} {
		if !runconfig.ModelParameterMatches(nil, decl, valid) {
			t.Errorf("expected boolean decl to match %+v", valid)
		}
		if !runconfig.ModelParameterMatches(nil, declAlias, valid) {
			t.Errorf("expected bool alias decl to match %+v", valid)
		}
	}

	for _, invalid := range []contract.Document{
		{"type": "boolean"},
		{"type": "boolean", "value": nil},
		{"type": "boolean", "value": ""},
		{"type": "boolean", "value": "yes"},
		{"type": "boolean", "value": "0"},
		{"type": "boolean", "value": 0},
		{"type": "string", "value": "false"},
		{"type": "hosts", "value": []contract.Document{{"hostName": "h1"}}},
	} {
		if runconfig.ModelParameterMatches(nil, decl, invalid) {
			t.Errorf("expected boolean decl to reject %+v", invalid)
		}
	}
}

func TestVersionedDeclaredVarsBooleanSaveReadDefaultsAndDeployPostgres(t *testing.T) {
	db := modelDB(t)
	if _, err := db.Exec(configcenter.SplitSchema); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	registerGroupMux(mux, db, func(h http.Handler) http.Handler { return h }, nil)

	server := httptest.NewServer(mux)
	defer server.Close()

	call := func(path string, payload any, wantCode string) contract.Document {
		t.Helper()
		body, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequest(http.MethodPost, server.URL+path, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("appid", "owner")
		req.Header.Set("userid", "operator")
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var reply contract.Document
		if err := json.NewDecoder(resp.Body).Decode(&reply); err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != http.StatusOK || reply.String("code") != wantCode {
			t.Fatalf("%s: HTTP %d code=%s msg=%s", path, resp.StatusCode, reply.String("code"), reply.String("msg"))
		}
		return reply
	}

	// 1. Reject invalid varType and invalid boolean defaultVal with field-located message.
	badType := call(contract.AppModelVersionPrefix+"/save", contract.Document{
		"amName":    "invalid-var-type",
		"amVersion": "1.0.0",
		"amType":    "app",
		"declaredVars": []contract.Document{
			{"key": "bad", "varType": "int", "defaultVal": "1"},
		},
		"steps": []contract.Document{{"stepType": "startStep", "stepName": "ready"}},
	}, "201")
	if !strings.Contains(badType.String("msg"), "declaredVars[0].varType") {
		t.Fatalf("expected declaredVars[0].varType in error, got %q", badType.String("msg"))
	}

	badBool := call(contract.AppModelVersionPrefix+"/save", contract.Document{
		"amName":    "invalid-bool-default",
		"amVersion": "1.0.0",
		"amType":    "app",
		"declaredVars": []contract.Document{
			{"key": "skipInit", "varType": "boolean", "defaultVal": "yes"},
		},
		"steps": []contract.Document{{"stepType": "startStep", "stepName": "ready"}},
	}, "201")
	if !strings.Contains(badBool.String("msg"), "declaredVars[0].defaultVal") {
		t.Fatalf("expected declaredVars[0].defaultVal in error, got %q", badBool.String("msg"))
	}

	for _, tc := range []struct {
		name      string
		entry     contract.Document
		wantField string
	}{
		{"varTypeArray", contract.Document{"key": "enabled", "varType": []any{"boolean"}, "defaultVal": "false"}, "declaredVars[0].varType"},
		{"varTypeObject", contract.Document{"key": "enabled", "varType": contract.Document{"name": "bool"}, "defaultVal": false}, "declaredVars[0].varType"},
		{"typeObject", contract.Document{"key": "enabled", "type": contract.Document{"name": "bool"}, "defaultVal": false}, "declaredVars[0].type"},
		{"keyArray", contract.Document{"key": []any{"enabled"}, "varType": "boolean"}, "declaredVars[0].key"},
		{"descObject", contract.Document{"key": "enabled", "varType": "boolean", "desc": contract.Document{"text": "x"}}, "declaredVars[0].desc"},
	} {
		reply := call(contract.AppModelVersionPrefix+"/save", contract.Document{
			"amName":       "invalid-nonstring-" + tc.name,
			"amVersion":    "1.0.0",
			"amType":       "app",
			"declaredVars": []contract.Document{tc.entry},
			"steps":        []contract.Document{{"stepType": "startStep", "stepName": "ready"}},
		}, "201")
		if !strings.Contains(reply.String("msg"), tc.wantField) {
			t.Fatalf("%s: expected %q in error, got %q", tc.name, tc.wantField, reply.String("msg"))
		}
	}

	// 2. Save versioned model declaring boolean false, boolean true, boolean unset, string, and hosts.
	saved := call(contract.AppModelVersionPrefix+"/save", contract.Document{
		"amName":    "bool-vars-model",
		"amVersion": "1.0.0",
		"amType":    "app",
		"stepParams": []contract.Document{
			{"name": "skipInit", "type": "boolean", "desc": "是否跳过等待"},
			{"name": "mustSetFlag", "type": "boolean", "desc": "无默认值布尔参数"},
		},
		"declaredVars": []contract.Document{
			{"key": "skipInit", "varType": "boolean", "defaultVal": false, "desc": "默认不跳过"},
			{"key": "enableAudit", "varType": "bool", "defaultVal": "true", "desc": "默认开启"},
			{"key": "mustSetFlag", "varType": "boolean", "desc": "未设默认值"},
			{"key": "region", "varType": "string", "defaultVal": "cn"},
			{"key": "targets", "varType": "host", "defaultVal": "web-01,web-02"},
		},
		"steps": []contract.Document{
			{"stepType": "sleepStep", "stepName": "await", "startAmId": "src", "startName": "ready", "amName": "src", "skip": "${skipInit}"},
		},
	}, "200")
	amID := contract.ObjectField(saved, "data").String("amId")

	// 3. Query saved version and check round-trip + DeclaredVarDefaults distinction (false vs unset).
	verReply := call(contract.AppModelVersionPrefix+"/queryVersion", contract.Document{
		"amId":      amID,
		"amVersion": "1.0.0",
	}, "200")
	verDoc := contract.ObjectField(verReply, "data")
	defaults := model.DeclaredVarDefaults(verDoc)
	if v, ok := defaults["skipInit"]; !ok || v.String("type") != "boolean" || v["value"] != false {
		t.Fatalf("skipInit default should be bool false, got %+v", defaults["skipInit"])
	}
	if v, ok := defaults["enableAudit"]; !ok || v.String("type") != "boolean" || v["value"] != true {
		t.Fatalf("enableAudit default should be bool true, got %+v", defaults["enableAudit"])
	}
	if _, exists := defaults["mustSetFlag"]; exists {
		t.Fatalf("unset boolean mustSetFlag must NOT appear in DeclaredVarDefaults: %+v", defaults["mustSetFlag"])
	}
	if v, ok := defaults["targets"]; !ok || v.String("type") != "hosts" || v["value"] != "web-01,web-02" {
		t.Fatalf("targets default mismatch: %+v", defaults["targets"])
	}

	// 4. Deploy model: omitted mustSetFlag (no default) MUST fail; empty string MUST fail; explicit false succeeds!
	call(contract.DeployPrefix+"/deployApp", contract.Document{
		"amId":      amID,
		"amVersion": "1.0.0",
		"jobName":   "missing-unset-bool",
		"regions":   "default",
		"timeOut":   30,
	}, "201")

	call(contract.DeployPrefix+"/deployApp", contract.Document{
		"amId":      amID,
		"amVersion": "1.0.0",
		"jobName":   "empty-unset-bool",
		"regions":   "default",
		"timeOut":   30,
		"inputParams": []contract.Document{
			{"key": "mustSetFlag", "type": "boolean", "value": ""},
		},
	}, "201")

	call(contract.DeployPrefix+"/deployApp", contract.Document{
		"amId":      amID,
		"amVersion": "1.0.0",
		"jobName":   "invalid-bool-input",
		"regions":   "default",
		"timeOut":   30,
		"inputParams": []contract.Document{
			{"key": "mustSetFlag", "type": "boolean", "value": "yes"},
		},
	}, "201")

	// Explicit false for mustSetFlag, skipInit falls back to declaredVars false -> sleepStep NOT skipped.
	runDefaultFalse := call(contract.DeployPrefix+"/deployApp", contract.Document{
		"amId":      amID,
		"amVersion": "1.0.0",
		"jobName":   "explicit-false-succeeds",
		"regions":   "default",
		"timeOut":   30,
		"inputParams": []contract.Document{
			{"key": "mustSetFlag", "type": "boolean", "value": false},
		},
	}, "200")
	var msgFalse string
	if err := db.QueryRow(`SELECT l.payload#>>'{execResult,0,msg}' FROM deploy_stack_logs l
		JOIN deploy_stack_tasks t ON t.id=l.payload->>'taskId'
		WHERE l.family=$1 AND t.family=$2 AND t.payload->>'jobId'=$3`,
		contract.TaskLogFamily, contract.TaskFamily, runDefaultFalse.String("jobId")).Scan(&msgFalse); err != nil {
		t.Fatalf("read log for default false run: %v", err)
	}
	if msgFalse == "skip=true,步骤跳过" {
		t.Fatalf("default false should not skip sleepStep, got %q", msgFalse)
	}

	// Explicit override skipInit=true -> sleepStep skipped!
	runOverrideTrue := call(contract.DeployPrefix+"/deployApp", contract.Document{
		"amId":      amID,
		"amVersion": "1.0.0",
		"jobName":   "override-skip-true",
		"regions":   "default",
		"timeOut":   30,
		"inputParams": []contract.Document{
			{"key": "mustSetFlag", "type": "boolean", "value": false},
			{"key": "skipInit", "type": "boolean", "value": true},
		},
	}, "200")
	var msgTrue string
	if err := db.QueryRow(`SELECT l.payload#>>'{execResult,0,msg}' FROM deploy_stack_logs l
		JOIN deploy_stack_tasks t ON t.id=l.payload->>'taskId'
		WHERE l.family=$1 AND t.family=$2 AND t.payload->>'jobId'=$3`,
		contract.TaskLogFamily, contract.TaskFamily, runOverrideTrue.String("jobId")).Scan(&msgTrue); err != nil {
		t.Fatalf("read log for override true run: %v", err)
	}
	if msgTrue != "skip=true,步骤跳过" {
		t.Fatalf("override skipInit=true expected skip message, got %q", msgTrue)
	}

	// 5. Legacy config-tag boolean default parsing (false/true vs invalid).
	if _, err := db.Exec(`INSERT INTO config_labels(id,payload) VALUES
		('bool-label','{"appId":"owner","labelName":"bool-tag"}'),
		('bad-bool-label','{"appId":"owner","labelName":"bad-bool-tag"}');
	INSERT INTO config_items(id,payload) VALUES
		('cfg-b1','{"appId":"owner","confId":"bool-label","key":"mustSetFlag","type":"string","value":"false"}'),
		('cfg-b2','{"appId":"owner","confId":"bad-bool-label","key":"mustSetFlag","type":"string","value":"notabool"}')`); err != nil {
		t.Fatal(err)
	}
	// Seed a legacy flat model referencing config label with boolean stepParam.
	if _, err := db.Exec(`INSERT INTO deploy_templates(family,id,payload) VALUES
		('dp_appmodel_t','cfg-bool-ok','{"amId":"cfg-bool-ok","appId":"owner","amName":"cfg-ok","amVersion":"1","amType":"app","share":"N","defaultFlageId":"bool-label","stepParams":[{"name":"mustSetFlag","type":"boolean"}],"steps":[{"stepType":"startStep","stepName":"ready"}]}'),
		('dp_appmodel_t','cfg-bool-bad','{"amId":"cfg-bool-bad","appId":"owner","amName":"cfg-bad","amVersion":"1","amType":"app","share":"N","defaultFlageId":"bad-bool-label","stepParams":[{"name":"mustSetFlag","type":"boolean"}],"steps":[{"stepType":"startStep","stepName":"ready"}]}')`); err != nil {
		t.Fatal(err)
	}
	call(contract.DeployPrefix+"/deployApp", contract.Document{
		"amId": "cfg-bool-ok", "jobName": "cfg-bool-ok-run", "regions": "default", "timeOut": 30,
	}, "200")
	badCfg := call(contract.DeployPrefix+"/deployApp", contract.Document{
		"amId": "cfg-bool-bad", "jobName": "cfg-bool-bad-run", "regions": "default", "timeOut": 30,
	}, "201")
	if !strings.Contains(badCfg.String("msg"), "true 或 false") {
		t.Fatalf("expected invalid config bool error, got %q", badCfg.String("msg"))
	}
	_ = fmt.Sprintf("verified %s", amID)
}
