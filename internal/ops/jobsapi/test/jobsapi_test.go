package jobsapi_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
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
}
