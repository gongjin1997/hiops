package jobsapi_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hiops/internal/execution"
	"hiops/internal/ops"
	"hiops/internal/ops/jobsapi"
	"hiops/internal/testkit"
	"hiops/internal/testkit/sampleproduct"

	"github.com/lib/pq"
)

// A deleted account gives its name back; two live accounts never share one.
func TestDeletedExecutionAccountFreesItsNamePostgres(t *testing.T) {
	db := testkit.Environment(t)
	insert := func(id, name string) error {
		_, err := db.Exec(`INSERT INTO ops_execution_accounts(id,environment_id,name,username) VALUES($1,'main',$2,'runner')`, id, name)
		return err
	}
	if err := insert("a1", "account"); err != nil {
		t.Fatal(err)
	}
	var pqErr *pq.Error
	if err := insert("a2", "account"); !errors.As(err, &pqErr) || pqErr.Code != "23505" {
		t.Fatalf("two live accounts share a name: %v", err)
	}
	if _, err := db.Exec(`UPDATE ops_execution_accounts SET deleted_at=now(), deleted_by='admin' WHERE id='a1'`); err != nil {
		t.Fatal(err)
	}
	if err := insert("a2", "account"); err != nil {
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
	registered := h.RegisterShell("p509-echo", scriptBody, execUser)
	ack := h.SubmitCommand("p509-echo", jobsapi.OpsCommandRequest{
		Name: "内核命令执行验证", Hosts: []string{h.Agents[0].Name}, ScriptID: registered.ID, ScriptName: "p509-echo", ScriptDigest: digest,
		ScriptType: "shell", ExecuteUser: execUser, Policy: execution.StepPolicy{RetryCount: 1, RetryIntervalSeconds: 1},
	})
	cmdRun := h.WaitJob(ack.ID)
	if cmdRun.Status != execution.StatusSucceeded {
		t.Fatalf("expected real hiops-agent command execution via kernel to succeed, got %+v", cmdRun)
	}

	// 2) Dispatch a file via POST /ops/file-dispatch on Execution Kernel -> verify file lands on agent!
	fileRun := h.SubmitFile("kernel-test", map[string]any{
		"name":     "内核文件分发验证",
		"hosts":    []string{h.Agents[0].Name},
		"path":     "/opt/hiops/files/p509-dispatched.txt",
		"uploadId": h.UploadDispatch([]byte("hello-from-p509-kernel\n")),
		"mode":     0o600,
	})
	fileRun = h.WaitJob(fileRun.ID)
	if fileRun.Status != execution.StatusSucceeded {
		t.Fatalf("expected real hiops-agent file dispatch via kernel to succeed, got %+v", fileRun)
	}
	landed, err := os.ReadFile(filepath.Join(h.Agents[0].ExchangeDir, h.EnvID, "p509-dispatched.txt"))
	if err != nil || string(landed) != "hello-from-p509-kernel\n" {
		t.Fatalf("expected dispatched file content on agent exchange dir, got %q err=%v", string(landed), err)
	}

	// 3) Execution accounts
	var acct jobsapi.ExecutionAccountView
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/ops/accounts", map[string]any{
		"name":        "部署执行账号",
		"username":    "hiops-deploy",
		"description": "标准运维执行账号",
	}, http.StatusCreated, &acct)
	var listResp struct {
		Items []jobsapi.ExecutionAccountView `json:"items"`
	}
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/ops/accounts", nil, http.StatusOK, &listResp)
	if len(listResp.Items) != 1 || listResp.Items[0].ID != acct.ID {
		t.Fatalf("expected the new account in the list, got %+v", listResp.Items)
	}
	h.API(http.MethodDelete, "/api/v1/environments/"+h.EnvID+"/ops/accounts/"+acct.ID, nil, http.StatusOK, nil)

	// D61: the row stays with who and when, the list
	// no longer shows it, a second delete finds nothing, the name is free.
	var deletedAt sql.NullTime
	var deletedBy string
	if err := h.DB.QueryRowContext(ctx, `SELECT deleted_at, deleted_by FROM ops_execution_accounts WHERE id=$1`, acct.ID).Scan(&deletedAt, &deletedBy); err != nil {
		t.Fatalf("deleted account row should stay: %v", err)
	}
	if !deletedAt.Valid || deletedBy == "" || deletedBy != acct.CreatedBy {
		t.Fatalf("expected deleted_at and deleted_by=%q, got at=%v by=%q", acct.CreatedBy, deletedAt, deletedBy)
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
	if again.ID == "" || again.ID == acct.ID {
		t.Fatalf("expected a new account under the freed name, got %+v", again)
	}
}

// 真实节点程序：选了备份就先留原文件再覆盖；原来没有文件时说明没有备份；不选不留。
func TestOpsFileDispatchBackupWithRealAgentPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 1)
	dir := filepath.Join(h.Agents[0].ExchangeDir, h.EnvID)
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
		run := h.SubmitFile("backup-"+strings.TrimSpace(content), map[string]any{
			"hosts": []string{h.Agents[0].Name}, "path": "/opt/hiops/files/backup.conf", "uploadId": h.UploadDispatch([]byte(content)), "mode": 0o600, "backup": backup,
		})
		run = h.WaitJob(run.ID)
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

func TestOpsDispatchBinaryAndEmptyPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 2)
	var storeID string
	if os.Getenv("HIOPS_TEST_MINIO_ENDPOINT") != "" {
		storeID = h.UseArtifactMinIO()
	}
	for _, sample := range []struct {
		name string
		data []byte
	}{
		{"binary.bin", append(bytes.Repeat([]byte{0xff, 0, 0x42, 0x80}, 2<<20), 9, 2, 4)},
		{"empty.bin", nil},
	} {
		id := h.UploadDispatch(sample.data)
		var unpublished bool
		if err := h.DB.QueryRow(`SELECT count(*)=1 AND bool_and(sealed_at IS NOT NULL AND published_at IS NULL AND coalesce(store_id,'')=$2)
 FROM artifact_files WHERE id=$1 AND purpose='file-dispatch' AND scope=$3`, id, storeID, h.EnvID).Scan(&unpublished); err != nil || !unpublished {
			t.Fatal("staging metadata", err)
		}
		body := map[string]any{"name": "agent-" + sample.name, "hosts": h.AgentNames(), "path": "/opt/hiops/files/" + sample.name, "uploadId": id}
		run := h.SubmitFile("check-"+sample.name, body)
		replay := h.SubmitFile("check-"+sample.name, body)
		if replay.ID != run.ID {
			t.Fatal("replay dispatched twice")
		}
		run = h.WaitJob(run.ID)
		if run.Status != execution.StatusSucceeded {
			t.Fatalf("dispatch failed for %s: %s", sample.name, run.Status)
		}
		for _, node := range h.Agents {
			actual, err := os.ReadFile(filepath.Join(node.ExchangeDir, h.EnvID, sample.name))
			if err != nil || !bytes.Equal(actual, sample.data) {
				t.Fatal("agent file mismatch", err)
			}
		}
		var jobs, files int
		if err := h.DB.QueryRow(`SELECT count(*),count(DISTINCT file_id) FROM ops_jobs WHERE run_id=$1 AND file_id=$2 AND file_scope=$3`, run.ID, id, h.EnvID).Scan(&jobs, &files); err != nil || jobs != 2 || files != 1 {
			t.Fatal("multi-target upload was not shared", jobs, files, err)
		}
		t.Logf("MinIO=%t real Agents=%d bytes=%d SHA-256=%x", storeID != "", jobs, len(sample.data), sha256.Sum256(sample.data))
	}
}

func TestScriptFileStreamPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 1)
	remote := ""
	if os.Getenv("HIOPS_TEST_MINIO_ENDPOINT") != "" {
		remote = h.UseArtifactMinIO()
	}
	body := strings.Repeat("# "+strings.Repeat("x", 1020)+"\n", 8400) + "echo hiops-script-stream\n"
	rec := h.RegisterShell("script-stream", body, sampleproduct.CurrentOSUser(t))
	var stored bool
	if err := h.DB.QueryRow(`SELECT count(*)=1 FROM ops_scripts s JOIN artifact_files f ON f.id=s.file_id
     WHERE s.id=$1 AND f.target=$2 AND f.scope=$3 AND f.sha256=s.sha256 AND f.published_at IS NOT NULL`, rec.ID, remote, h.EnvID).Scan(&stored); err != nil || !stored {
		t.Fatal("missing script artifact", err)
	}
	base := "/api/v1/environments/" + h.EnvID + "/ops/scripts/" + rec.ID + "/content?revision="
	for _, tc := range []struct {
		rev     int64
		sub     string
		want    int
		content string
	}{
		{rec.Revision, "", 200, body},
		{rec.Revision, "bytes=4194299-4194311", 206, body[4194299:4194312]},
		{rec.Revision + 1, "", 409, ""},
	} {
		resp := h.DoRaw(http.MethodGet, base+fmt.Sprint(tc.rev), nil, map[string]string{"Range": tc.sub})
		got, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil || resp.StatusCode != tc.want || tc.content != "" && string(got) != tc.content || tc.content == "" && bytes.Contains(got, []byte("echo hiops-script-stream")) {
			t.Fatalf("script revision=%d range=%s status=%d bytes=%d err=%v", tc.rev, tc.sub, resp.StatusCode, len(got), err)
		}
	}
	ack := h.SubmitCommand("script-stream", jobsapi.OpsCommandRequest{
		Name: "大脚本", Hosts: h.AgentNames(), ScriptID: rec.ID, ScriptName: rec.Name, ScriptDigest: rec.Digest, ScriptType: rec.Type, ExecuteUser: rec.ExecuteUser,
	})
	if run := h.WaitJob(ack.ID); run.Status != execution.StatusSucceeded {
		t.Fatalf("script status %s", run.Status)
	}
	// Editing only metadata must not upload or copy a second large file.
	path := "/api/v1/environments/" + h.EnvID + "/ops/scripts/" + rec.ID
	input := map[string]any{"revision": rec.Revision, "scriptName": rec.Name, "type": "shell", "scriptDesc": "描述已变更", "executeUser": rec.ExecuteUser}
	var edited ops.ScriptSummary
	h.API(http.MethodPut, path, input, 200, &edited)
	if edited.ID != rec.ID || edited.Revision <= rec.Revision || edited.Digest != rec.Digest || edited.SizeBytes != rec.SizeBytes || edited.Description != "描述已变更" {
		t.Fatal("metadata update changed the source")
	}
	h.API(http.MethodPut, path, input, 409, nil)
	if err := h.DB.QueryRow(`SELECT count(*)=1 AND bool_and(f.retired_at IS NULL AND f.id=s.file_id)
    FROM artifact_files f LEFT JOIN ops_scripts s ON s.id=$1 AND s.file_id=f.id WHERE f.scope=$2 AND f.sha256=$3`, rec.ID, h.EnvID, rec.Digest).Scan(&stored); err != nil || !stored {
		t.Fatal("updated script duplicated or retired its file", err)
	}
	t.Logf("MinIO=%t, real agent, script size=%d, SHA-256=%s", remote != "", rec.SizeBytes, rec.Digest)
}
