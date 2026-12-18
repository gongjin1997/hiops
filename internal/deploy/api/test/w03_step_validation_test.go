package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	deployapi "hiops/internal/deploy/api"
	"hiops/internal/execution"
	"hiops/internal/store"
	"hiops/internal/testkit/sampleproduct"
)

func readErrMessage(t *testing.T, resp *http.Response) string {
	t.Helper()
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response body: %v", err)
	}
	var env struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(raw, &env)
	if env.Error.Message != "" {
		return env.Error.Message
	}
	return string(raw)
}

// TestW03RejectEmptyUnknownStepsAndLegacyFormatStackPostgres reproduces W03:
//   - Saving/updating templates with empty or unknown step types must return 422 identifying the step.
//   - Zero-step templates cannot create stacks (422).
//   - Legacy-format templates (stepType instead of type) must return 422 on stack creation & run-group execution,
//     never silently falling back to startStep and reporting success.
func TestW03RejectEmptyUnknownStepsAndLegacyFormatStackPostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 0)
	base := "/api/v1/environments/" + h.EnvID + "/deploy"

	// 1. Create template with empty step type -> 422 mentioning 第 1 步
	resp := h.DoRaw(http.MethodPost, base+"/templates", map[string]any{
		"name": "空步骤类型模板",
		"steps": []map[string]any{
			{"key": "s1", "name": "未填类型步骤", "type": ""},
		},
	}, nil)
	msg := readErrMessage(t, resp)
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(msg, "第 1 步") {
		t.Fatalf("create template empty step type: status=%d msg=%q, want 422 mentioning 第 1 步", resp.StatusCode, msg)
	}

	// 2. Create template with unknown step type -> 422 mentioning 第 2 步 and type name
	resp = h.DoRaw(http.MethodPost, base+"/templates", map[string]any{
		"name": "未知步骤类型模板",
		"steps": []map[string]any{
			{"key": "s1", "name": "起始", "type": "startStep"},
			{"key": "s2", "name": "未知动作", "type": "bogusMagicStep"},
		},
	}, nil)
	msg = readErrMessage(t, resp)
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(msg, "第 2 步") || !strings.Contains(msg, "bogusMagicStep") {
		t.Fatalf("create template unknown step type: status=%d msg=%q, want 422 mentioning 第 2 步 and bogusMagicStep", resp.StatusCode, msg)
	}

	// 3. Zero-step template: allowed to save as draft, MUST NOT create a stack (422)
	var emptyTpl deployapi.TemplateRecord
	h.API(http.MethodPost, base+"/templates", map[string]any{
		"name":  "无步骤模板",
		"steps": []map[string]any{},
	}, http.StatusCreated, &emptyTpl)

	// Update template with unknown step type -> 422
	resp = h.DoRaw(http.MethodPut, base+"/templates/"+emptyTpl.ID, map[string]any{
		"name": "无步骤模板",
		"steps": []map[string]any{
			{"key": "s1", "name": "非法", "type": "noSuchExecutor"},
		},
	}, nil)
	msg = readErrMessage(t, resp)
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(msg, "第 1 步") {
		t.Fatalf("update template unknown step type: status=%d msg=%q, want 422 mentioning 第 1 步", resp.StatusCode, msg)
	}

	resp = h.DoRaw(http.MethodPost, base+"/stacks", map[string]any{
		"name":       "空模板建堆栈",
		"templateId": emptyTpl.ID,
	}, nil)
	msg = readErrMessage(t, resp)
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("create stack from zero-step template: status=%d msg=%q, want 422", resp.StatusCode, msg)
	}

	// 4. Legacy-format template stored directly in deploy_templates (stepType instead of type) -> stack creation MUST return 422!
	legacyID := store.UID()
	legacyPayload := `{"amName":"旧格式模板","amVersion":"1.0.0","steps":[{"stepType":"script","stepName":"安装脚本"},{"stepType":"sendFile","stepName":"发文件"}]}`
	envDB, err := h.Server.OpenEnvironmentDB(ctx, h.EnvID)
	if err != nil {
		t.Fatalf("OpenEnvironmentDB: %v", err)
	}
	if _, err := envDB.ExecContext(ctx, `INSERT INTO deploy_templates(family, id, payload) VALUES('dp_appmodel_t', $1, $2)`, legacyID, legacyPayload); err != nil {
		t.Fatalf("seed legacy template: %v", err)
	}

	resp = h.DoRaw(http.MethodPost, base+"/stacks", map[string]any{
		"name":       "旧格式模板建堆栈",
		"templateId": legacyID,
	}, nil)
	msg = readErrMessage(t, resp)
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(msg, "第 1 步") {
		t.Fatalf("create stack from legacy-format template: status=%d msg=%q, want 422 mentioning 第 1 步", resp.StatusCode, msg)
	}

	// 5. Run group referencing legacy-format template -> execute MUST return 422!
	var rg deployapi.RunGroupRecord
	h.API(http.MethodPost, base+"/run-groups", map[string]any{
		"name": "含旧模板运行组",
		"members": []map[string]any{
			{"key": "m1", "templateId": legacyID, "name": "旧模板成员"},
		},
	}, http.StatusCreated, &rg)
	resp = h.DoRaw(http.MethodPost, base+"/run-groups/"+rg.ID+"/execute", map[string]any{
		"name": "旧模板运行组执行",
	}, nil)
	msg = readErrMessage(t, resp)
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(msg, "第 1 步") {
		t.Fatalf("execute run-group with legacy-format template: status=%d msg=%q, want 422 mentioning 第 1 步", resp.StatusCode, msg)
	}
}

// TestW03AllLegacyTypesAmbiguousReadOnlyAndSampleProductPostgres verifies W03 end-to-end on PG16:
//   - Every legacy step type in model.StepRules plus retired/internal/aggregate/unknown/empty types
//   - Ambiguous legacy host steps (duplicate aliases, mixed format, unmodeled attrs, non-string scalars)
//     and malformed non-array steps stay read-only and cannot be silently overwritten on GET -> PUT
//   - All 5 sampleproduct 1.0.0 and 1.1.0 templates read without becoming empty, never fake-succeed on
//     unadapted stack creation (422), protect version-owned templates (409), and execute cleanly on PG16
//     and two real hiops-agent subprocesses once adapted to D26/D27 bindings.
func TestW03AllLegacyTypesAmbiguousReadOnlyAndSampleProductPostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 2)
	h.AllowLocalOutbound()
	db := h.EnvDB()
	envBase := "/api/v1/environments/" + h.EnvID
	base := envBase + "/deploy"
	execUser := sampleproduct.CurrentOSUser(t)
	node1, node2 := h.Agents[0].Name, h.Agents[1].Name

	// Register a real PG16 database connection targeting a fresh isolated schema.
	jdbcURL, dbUser, dbPass, targetSchema := h.PGTargetSchema()
	parsedPG, err := url.Parse(h.DSN)
	if err != nil {
		t.Fatalf("parse DSN: %v", err)
	}
	pgPort, _ := strconv.Atoi(parsedPG.Port())
	if pgPort == 0 {
		pgPort = 5432
	}
	h.API(http.MethodPost, envBase+"/database-connections", stepMap{
		"name": "w03-target-pg", "host": parsedPG.Hostname(), "port": pgPort,
		"dbname": strings.TrimPrefix(parsedPG.Path, "/"), "username": dbUser, "password": dbPass,
		"settings": []stepMap{{"key": "sslmode", "value": "disable"}},
	}, http.StatusCreated, nil)
	_ = jdbcURL

	// 1. All unsupported / retired / internal / aggregate / unknown / empty legacy step types
	//    must be readable on GET (never crash) and rejected with 422 on PUT / versions / save-as / stacks / run-group,
	//    both enabled and disabled, with zero execution runs created.
	beforeState := deploymentState(t, db)
	unsupportedLegacy := []struct {
		name, typ string
		extra     stepMap
	}{
		{"empty", "", nil},
		{"common", "common", stepMap{"yamlString": "steps: []"}},
		{"app", "app", stepMap{"amId": "nested-1", "amType": "1", "stepParams": []any{}}},
		{"createStack", "createStack", stepMap{"groupId": "g1", "groupName": "web", "processRule": "nginx", "runUser": "runner", "port": "80", "command": "start"}},
		{"installMinion", "installMinion", stepMap{"hosts": []string{node1}}},
		{"fileOps", "fileOps", stepMap{"hosts": []string{node1}, "execUser": execUser}},
		{"userOps", "userOps", stepMap{"hosts": []string{node1}, "execUser": execUser}},
		{"releaseInstall", "releaseInstall", stepMap{"hosts": []string{node1}}},
		{"sendArtifact", "sendArtifact", stepMap{"hosts": []string{node1}}},
		{"serviceCheck", "serviceCheck", stepMap{"target": "http://127.0.0.1:8080"}},
		{"retiredCloud", "awsEc2", stepMap{"region": "us-east-1"}},
	}
	for _, disable := range []bool{false, true} {
		for _, tc := range unsupportedLegacy {
			id := store.UID()
			stepDoc := stepMap{"stepType": tc.typ, "stepName": "存量-" + tc.name, "key": "k-" + tc.name, "disable": disable}
			for k, v := range tc.extra {
				stepDoc[k] = v
			}
			raw, _ := json.Marshal(stepMap{
				"appId": h.EnvServer().LegacyAppID(), "amName": "w03-unsup-" + tc.name, "amVersion": "1.0",
				"steps": []stepMap{{"stepType": "startStep", "stepName": "起点", "key": "start"}, stepDoc},
			})
			writeFixture(t, db, `INSERT INTO deploy_templates(family,id,payload) VALUES('dp_appmodel_t',$1,$2::jsonb)`, id, raw)

			var got deployapi.TemplateRecord
			h.API(http.MethodGet, base+"/templates/"+id, nil, http.StatusOK, &got)
			if len(got.Steps) != 2 || got.Steps[1].Type != tc.typ {
				t.Fatalf("legacy %s (disable=%v) GET projection mismatch: %+v", tc.name, disable, got.Steps)
			}
			badStep(t, h, http.MethodPut, base+"/templates/"+id, stepMap{"steps": got.Steps, "expectedRevision": got.Revision}, "steps[1].type")
			badStep(t, h, http.MethodPost, base+"/templates/"+id+"/save-as", stepMap{"name": "copy-" + tc.name}, "steps[1].stepType")
			badStep(t, h, http.MethodPost, base+"/stacks", stepMap{"templateId": id}, "steps[1].type")
		}
	}
	if deploymentState(t, db) != beforeState {
		t.Fatal("unsupported legacy types mutated execution state")
	}

	// 2. Legacy secret-bearing unmigrated types (sqlTool legacy conn, sendAPI legacy top-level,
	//    updateConfig legacy configs, addUser/updateUser plaintext password):
	//    GET & export must NEVER leak secrets; PUT with GET payload and POST /stacks must return 422.
	const secretCanary = "W03-Secret-Canary-9911"
	secretCases := []struct {
		name      string
		stepDoc   stepMap
		wantField string
	}{
		{
			"legacy-sql-inline-cred",
			stepMap{"stepType": "sqlTool", "stepName": "旧库脚本", "key": "s1", "connectionUrl": "jdbc:postgresql://127.0.0.1:5432/db", "username": "u1", "password": secretCanary, "sqlContent": "SELECT 1"},
			"steps[0].config.connectionRef",
		},
		{
			"legacy-sendapi-raw",
			stepMap{"stepType": "sendAPI", "stepName": "旧接口", "key": "s1", "execMachine": "local", "apiUrl": "https://legacy.example.invalid/hook", "apiType": "POST", "outParam": "res", "successCode": "200", "header": []stepMap{{"key": "Authorization", "value": "Bearer " + secretCanary}}},
			"steps[0].type",
		},
		{
			"legacy-updateconfig-raw",
			stepMap{"stepType": "updateConfig", "stepName": "旧配置", "key": "s1", "configs": []stepMap{{"confId": "c1", "paramName": "k", "paramValue": secretCanary}}},
			"steps[0].type",
		},
		{
			"legacy-adduser-plaintext-pass",
			stepMap{"stepType": "addUser", "stepName": "旧建用户", "key": "s1", "execUser": execUser, "hosts": []string{node1}, "userName": "appuser", "password": secretCanary},
			"steps[0].config.password",
		},
	}
	for _, tc := range secretCases {
		id := store.UID()
		raw, _ := json.Marshal(stepMap{
			"appId": h.EnvServer().LegacyAppID(), "amName": tc.name, "amVersion": "1.0",
			"steps": []stepMap{tc.stepDoc},
		})
		writeFixture(t, db, `INSERT INTO deploy_templates(family,id,payload) VALUES('dp_appmodel_t',$1,$2::jsonb)`, id, raw)
		for _, suffix := range []string{"", "/export"} {
			var body json.RawMessage
			h.API(http.MethodGet, base+"/templates/"+id+suffix, nil, http.StatusOK, &body)
			if bytes.Contains(body, []byte(secretCanary)) || bytes.Contains(body, []byte("legacy.example.invalid")) {
				t.Fatalf("%s GET%s leaked secret/legacy URL: %s", tc.name, suffix, string(body))
			}
		}
		var got deployapi.TemplateRecord
		h.API(http.MethodGet, base+"/templates/"+id, nil, http.StatusOK, &got)
		badStep(t, h, http.MethodPut, base+"/templates/"+id, stepMap{"steps": got.Steps, "expectedRevision": got.Revision}, tc.wantField)
		badStep(t, h, http.MethodPost, base+"/stacks", stepMap{"templateId": id}, tc.wantField)
	}

	// 3. Ambiguous stored legacy templates MUST stay read-only (legacyCustom=true, config=nil)
	//    and MUST NOT be silently stripped or overwritten via GET -> PUT.
	ambiguousCases := []struct {
		name    string
		stepDoc stepMap
	}{
		{
			"dup-top-host-alias",
			stepMap{"stepType": "copyFile", "stepName": "歧义主机", "key": "amb-1", "execUser": execUser, "hosts": []string{node1}, "hostInfos": node2, "fileParams": []stepMap{{"srcPath": "/srv/a", "destPath": "/srv/b"}}},
		},
		{
			"dup-top-user-alias",
			stepMap{"stepType": "copyFile", "stepName": "歧义账号", "key": "amb-2", "execUser": execUser, "executeUser": "otheruser", "hosts": []string{node1}, "fileParams": []stepMap{{"srcPath": "/srv/a", "destPath": "/srv/b"}}},
		},
		{
			"dup-row-src-alias",
			stepMap{"stepType": "copyFile", "stepName": "歧义路径", "key": "amb-3", "execUser": execUser, "hosts": []string{node1}, "fileParams": []stepMap{{"srcPath": "/srv/a", "sourcePath": "/srv/other", "destPath": "/srv/b"}}},
		},
		{
			"ambig-owner-and-group",
			stepMap{"stepType": "updatePermissions", "stepName": "歧义属组", "key": "amb-4", "execUser": execUser, "hosts": []string{node1}, "fileParams": []stepMap{{"filePath": "/srv/a", "owner": "u1:g1", "group": "g2"}}},
		},
		{
			"unmodeled-row-attr",
			stepMap{"stepType": "copyFile", "stepName": "未建模行属性", "key": "amb-5", "execUser": execUser, "hosts": []string{node1}, "fileParams": []stepMap{{"srcPath": "/srv/a", "destPath": "/srv/b", "recursive": true}}},
		},
		{
			"unmodeled-top-attr",
			stepMap{"stepType": "delGroup", "stepName": "未建模顶层属性", "key": "amb-6", "execUser": execUser, "hosts": []string{node1}, "groupName": "appops", "sudo": true},
		},
		{
			"non-string-row-mode",
			stepMap{"stepType": "updatePermissions", "stepName": "非文本权限", "key": "amb-7", "execUser": execUser, "hosts": []string{node1}, "fileParams": []stepMap{{"filePath": "/srv/a", "mode": 640}}},
		},
		{
			"mixed-step-format",
			stepMap{"stepType": "copyFile", "type": "deleteFile", "stepName": "混用格式", "key": "amb-8", "execUser": execUser, "hosts": []string{node1}, "fileParams": []stepMap{{"srcPath": "/srv/a", "destPath": "/srv/b"}}},
		},
	}
	for _, tc := range ambiguousCases {
		id := store.UID()
		raw, _ := json.Marshal(stepMap{
			"appId": h.EnvServer().LegacyAppID(), "amName": "w03-ambig-" + tc.name, "amVersion": "1.0",
			"steps": []stepMap{tc.stepDoc, {"stepType": "startStep", "stepName": "尾步", "key": "tail"}},
		})
		writeFixture(t, db, `INSERT INTO deploy_templates(family,id,payload) VALUES('dp_appmodel_t',$1,$2::jsonb)`, id, raw)

		var rawView map[string]any
		h.API(http.MethodGet, base+"/templates/"+id, nil, http.StatusOK, &rawView)
		stepsView := rawView["steps"].([]any)
		st0 := stepsView[0].(map[string]any)
		if st0["legacyCustom"] != true || st0["config"] != nil {
			t.Fatalf("%s must project as read-only legacyCustom=true config=nil, got %+v", tc.name, st0)
		}
		origRev := rawView["revision"].(string)

		// GET -> PUT without explicit removal MUST be rejected (422) and preserve exact original revision.
		badStep(t, h, http.MethodPut, base+"/templates/"+id, stepMap{
			"steps": stepsView, "expectedRevision": origRev, "baseVersion": "1.0", "baseRevision": origRev,
		}, "steps[0].type")
		badStep(t, h, http.MethodPost, base+"/templates/"+id+"/save-as", stepMap{"name": "clone-" + tc.name}, "steps[0].type")
		badStep(t, h, http.MethodPost, base+"/stacks", stepMap{"templateId": id}, "steps[0].type")

		var afterCheck map[string]any
		h.API(http.MethodGet, base+"/templates/"+id, nil, http.StatusOK, &afterCheck)
		if afterCheck["revision"] != origRev {
			t.Fatalf("%s rejected edits mutated stored revision", tc.name)
		}

		// Explicit branch removal via removedLegacyStepKeys succeeds as v2.0 while preserving v1.0 original.
		var v2 map[string]any
		h.API(http.MethodPost, base+"/templates/"+id+"/versions", stepMap{
			"version":               "2.0",
			"baseVersion":           "1.0",
			"baseRevision":          origRev,
			"expectedRevision":      origRev,
			"removedLegacyStepKeys": []string{tc.stepDoc["key"].(string)},
			"steps":                 []any{stepsView[1]},
		}, http.StatusCreated, &v2)
		if v2["version"] != "2.0" || len(v2["steps"].([]any)) != 1 {
			t.Fatalf("%s explicit branch removal unexpected result: %+v", tc.name, v2)
		}
		var v1Check map[string]any
		h.API(http.MethodGet, base+"/templates/"+id+"/versions/1.0", nil, http.StatusOK, &v1Check)
		if v1Check["revision"] != origRev {
			t.Fatalf("%s v1.0 original was not preserved after branch removal", tc.name)
		}
	}

	// Malformed non-array stored steps MUST NOT be silently wiped to [] by metadata-only PUT / versions.
	malformedID := store.UID()
	writeFixture(t, db, `INSERT INTO deploy_templates(family,id,payload) VALUES('dp_appmodel_t',$1,$2::jsonb)`,
		malformedID, `{"appId":"`+h.EnvServer().LegacyAppID()+`","amName":"malformed-steps","amVersion":"1.0","steps":"bad-non-array"}`)
	badStep(t, h, http.MethodPut, base+"/templates/"+malformedID, stepMap{"name": "try-wipe"}, "steps")
	badStep(t, h, http.MethodPost, base+"/templates/"+malformedID+"/versions", stepMap{"version": "2.0", "name": "try-wipe-v2"}, "steps")
	var stillMalformed string
	if err := db.QueryRow(`SELECT payload->>'steps' FROM deploy_templates WHERE family='dp_appmodel_t' AND id=$1`, malformedID).Scan(&stillMalformed); err != nil || stillMalformed != "bad-non-array" {
		t.Fatalf("malformed steps was overwritten: got=%q err=%v", stillMalformed, err)
	}

	// 4. Sample product 1.0.0 and 1.1.0 templates (all 5 templates per version):
	//    Seed native documents directly into deploy_templates, verify GET reads real typed steps,
	//    unadapted stacks & run-groups return 422 (never fake-succeed), readOnly product templates return 409 on PUT,
	//    and adapted templates execute end-to-end against PG16 + two real hiops-agent subprocesses.
	//    Register the adapted script first so "script" is available in step-types and unadapted sample
	//    script templates exercise field-level admission validation (steps[0].hosts & steps[0].execUser).
	outDir := t.TempDir()
	orderScript := fmt.Sprintf("#!/bin/sh\nset -eu\nprintf 'order-api-1.1.0 host=%%s limit=%%s\\n' \"$HIOPS_HOST\" \"$ORDER_RATE_LIMIT\" > %q/\"$HIOPS_HOST\".txt\n", outDir)
	var regOrder struct {
		ID     string `json:"id"`
		SHA256 string `json:"sha256"`
	}
	h.API(http.MethodPost, envBase+"/ops/scripts", stepMap{
		"scriptName": "sample-order-api-1.1.0", "type": "shell", "content": orderScript, "executeUser": execUser,
		"paramRules": map[string]string{
			"HIOPS_HOST":       "^[A-Za-z0-9._-]+$",
			"ORDER_RATE_LIMIT": "^[0-9]{1,6}$",
		},
	}, http.StatusCreated, &regOrder)

	syncDeadline := time.Now().Add(15 * time.Second)
	for {
		var synced int
		if err := db.QueryRow(`SELECT count(*) FROM ops_node_script_sync WHERE project_id=$1 AND node_name IN ($2,$3) AND synced_digests @> jsonb_build_array($4::text)`,
			h.EnvID, node1, node2, regOrder.SHA256).Scan(&synced); err == nil && synced == 2 {
			break
		}
		if time.Now().After(syncDeadline) {
			t.Fatal("timed out waiting for dual hiops-agent script sync")
		}
		time.Sleep(150 * time.Millisecond)
	}

	kitRoot := t.TempDir()
	built100, err := sampleproduct.BuildVersion(kitRoot, "1.0.0", sampleproduct.BuildOptions{LargeArtifactBytes: 4096})
	if err != nil {
		t.Fatalf("BuildVersion 1.0.0: %v", err)
	}
	built110, err := sampleproduct.BuildVersion(kitRoot, "1.1.0", sampleproduct.BuildOptions{LargeArtifactBytes: 4096})
	if err != nil {
		t.Fatalf("BuildVersion 1.1.0: %v", err)
	}

	for _, built := range []*sampleproduct.BuiltVersion{built100, built110} {
		for _, tplRef := range []string{"tpl-db-init", "tpl-cfg-core", "tpl-auth-svc", "tpl-order-api", "tpl-report-worker"} {
			doc := built.Templates[tplRef]
			if doc == nil {
				t.Fatalf("missing sampleproduct template %s in %s", tplRef, built.Version)
			}
			seeded := map[string]any{}
			for k, v := range doc {
				seeded[k] = v
			}
			seeded["appId"] = h.EnvServer().LegacyAppID()
			seeded["readOnly"] = true
			seeded["sourceVersionId"] = "sample-ver-" + built.Version
			tplID := store.UID()
			raw, _ := json.Marshal(seeded)
			writeFixture(t, db, `INSERT INTO deploy_templates(family,id,payload) VALUES('dp_appmodel_t',$1,$2::jsonb)`, tplID, raw)

			// GET must read real typed steps (never empty!) and strip DB credentials on tpl-db-init.
			var got deployapi.TemplateRecord
			h.API(http.MethodGet, base+"/templates/"+tplID, nil, http.StatusOK, &got)
			if len(got.Steps) != 1 || !got.ReadOnly || got.SourceVersionID != "sample-ver-"+built.Version {
				t.Fatalf("%s/%s unexpected GET projection: %+v", built.Version, tplRef, got)
			}
			wantType := "script"
			wantFields := []string{"steps[0].hosts", "steps[0].execUser"}
			if tplRef == "tpl-db-init" {
				wantType = "sqlTool"
				wantFields = []string{"steps[0].config.connectionRef"}
				if got.Steps[0].Config["connectionUrl"] != nil || got.Steps[0].Config["password"] != nil {
					t.Fatalf("%s/tpl-db-init leaked legacy DB connection fields on GET: %+v", built.Version, got.Steps[0].Config)
				}
			}
			if got.Steps[0].Type != wantType {
				t.Fatalf("%s/%s got step type %q want %q", built.Version, tplRef, got.Steps[0].Type, wantType)
			}

			// Version-owned read-only template rejects direct PUT with 409.
			putResp := h.DoRaw(http.MethodPut, base+"/templates/"+tplID, stepMap{"name": "try-edit"}, nil)
			_ = putResp.Body.Close()
			if putResp.StatusCode != http.StatusConflict {
				t.Fatalf("%s/%s PUT on readOnly template got %d want 409", built.Version, tplRef, putResp.StatusCode)
			}

			// Unadapted sample product template MUST return 422 on POST /stacks and POST /run-groups/{id}/execute.
			badStep(t, h, http.MethodPost, base+"/stacks", stepMap{"templateId": tplID}, wantFields...)
			var rg deployapi.RunGroupRecord
			h.API(http.MethodPost, base+"/run-groups", stepMap{
				"name": "rg-" + built.Version + "-" + tplRef, "members": []stepMap{{"key": "m1", "templateId": tplID}},
			}, http.StatusCreated, &rg)
			memberFields := make([]string, len(wantFields))
			for i, wf := range wantFields {
				memberFields[i] = "members[0]." + wf
			}
			badStep(t, h, http.MethodPost, base+"/run-groups/"+rg.ID+"/execute", stepMap{}, memberFields...)
		}
	}
	var execCount int
	if err := db.QueryRow(`SELECT (SELECT count(*) FROM deploy_stacks WHERE family='dp_stack_v1') + (SELECT count(*) FROM exec_runs) + (SELECT count(*) FROM ops_jobs)`).Scan(&execCount); err != nil || execCount != 0 {
		t.Fatalf("unadapted sample product templates created unexpected execution rows: count=%d err=%v", execCount, err)
	}

	// 5. Adapt sampleproduct 1.1.0 templates (db-init SQL + order-api script with ORDER_RATE_LIMIT)
	//    to D26/D27 bindings, verify export -> import round-trip, and run FOR REAL against PG16 + 2 real hiops-agents!

	sqlInitContent := fmt.Sprintf(
		`CREATE TABLE IF NOT EXISTS "%s".w03_sample_orders (id text PRIMARY KEY, version text NOT NULL); INSERT INTO "%s".w03_sample_orders(id, version) VALUES ('sample-1.1.0', '1.1.0') ON CONFLICT (id) DO NOTHING;`,
		targetSchema, targetSchema,
	)
	var adaptedTpl deployapi.TemplateRecord
	h.API(http.MethodPost, base+"/templates", stepMap{
		"name":    "sample-erp-1.1.0-adapted",
		"version": "1.1.0",
		"parameters": []stepMap{
			{"key": "TARGET_HOSTS", "type": "host", "required": true},
			{"key": "ORDER_RATE_LIMIT", "type": "string", "defaultValue": "200", "required": true},
		},
		"steps": []stepMap{
			{
				"key": "db-init", "name": "数据库初始化", "type": "sqlTool",
				"config": stepMap{"connectionRef": "w03-target-pg", "sqlContent": sqlInitContent},
			},
			{
				"key": "order-api", "name": "订单接口部署", "type": "script",
				"config": stepMap{
					"scriptId": regOrder.ID, "execUser": execUser, "hosts": "${TARGET_HOSTS}",
					"params": map[string]string{"ORDER_RATE_LIMIT": "${ORDER_RATE_LIMIT}"},
				},
			},
		},
	}, http.StatusCreated, &adaptedTpl)

	// Export -> Import round-trip preserves adapted sample template cleanly.
	var exported struct {
		Template json.RawMessage `json:"template"`
	}
	h.API(http.MethodGet, base+"/templates/"+adaptedTpl.ID+"/export", nil, http.StatusOK, &exported)
	var imported deployapi.TemplateRecord
	h.API(http.MethodPost, base+"/templates/import", exported, http.StatusCreated, &imported)
	if len(imported.Steps) != 2 || imported.Steps[0].Type != "sqlTool" || imported.Steps[1].Type != "script" {
		t.Fatalf("adapted sample template round-trip mismatch: %+v", imported)
	}

	// Start scheduler and execute the adapted template across real PG16 + 2 real hiops-agents.
	stopSched := h.StartScheduler("w03-sample-sched")
	defer stopSched()

	var stack deployapi.StackRecord
	h.API(http.MethodPost, base+"/stacks", stepMap{
		"name":       "sample-1.1.0-run",
		"templateId": imported.ID,
		"parameters": stepMap{"TARGET_HOSTS": []string{node1, node2}, "ORDER_RATE_LIMIT": "350"},
	}, http.StatusAccepted, &stack)

	deadline := time.Now().Add(30 * time.Second)
	var detail deployapi.StackRecord
	for {
		h.API(http.MethodGet, base+"/stacks/"+stack.ID, nil, http.StatusOK, &detail)
		if detail.Status == execution.StatusSucceeded || detail.Status == execution.StatusFailed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for adapted sample stack %s (status=%s)", stack.ID, detail.Status)
		}
		time.Sleep(200 * time.Millisecond)
	}
	if detail.Status != execution.StatusSucceeded || detail.ExecutionRunID != stack.ExecutionRunID || detail.Run == nil || len(detail.Run.Steps) != 2 {
		t.Fatalf("adapted sample stack did not succeed: status=%s run=%+v", detail.Status, detail.Run)
	}

	// Verify real PG16 side-effect & real dual-host agent file outputs.
	var ver string
	if err := h.DB.QueryRowContext(ctx, fmt.Sprintf(`SELECT version FROM "%s".w03_sample_orders WHERE id='sample-1.1.0'`, targetSchema)).Scan(&ver); err != nil || ver != "1.1.0" {
		t.Fatalf("real PG16 sqlTool row check failed: ver=%q err=%v", ver, err)
	}
	for _, host := range []string{node1, node2} {
		data, err := os.ReadFile(filepath.Join(outDir, host+".txt"))
		if err != nil {
			t.Fatalf("missing real agent output for %s: %v", host, err)
		}
		want := fmt.Sprintf("order-api-1.1.0 host=%s limit=350\n", host)
		if string(data) != want {
			t.Fatalf("real agent %s output=%q want %q", host, string(data), want)
		}
	}
	t.Log("W03 evidence: all 11 unsupported/retired/disabled legacy types rejected (422), 4 legacy secret types masked & blocked, 8 ambiguous legacy host steps kept read-only (legacyCustom=true) with explicit branch removal, malformed non-array steps protected on metadata PUT, all 10 sampleproduct 1.0.0/1.1.0 templates read without empty fallback and adapted 1.1.0 executed on PG16 + 2 real hiops-agent subprocesses")
}

// TestW03SampleProductFormalImportAndDirectDeployPostgres verifies Audit D #5 + D26/D27:
//  1. Formal import of unmodified sample-erp 1.0.0 & 1.1.0 automatically materializes read-only bundled
//     templates in /deploy/templates (and in newly created environments) without storing plaintext credentials;
//  2. Importing without an explicit executeUser fails closed with 422 on steps[0].execUser (never guesses/fabricates);
//  3. Missing/unregistered DB connection or hosts fail closed with 422 and zero execution rows;
//  4. Direct deployment of formally imported sample-db-init, sample-cfg-core (1.0.0), and sample-order-api (1.1.0
//     with ORDER_RATE_LIMIT) succeeds against real PG16 + 2 real hiops-agent subprocesses with verified side effects;
//  5. Isolated-seeded raw read-only version templates with a genuine sourceVersionId deploy cleanly, while a fake
//     sourceVersionId still fails closed with 422.
func TestW03SampleProductFormalImportAndDirectDeployPostgres(t *testing.T) {
	ctx := context.Background()

	// Part A: Unmodified sample-erp 1.0.0 imported WITHOUT scriptRegistration.executeUser ->
	// bundled templates appear read-only in /deploy/templates, and script deploy MUST fail closed on execUser.
	t.Run("FailClosedWithoutExecuteUser", func(t *testing.T) {
		h := sampleproduct.NewClusterHarness(t, 2)
		h.AllowLocalOutbound()
		envBase := "/api/v1/environments/" + h.EnvID
		base := envBase + "/deploy"
		if _, err := sampleproduct.BuildVersion(h.KitRoot, "1.0.0", sampleproduct.BuildOptions{LargeArtifactBytes: 4096}); err != nil {
			t.Fatalf("BuildVersion 1.0.0: %v", err)
		}
		var pv struct {
			ID string `json:"id"`
		}
		h.API(http.MethodPost, "/api/v1/system/product-versions/import", stepMap{
			"manifestRelPath": "1.0.0/" + sampleproduct.ProductCode + "/manifest-v2.json",
		}, http.StatusCreated, &pv)

		var list deployapi.DeployTemplateList
		h.API(http.MethodGet, base+"/templates", nil, http.StatusOK, &list)
		byName := map[string]deployapi.DeployTemplateListItem{}
		for _, item := range list.Items {
			byName[item.Name] = item
		}
		for _, wantName := range []string{"sample-db-init", "sample-cfg-core", "sample-auth-svc", "sample-order-api"} {
			it, ok := byName[wantName]
			if !ok {
				t.Fatalf("formal import missing bundled template %q in /deploy/templates (got %d items)", wantName, len(list.Items))
			}
			if !it.ReadOnly || it.SourceVersionID != pv.ID {
				t.Fatalf("bundled template %q ownership mismatch: readOnly=%v sourceVersionId=%q want %q", wantName, it.ReadOnly, it.SourceVersionID, pv.ID)
			}
		}

		// No legacy credential fields persisted in deploy_templates for sample-db-init.
		var rawPayload string
		if err := h.EnvDB().QueryRowContext(ctx, `SELECT payload::text FROM deploy_templates WHERE family='dp_appmodel_t' AND id=$1`, byName["sample-db-init"].ID).Scan(&rawPayload); err != nil {
			t.Fatalf("read stored sample-db-init payload: %v", err)
		}
		for _, forbidden := range []string{"connectionUrl", "DB_JDBC_URL", "DB_PASSWORD", "paramSnapshotId"} {
			if strings.Contains(rawPayload, forbidden) {
				t.Fatalf("stored sample-db-init persisted legacy credential field %q: %s", forbidden, rawPayload)
			}
		}

		// Even with valid TARGET_HOSTS, sample-cfg-core MUST fail closed on steps[0].execUser because
		// scripts were registered without executeUser (never fabricate an account).
		badStep(t, h, http.MethodPost, base+"/stacks", stepMap{
			"templateId": byName["sample-cfg-core"].ID,
			"parameters": stepMap{"TARGET_HOSTS": []string{h.Agents[0].Name, h.Agents[1].Name}},
		}, "steps[0].execUser")
		badStep(t, h, http.MethodPost, base+"/stacks", stepMap{
			"templateId": byName["sample-db-init"].ID,
			"parameters": stepMap{"DB_CONNECTION_REF": "unregistered-db"},
		}, "steps[0].config.connectionRef")
		var execCount int
		if err := h.EnvDB().QueryRowContext(ctx, `SELECT (SELECT count(*) FROM deploy_stacks WHERE family='dp_stack_v1') + (SELECT count(*) FROM exec_runs) + (SELECT count(*) FROM ops_jobs)`).Scan(&execCount); err != nil || execCount != 0 {
			t.Fatalf("rejected stacks created unexpected rows: count=%d err=%v", execCount, err)
		}
	})

	// Part B: Formal import of unmodified sample-erp 1.0.0 & 1.1.0 WITH scriptRegistration ->
	// direct deploy of sample-db-init, sample-cfg-core, sample-order-api (1.1.0), plus new environment sync
	// and isolated-seeded read-only template direct deploy on real PG16 + 2 real hiops-agents.
	h := sampleproduct.NewClusterHarness(t, 2)
	h.AllowLocalOutbound()
	db := h.EnvDB()
	envBase := "/api/v1/environments/" + h.EnvID
	base := envBase + "/deploy"
	execUser := sampleproduct.CurrentOSUser(t)
	node1, node2 := h.Agents[0].Name, h.Agents[1].Name

	_, dbUser, dbPass, targetSchema := h.PGTargetSchema()
	parsedPG, err := url.Parse(h.DSN)
	if err != nil {
		t.Fatalf("parse DSN: %v", err)
	}
	pgPort, _ := strconv.Atoi(parsedPG.Port())
	if pgPort == 0 {
		pgPort = 5432
	}
	h.API(http.MethodPost, envBase+"/database-connections", stepMap{
		"name": "w03-sample-pg", "host": parsedPG.Hostname(), "port": pgPort,
		"dbname": strings.TrimPrefix(parsedPG.Path, "/"), "username": dbUser, "password": dbPass,
		"settings": []stepMap{
			{"key": "sslmode", "value": "disable"},
			{"key": "currentSchema", "value": targetSchema},
		},
	}, http.StatusCreated, nil)

	built100, err := sampleproduct.BuildVersion(h.KitRoot, "1.0.0", sampleproduct.BuildOptions{LargeArtifactBytes: 4096})
	if err != nil {
		t.Fatalf("BuildVersion 1.0.0: %v", err)
	}
	built110, err := sampleproduct.BuildVersion(h.KitRoot, "1.1.0", sampleproduct.BuildOptions{LargeArtifactBytes: 4096})
	if err != nil {
		t.Fatalf("BuildVersion 1.1.0: %v", err)
	}

	var pv100, pv110 struct {
		ID string `json:"id"`
	}
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", stepMap{
		"manifestRelPath":    "1.0.0/" + sampleproduct.ProductCode + "/manifest-v2.json",
		"scriptRegistration": stepMap{"environmentId": h.EnvID, "executeUser": execUser},
	}, http.StatusCreated, &pv100)
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", stepMap{
		"manifestRelPath":    "1.1.0/" + sampleproduct.ProductCode + "/manifest-v2.json",
		"scriptRegistration": stepMap{"environmentId": h.EnvID, "executeUser": execUser},
	}, http.StatusCreated, &pv110)

	// Wait until both real hiops-agent subprocesses sync the imported version scripts.
	wantDigests := []string{
		built100.Scripts["cfg-core-deploy"].SHA256,
		built110.Scripts["order-api-deploy"].SHA256,
	}
	syncDeadline := time.Now().Add(20 * time.Second)
	for {
		var syncedNodes int
		err := db.QueryRowContext(ctx, `SELECT count(DISTINCT node_id) FROM ops_node_script_sync
WHERE project_id=$1 AND synced_digests @> jsonb_build_array($2::text, $3::text)`,
			h.EnvID, wantDigests[0], wantDigests[1]).Scan(&syncedNodes)
		if err == nil && syncedNodes >= 2 {
			break
		}
		if time.Now().After(syncDeadline) {
			t.Fatalf("timed out waiting for dual agents to sync imported sample-erp scripts (synced=%d err=%v)", syncedNodes, err)
		}
		time.Sleep(200 * time.Millisecond)
	}

	// Verify bundled templates appear in /deploy/templates for both 1.0.0 and 1.1.0 and stay read-only.
	var list deployapi.DeployTemplateList
	h.API(http.MethodGet, base+"/templates?page=1&pageSize=50", nil, http.StatusOK, &list)
	findTpl := func(verID, name string) deployapi.DeployTemplateListItem {
		t.Helper()
		for _, it := range list.Items {
			if it.SourceVersionID == verID && it.Name == name {
				return it
			}
		}
		t.Fatalf("missing bundled template name=%q sourceVersionId=%q in %d items", name, verID, len(list.Items))
		return deployapi.DeployTemplateListItem{}
	}
	dbInit100 := findTpl(pv100.ID, "sample-db-init")
	cfgCore100 := findTpl(pv100.ID, "sample-cfg-core")
	orderAPI110 := findTpl(pv110.ID, "sample-order-api")

	putResp := h.DoRaw(http.MethodPut, base+"/templates/"+cfgCore100.ID, stepMap{"description": "try-edit"}, nil)
	_ = putResp.Body.Close()
	if putResp.StatusCode != http.StatusConflict {
		t.Fatalf("PUT on formally imported bundled template got %d want 409", putResp.StatusCode)
	}

	// Newly created environments also receive ready platform version bundled templates.
	var newEnv struct {
		ID string `json:"id"`
	}
	h.API(http.MethodPost, "/api/v1/system/environments", stepMap{
		"name": "w03-late-env", "class": "staging", "stageRoot": filepath.Join(t.TempDir(), "stage"),
	}, http.StatusCreated, &newEnv)
	var lateList deployapi.DeployTemplateList
	h.API(http.MethodGet, "/api/v1/environments/"+newEnv.ID+"/deploy/templates?page=1&pageSize=50", nil, http.StatusOK, &lateList)
	foundLate := false
	for _, it := range lateList.Items {
		if it.SourceVersionID == pv100.ID && it.Name == "sample-cfg-core" && it.ReadOnly {
			foundLate = true
			break
		}
	}
	if !foundLate {
		t.Fatalf("newly created environment %s did not receive ready platform bundled templates: %+v", newEnv.ID, lateList.Items)
	}

	// Validation checks before execution:
	// - Invalid ORDER_RATE_LIMIT violating ops_scripts.param_rules -> 422
	// - Missing DB_CONNECTION_REF / TARGET_HOSTS -> 422
	badStep(t, h, http.MethodPost, base+"/stacks", stepMap{
		"templateId": orderAPI110.ID,
		"parameters": stepMap{"TARGET_HOSTS": []string{node1, node2}, "ORDER_RATE_LIMIT": "not-int"},
	}, "steps[0].params")
	badStep(t, h, http.MethodPost, base+"/stacks", stepMap{
		"templateId": dbInit100.ID,
		"parameters": stepMap{},
	}, "parameters.DB_CONNECTION_REF", "steps[0].config.connectionRef")
	badStep(t, h, http.MethodPost, base+"/stacks", stepMap{
		"templateId": cfgCore100.ID,
		"parameters": stepMap{},
	}, "parameters.TARGET_HOSTS", "steps[0].hosts")

	stopSched := h.StartScheduler("w03-formal-sample-sched")
	defer stopSched()

	waitStack := func(stackID string) deployapi.StackRecord {
		t.Helper()
		deadline := time.Now().Add(30 * time.Second)
		for {
			var detail deployapi.StackRecord
			h.API(http.MethodGet, base+"/stacks/"+stackID, nil, http.StatusOK, &detail)
			if detail.Status == execution.StatusSucceeded || detail.Status == execution.StatusFailed {
				return detail
			}
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for stack %s (status=%s)", stackID, detail.Status)
			}
			time.Sleep(200 * time.Millisecond)
		}
	}

	// 1) Direct deploy sample-db-init (1.0.0) -> creates sample_erp_orders + hiops_sql_versions row in targetSchema.
	var dbStack1 deployapi.StackRecord
	h.API(http.MethodPost, base+"/stacks", stepMap{
		"name":       "formal-db-init-run1",
		"templateId": dbInit100.ID,
		"parameters": stepMap{"DB_CONNECTION_REF": "w03-sample-pg"},
	}, http.StatusAccepted, &dbStack1)
	dbFin1 := waitStack(dbStack1.ID)
	if dbFin1.Status != execution.StatusSucceeded {
		t.Fatalf("formal sample-db-init stack failed: %+v", dbFin1.Run)
	}
	var seedVer string
	if err := h.DB.QueryRowContext(ctx, fmt.Sprintf(`SELECT version FROM "%s".sample_erp_orders WHERE id='seed-1.0.0'`, targetSchema)).Scan(&seedVer); err != nil || seedVer != "1.0.0" {
		t.Fatalf("sample_erp_orders readback failed: ver=%q err=%v", seedVer, err)
	}
	var sqlVerCount int
	if err := h.DB.QueryRowContext(ctx, fmt.Sprintf(`SELECT count(*) FROM "%s".hiops_sql_versions WHERE sql_version='1.0.0'`, targetSchema)).Scan(&sqlVerCount); err != nil || sqlVerCount != 1 {
		t.Fatalf("hiops_sql_versions readback failed: count=%d err=%v", sqlVerCount, err)
	}
	// Second run is idempotently skipped by hiops_sql_versions.
	var dbStack2 deployapi.StackRecord
	h.API(http.MethodPost, base+"/stacks", stepMap{
		"name":       "formal-db-init-run2",
		"templateId": dbInit100.ID,
		"parameters": stepMap{"DB_CONNECTION_REF": "w03-sample-pg"},
	}, http.StatusAccepted, &dbStack2)
	dbFin2 := waitStack(dbStack2.ID)
	if dbFin2.Status != execution.StatusSucceeded || !strings.Contains(string(dbFin2.Run.Steps[0].Targets[0].Output), `"skippedIdempotent":true`) {
		t.Fatalf("second sample-db-init expected idempotent skip, got status=%s run=%+v", dbFin2.Status, dbFin2.Run)
	}

	// 2) Direct deploy sample-cfg-core (1.0.0) on BOTH real hiops-agent subprocesses.
	var cfgStack deployapi.StackRecord
	h.API(http.MethodPost, base+"/stacks", stepMap{
		"name":       "formal-cfg-core-run",
		"templateId": cfgCore100.ID,
		"parameters": stepMap{"TARGET_HOSTS": []string{node1, node2}},
	}, http.StatusAccepted, &cfgStack)
	cfgFin := waitStack(cfgStack.ID)
	if cfgFin.Status != execution.StatusSucceeded || cfgFin.Run == nil || len(cfgFin.Run.Steps) != 1 || len(cfgFin.Run.Steps[0].Targets) != 2 {
		t.Fatalf("formal sample-cfg-core stack did not succeed on 2 nodes: %+v", cfgFin.Run)
	}
	for _, tg := range cfgFin.Run.Steps[0].Targets {
		if tg.Status != execution.StatusSucceeded || !strings.Contains(string(tg.Output), "cfg-core-ready v1.0.0") {
			t.Fatalf("cfg-core target %s unexpected output: status=%s out=%s err=%s", tg.TargetKey, tg.Status, string(tg.Output), tg.ErrorMessage)
		}
	}

	// 3) Direct deploy sample-order-api (1.1.0) with ORDER_RATE_LIMIT=360 on BOTH real hiops-agents.
	var orderStack deployapi.StackRecord
	h.API(http.MethodPost, base+"/stacks", stepMap{
		"name":       "formal-order-api-110-run",
		"templateId": orderAPI110.ID,
		"parameters": stepMap{"TARGET_HOSTS": []string{node1, node2}, "ORDER_RATE_LIMIT": "360"},
	}, http.StatusAccepted, &orderStack)
	orderFin := waitStack(orderStack.ID)
	if orderFin.Status != execution.StatusSucceeded || orderFin.Run == nil || len(orderFin.Run.Steps[0].Targets) != 2 {
		t.Fatalf("formal sample-order-api 1.1.0 stack did not succeed: %+v", orderFin.Run)
	}
	for _, tg := range orderFin.Run.Steps[0].Targets {
		if tg.Status != execution.StatusSucceeded || !strings.Contains(string(tg.Output), "order-api-ready v1.1.0 rate_limit=360") {
			t.Fatalf("order-api 1.1.0 target %s unexpected output: status=%s out=%s err=%s", tg.TargetKey, tg.Status, string(tg.Output), tg.ErrorMessage)
		}
	}

	// 4) Isolated-seeded raw read-only version templates (tpl-cfg-core & tpl-db-init) with real pv100.ID
	//    MUST also deploy directly, while fake sourceVersionId MUST still fail closed with 422.
	seedRaw := func(tplRef, srcVerID string) string {
		t.Helper()
		rawMap := map[string]any{}
		for k, v := range built100.Templates[tplRef] {
			rawMap[k] = v
		}
		rawMap["appId"] = h.EnvServer().LegacyAppID()
		rawMap["readOnly"] = true
		rawMap["sourceVersionId"] = srcVerID
		id := store.UID()
		b, _ := json.Marshal(rawMap)
		writeFixture(t, db, `INSERT INTO deploy_templates(family,id,payload) VALUES('dp_appmodel_t',$1,$2::jsonb)`, id, b)
		return id
	}
	isoCfgID := seedRaw("tpl-cfg-core", pv100.ID)
	isoDBID := seedRaw("tpl-db-init", pv100.ID)
	fakeCfgID := seedRaw("tpl-cfg-core", "fake-nonexistent-version")
	fakeDBID := seedRaw("tpl-db-init", "fake-nonexistent-version")

	badStep(t, h, http.MethodPost, base+"/stacks", stepMap{
		"templateId": fakeCfgID, "parameters": stepMap{"TARGET_HOSTS": []string{node1}},
	}, "steps[0].execUser")
	badStep(t, h, http.MethodPost, base+"/stacks", stepMap{
		"templateId": fakeDBID, "parameters": stepMap{"DB_CONNECTION_REF": "w03-sample-pg"},
	}, "steps[0].config.sqlFile")

	var isoCfgStack, isoDBStack deployapi.StackRecord
	h.API(http.MethodPost, base+"/stacks", stepMap{
		"name": "isolated-ro-cfg-core", "templateId": isoCfgID,
		"parameters": stepMap{"TARGET_HOSTS": []string{node1, node2}},
	}, http.StatusAccepted, &isoCfgStack)
	h.API(http.MethodPost, base+"/stacks", stepMap{
		"name": "isolated-ro-db-init", "templateId": isoDBID,
		"parameters": stepMap{"DB_CONNECTION_REF": "w03-sample-pg"},
	}, http.StatusAccepted, &isoDBStack)
	if fin := waitStack(isoCfgStack.ID); fin.Status != execution.StatusSucceeded {
		t.Fatalf("isolated read-only tpl-cfg-core failed: %+v", fin.Run)
	}
	if fin := waitStack(isoDBStack.ID); fin.Status != execution.StatusSucceeded {
		t.Fatalf("isolated read-only tpl-db-init failed: %+v", fin.Run)
	}
	t.Logf("W03 formal import & direct deploy evidence: pv100=%s pv110=%s dbRun=%s cfgRun=%s orderRun=%s isoCfgRun=%s isoDBRun=%s",
		pv100.ID, pv110.ID, dbFin1.ExecutionRunID, cfgFin.ExecutionRunID, orderFin.ExecutionRunID, isoCfgStack.ExecutionRunID, isoDBStack.ExecutionRunID)
}
