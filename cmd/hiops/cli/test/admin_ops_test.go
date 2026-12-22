package cli_test

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"hiops/internal/recordformat"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hiops/cmd/hiops/cli"
	"hiops/internal/app"
	"hiops/internal/audit"
	"hiops/internal/deploy/apicall"
	"hiops/internal/httpx"
	"hiops/internal/keyring"
	"hiops/internal/keyring/rotate"
	"hiops/internal/store"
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

func legacySealNoAAD(t *testing.T, hexKey string, plaintext []byte) []byte {
	t.Helper()
	rawKey, err := hex.DecodeString(hexKey)
	if err != nil {
		t.Fatal(err)
	}
	block, err := aes.NewCipher(rawKey)
	if err != nil {
		t.Fatal(err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		t.Fatal(err)
	}
	return gcm.Seal(nonce, nonce, plaintext, nil)
}

func legacySealWithAAD(t *testing.T, hexKey, owner string, plaintext []byte) []byte {
	t.Helper()
	rawKey, err := hex.DecodeString(hexKey)
	if err != nil {
		t.Fatal(err)
	}
	block, err := aes.NewCipher(rawKey)
	if err != nil {
		t.Fatal(err)
	}
	gcm, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		t.Fatal(err)
	}
	return gcm.Seal(nil, nil, plaintext, []byte(owner))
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

	// 1. Fresh install step 1: hiops migrate creates schema without requiring initial admin password.
	var out bytes.Buffer
	if err := cli.Run([]string{"migrate", "--config", cfgPath}, &out); err != nil {
		t.Fatalf("hiops migrate failed: %v", err)
	}
	if !strings.Contains(out.String(), "数据库迁移已完成") {
		t.Fatalf("unexpected migrate output: %q", out.String())
	}

	// 2. Fresh install step 2: hiops admin init creates admin with strong random password written to 0600 file.
	initPwFile := filepath.Join(dir, "initial-admin.pass")
	out.Reset()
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

func TestAdminKeyRotateAndVerifyAllStoresAndAuditRotationPostgres(t *testing.T) {
	dsn, db, _ := isolatedSchemaDSN(t)
	clearHiopsEnv(t)
	dir := t.TempDir()
	k1 := strings.Repeat("11", 32)
	k2 := strings.Repeat("22", 32)
	ak1 := "audit-key-generation-1"
	ak2 := "audit-key-generation-2"

	dsnFile := writeTestSecretFile(t, dir, "db.dsn", dsn)
	k1File := writeTestSecretFile(t, dir, "cred.k1", k1)
	k2File := writeTestSecretFile(t, dir, "cred.k2", k2)
	ak1File := writeTestSecretFile(t, dir, "audit.k1", ak1)
	ak2File := writeTestSecretFile(t, dir, "audit.k2", ak2)
	initPwFile := writeTestSecretFile(t, dir, "admin.pass", "Init-Rotate-Pass-2026!")

	cfgK1 := writeTestSecretFile(t, dir, "hiops-k1.yaml",
		"database:\n  url_file: "+dsnFile+"\n"+
			"security:\n  credential_key_file: "+k1File+"\n  initial_admin_password_file: "+initPwFile+"\n"+
			"audit:\n  hmac_key_file: "+ak1File+"\n")

	// Migrate & initialize platform using k1 + ak1.
	var out bytes.Buffer
	if err := cli.Run([]string{"migrate", "--config", cfgK1}, &out); err != nil {
		t.Fatalf("migrate failed: %v", err)
	}
	signerK1, err := audit.ParseAuditSigner(ak1, false, "")
	if err != nil {
		t.Fatal(err)
	}
	srv, err := app.New(t.Context(), db, app.Options{
		AdminPassword:  "Init-Rotate-Pass-2026!",
		EnvironmentDSN: dsn,
		AuditSigner:    signerK1,
	})
	if err != nil {
		t.Fatalf("app.New failed: %v", err)
	}
	defer srv.Close()
	envDB, err := srv.OpenEnvironmentDB(t.Context(), "main")
	if err != nil {
		t.Fatalf("OpenEnvironmentDB(main) failed: %v", err)
	}

	// Seed ALL 7+ encrypted credential stores using k1 (mixing legacy pre-envelope and hk1 k1 rows!):
	// 1. Object store (delivery_object_stores) — legacy headerless ciphertext
	storeAK := legacySealWithAAD(t, k1, "repo-1/accessKeyId", []byte("ak-store-secret"))
	storeSK := legacySealWithAAD(t, k1, "repo-1/secretAccesskey", []byte("sk-store-secret"))
	if _, err := envDB.Exec(`INSERT INTO delivery_object_stores(id,name,host,access_keyid,secret_accesskey,cache_path,created_by)
 VALUES('repo-1','minio-main','https://minio.invalid',$1,$2,'/tmp','initial-admin')`, storeAK, storeSK); err != nil {
		t.Fatalf("seed repo: %v", err)
	}

	// 2. Environment OCI registry — hk1 k1 ciphertext
	regOwner := strings.Join([]string{recordformat.V1().Envelope.Registry, "main", "https://reg.invalid", "hiops", "", "basic"}, "\x00")
	regSealed, err := keyring.SealCredential(k1, regOwner, `{"username":"u","password":"reg-password"}`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO env_registries(environment_id,registry_url,registry_namespace,token_realm,auth_mode,sealed_credentials,revision)
 VALUES('main','https://reg.invalid','hiops','','basic',$1,1)`, regSealed); err != nil {
		t.Fatalf("seed registry: %v", err)
	}

	// 3. API call rules (env_api_call_rules) — legacy headerless base64 ciphertext
	apiRuleOwner := "hiops-api-call-rule-v1:main:rule-1"
	apiRuleSealed := base64.StdEncoding.EncodeToString(legacySealWithAAD(t, k1, apiRuleOwner, []byte(`{"token":"api-bearer-secret"}`)))
	if _, err := envDB.Exec(`INSERT INTO env_api_call_rules(id,app_id,name,https_prefix,auth_type,credentials_encrypted,created_by,updated_by)
 VALUES('rule-1','main','billing','https://api.invalid/v1','bearer',$1,'initial-admin','initial-admin')`, apiRuleSealed); err != nil {
		t.Fatalf("seed api call rule: %v", err)
	}

	// 4. SSO provider (iam_sso_providers) — legacy pre-P4-18 no-AAD ciphertext!
	ssoLegacy := legacySealNoAAD(t, k1, []byte("oidc-client-secret-v1"))
	if _, err := db.Exec(`INSERT INTO iam_sso_providers(id,kind,name,enabled,auto_provision,config_json,secret_ciphertext,group_mapping)
 VALUES('sso-oidc','oidc','Corp OIDC',true,false,'{}'::jsonb,$1,'{}'::jsonb)`, ssoLegacy); err != nil {
		t.Fatalf("seed sso: %v", err)
	}

	// 5. TOTP MFA (iam_mfa) — legacy pre-P4-18 no-AAD ciphertext!
	mfaLegacy := legacySealNoAAD(t, k1, []byte("JBSWY3DPEHPK3PXP"))
	if _, err := db.Exec(`INSERT INTO iam_mfa(user_id,secret_ciphertext,enabled,recovery_hashes,last_used_step)
 VALUES('initial-admin',$1,true,'[]'::jsonb,0)`, mfaLegacy); err != nil {
		t.Fatalf("seed mfa: %v", err)
	}

	// 6. Certificates, sensitive parameters (global & service), and sealed config revision
	certSealed := legacySealWithAAD(t, k1, "certificate/cert-1", []byte("-----BEGIN PRIVATE KEY-----\nSECRET\n-----END PRIVATE KEY-----"))
	if _, err := envDB.Exec(`INSERT INTO delivery_cert_parameters(id,cert_name,cert_value,created_by,last_updated_by)
 VALUES('cert-1','tls-key',$1,'initial-admin','initial-admin')`, certSealed); err != nil {
		t.Fatalf("seed cert: %v", err)
	}
	gParamSealed := recordformat.V1().Envelope.Parameter + base64.RawStdEncoding.EncodeToString(legacySealWithAAD(t, k1, "main/db.pass", []byte("global-db-pass")))
	sParamSealed := httpx.LegacySecretPrefix + base64.RawStdEncoding.EncodeToString(legacySealWithAAD(t, k1, "service/orders/api.key", []byte("svc-api-key")))
	if _, err := envDB.Exec(`INSERT INTO delivery_parameter_versions(id,key_name,key_value,encrypt_tag,parameter_type,appid,mapping,version_tag,version_time)
 VALUES('gp-1','db.pass',$1,'1','global','main','','last',1),
       ('sp-1','api.key',$2,'1','service','main','orders','last',1)`, gParamSealed, sParamSealed); err != nil {
		t.Fatalf("seed params: %v", err)
	}
	cfgRevSealed := legacySealWithAAD(t, k1, "config/cfg-1", []byte("secret-app-config=true"))
	if _, err := envDB.Exec(`INSERT INTO config_files(id,appid,group_name,file_name,current_version,created_by,updated_by)
 VALUES('cfg-1','main','default','app.properties',1,'initial-admin','initial-admin')`); err != nil {
		t.Fatalf("seed config file: %v", err)
	}
	if _, err := envDB.Exec(`INSERT INTO config_file_revisions(file_id,revision,version_id,contents,content_encoding,created_by)
 VALUES('cfg-1',1,'cfg-1:v1',$1,'sealed','initial-admin')`, cfgRevSealed); err != nil {
		t.Fatalf("seed config revision: %v", err)
	}
	// Verify normal UPDATE on config_revision is STILL blocked by the immutability trigger!
	if _, err := envDB.Exec(`UPDATE config_file_revisions SET contents=$1 WHERE file_id='cfg-1' AND revision=1`, []byte("tampered")); err == nil {
		t.Fatal("expected normal UPDATE on sealed config_revision to be blocked by immutability trigger")
	}

	// 7. Node script signing keys (current + previous)
	nodeCurKey, _ := keyring.SealCredential(k1, "node-script-signing-key:node-rot-1", strings.Repeat("9a", 32))
	nodePrevKey := legacySealWithAAD(t, k1, "node-script-signing-key-prev:node-rot-1", []byte(strings.Repeat("8b", 32)))
	if _, err := db.Exec(`INSERT INTO env_targets(project_id,slug,name,protected,revision) VALUES('main','staging','预发',false,1) ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO node_agents(id,project_id,name,address,environment,token_hash,script_signing_key_enc,script_signing_key_prev_enc,script_signing_key_version)
 VALUES('node-rot-1','main','rot-host','192.0.2.50','staging','hash-1',$1,$2,2)`, nodeCurKey, nodePrevKey); err != nil {
		t.Fatalf("seed node script keys: %v", err)
	}

	// 8. Approval webhook channel & queued delivery secrets
	whSealed := legacySealWithAAD(t, k1, "approval-webhook-channel:wh-1", []byte("webhook-hmac-secret-1"))
	if _, err := db.Exec(`INSERT INTO approval_notification_channels(id,project_id,kind,name,target,enabled,secret_enc,updated_by)
 VALUES('wh-1','main','webhook','ops-hook','https://hook.invalid/cb',true,$1,'initial-admin')`, whSealed); err != nil {
		t.Fatalf("seed webhook channel: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO approval_webhook_deliveries(id,project_id,channel_id,approval_type,approval_id,event,target_url,secret_enc,payload,status)
 VALUES('awhd-1','main','wh-1','change','chg-1','approved','https://hook.invalid/cb',$1,'{}'::jsonb,'pending')`, whSealed); err != nil {
		t.Fatalf("seed webhook delivery: %v", err)
	}

	// Archived approval data and current webhook credentials coexist after v176.
	notifyURL := legacySealWithAAD(t, k1, "notification-url:notify-1", []byte("https://notify.invalid/events"))
	notifySigning := legacySealWithAAD(t, k1, "notification-signing:notify-1", []byte("fixture-signing-value"))
	if _, err := db.Exec(`INSERT INTO notification_channels(id,name,name_key,kind,enabled,purposes,url_enc,signing_enc)
 VALUES('notify-1','notify','notify','webhook',false,'{task}',$1,$2)`, notifyURL, notifySigning); err != nil {
		t.Fatalf("seed notification channel: %v", err)
	}

	// 9. Salt master password
	saltSealed := legacySealWithAAD(t, k1, "master/main/701", []byte("salt-master-pass"))
	if _, err := envDB.Exec(`INSERT INTO node_salt_masters(id,endpoint,address,username,secret,properties,creator,updater) OVERRIDING SYSTEM VALUE
 VALUES(701,'https://salt.invalid','192.0.2.70','saltuser',$1,'{}'::jsonb,'initial-admin','initial-admin')`, saltSealed); err != nil {
		t.Fatalf("seed salt master: %v", err)
	}

	// 10. Seed signed platform & env audit records with ak1 (including one pre-key-id row with sign_key_id='').
	if err := audit.RecordPlatform(t.Context(), db, audit.Event{
		ActorID: "initial-admin", Action: "system.settings.update", ResourceType: "settings", ResourceID: "security", Outcome: "success",
	}); err != nil {
		t.Fatal(err)
	}
	if err := audit.RecordEnv(t.Context(), db, audit.Event{
		ProjectID: "main", ActorID: "initial-admin", Action: "deploy.stack.create", ResourceType: "deploy", ResourceID: "stk-1", Outcome: "success",
	}); err != nil {
		t.Fatal(err)
	}
	// Also simulate a pre-v127 signed row with blank sign_key_id (valid signature under ak1).
	legacyAt := time.Now().UTC().Truncate(time.Microsecond)
	legacyCanon := audit.CanonicalAuditPayload("platform", "", legacyAt, "user", "initial-admin", "auth.login", "auth", "initial-admin", "success", "", "", []byte(`{}`))
	if _, err := db.Exec(`INSERT INTO audit_platform_logs(occurred_at,actor_type,actor_id,actor_name,action,resource_type,resource_id,outcome,source_ip,request_id,detail,signature,sign_algorithm,sign_key_id,legacy_ref)
 VALUES($1,'user','initial-admin','initial-admin','auth.login','auth','initial-admin','success','','','{}'::jsonb,$2,'HmacSHA256','','')`,
		legacyAt, signerK1.Sign(legacyCanon)); err != nil {
		t.Fatalf("seed legacy-keyid audit row: %v", err)
	}

	// Simulate an interrupted partial rotation: manually rewrap ONLY ops_obsconfig_t to k2, leaving all other stores on k1.
	krDual, err := keyring.New("k2", map[string]string{"k1": k1, "k2": k2}, "k1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := envDB.Exec(`UPDATE delivery_object_stores SET access_keyid=$2 WHERE id=$1`, "repo-1", krDual.Seal("repo-1/accessKeyId", []byte("ak-store-secret"))); err != nil {
		t.Fatal(err)
	}

	// Switch hiops.yaml to dual keys (cred active=k2 prev=k1; audit active=ak2 prev=ak1) and run hiops admin key rotate --batch 2!
	cfgDual := writeTestSecretFile(t, dir, "hiops-dual.yaml",
		"database:\n  url_file: "+dsnFile+"\n"+
			"security:\n  credential_key_file: "+k2File+"\n  credential_key_id: k2\n  credential_key_previous_file: "+k1File+"\n  credential_key_previous_id: k1\n"+
			"audit:\n  hmac_key_file: "+ak2File+"\n  hmac_key_id: ak2\n  hmac_key_previous_file: "+ak1File+"\n  hmac_key_previous_id: k1\n")

	out.Reset()
	if err := cli.Run([]string{"admin", "key", "rotate", "--config", cfgDual, "--batch", "2"}, &out); err != nil {
		t.Fatalf("hiops admin key rotate failed: %v\noutput:\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "activeKeyId=k2") || strings.Contains(out.String(), "totalRotated=0") {
		t.Fatalf("unexpected rotate output:\n%s", out.String())
	}

	// Re-running key rotate immediately must be an idempotent no-op (totalRotated=0).
	out.Reset()
	if err := cli.Run([]string{"admin", "key", "rotate", "--config", cfgDual, "--batch", "2"}, &out); err != nil {
		t.Fatalf("second hiops admin key rotate failed: %v", err)
	}
	if !strings.Contains(out.String(), "totalRotated=0") {
		t.Fatalf("expected second rotation to report totalRotated=0, got:\n%s", out.String())
	}

	// Record one more env audit event under the rotated audit signer (ak2).
	if err := audit.RecordEnv(t.Context(), db, audit.Event{
		ProjectID: "main", ActorID: "initial-admin", Action: "deploy.stack.update", ResourceType: "deploy", ResourceID: "stk-1", Outcome: "success",
	}); err != nil {
		t.Fatal(err)
	}

	// Now DROP k1 completely from credential config (k2 ONLY!), keeping ak1+ak2 for audit verification!
	cfgK2Only := writeTestSecretFile(t, dir, "hiops-k2-only.yaml",
		"database:\n  url_file: "+dsnFile+"\n"+
			"security:\n  credential_key_file: "+k2File+"\n  credential_key_id: k2\n"+
			"audit:\n  hmac_key_file: "+ak2File+"\n  hmac_key_id: ak2\n  hmac_key_previous_file: "+ak1File+"\n  hmac_key_previous_id: k1\n")

	// Run hiops admin verify with k2-ONLY credential key + ak2/ak1 audit keyring!
	out.Reset()
	if err := cli.Run([]string{"admin", "verify", "--config", cfgK2Only}, &out); err != nil {
		t.Fatalf("hiops admin verify (k2-only) failed: %v\noutput:\n%s", err, out.String())
	}
	verifyText := out.String()
	if !strings.Contains(verifyText, "PASS 数据校验全部通过") || !strings.Contains(verifyText, "legacy=0 failed=0") || !strings.Contains(verifyText, "invalid=0") {
		t.Fatalf("unexpected verify output:\n%s", verifyText)
	}

	// Explicitly verify every single store decrypts back to its EXACT original plaintext using k2-only!
	k2OnlySpec, err := keyring.EncodeSpec("k2", map[string]string{"k2": k2}, "")
	if err != nil {
		t.Fatal(err)
	}
	currentKey, err := keyring.New("k2", map[string]string{"k2": k2}, "")
	if err != nil {
		t.Fatal(err)
	}
	credentials, err := rotate.VerifyAll(t.Context(), db, currentKey, "main")
	if err != nil {
		t.Fatal(err)
	}
	expectedStores := map[string]int64{
		"approval_notification_channels": 1,
		"approval_webhook_deliveries":    1,
		"notification_channels":          2,
	}
	for _, store := range credentials.Stores {
		if want, ok := expectedStores[store.Store]; ok && store.Scope == "platform" {
			if store.Checked != want || store.Active != want || store.Legacy != 0 {
				t.Fatalf("unexpected verification counts for %s: %+v", store.Store, store)
			}
			delete(expectedStores, store.Store)
		}
	}
	if len(expectedStores) != 0 {
		t.Fatalf("unverified webhook stores: %v", expectedStores)
	}
	if err := db.QueryRow(`SELECT url_enc,signing_enc FROM notification_channels WHERE id='notify-1' AND NOT enabled AND revision=1`).Scan(&notifyURL, &notifySigning); err != nil {
		t.Fatal(err)
	}
	var akB, skB, regB, ssoB, mfaB, certB, nCurB, nPrevB, whB, awhdB, saltB, revB []byte
	var apiRuleEnc, gpVal, spVal string
	if err := envDB.QueryRow(`SELECT access_keyid, secret_accesskey FROM delivery_object_stores WHERE id='repo-1'`).Scan(&akB, &skB); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT sealed_credentials FROM env_registries WHERE environment_id='main'`).Scan(&regB); err != nil {
		t.Fatal(err)
	}
	if err := envDB.QueryRow(`SELECT credentials_encrypted FROM env_api_call_rules WHERE id='rule-1'`).Scan(&apiRuleEnc); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT secret_ciphertext FROM iam_sso_providers WHERE kind='oidc'`).Scan(&ssoB); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT secret_ciphertext FROM iam_mfa WHERE user_id='initial-admin'`).Scan(&mfaB); err != nil {
		t.Fatal(err)
	}
	if err := envDB.QueryRow(`SELECT cert_value FROM delivery_cert_parameters WHERE id='cert-1'`).Scan(&certB); err != nil {
		t.Fatal(err)
	}
	if err := envDB.QueryRow(`SELECT key_value FROM delivery_parameter_versions WHERE id='gp-1'`).Scan(&gpVal); err != nil {
		t.Fatal(err)
	}
	if err := envDB.QueryRow(`SELECT key_value FROM delivery_parameter_versions WHERE id='sp-1'`).Scan(&spVal); err != nil {
		t.Fatal(err)
	}
	if err := envDB.QueryRow(`SELECT contents FROM config_file_revisions WHERE file_id='cfg-1' AND revision=1`).Scan(&revB); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT script_signing_key_enc, script_signing_key_prev_enc FROM node_agents WHERE id='node-rot-1'`).Scan(&nCurB, &nPrevB); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT secret_enc FROM approval_notification_channels WHERE id='wh-1'`).Scan(&whB); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT secret_enc FROM approval_webhook_deliveries WHERE id='awhd-1'`).Scan(&awhdB); err != nil {
		t.Fatal(err)
	}
	if err := envDB.QueryRow(`SELECT secret FROM node_salt_masters WHERE id=701`).Scan(&saltB); err != nil {
		t.Fatal(err)
	}

	assertOpen := func(label, owner string, raw []byte, want string) {
		t.Helper()
		got, err := keyring.OpenCredential(k2OnlySpec, owner, raw)
		if err != nil || got != want {
			t.Fatalf("%s failed to decrypt with k2-only: got=%q want=%q err=%v", label, got, want, err)
		}
	}
	assertOpen("repo.ak", "repo-1/accessKeyId", akB, "ak-store-secret")
	assertOpen("repo.sk", "repo-1/secretAccesskey", skB, "sk-store-secret")
	assertOpen("registry", regOwner, regB, `{"username":"u","password":"reg-password"}`)
	creds, err := apicall.OpenCredentials(k2OnlySpec, "main", "rule-1", apicall.AuthTypeBearer, apiRuleEnc)
	if err != nil || creds.Token != "api-bearer-secret" {
		t.Fatalf("api call rule decrypt failed: %+v %v", creds, err)
	}
	assertOpen("sso", "iam-sso-provider:oidc", ssoB, "oidc-client-secret-v1")
	assertOpen("mfa", "iam-mfa-totp:initial-admin", mfaB, "JBSWY3DPEHPK3PXP")
	assertOpen("cert", "certificate/cert-1", certB, "-----BEGIN PRIVATE KEY-----\nSECRET\n-----END PRIVATE KEY-----")
	gpRaw, _ := base64.RawStdEncoding.DecodeString(strings.TrimPrefix(gpVal, httpx.LegacySecretPrefix))
	spRaw, _ := base64.RawStdEncoding.DecodeString(strings.TrimPrefix(spVal, httpx.LegacySecretPrefix))
	assertOpen("global_param", "main/db.pass", gpRaw, "global-db-pass")
	assertOpen("service_param", "service/orders/api.key", spRaw, "svc-api-key")
	assertOpen("config_rev", "config/cfg-1", revB, "secret-app-config=true")
	assertOpen("node_key", "node-script-signing-key:node-rot-1", nCurB, strings.Repeat("9a", 32))
	assertOpen("node_prev_key", "node-script-signing-key-prev:node-rot-1", nPrevB, strings.Repeat("8b", 32))
	assertOpen("notification_url", "notification-url:notify-1", notifyURL, "https://notify.invalid/events")
	assertOpen("notification_signing", "notification-signing:notify-1", notifySigning, "fixture-signing-value")
	assertOpen("webhook_channel", "approval-webhook-channel:wh-1", whB, "webhook-hmac-secret-1")
	assertOpen("webhook_delivery", "approval-webhook-channel:wh-1", awhdB, "webhook-hmac-secret-1")
	assertOpen("salt_master", "master/main/701", saltB, "salt-master-pass")

	// Verify stopping on unopenable row: corrupt one row and confirm RotateAll stops and names it.
	if _, err := envDB.Exec(`UPDATE delivery_object_stores SET secret_accesskey=$1 WHERE id='repo-1'`, []byte("corrupted-bytes")); err != nil {
		t.Fatal(err)
	}
	krK3, err := keyring.New("k3", map[string]string{"k2": k2, "k3": strings.Repeat("33", 32)}, "k2")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rotate.RotateAll(t.Context(), db, krK3, "main", 2); err == nil || !strings.Contains(err.Error(), "delivery_object_stores") || !strings.Contains(err.Error(), "repo-1") {
		t.Fatalf("expected rotate to fail naming ops_obsconfig_t/repo-1, got %v", err)
	}
	// Verify admin verify also returns non-zero when a row cannot be opened.
	out.Reset()
	if err := cli.Run([]string{"admin", "verify", "--config", cfgK2Only}, &out); err == nil {
		t.Fatalf("expected hiops admin verify to fail on corrupted credential, output:\n%s", out.String())
	}
}

func TestMigrationV127AndV128FreshReplayAndUpgradePostgres(t *testing.T) {
	_, db, _ := isolatedSchemaDSN(t)
	all := app.SchemaMigrations()
	var upTo126 []store.Migration
	for _, m := range all {
		if m.Version <= 126 {
			upTo126 = append(upTo126, m)
		}
	}
	// 1. Apply migrations up to v126 and seed pre-upgrade audit + sealed config revision.
	tx1, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyMigrations(t.Context(), tx1, upTo126); err != nil {
		_ = tx1.Rollback()
		t.Fatalf("apply <=126: %v", err)
	}
	if err := tx1.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := audit.RefreshPartitionState(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	signer, _ := audit.ParseAuditSigner("upgrade-test-hmac", false, "")
	audit.SetActiveAuditSigner(signer)
	if err := audit.RecordPlatform(t.Context(), db, audit.Event{
		ActorID: "initial-admin", Action: "auth.login", ResourceType: "auth", ResourceID: "initial-admin", Outcome: "success",
	}); err != nil {
		t.Fatalf("seed v126 audit: %v", err)
	}
	k1 := strings.Repeat("55", 32)
	revSealed, _ := keyring.SealCredential(k1, "config/up-1", "v126-body")
	if _, err := db.Exec(`INSERT INTO ` + store.BootstrapTablePrefix + `config_file(id,appid,group_name,file_name,current_version,created_by,updated_by)
 VALUES('up-1','main','default','app.yml',1,'initial-admin','initial-admin')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO `+store.BootstrapTablePrefix+`config_revision(file_id,revision,version_id,contents,content_encoding,created_by)
 VALUES('up-1',1,'up-1:v1',$1,'sealed','initial-admin')`, revSealed); err != nil {
		t.Fatal(err)
	}

	// 2. Step-upgrade from v126 to latest (v127+v128).
	if err := app.MigrateSchema(t.Context(), db, "main"); err != nil {
		t.Fatalf("upgrade 126->latest: %v", err)
	}
	// Verify pre-upgrade audit row still verifies cleanly!
	rep, err := audit.VerifyAllAuditTables(t.Context(), db, signer)
	if err != nil || rep.Platform.Verified != 1 || rep.HasInvalid() {
		t.Fatalf("post-upgrade audit verify failed: %+v err=%v", rep, err)
	}
	// Verify idempotent replay on upgraded schema!
	if err := app.MigrateSchema(t.Context(), db, "main"); err != nil {
		t.Fatalf("idempotent replay failed: %v", err)
	}
}
