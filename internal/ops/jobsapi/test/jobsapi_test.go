package jobsapi_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hiops/internal/app"
	"hiops/internal/execution"
	"hiops/internal/ops/jobsapi"
	"hiops/internal/store"
	"hiops/internal/testkit"
	"hiops/internal/testkit/sampleproduct"

	"github.com/lib/pq"
)

// TestMigrationV151ThreeWayPostgres verifies Migration v151 (ops_execution_accounts).
func TestMigrationV151ThreeWayPostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 0)
	if _, err := h.DB.ExecContext(ctx, jobsapi.Schema); err != nil {
		t.Fatalf("replay v151 jobsapi.Schema: %v", err)
	}
	var exists bool
	if err := h.DB.QueryRowContext(ctx, `SELECT to_regclass('ops_execution_accounts') IS NOT NULL`).Scan(&exists); err != nil || !exists {
		t.Fatalf("expected ops_execution_accounts table")
	}
	upDSN := testkit.PostgresDSN(t)
	upDB, err := sql.Open("postgres", upDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer upDB.Close()
	var upTo150 []store.Migration
	for _, m := range app.SchemaMigrations() {
		if m.Version <= 150 {
			upTo150 = append(upTo150, m)
		}
	}
	tx, err := upDB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyMigrations(ctx, tx, upTo150); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := app.MigrateSchema(ctx, upDB, "main"); err != nil {
		t.Fatalf("step upgrade v150->v151: %v", err)
	}
}

// TestExecutionAccountSoftDeleteMigrationPostgres: migration 194 (D61) on a
// table that already holds accounts keeps every row live, replaces the name
// constraint with a unique index over accounts that are not deleted, and can
// run again.
func TestExecutionAccountSoftDeleteMigrationPostgres(t *testing.T) {
	db := testkit.Postgres(t)
	if _, err := db.Exec(jobsapi.Schema); err != nil {
		t.Fatal(err)
	}
	var named int
	if err := db.QueryRow(`SELECT count(*) FROM pg_constraint WHERE conrelid='ops_execution_accounts'::regclass AND conname='ops_execution_accounts_env_id_name_key'`).Scan(&named); err != nil || named != 1 {
		t.Fatalf("name constraint before upgrade=%d err=%v", named, err)
	}
	insert := func(id, name string) error {
		_, err := db.Exec(`INSERT INTO ops_execution_accounts(id,env_id,name,username) VALUES($1,'main',$2,'runner')`, id, name)
		return err
	}
	for _, id := range []string{"a1", "a2"} {
		if err := insert(id, "account-"+id); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if _, err := db.Exec(jobsapi.SoftDeleteSchema); err != nil {
			t.Fatalf("migration 194: %v", err)
		}
	}
	var live int
	if err := db.QueryRow(`SELECT count(*) FROM ops_execution_accounts WHERE deleted_at IS NULL AND deleted_by=''`).Scan(&live); err != nil || live != 2 {
		t.Fatalf("existing accounts after upgrade=%d err=%v", live, err)
	}
	var constraints int
	if err := db.QueryRow(`SELECT count(*) FROM pg_constraint WHERE conrelid='ops_execution_accounts'::regclass AND contype='u'`).Scan(&constraints); err != nil || constraints != 0 {
		t.Fatalf("name constraint still there: %d err=%v", constraints, err)
	}
	var partial string
	if err := db.QueryRow(`SELECT indexdef FROM pg_indexes WHERE schemaname=current_schema() AND tablename='ops_execution_accounts' AND indexname='ops_execution_accounts_env_id_name_key'`).Scan(&partial); err != nil ||
		!strings.Contains(partial, "UNIQUE") || !strings.Contains(partial, "deleted_at IS NULL") {
		t.Fatalf("partial unique index=%q err=%v", partial, err)
	}
	var pqErr *pq.Error
	if err := insert("a3", "account-a1"); !errors.As(err, &pqErr) || pqErr.Code != "23505" {
		t.Fatalf("two live accounts share a name: %v", err)
	}
	if _, err := db.Exec(`UPDATE ops_execution_accounts SET deleted_at=now(), deleted_by='admin' WHERE id='a1'`); err != nil {
		t.Fatal(err)
	}
	if err := insert("a3", "account-a1"); err != nil {
		t.Fatalf("deleted account still holds its name: %v", err)
	}
}

// TestOpsJobsKernelDispatchCommandFileAndEncryptedAccountsPostgres verifies P5-09:
//   - POST /ops/commands executes an approved shell script on a REAL hiops-agent via P5-15 Execution Kernel
//   - POST /ops/file-dispatch transfers a file to a REAL hiops-agent via P5-15 Execution Kernel
//   - POST/GET/DELETE /ops/accounts stores encrypted writeOnly secrets without leaking plaintext.
func TestOpsJobsKernelDispatchCommandFileAndEncryptedAccountsPostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 1)
	execUser := sampleproduct.CurrentOSUser(t)

	// 1) Register & approve a shell script in ops_scripts, then run via POST /ops/commands on Execution Kernel!
	scriptBody := "#!/bin/sh\nset -eu\necho \"p509-kernel-cmd-ok\"\n"
	sum := sha256.Sum256([]byte(scriptBody))
	digest := hex.EncodeToString(sum[:])
	h.RegisterApproveAndSyncScripts([]sampleproduct.ScriptEntry{
		{Name: "p509-echo", Service: "ops", Type: "shell", Content: scriptBody, SHA256: digest},
	}, execUser)

	var cmdRun execution.Run
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/ops/commands", map[string]any{
		"name":         "内核命令执行验证",
		"hosts":        []string{h.Agents[0].Name},
		"scriptName":   "p509-echo",
		"scriptDigest": digest,
		"scriptType":   "shell",
		"executeUser":  execUser,
		"policy":       map[string]any{"retryCount": 1, "retryIntervalSeconds": 1},
	}, http.StatusAccepted, &cmdRun)
	if cmdRun.Kind != execution.KindOpsJob {
		t.Fatalf("expected kind=ops_job on Execution Kernel, got %+v", cmdRun)
	}

	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		_, _ = h.Server.ExecutionService().AdvanceRun(ctx, cmdRun.ID)
		r, err := h.Server.ExecutionService().GetRun(ctx, h.EnvID, cmdRun.ID)
		if err == nil && execution.IsTerminalStatus(r.Status) {
			cmdRun = r
			break
		}
		time.Sleep(150 * time.Millisecond)
	}
	if cmdRun.Status != execution.StatusSucceeded {
		t.Fatalf("expected real hiops-agent command execution via kernel to succeed, got %+v", cmdRun)
	}

	// 2) Dispatch a file via POST /ops/file-dispatch on Execution Kernel -> verify file lands on agent!
	var fileRun execution.Run
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/ops/file-dispatch", map[string]any{
		"name":        "内核文件分发验证",
		"hosts":       []string{h.Agents[0].Name},
		"path":        "/opt/hiops/files/p509-dispatched.txt",
		"content":     "hello-from-p509-kernel\n",
		"executeUser": execUser,
		"mode":        0o600,
	}, http.StatusAccepted, &fileRun)
	deadline = time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		_, _ = h.Server.ExecutionService().AdvanceRun(ctx, fileRun.ID)
		r, err := h.Server.ExecutionService().GetRun(ctx, h.EnvID, fileRun.ID)
		if err == nil && execution.IsTerminalStatus(r.Status) {
			fileRun = r
			break
		}
		time.Sleep(150 * time.Millisecond)
	}
	if fileRun.Status != execution.StatusSucceeded {
		t.Fatalf("expected real hiops-agent file dispatch via kernel to succeed, got %+v", fileRun)
	}
	landed, err := os.ReadFile(filepath.Join(h.Agents[0].ExchangeDir, h.EnvServer().LegacyAppID(), h.Agents[0].Environment, "p509-dispatched.txt"))
	if err != nil || string(landed) != "hello-from-p509-kernel\n" {
		t.Fatalf("expected dispatched file content on agent exchange dir, got %q err=%v", string(landed), err)
	}

	// 3) Execution accounts: secret encrypted in DB & never echoed in GET!
	const secretVal = "SuperSecretOpsPass#2026!"
	var acct jobsapi.ExecutionAccountView
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/ops/accounts", map[string]any{
		"name":        "部署执行账号",
		"username":    "hiops-deploy",
		"authKind":    "password",
		"secret":      secretVal,
		"description": "标准运维执行账号",
	}, http.StatusCreated, &acct)
	if !acct.HasSecret {
		t.Fatalf("expected hasSecret=true, got %+v", acct)
	}
	var encInDB string
	if err := h.DB.QueryRowContext(ctx, `SELECT secret_enc FROM ops_execution_accounts WHERE id=$1`, acct.ID).Scan(&encInDB); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(encInDB, "sealed:") || strings.Contains(encInDB, secretVal) {
		t.Fatalf("expected sealed encrypted secret in DB, got %q", encInDB)
	}
	var listResp struct {
		Items []jobsapi.ExecutionAccountView `json:"items"`
	}
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/ops/accounts", nil, http.StatusOK, &listResp)
	if len(listResp.Items) != 1 || !listResp.Items[0].HasSecret {
		t.Fatalf("expected 1 listed account with hasSecret=true, got %+v", listResp.Items)
	}
	h.API(http.MethodDelete, "/api/v1/environments/"+h.EnvID+"/ops/accounts/"+acct.ID, nil, http.StatusOK, nil)

	// D61: the row stays with who and when, the sealed secret is cleared, the
	// list no longer shows it, a second delete finds nothing, the name is free.
	var deletedAt sql.NullTime
	var deletedBy, encAfter string
	if err := h.DB.QueryRowContext(ctx, `SELECT deleted_at, deleted_by, secret_enc FROM ops_execution_accounts WHERE id=$1`, acct.ID).Scan(&deletedAt, &deletedBy, &encAfter); err != nil {
		t.Fatalf("deleted account row should stay: %v", err)
	}
	if !deletedAt.Valid || deletedBy == "" || deletedBy != acct.CreatedBy || encAfter != "" {
		t.Fatalf("expected deleted_at, deleted_by=%q and a cleared secret, got at=%v by=%q cleared=%v", acct.CreatedBy, deletedAt, deletedBy, encAfter == "")
	}
	var afterDelete struct {
		Items []jobsapi.ExecutionAccountView `json:"items"`
	}
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/ops/accounts", nil, http.StatusOK, &afterDelete)
	if len(afterDelete.Items) != 0 {
		t.Fatalf("deleted account still listed: %+v", afterDelete.Items)
	}
	h.API(http.MethodDelete, "/api/v1/environments/"+h.EnvID+"/ops/accounts/"+acct.ID, nil, http.StatusNotFound, nil)
	var again jobsapi.ExecutionAccountView
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/ops/accounts", map[string]any{
		"name": "部署执行账号", "username": "hiops-deploy",
	}, http.StatusCreated, &again)
	if again.ID == "" || again.ID == acct.ID || again.HasSecret {
		t.Fatalf("expected a new account under the freed name, got %+v", again)
	}
}

// 真实节点程序：选了备份就先留原文件再覆盖；原来没有文件时说明没有备份；不选不留。
func TestOpsFileDispatchBackupWithRealAgentPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 1)
	dir := filepath.Join(h.Agents[0].ExchangeDir, h.EnvServer().LegacyAppID(), h.Agents[0].Environment)
	file := filepath.Join(dir, "backup.conf")
	backups := func() []string {
		t.Helper()
		found, err := filepath.Glob(file + ".backup-*")
		if err != nil {
			t.Fatal(err)
		}
		return found
	}
	send := func(content string, backup bool) string {
		t.Helper()
		var run execution.Run
		h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/ops/file-dispatch", map[string]any{
			"hosts": []string{h.Agents[0].Name}, "path": "/opt/hiops/files/backup.conf", "content": content, "mode": 0o600, "backup": backup,
		}, http.StatusAccepted, &run)
		for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
			_, _ = h.Server.ExecutionService().AdvanceRun(t.Context(), run.ID)
			if r, err := h.Server.ExecutionService().GetRun(t.Context(), h.EnvID, run.ID); err == nil && execution.IsTerminalStatus(r.Status) {
				run = r
				break
			}
		}
		if run.Status != execution.StatusSucceeded || len(run.Steps) != 1 || len(run.Steps[0].Targets) != 1 {
			t.Fatalf("分发没有成功：%+v", run)
		}
		if got, err := os.ReadFile(file); err != nil || string(got) != content {
			t.Fatalf("目标文件不对：%q %v", got, err)
		}
		var out struct {
			Message string `json:"message"`
		}
		if err := json.Unmarshal(run.Steps[0].Targets[0].Output, &out); err != nil {
			t.Fatal(err)
		}
		return out.Message
	}

	if message := send("one\n", true); !strings.Contains(message, "目标位置原来没有文件，没有备份") || len(backups()) != 0 {
		t.Fatalf("原来没有文件时不该有备份：%q %v", message, backups())
	}
	message := send("two\n", true)
	kept := backups()
	if len(kept) != 1 {
		t.Fatalf("应该留一份备份：%v", kept)
	}
	if old, err := os.ReadFile(kept[0]); err != nil || string(old) != "one\n" {
		t.Fatalf("备份内容不是原文件：%q %v", old, err)
	}
	if _, suffix, ok := strings.Cut(filepath.Base(kept[0]), "backup.conf"); !ok || !strings.HasSuffix(message, "原文件已在同目录备份，文件名后缀为 "+suffix) {
		t.Fatalf("执行结果没有写明备份文件名：%q %v", message, kept)
	}
	if message = send("three\n", false); strings.Contains(message, "备份") || len(backups()) != 1 {
		t.Fatalf("没选备份时不该再留：%q %v", message, backups())
	}
}
