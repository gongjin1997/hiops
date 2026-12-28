package cli_test

import (
	"bytes"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hiops/cmd/hiops/cli"
	"hiops/internal/app"
	"hiops/internal/audit"
	"hiops/internal/configcenter"
	"hiops/internal/deploy/apicall"
	"hiops/internal/environment"
	"hiops/internal/keyring"
	"hiops/internal/testkit"
)

func isolatedSchemaDSN(t *testing.T) (string, *sql.DB, string) {
	t.Helper()
	baseDSN := strings.TrimSpace(os.Getenv("HIOPS_TEST_DATABASE_URL"))
	if baseDSN == "" {
		t.Skip("set HIOPS_TEST_DATABASE_URL")
	}
	adminDB, err := sql.Open("postgres", baseDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = adminDB.Close() })
	var rnd [12]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		t.Fatal(err)
	}
	schema := "relay_it_p418_" + hex.EncodeToString(rnd[:])
	if _, err := adminDB.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = testkit.DropEnvironmentSchemas(adminDB, schema)
		_, _ = adminDB.Exec("DROP SCHEMA IF EXISTS " + schema + " CASCADE")
	})

	u, err := url.Parse(baseDSN)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	scopedDSN := u.String()

	db, err := sql.Open("postgres", scopedDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return scopedDSN, db, schema
}

func writeTestSecretFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestAdminInitAndResetPasswordEndToEndPostgres(t *testing.T) {
	dsn, db, _ := isolatedSchemaDSN(t)
	clearHiopsEnv(t)
	dir := t.TempDir()
	k1 := strings.Repeat("41", 32)
	dsnFile := writeTestSecretFile(t, dir, "db.dsn", dsn)
	credFile := writeTestSecretFile(t, dir, "cred.k1", k1)
	auditKeyFile := writeTestSecretFile(t, dir, "audit.k1", "init-audit-secret-k1")
	cfgPath := writeTestSecretFile(t, dir, "hiops.yaml",
		"database:\n  url_file: "+dsnFile+"\n"+
			"security:\n  credential_key_file: "+credFile+"\n"+
			"audit:\n  hmac_key_file: "+auditKeyFile+"\n")

	// On an empty database, hiops admin init creates the tables and the
	// administrator, whose random password goes to a 0600 file.
	var out bytes.Buffer
	initPwFile := filepath.Join(dir, "initial-admin.pass")
	if err := cli.Run([]string{"admin", "init", "--config", cfgPath, "--password-file", initPwFile}, &out); err != nil {
		t.Fatalf("hiops admin init failed: %v", err)
	}
	rawInitPw, err := os.ReadFile(initPwFile)
	if err != nil {
		t.Fatal(err)
	}
	initPw := strings.TrimSpace(string(rawInitPw))
	if len(initPw) < 20 {
		t.Fatalf("expected strong random password, got len=%d", len(initPw))
	}
	if strings.Contains(out.String(), initPw) {
		t.Fatal("hiops admin init leaked password to stdout")
	}
	info, err := os.Stat(initPwFile)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("password file must be 0600, got %v err=%v", info.Mode().Perm(), err)
	}

	// Re-running admin init must fail once an administrator exists.
	if err := cli.Run([]string{"admin", "init", "--config", cfgPath, "--password-file", initPwFile}, &out); err == nil {
		t.Fatal("expected second hiops admin init to fail")
	}

	// 3. Boot app.Server, log in with generated password, verify mustChangePassword & active session.
	signer, err := audit.ParseAuditSigner("init-audit-secret-k1", false, "")
	if err != nil {
		t.Fatal(err)
	}
	srv, err := app.New(t.Context(), db, app.Options{
		AuditSigner: signer,
		Delivery:    app.Options{}.Delivery,
	})
	if err != nil {
		t.Fatalf("app.New after admin init failed: %v", err)
	}
	defer srv.Close()
	h := srv.Handler(nil)

	loginReq := httptest.NewRequest(http.MethodPost, "/api/v1/login", strings.NewReader(`{"username":"admin","password":"`+initPw+`"}`))
	loginReq.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, loginReq)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"mustChangePassword":true`) {
		t.Fatalf("login with initialized password failed: code=%d body=%s", w.Code, w.Body.String())
	}
	var sessionCount int
	if err := db.QueryRow(`SELECT count(*) FROM iam_sessions WHERE user_id='initial-admin'`).Scan(&sessionCount); err != nil || sessionCount != 1 {
		t.Fatalf("expected 1 active session before reset, got %d err=%v", sessionCount, err)
	}

	// 4. Symlink password-file must be rejected BEFORE mutating DB or revoking sessions!
	symlinkTarget := filepath.Join(dir, "innocent-target.txt")
	if err := os.WriteFile(symlinkTarget, []byte("do-not-overwrite"), 0600); err != nil {
		t.Fatal(err)
	}
	symlinkPath := filepath.Join(dir, "reset-link.pass")
	if err := os.Symlink(symlinkTarget, symlinkPath); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := cli.Run([]string{"admin", "reset-password", "--config", cfgPath, "--username", "admin", "--password-file", symlinkPath}, &out); err == nil {
		t.Fatal("expected admin reset-password to reject symlink password-file")
	}
	if raw, _ := os.ReadFile(symlinkTarget); string(raw) != "do-not-overwrite" {
		t.Fatalf("symlink target was clobbered: %q", string(raw))
	}
	if err := db.QueryRow(`SELECT count(*) FROM iam_sessions WHERE user_id='initial-admin'`).Scan(&sessionCount); err != nil || sessionCount != 1 {
		t.Fatalf("expected session untouched after failed password-file write, got %d err=%v", sessionCount, err)
	}

	// 5. Reset password via hiops admin reset-password; sessions must be revoked and new password works.
	resetPwFile := filepath.Join(dir, "reset-admin.pass")
	out.Reset()
	if err := cli.Run([]string{"admin", "reset-password", "--config", cfgPath, "--username", "admin", "--password-file", resetPwFile}, &out); err != nil {
		t.Fatalf("hiops admin reset-password failed: %v", err)
	}
	rawResetPw, err := os.ReadFile(resetPwFile)
	if err != nil {
		t.Fatal(err)
	}
	resetPw := strings.TrimSpace(string(rawResetPw))
	if resetPw == initPw || len(resetPw) < 20 {
		t.Fatalf("reset password invalid or unchanged")
	}
	if strings.Contains(out.String(), resetPw) {
		t.Fatal("hiops admin reset-password leaked password to stdout")
	}
	if err := db.QueryRow(`SELECT count(*) FROM iam_sessions WHERE user_id='initial-admin'`).Scan(&sessionCount); err != nil || sessionCount != 0 {
		t.Fatalf("expected sessions revoked after reset, got %d err=%v", sessionCount, err)
	}

	// Old password must fail; new password must succeed.
	wOld := httptest.NewRecorder()
	h.ServeHTTP(wOld, httptest.NewRequest(http.MethodPost, "/api/v1/login", strings.NewReader(`{"username":"admin","password":"`+initPw+`"}`)))
	if wOld.Code == http.StatusOK {
		t.Fatal("old password should no longer authenticate after reset")
	}
	wNew := httptest.NewRecorder()
	h.ServeHTTP(wNew, httptest.NewRequest(http.MethodPost, "/api/v1/login", strings.NewReader(`{"username":"admin","password":"`+resetPw+`"}`)))
	if wNew.Code != http.StatusOK {
		t.Fatalf("new password login failed: code=%d body=%s", wNew.Code, wNew.Body.String())
	}

	// Both admin.init and admin.reset_password audit records must exist and verify cleanly.
	var initAudit, resetAudit int
	_ = db.QueryRow(`SELECT count(*) FROM audit_platform_logs WHERE action='admin.init'`).Scan(&initAudit)
	_ = db.QueryRow(`SELECT count(*) FROM audit_platform_logs WHERE action='admin.reset_password'`).Scan(&resetAudit)
	if initAudit != 1 || resetAudit != 1 {
		t.Fatalf("expected 1 admin.init and 1 admin.reset_password audit row, got %d / %d", initAudit, resetAudit)
	}
}

// Every sealed column is covered by the rotation tests in keyring/rotate. This
// one runs the two commands: an interrupted rotation is finished, a second run
// changes nothing, and a value that does not open stops both commands.
func TestAdminKeyRotateAndVerifyCommandsPostgres(t *testing.T) {
	dsn, db, _ := isolatedSchemaDSN(t)
	clearHiopsEnv(t)
	dir := t.TempDir()
	k1, k2 := strings.Repeat("11", 32), strings.Repeat("22", 32)
	ak1, ak2 := "audit-key-generation-1", "audit-key-generation-2"
	dsnFile := writeTestSecretFile(t, dir, "db.dsn", dsn)
	k1File := writeTestSecretFile(t, dir, "cred.k1", k1)
	k2File := writeTestSecretFile(t, dir, "cred.k2", k2)
	ak1File := writeTestSecretFile(t, dir, "audit.k1", ak1)
	ak2File := writeTestSecretFile(t, dir, "audit.k2", ak2)

	signer, err := audit.ParseAuditSigner(ak1, false, "")
	if err != nil {
		t.Fatal(err)
	}
	srv, err := app.New(t.Context(), db, app.Options{AdminPassword: "Init-Rotate-Pass-2026!", EnvironmentDSN: dsn, AuditSigner: signer})
	if err != nil {
		t.Fatalf("app.New failed: %v", err)
	}
	defer srv.Close()
	envDB, err := srv.OpenEnvironmentDB(t.Context(), "main")
	if err != nil {
		t.Fatal(err)
	}

	registryOwner := environment.RegistrySecretOwner("main", environment.EnvRegistryConfiguration{URL: "https://reg.invalid", Namespace: "hiops", Mode: "basic"})
	registry, err := keyring.SealCredential(k1, registryOwner, `{"username":"u","password":"reg-password"}`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO env_registries(environment_id,registry_url,registry_namespace,token_realm,auth_mode,sealed_credentials,revision)
 VALUES('main','https://reg.invalid','hiops','','basic',$1,1)`, registry); err != nil {
		t.Fatal(err)
	}
	revision, err := keyring.SealCredential(k1, configcenter.FileSecretOwner("cfg-1"), "secret-app-config=true")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := envDB.Exec(`INSERT INTO config_files(id,environment_id,application,file_name,current_version) VALUES('cfg-1','main','default','app.properties',1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := envDB.Exec(`INSERT INTO config_file_revisions(file_id,revision,version_id,contents,content_encoding) VALUES('cfg-1',1,'cfg-1:v1',$1,'sealed')`, revision); err != nil {
		t.Fatal(err)
	}
	// A published revision is read-only for everything except the rotation.
	if _, err := envDB.Exec(`UPDATE config_file_revisions SET contents=$1 WHERE file_id='cfg-1' AND revision=1`, []byte("tampered")); err == nil {
		t.Fatal("a published revision was changed")
	}
	// This row was already rotated when the previous run stopped.
	both, err := keyring.New("k2", map[string]string{"k1": k1, "k2": k2})
	if err != nil {
		t.Fatal(err)
	}
	rule := base64.StdEncoding.EncodeToString(both.Seal(apicall.RuleSecretOwner("main", "rule-1"), []byte(`{"token":"api-bearer-secret"}`)))
	if _, err := envDB.Exec(`INSERT INTO env_api_call_rules(id,environment_id,name,https_prefix,auth_type,credentials_encrypted)
 VALUES('rule-1','main','billing','https://api.invalid/v1','bearer',$1)`, rule); err != nil {
		t.Fatal(err)
	}
	if err := audit.RecordPlatform(t.Context(), db, audit.Event{
		ActorID: "initial-admin", Action: "system.settings.update", ResourceType: "settings", ResourceID: "security", Outcome: "success",
	}); err != nil {
		t.Fatal(err)
	}
	recordEnv := func(action string) {
		t.Helper()
		if err := audit.RecordEnv(t.Context(), db, audit.Event{
			ProjectID: "main", ActorID: "initial-admin", Action: action, ResourceType: "deploy", ResourceID: "stk-1", Outcome: "success",
		}); err != nil {
			t.Fatal(err)
		}
	}
	recordEnv("deploy.stack.create")

	const auditKeys = "audit:\n  hmac_key_file: %s\n  hmac_key_id: ak2\n  hmac_key_previous_file: %s\n  hmac_key_previous_id: k1\n"
	database := "database:\n  url_file: " + dsnFile + "\n"
	bothConfig := writeTestSecretFile(t, dir, "hiops-both.yaml", database+
		"security:\n  credential_key_file: "+k2File+"\n  credential_key_id: k2\n  credential_key_previous_file: "+k1File+"\n  credential_key_previous_id: k1\n"+
		fmt.Sprintf(auditKeys, ak2File, ak1File))
	newConfig := writeTestSecretFile(t, dir, "hiops-new.yaml", database+
		"security:\n  credential_key_file: "+k2File+"\n  credential_key_id: k2\n"+fmt.Sprintf(auditKeys, ak2File, ak1File))
	run := func(args ...string) (string, error) {
		var out bytes.Buffer
		err := cli.Run(append([]string{"admin"}, args...), &out)
		return out.String(), err
	}

	if out, err := run("verify", "--config", bothConfig); err != nil || !strings.Contains(out, "total=3 active=1 old=2 failed=0") {
		t.Fatalf("verify with both keys: %v\n%s", err, out)
	}
	if out, err := run("verify", "--config", newConfig); err == nil || !strings.Contains(out, "failed=2") || !strings.Contains(out, "env_registries.sealed_credentials") {
		t.Fatalf("verify without the old key before the rotation: %v\n%s", err, out)
	}
	if out, err := run("key", "rotate", "--config", bothConfig, "--batch", "1"); err != nil || !strings.Contains(out, "activeKeyId=k2") || !strings.Contains(out, "totalRotated=2") {
		t.Fatalf("rotate: %v\n%s", err, out)
	}
	if out, err := run("key", "rotate", "--config", bothConfig, "--batch", "1"); err != nil || !strings.Contains(out, "totalRotated=0") {
		t.Fatalf("second rotate: %v\n%s", err, out)
	}
	recordEnv("deploy.stack.update")
	if out, err := run("verify", "--config", newConfig); err != nil || !strings.Contains(out, "PASS 数据校验全部通过") ||
		!strings.Contains(out, "total=3 active=3 old=0 failed=0") || !strings.Contains(out, "invalid=0") {
		t.Fatalf("verify with the new key only: %v\n%s", err, out)
	}
	newKey, err := keyring.EncodeSpec("k2", map[string]string{"k2": k2})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT sealed_credentials FROM env_registries WHERE environment_id='main'`).Scan(&registry); err != nil {
		t.Fatal(err)
	}
	if got, err := keyring.OpenCredential(newKey, registryOwner, registry); err != nil || got != `{"username":"u","password":"reg-password"}` {
		t.Fatalf("wrong registry secret after the rotation: %q %v", got, err)
	}

	if _, err := envDB.Exec(`UPDATE env_api_call_rules SET credentials_encrypted=$1 WHERE id='rule-1'`, base64.StdEncoding.EncodeToString([]byte("corrupted-bytes"))); err != nil {
		t.Fatal(err)
	}
	if _, err := run("key", "rotate", "--config", bothConfig); err == nil || !strings.Contains(err.Error(), "env_api_call_rules") || !strings.Contains(err.Error(), "rule-1") {
		t.Fatalf("rotate must stop and name the row, got %v", err)
	}
	if out, err := run("verify", "--config", newConfig); err == nil || !strings.Contains(out, "failed=1") {
		t.Fatalf("verify must fail on a value that does not open: %v\n%s", err, out)
	}
}
