package hostaction_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
	"time"

	deployapi "hiops/internal/deploy/api"
	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/hostaction"
	"hiops/internal/deploy/step"
	"hiops/internal/execution"
	"hiops/internal/ops"
	"hiops/internal/testkit/sampleproduct"
)

func mustJSONString(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestW05MigratedLegacyAggregateExecutabilityAndAmbiguityGuardPostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 2)
	db := h.EnvDB()
	appID := h.EnvServer().LegacyAppID()
	envBase := "/api/v1/environments/" + h.EnvID
	deployBase := envBase + "/deploy"

	curUser, err := user.Current()
	if err != nil || curUser.Username == "" {
		t.Fatalf("resolve current OS user: %v", err)
	}
	execUser := curUser.Username
	node1, node2 := h.Agents[0].Name, h.Agents[1].Name

	// Prepare real isolated temp files & zip archive for all 5 file operations on BOTH real agents.
	workDir := t.TempDir()
	srcFile := filepath.Join(workDir, "src.conf")
	dstFile := filepath.Join(workDir, "copied.conf")
	delFile := filepath.Join(workDir, "to-delete.tmp")
	zipFile := filepath.Join(workDir, "bundle.zip")
	unzipDir := filepath.Join(workDir, "extracted")
	if err := os.WriteFile(srcFile, []byte("mode=LEGACY_TOKEN\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(delFile, []byte("obsolete\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(unzipDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeZipFixture(t, zipFile, "migrated.txt", "unzip-from-legacy-fileops")

	// Seed a real legacy fileOps template covering all 5 concrete 5.15 file operations,
	// a legacy userOps template covering all 5 concrete user/group operations (with legacy plaintext password),
	// and two ambiguous legacy templates (fileOps & userOps).
	seqPolicy := doc{"batchSize": 1, "timeoutSeconds": 60}
	legacyFileTpl := mustJSONString(t, doc{
		"amId": "mig-exec-fileops", "amName": "旧文件聚合五步模板", "amVersion": "1.0", "appId": appID,
		"steps": []doc{
			{
				"stepType": "fileOps", "stepName": "复制样本文件", "key": "s-copy", "policy": seqPolicy,
				"action": "copyFile", "hostInfos": []string{node1, node2}, "executeUser": execUser,
				"fileParams": []doc{{"sourcePath": srcFile, "targetPath": dstFile}},
			},
			{
				"stepType": "fileOps", "stepName": "替换配置文本", "key": "s-sed", "policy": seqPolicy,
				"dependsOn": []string{"s-copy"}, "hosts": []string{node1, node2}, "execUser": execUser,
				"profilePath": dstFile, "sourceContent": "LEGACY_TOKEN", "targetContent": "MIGRATED_OK",
			},
			{
				"type": "fileOps", "name": "收紧文件权限", "key": "s-perm", "policy": seqPolicy,
				"dependsOn": []string{"s-sed"},
				"config": doc{
					"hosts": []string{node1, node2}, "execUser": execUser,
					"fileParams": []doc{{"targetPath": dstFile, "permissions": "0640"}},
				},
			},
			{
				"stepType": "fileOps", "stepName": "解压归档包", "key": "s-unzip", "policy": seqPolicy,
				"dependsOn": []string{"s-perm"}, "hosts": []string{node1, node2}, "execUser": execUser,
				"sourcePath": zipFile, "uncompressDir": unzipDir,
			},
			{
				"stepType": "fileOps", "stepName": "清理临时文件", "key": "s-del", "policy": seqPolicy,
				"dependsOn": []string{"s-unzip"}, "op": "delete", "hosts": []string{node1, node2}, "execUser": execUser,
				"targetPath": delFile,
			},
		},
	})

	legacyUserTpl := mustJSONString(t, doc{
		"amId": "mig-exec-userops", "amName": "旧账号聚合五步模板", "amVersion": "1.0", "appId": appID,
		"steps": []doc{
			{
				"stepType": "userOps", "stepName": "创建组", "key": "u1",
				"action": "addGroup", "hosts": []string{node1}, "execUser": execUser,
				"groupName": "w05miggrp", "gid": 3021,
			},
			{
				"stepType": "userOps", "stepName": "创建用户", "key": "u2",
				"action": "addUser", "hosts": []string{node1}, "execUser": execUser,
				"userName": "w05migusr", "groupName": "w05miggrp", "password": secret,
			},
			{
				"stepType": "userOps", "stepName": "修改用户", "key": "u3",
				"action": "modifyUser", "hosts": []string{node1}, "execUser": execUser,
				"userName": "w05migusr", "groupName": "w05miggrp",
			},
			{
				"stepType": "userOps", "stepName": "删除用户", "key": "u4",
				"action": "delUser", "hosts": []string{node1}, "execUser": execUser,
				"userName": "w05migusr",
			},
			{
				"stepType": "userOps", "stepName": "删除组", "key": "u5",
				"action": "delGroup", "hosts": []string{node1}, "execUser": execUser,
				"groupName": "w05miggrp",
			},
		},
	})

	ambFileRaw := mustJSONString(t, doc{
		"amId": "amb-live-fileops", "amName": "歧义文件模板", "amVersion": "1.0", "appId": appID,
		"steps": []doc{{
			"stepType": "fileOps", "stepName": "未指明子操作", "key": "amb-f",
			"hosts": []string{node1}, "execUser": execUser, "sourcePath": srcFile, "targetPath": dstFile,
		}},
	})
	ambUserRaw := mustJSONString(t, doc{
		"amId": "amb-live-userops", "amName": "歧义账号模板", "amVersion": "1.0", "appId": appID,
		"steps": []doc{{
			"stepType": "userOps", "stepName": "自由命令账号操作", "key": "amb-u",
			"hosts": []string{node1}, "execUser": execUser, "command": "useradd unsafe", "note": "raw-keep",
		}},
	})

	if _, err := db.ExecContext(ctx, `INSERT INTO deploy_templates(family, id, payload) VALUES
		('dp_appmodel_t', 'mig-exec-fileops', $1::jsonb),
		('dp_appmodel_t', 'mig-exec-userops', $2::jsonb),
		('dp_appmodel_t', 'amb-live-fileops', $3::jsonb),
		('dp_appmodel_t', 'amb-live-userops', $4::jsonb)`,
		legacyFileTpl, legacyUserTpl, ambFileRaw, ambUserRaw); err != nil {
		t.Fatal(err)
	}

	// Run migration v187 DDL against the environment schema.
	if _, err := db.ExecContext(ctx, hostaction.LegacyAggregateStepsSchema); err != nil {
		t.Fatalf("apply v187 DDL: %v", err)
	}

	// 1. Reopen migrated fileOps template, verify all 5 concrete 5.15 step types & round-trip edit without field loss.
	var fileTpl map[string]any
	h.API(http.MethodGet, deployBase+"/templates/mig-exec-fileops", nil, http.StatusOK, &fileTpl)
	fileSteps := fileTpl["steps"].([]any)
	wantFileTypes := []string{"copyFile", "sedProfile", "updatePermissions", "uncompress", "deleteFile"}
	if len(fileSteps) != len(wantFileTypes) {
		t.Fatalf("expected %d steps, got %d", len(wantFileTypes), len(fileSteps))
	}
	for i, wantType := range wantFileTypes {
		st := fileSteps[i].(map[string]any)
		if st["type"] != wantType || st["legacyCustom"] == true {
			t.Fatalf("step %d got type=%v legacyCustom=%v want=%s", i, st["type"], st["legacyCustom"], wantType)
		}
	}
	var updatedFileTpl map[string]any
	h.API(http.MethodPut, deployBase+"/templates/mig-exec-fileops", doc{
		"name":             fileTpl["name"],
		"description":      "v187迁移后往返校验",
		"expectedRevision": fileTpl["revision"],
		"steps":            fileSteps,
	}, http.StatusOK, &updatedFileTpl)
	if len(updatedFileTpl["steps"].([]any)) != 5 {
		t.Fatalf("round-trip PUT dropped steps: %+v", updatedFileTpl["steps"])
	}

	// Register compiled host-action scripts, start scheduler, wait for BOTH real agents to sync, and execute!
	digests := make([]string, 0, len(fileSteps))
	for i, rawStep := range updatedFileTpl["steps"].([]any) {
		st := rawStep.(map[string]any)
		rawCfg, _ := json.Marshal(st["config"])
		var m contract.Document
		_ = json.Unmarshal(rawCfg, &m)
		m["stepType"] = st["type"]
		compiled, err := step.CompileRegisteredAction(m)
		if err != nil {
			t.Fatalf("compile migrated step %d (%v): %v", i, st["type"], err)
		}
		var created ops.ScriptRecord
		h.API(http.MethodPost, envBase+"/ops/scripts", ops.OpsScriptMutationRequest{
			Name: fmt.Sprintf("w05-mig-%d-%s", i, st["type"]), Type: "shell", Content: compiled, ExecuteUser: execUser,
		}, http.StatusCreated, &created)
		digests = append(digests, created.Digest)
	}
	waitForDualAgentSync(t, db, h.EnvID, node1, node2, digests)
	stopSched := h.StartScheduler()
	defer stopSched()

	var createdStack deployapi.StackRecord
	h.API(http.MethodPost, deployBase+"/stacks", doc{
		"name":            "w05-migrated-fileops",
		"templateId":      "mig-exec-fileops",
		"templateVersion": "1.0",
	}, http.StatusAccepted, &createdStack)
	finalStack := waitStackTerminal(t, h, deployBase, createdStack.ID, 30*time.Second)
	if finalStack.Status != execution.StatusSucceeded {
		t.Fatalf("migrated fileOps stack failed: status=%s run=%+v", finalStack.Status, finalStack.Run)
	}
	verifySameRunReadback(t, h, envBase, createdStack.ID, createdStack.ExecutionRunID, execution.StatusSucceeded, 5)

	// Physical disk readback proving all 5 migrated fileOps operations truly executed via real agents!
	gotDst, err := os.ReadFile(dstFile)
	if err != nil || string(gotDst) != "mode=MIGRATED_OK\n" {
		t.Fatalf("copyFile+sedProfile disk readback mismatch: content=%q err=%v", string(gotDst), err)
	}
	fi, err := os.Stat(dstFile)
	if err != nil || fi.Mode().Perm() != 0o640 {
		t.Fatalf("updatePermissions disk readback mismatch: perm=%#o err=%v", fi.Mode().Perm(), err)
	}
	gotUnzip, err := os.ReadFile(filepath.Join(unzipDir, "migrated.txt"))
	if err != nil || string(gotUnzip) != "unzip-from-legacy-fileops" {
		t.Fatalf("uncompress disk readback mismatch: content=%q err=%v", string(gotUnzip), err)
	}
	if _, err := os.Stat(delFile); !os.IsNotExist(err) {
		t.Fatalf("deleteFile disk readback failed: expected NotExist, got err=%v", err)
	}

	// 2. Migrated userOps template: verify concrete types, zero plaintext leak on GET,
	// legacy plaintext password blocked with 422 until re-entered and sealed (NO host OS account execution!).
	var userTpl map[string]any
	h.API(http.MethodGet, deployBase+"/templates/mig-exec-userops", nil, http.StatusOK, &userTpl)
	clean(t, []byte(mustJSONString(t, userTpl)))
	userSteps := userTpl["steps"].([]any)
	wantUserTypes := []string{"addGroup", "addUser", "updateUser", "delUser", "delGroup"}
	for i, wantType := range wantUserTypes {
		st := userSteps[i].(map[string]any)
		if st["type"] != wantType || st["legacyCustom"] == true {
			t.Fatalf("user step %d got type=%v legacyCustom=%v want=%s", i, st["type"], st["legacyCustom"], wantType)
		}
	}
	addUserCfg := userSteps[1].(map[string]any)["config"].(map[string]any)
	if _, leaked := addUserCfg["password"]; leaked {
		t.Fatalf("legacy plaintext password leaked in GET response: %+v", addUserCfg)
	}
	if addUserCfg["passwordSet"] == true {
		t.Fatalf("unsealed legacy plaintext password must NOT report passwordSet=true")
	}

	// Executing before re-entering password MUST fail with 422 (no new exec_runs!).
	var runsBefore int
	if err := h.DB.QueryRowContext(ctx, `SELECT count(*) FROM exec_runs`).Scan(&runsBefore); err != nil {
		t.Fatal(err)
	}
	var plainErr map[string]any
	h.API(http.MethodPost, deployBase+"/stacks", doc{
		"name":            "w05-userops-plain-blocked",
		"templateId":      "mig-exec-userops",
		"templateVersion": "1.0",
	}, http.StatusUnprocessableEntity, &plainErr)
	if !strings.Contains(mustJSONString(t, plainErr), "旧口令需要重新设置") {
		t.Fatalf("expected legacy plaintext password rejection message, got: %s", mustJSONString(t, plainErr))
	}

	// Re-enter password via PUT -> seals into v1HostCredential, GET reports passwordSet=true without leaking plaintext.
	addUserCfg["password"] = "Resealed-Synthetic-W05!99"
	var resealedTpl map[string]any
	h.API(http.MethodPut, deployBase+"/templates/mig-exec-userops", doc{
		"name":             userTpl["name"],
		"expectedRevision": userTpl["revision"],
		"steps":            userSteps,
	}, http.StatusOK, &resealedTpl)
	resealedRaw := mustJSONString(t, resealedTpl)
	clean(t, []byte(resealedRaw))
	if strings.Contains(resealedRaw, "Resealed-Synthetic-W05!99") {
		t.Fatalf("resealed password leaked in PUT response")
	}
	if resealedTpl["steps"].([]any)[1].(map[string]any)["config"].(map[string]any)["passwordSet"] != true {
		t.Fatalf("expected passwordSet=true after re-entering password")
	}
	var dbUserRaw string
	if err := db.QueryRowContext(ctx, `SELECT payload::text FROM deploy_templates WHERE family='dp_appmodel_t' AND id='mig-exec-userops'`).Scan(&dbUserRaw); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(dbUserRaw, "Resealed-Synthetic-W05!99") || strings.Contains(dbUserRaw, secret) || !strings.Contains(dbUserRaw, "v1HostCredential") {
		t.Fatalf("expected sealed v1HostCredential without plaintext password in DB")
	}

	// 3. Ambiguous legacy fileOps & userOps templates: GET read-only (no secret/command leak),
	// PUT / versions / save-as / stacks / run-groups ALL return 422, ZERO new exec_runs, DB raw untouched!
	for id, wantRaw := range map[string]string{"amb-live-fileops": ambFileRaw, "amb-live-userops": ambUserRaw} {
		var ambGet map[string]any
		h.API(http.MethodGet, deployBase+"/templates/"+id, nil, http.StatusOK, &ambGet)
		ambGetRaw := mustJSONString(t, ambGet)
		if strings.Contains(ambGetRaw, "useradd unsafe") || strings.Contains(ambGetRaw, "raw-keep") {
			t.Fatalf("ambiguous legacy raw command/note leaked on GET %s: %s", id, ambGetRaw)
		}
		h.API(http.MethodPut, deployBase+"/templates/"+id, doc{
			"name":             ambGet["name"],
			"expectedRevision": ambGet["revision"],
			"steps":            ambGet["steps"],
		}, http.StatusUnprocessableEntity, nil)
		h.API(http.MethodPost, deployBase+"/templates/"+id+"/versions", doc{
			"version": "2.0", "steps": ambGet["steps"],
		}, http.StatusUnprocessableEntity, nil)
		h.API(http.MethodPost, deployBase+"/templates/"+id+"/save-as", doc{"name": id + "-copy"}, http.StatusUnprocessableEntity, nil)
		var stackErr map[string]any
		h.API(http.MethodPost, deployBase+"/stacks", doc{"templateId": id, "templateVersion": "1.0"}, http.StatusUnprocessableEntity, &stackErr)
		expectField(t, stackErr, "steps[0].type")
		var rg map[string]any
		h.API(http.MethodPost, deployBase+"/run-groups", doc{
			"name": "rg-" + id, "members": []doc{{"templateId": id, "templateVersion": "1.0"}},
		}, http.StatusCreated, &rg)
		var rgErr map[string]any
		h.API(http.MethodPost, deployBase+"/run-groups/"+rg["id"].(string)+"/execute", doc{}, http.StatusUnprocessableEntity, &rgErr)
		expectField(t, rgErr, "members[0].steps[0].type")
		var untouched bool
		if err := db.QueryRowContext(ctx, `SELECT payload=$2::jsonb FROM deploy_templates WHERE family='dp_appmodel_t' AND id=$1`, id, wantRaw).Scan(&untouched); err != nil || !untouched {
			t.Fatalf("refused template %s was rewritten: %v", id, err)
		}
	}

	var runsAfter int
	if err := h.DB.QueryRowContext(ctx, `SELECT count(*) FROM exec_runs`).Scan(&runsAfter); err != nil {
		t.Fatal(err)
	}
	if runsAfter != runsBefore {
		t.Fatalf("blocked userOps/ambiguous requests created unexpected exec_runs: before=%d after=%d", runsBefore, runsAfter)
	}
	t.Logf("evidence migrated 5-step fileOps executed on real dual agents (%s,%s) runId=%s with physical disk readback; migrated userOps masked & resealed safely without OS mutation; ambiguous fileOps/userOps blocked with 422 and raw DB preserved",
		node1, node2, createdStack.ExecutionRunID)
}
