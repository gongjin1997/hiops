package app

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"hiops/internal/delivery"
	"hiops/internal/deploy"
	"hiops/internal/httpx"
	"hiops/internal/store"
)

func TestEngineeringModelFileApprovalPostgres(t *testing.T) {
	for _, kind := range []string{"single", "batch"} {
		t.Run(kind, func(t *testing.T) {
			ctx := t.Context()
			const file, target = "/fixture/input.bin", "/opt/hiops/files/engineering-fixture.bin"
			const risk = httpx.LegacyPrefix + "/api/v1/projects/main/operation-risk"
			const forged = "fake-client-approval"
			action := engineeringAPI + "/start/deploy/" + kind
			rule := deploy.IACFileRule{Environment: "main", App: "main", User: "1000", Source: "local", Reference: file,
				LocalFile: "/fixture/registered.bin", Destination: target, Mode: "0640", SHA256: releaseHash([]byte("fixture"))}
			raw, err := json.Marshal([]deploy.IACFileRule{rule})
			if err != nil {
				t.Fatal(err)
			}
			rules, err := deploy.ParseIACFileRegistry(string(raw))
			if err != nil {
				t.Fatal(err)
			}
			s, h := projectionServer(t, Options{IACFileRules: rules, Delivery: delivery.Options{CredentialKey: strings.Repeat("71", 32)}})
			admin := loginProjectionUser(t, h, "admin")
			actor := grantProjectionUser(t, h, admin, "main", "engineering-file-fixture", "operator")
			owner := loginProjectionUser(t, h, actor.Username)
			owners, admins := []*http.Cookie{owner}, []*http.Cookie{admin}
			call := func(method, path string, body any, cookies []*http.Cookie, headers map[string]string, status int) (*httptest.ResponseRecorder, portalInput) {
				t.Helper()
				req := httptest.NewRequest(method, path, bytes.NewBufferString(marshalEngineering(body))).WithContext(ctx)
				for _, c := range cookies {
					req.AddCookie(c)
				}
				for key, val := range headers {
					req.Header.Set(key, val)
				}
				res := httptest.NewRecorder()
				h.ServeHTTP(res, req)
				var v portalInput
				if res.Code != status || json.Unmarshal(res.Body.Bytes(), &v) != nil {
					t.Fatalf("%s %s: HTTP %d, expected %d: %s", method, path, res.Code, status, res.Body)
				}
				return res, v
			}
			post := func(path string, body any) portalInput {
				t.Helper()
				_, v := call("POST", path, body, owners, nil, 200)
				if !recSuccess(v) {
					t.Fatalf("%s rejected the fixture: %v", path, v)
				}
				return v
			}
			exec := func(q string, args ...any) {
				t.Helper()
				if _, err := s.DB.ExecContext(ctx, q, args...); err != nil {
					t.Fatal(err)
				}
			}
			template := portalText(post(deploy.Prefix+"/save", portalInput{"amName": "Fixture File", "amVersion": "1", "amType": "app", "share": "N",
				"steps": []portalInput{{"stepType": "sendFile", "stepName": "Registered File", "hostInfos": "$" + "{targets}", "filePath": file, "targetPath": target, "execUser": "1000"}}}), "data")
			if kind == "batch" {
				post(deploy.GroupPrefix+"/save", portalInput{"groupName": "Fixture Group", "groupVersion": "1", "serviceName": "Fixture", "microService": "Fixture",
					"amMembers": []portalInput{{"amId": template, "aliaName": "member"}}})
				rows := post(deploy.GroupPrefix+"/query", portalInput{"groupName": "Fixture Group"})["data"].([]any)
				template = portalText(rows[0].(map[string]any), "id")
			}
			if template == "" {
				t.Fatal("model or group ID missing")
			}
			for _, service := range []string{"approved", "copy", "no-risk"} {
				exec("INSERT INTO legacy_deploy_project(id,name,version) VALUES($1,'Fixture','1')", "engineering-file-"+service)
				params := portalInput{"id": template, "appid": "main", "modelFileApproval": forged, engineeringFileApprovalField: forged,
					"serviceConfig": []portalInput{{"key": "targets", "type": "hosts", "value": []portalInput{{"hostName": "fixture", "ip": "192.0.2.67"}}}}}
				if kind == "batch" {
					params["templateType"] = "groupModel"
				}
				exec("INSERT INTO legacy_deploy_service_log(id,project_id,service_id,service_name,template_name,app_id,deploy_type,deploy_level,batch_id,status,deploy_parameter) VALUES($1,$2,$3,$1,$1,'main','appDeploy','M3',1,'suspend',$4)",
					service, "engineering-file-"+service, template, marshalEngineering(params))
			}
			submit := func(service string, headers map[string]string, want string) {
				t.Helper()
				query := "?projectId=engineering-file-" + service + "&deployLevel=M3"
				var body any
				if kind == "single" {
					query += "&id=" + service
				} else {
					body = []string{service}
				}
				_, v := call("POST", action+query, body, owners, headers, 200)
				if v["code"] != want || strings.Contains(marshalEngineering(v), forged) {
					t.Fatalf("%s: %v, want %s", service, v, want)
				}
			}
			setRisk := func(enabled bool) {
				call("PUT", risk+"/policy/"+riskSendFile, portalInput{"enabled": enabled}, admins, nil, 200)
			}
			setRisk(true)
			submit("approved", nil, "5000")
			_, order := call("POST", risk, riskOrderInput{Operation: riskSendFile, Resource: "main", RuleID: 2, Reason: "Fixture approval"}, owners, nil, 201)
			number := portalText(order, "processNumber")
			call("POST", risk+"/"+number+"/decision", riskDecision{Status: "approved", Reason: "Independent review"}, admins, nil, 200)
			envelope := func(v portalInput) portalInput { return portalInput{"data": portalInput{"attributes": v}} }
			init, _ := call("POST", legacyRiskAPI+"/initialization", envelope(portalInput{"invokingMethod": riskLegacyFileMethod, "objectList": []string{"main"}, "projectId": "main"}), owners, nil, 200)
			for _, cookie := range init.Result().Cookies() {
				if cookie.Name == httpx.LegacyRiskAPICodeCookie {
					owners = append(owners, cookie)
				}
			}
			grant, reply := call("POST", legacyRiskAPI+"/"+httpx.LegacyRiskCheckSegment, envelope(portalInput{"processNumber": number, "resourcesObjects": []string{"main"}, "rulesId": "2"}), owners, nil, 200)
			headers := map[string]string{"fourNum": number, "fourNumType": "2", httpx.LegacyRiskTokenHeader: grant.Header().Get(httpx.LegacyRiskTokenHeader)}
			if reply["data"] != "Success" || headers[httpx.LegacyRiskTokenHeader] == "" {
				t.Fatal("legacy risk grant not created")
			}
			submit("approved", headers, "200")
			var run, snapshot string
			var consumed bool
			err = s.DB.QueryRowContext(ctx, "SELECT i.run_id,i.inputs,o.consumed_at IS NOT NULL FROM "+store.LegacyTablePrefix+"engineering_items i JOIN "+store.LegacyTablePrefix+"operation_risk_orders o ON o.id=$1 WHERE i.service='approved'", number).
				Scan(&run, &snapshot, &consumed)
			if err != nil || !consumed || strings.Contains(snapshot, forged) || strings.Contains(snapshot, number) || strings.Contains(snapshot, headers[httpx.LegacyRiskTokenHeader]) {
				t.Fatalf("approval was not consumed and sealed: %v", err)
			}
			for _, service := range []string{"approved", "copy"} {
				var config portalInput
				if err := json.Unmarshal([]byte(snapshot), &config); err != nil {
					t.Fatal(err)
				}
				tx, err := s.DB.BeginTx(ctx, nil)
				if err != nil {
					t.Fatal(err)
				}
				value, err := s.openEngineeringFileApproval(ctx, tx, engineeringItem{run: run, service: service, actor: actor.ID, config: config})
				_ = tx.Rollback()
				if service == "approved" && (err != nil || value != number) || service == "copy" && (err == nil || value != "") {
					t.Fatalf("approval's work binding was lost: %s %v", service, err)
				}
			}
			submit("copy", headers, "5000")
			if ok, err := s.processEngineering(ctx); !ok || err != nil {
				t.Fatalf("engineering worker did not admit its own approved work: %v", err)
			}
			var state, savedAction, savedActor, app string
			err = s.DB.QueryRowContext(ctx, "SELECT i.state,w.action,w.actor,w.app_id FROM "+store.LegacyTablePrefix+"engineering_items i JOIN "+store.LegacyTablePrefix+"appmodel_runtime_work w ON w.job_id=i.receipt->>'jobId' OR EXISTS(SELECT 1 FROM "+store.LegacyTablePrefix+"deployment_doc d WHERE d.family='dp_appmodel_job_t' AND d.id=w.job_id AND d.payload->>'groupId'=i.receipt->>'id') WHERE i.run_id=$1 AND i.service='approved'", run).
				Scan(&state, &savedAction, &savedActor, &app)
			if err != nil || state != "watch" || savedAction != action || savedActor != actor.ID || app != "main" {
				var detail string
				_ = s.DB.QueryRowContext(ctx, "SELECT detail FROM "+store.LegacyTablePrefix+"engineering_items WHERE run_id=$1 AND service='approved'", run).Scan(&detail)
				t.Fatalf("engineering worker lost its app model's origin: %s %s %v", state, detail, err)
			}
			setRisk(false)
			submit("no-risk", nil, "200")
			var hasProof bool
			err = s.DB.QueryRowContext(ctx, "SELECT jsonb_exists(inputs,'sealedModelFileApproval') FROM "+store.LegacyTablePrefix+"engineering_items WHERE service='no-risk'").Scan(&hasProof)
			if err != nil || hasProof {
				t.Fatalf("disabled risk left an unexpected claim: %v", err)
			}
		})
	}
}
