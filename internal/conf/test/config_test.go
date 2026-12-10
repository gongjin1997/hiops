package conf_test

import (
	"hiops/internal/conf"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeSecret(t *testing.T, name, value string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(value), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadYAMLAndEnvOverrides(t *testing.T) {
	dir := t.TempDir()
	credFile := writeSecret(t, "cred.key", strings.Repeat("a1", 32)+"\n")
	sm4File := writeSecret(t, "sm4.key", strings.Repeat("b2", 16)+"\n")
	gmKeyFile := writeSecret(t, "gm.key", "super-secret-gm-key\n")
	workKeyFile := writeSecret(t, "work.key", "0123456789abcdef\n")
	adminFile := writeSecret(t, "admin.pass", "InitAdminPass!23\n")
	dbURLFile := writeSecret(t, "db.url", "postgres://hiops:SecretDBPass99@127.0.0.1:5432/hiops?sslmode=disable\n")

	yamlPath := filepath.Join(dir, "hiops.yaml")
	yamlBody := `
server:
  listen: "127.0.0.1:18080"
  external_url: "https://ops.example.internal"
  secure_cookie: true
database:
  url_file: "` + dbURLFile + `"
  max_open_conns: 32
  max_idle_conns: 8
security:
  initial_admin_password_file: "` + adminFile + `"
  credential_key_file: "` + credFile + `"
  config_work_key_file: "` + workKeyFile + `"
  sm4_work_key_file: "` + sm4File + `"
  encrypt_algorithm: "sm4"
delivery:
  kit_root: "/srv/kits"
  parameter_archive_months: 6
software:
  package_root: "/srv/software"
  stage_dir: "/srv/stage"
  manual_upload: true
exec:
  salt_error_keywords: "fatal,panic"
audit:
  gm_hmac_enabled: true
  gm_hmac_key_file: "` + gmKeyFile + `"
  operation_log_days: 90
maintenance:
  timezone: "Asia/Shanghai"
`
	if err := os.WriteFile(yamlPath, []byte(yamlBody), 0600); err != nil {
		t.Fatal(err)
	}

	cfg, sec, err := conf.Load(yamlPath, []string{
		"HIOPS_SERVER_LISTEN=127.0.0.1:19090",
		"HIOPS_AUDIT_OPERATION_LOG_DAYS=180",
	})
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if cfg.Server.Listen != "127.0.0.1:19090" {
		t.Fatalf("env override failed: listen=%q", cfg.Server.Listen)
	}
	if cfg.Audit.OperationLogDays != 180 || cfg.Delivery.ParameterArchiveMonths != 6 {
		t.Fatalf("unexpected retention config: audit=%d archive=%d", cfg.Audit.OperationLogDays, cfg.Delivery.ParameterArchiveMonths)
	}
	if sec.CredentialKey != strings.Repeat("a1", 32) || sec.SM4WorkKey != strings.Repeat("b2", 16) ||
		sec.AuditGMHMACKey != "super-secret-gm-key" || sec.ConfigWorkKey != "0123456789abcdef" ||
		sec.InitialAdminPassword != "InitAdminPass!23" {
		t.Fatal("secret files were not loaded cleanly")
	}

	summary := cfg.Summary(sec)
	for _, secret := range []string{"SecretDBPass99", "super-secret-gm-key", "0123456789abcdef", "InitAdminPass!23", strings.Repeat("a1", 32), strings.Repeat("b2", 16)} {
		if strings.Contains(summary, secret) {
			t.Fatalf("config summary leaked secret %q:\n%s", secret, summary)
		}
	}
	if !strings.Contains(summary, "127.0.0.1:19090") || !strings.Contains(summary, "postgres://hiops:xxxxx@127.0.0.1:5432/hiops") {
		t.Fatalf("unexpected summary output:\n%s", summary)
	}
}

func TestMovedOutboundSettingsAndWarnings(t *testing.T) {
	dir := t.TempDir()
	// 1. hiops.yaml with moved security.outbound_strict must fail with UI guidance.
	yamlStrict := filepath.Join(dir, "strict.yaml")
	if err := os.WriteFile(yamlStrict, []byte("security:\n  outbound_strict: true\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := conf.Load(yamlStrict, nil); err == nil || !strings.Contains(err.Error(), "系统管理 › 集成配置 › 安全") {
		t.Fatalf("expected moved-key hint for security.outbound_strict, got %v", err)
	}
	// 2. hiops.yaml with moved security.outbound_allowlist must fail with UI guidance.
	yamlAllow := filepath.Join(dir, "allow.yaml")
	if err := os.WriteFile(yamlAllow, []byte("security:\n  outbound_allowlist: \"10.0.0.0/8\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := conf.Load(yamlAllow, nil); err == nil || !strings.Contains(err.Error(), "系统管理 › 集成配置 › 安全") {
		t.Fatalf("expected moved-key hint for security.outbound_allowlist, got %v", err)
	}
	// 3. Env vars for moved outbound keys & removed session_ttl must fail with UI guidance.
	for _, kv := range []string{
		"HIOPS_SECURITY_OUTBOUND_STRICT=true",
		"HIOPS_SECURITY_OUTBOUND_ALLOWLIST=10.0.0.0/8",
		"HIOPS_SECURITY_SESSION_TTL=12h",
	} {
		if _, _, err := conf.Load("", []string{kv}); err == nil || !strings.Contains(err.Error(), "系统管理 › 集成配置 › 安全") {
			t.Fatalf("expected moved-key hint for %s, got %v", kv, err)
		}
	}
	// 4. Missing audit HMAC key & configured transition.stack_ops_commands emit clear warnings.
	yamlWarn := filepath.Join(dir, "warn.yaml")
	if err := os.WriteFile(yamlWarn, []byte("transition:\n  stack_ops_commands: '[{\"name\":\"restart\"}]'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, sec, err := conf.Load(yamlWarn, nil)
	if err != nil {
		t.Fatalf("Load warn yaml failed: %v", err)
	}
	summary := cfg.Summary(sec)
	if !strings.Contains(summary, "audit.hmac_key_file") || !strings.Contains(summary, "堆栈运维") {
		t.Fatalf("expected warnings for missing audit HMAC key and transition.stack_ops_commands, got:\n%s", summary)
	}
}

func TestTransitionConfigParsingValidationAndSummary(t *testing.T) {
	dir := t.TempDir()
	akFile := writeSecret(t, "s3-ak", "ak-secret-default-123\n")
	skFile := writeSecret(t, "s3-sk", "sk-secret-default-456\n")
	swAKFile := writeSecret(t, "sw-ak", "ak-secret-soft-789\n")
	swSKFile := writeSecret(t, "sw-sk", "sk-secret-soft-012\n")
	regAuthFile := writeSecret(t, "reg-auth.json", `{"127.0.0.1:5000":{"username":"reguser","password":"reg-password-secret"}}`)
	caFile := writeSecret(t, "reg-ca.pem", "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n")

	yamlPath := filepath.Join(dir, "hiops.yaml")
	yamlBody := `
transition:
  object_store_enabled: true
  object_store_endpoint: "http://127.0.0.1:9000"
  object_store_bucket: "delivery-bucket"
  object_store_access_key_file: "` + akFile + `"
  object_store_secret_key_file: "` + skFile + `"
  object_store_region: "cn-east-1"
  object_store_signature: "v4"
  software_object_store_enabled: true
  software_object_store_endpoint: "http://127.0.0.1:9001"
  software_object_store_bucket: "software-bucket"
  software_object_store_access_key_file: "` + swAKFile + `"
  software_object_store_secret_key_file: "` + swSKFile + `"
  software_object_store_region: "cn-east-1"
  software_object_store_signature: "v2"
  software_sources: "local,s3"
  kitting_registry_url: "http://127.0.0.1:5000"
  kitting_registry_namespace: "platform"
  kitting_registries_file: "` + regAuthFile + `"
  kitting_registry_ca_cert_file: "` + caFile + `"
  kitting_registry_allow_insecure_http: true
  delivery_source_bucket: "kit-src"
  delivery_template_target_dir: "/srv/templates"
  delivery_template_target_bucket: "kit-tpl"
  delivery_parameter_source_id: "src-1"
  import_path_keyword: "deploy_manifest"
  import_day_count: 14
  upstreams: '{"svc":"http://127.0.0.1:18081"}'
  stack_status_registrations: '[]'
  stack_ops_commands: '[]'
  installed_environment: "prod-a"
  installed_app_id: "app-a"
`
	if err := os.WriteFile(yamlPath, []byte(yamlBody), 0600); err != nil {
		t.Fatal(err)
	}

	cfg, sec, err := conf.Load(yamlPath, []string{
		"HIOPS_TRANSITION_IMPORT_DAY_COUNT=30",
		"HIOPS_TRANSITION_INSTALLED_ENVIRONMENT=prod-b",
	})
	if err != nil {
		t.Fatalf("Load transition YAML failed: %v", err)
	}
	if !cfg.Transition.ObjectStoreActive() || !cfg.Transition.SoftwareObjectStoreActive() {
		t.Fatal("expected transition object stores to be active")
	}
	if cfg.Transition.ImportDayCount != 30 || cfg.Transition.InstalledEnvironment != "prod-b" || cfg.Transition.InstalledAppID != "app-a" {
		t.Fatalf("unexpected transition override values: %+v", cfg.Transition)
	}
	if sec.ObjectStoreAccessKey != "ak-secret-default-123" || sec.ObjectStoreSecretKey != "sk-secret-default-456" ||
		sec.SoftwareObjectStoreAccessKey != "ak-secret-soft-789" || sec.SoftwareObjectStoreSecretKey != "sk-secret-soft-012" ||
		!strings.Contains(sec.KittingRegistries, "reg-password-secret") {
		t.Fatal("transition secret files were not loaded cleanly")
	}

	summary := cfg.Summary(sec)
	for _, want := range []string{
		"transition.object_store=已配置",
		"transition.software_object_store=已配置",
		"transition.software_sources=已配置",
		"transition.kitting_registry=已配置",
		"transition.kitting_registries=已配置(文件)",
		"transition.kitting_registry_ca_cert=已配置(文件)",
		"transition.delivery_source_bucket=已配置",
		"transition.delivery_template_target_dir=已配置",
		"transition.delivery_template_target_bucket=已配置",
		"transition.delivery_parameter_source_id=已配置",
		"transition.import_path_keyword=已配置",
		"transition.import_day_count=已配置",
		"transition.upstreams=已配置",
		"transition.stack_status_registrations=已配置",
		"transition.stack_ops_commands=已配置",
		"transition.installed_environment=已配置",
		"transition.installed_app_id=已配置",
	} {
		if !strings.Contains(summary, want) {
			t.Fatalf("summary missing %q:\n%s", want, summary)
		}
	}
	for _, secret := range []string{
		"ak-secret-default-123", "sk-secret-default-456",
		"ak-secret-soft-789", "sk-secret-soft-012",
		"reg-password-secret",
	} {
		if strings.Contains(summary, secret) {
			t.Fatalf("summary leaked transition secret %q:\n%s", secret, summary)
		}
	}
}

func TestLoadRejectsUnknownEnvAndDirectSecretsAndPasswordInDatabaseURL(t *testing.T) {
	if _, _, err := conf.Load("", []string{"HIOPS_NOT_A_REAL_OPTION=1"}); err == nil || !strings.Contains(err.Error(), "HIOPS_NOT_A_REAL_OPTION") {
		t.Fatalf("expected unknown HIOPS_ env error, got: %v", err)
	}
	if _, _, err := conf.Load("", []string{"HIOPS_SERVER_PORT=8080"}); err == nil || !strings.Contains(err.Error(), "HIOPS_SERVER_PORT") {
		t.Fatalf("expected typo HIOPS_SERVER_PORT error, got: %v", err)
	}
	for envKey, wantHint := range conf.SecretDirectHints() {
		_, _, err := conf.Load("", []string{envKey + "=plaintext-secret-value"})
		if err == nil || !strings.Contains(err.Error(), wantHint) || strings.Contains(err.Error(), "plaintext-secret-value") {
			t.Fatalf("direct secret %s should be rejected with hint %s and no leak, got: %v", envKey, wantHint, err)
		}
	}

	// Database URL containing password must use database.url_file / HIOPS_DATABASE_URL_FILE.
	for _, tc := range []struct {
		name string
		dsn  string
		pass string
	}{
		{"url with password", "postgres://hiops:InlineDBSecret99@127.0.0.1:5432/hiops?sslmode=disable", "InlineDBSecret99"},
		{"kv dsn with password", "host=127.0.0.1 user=hiops password=InlineKVSecret88 dbname=hiops", "InlineKVSecret88"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := conf.Load("", []string{"HIOPS_DATABASE_URL=" + tc.dsn})
			if err == nil || !strings.Contains(err.Error(), "HIOPS_DATABASE_URL_FILE") || strings.Contains(err.Error(), tc.pass) {
				t.Fatalf("expected password DSN rejection without secret leak, got: %v", err)
			}
		})
	}
	// Passwordless database.url (e.g. local trust/peer auth) remains valid.
	if _, sec, err := conf.Load("", []string{"HIOPS_DATABASE_URL=postgres://hiops@127.0.0.1:5432/hiops?sslmode=disable"}); err != nil || sec.DatabaseURL == "" {
		t.Fatalf("passwordless database.url should succeed, got: %v", err)
	}
}

func TestValidateRequiredForRun(t *testing.T) {
	cfg, sec, err := conf.Load("", nil)
	if err != nil {
		t.Fatalf("empty Load should succeed before required check: %v", err)
	}
	if err := conf.ValidateRequiredForRun(cfg, sec); err == nil || !strings.Contains(err.Error(), "HIOPS_DATABASE_URL_FILE") || !strings.Contains(err.Error(), "HIOPS_SECURITY_CREDENTIAL_KEY_FILE") {
		t.Fatalf("expected missing required fields error, got: %v", err)
	}
	dbFile := writeSecret(t, "db.url", "postgres://hiops:pass@127.0.0.1:5432/hiops?sslmode=disable")
	credFile := writeSecret(t, "cred.key", strings.Repeat("ab", 32))
	cfg, sec, err = conf.Load("", []string{
		"HIOPS_DATABASE_URL_FILE=" + dbFile,
		"HIOPS_SECURITY_CREDENTIAL_KEY_FILE=" + credFile,
	})
	if err != nil {
		t.Fatalf("valid Load failed: %v", err)
	}
	if err := conf.ValidateRequiredForRun(cfg, sec); err != nil {
		t.Fatalf("ValidateRequiredForRun unexpectedly failed: %v", err)
	}
}

func TestLoadRejectsUnknownYAMLKeyAndBadValues(t *testing.T) {
	badYAML := filepath.Join(t.TempDir(), "bad.yaml")
	if err := os.WriteFile(badYAML, []byte("server:\n  unknown_key: 1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := conf.Load(badYAML, nil); err == nil {
		t.Fatal("expected unknown YAML key to fail")
	}

	if _, _, err := conf.Load(filepath.Join(t.TempDir(), "missing.yaml"), nil); err == nil {
		t.Fatal("expected missing explicit config file to fail")
	}

	badCred := writeSecret(t, "bad-cred", "short-secret-value")
	badWork := writeSecret(t, "bad-work", "short-work")
	badSM4 := writeSecret(t, "bad-sm4", "bad-sm4-key")
	badEnvKeys := writeSecret(t, "bad-env-keys", `{"env1":"too-short"}`)
	badRegJSON := writeSecret(t, "bad-reg.json", `not-json-secret`)

	cases := []struct {
		name   string
		env    []string
		secret string
	}{
		{"bad listen", []string{"HIOPS_SERVER_LISTEN=not-a-host-port"}, ""},
		{"bad external url", []string{"HIOPS_SERVER_EXTERNAL_URL=ftp://example.test"}, ""},
		{"bad credential key", []string{"HIOPS_SECURITY_CREDENTIAL_KEY_FILE=" + badCred}, "short-secret-value"},
		{"bad config work key", []string{"HIOPS_SECURITY_CONFIG_WORK_KEY_FILE=" + badWork}, "short-work"},
		{"bad env work keys", []string{"HIOPS_SECURITY_CONFIG_ENV_WORK_KEYS_FILE=" + badEnvKeys}, "too-short"},
		{"bad sm4 key", []string{"HIOPS_SECURITY_SM4_WORK_KEY_FILE=" + badSM4}, "bad-sm4-key"},
		{"sm4 without key", []string{"HIOPS_SECURITY_ENCRYPT_ALGORITHM=sm4"}, ""},
		{"unknown encrypt alg", []string{"HIOPS_SECURITY_ENCRYPT_ALGORITHM=des"}, ""},
		{"gm hmac without key", []string{"HIOPS_AUDIT_GM_HMAC_ENABLED=true"}, ""},
		{"bad bool", []string{"HIOPS_SERVER_SECURE_COOKIE=maybe"}, ""},
		{"negative log days", []string{"HIOPS_AUDIT_OPERATION_LOG_DAYS=-5"}, ""},
		{"negative archive months", []string{"HIOPS_DELIVERY_PARAMETER_ARCHIVE_MONTHS=-1"}, ""},
		{"bad timezone", []string{"HIOPS_MAINTENANCE_TIMEZONE=Mars/Olympus"}, ""},
		{"bad systemd scope", []string{"HIOPS_AGENT_SYSTEMD_SCOPE=global"}, ""},
		{"bad upgrade digest", []string{"HIOPS_UPGRADE_DIGEST=not-hex"}, ""},
		{"relative upgrade state dir", []string{"HIOPS_UPGRADE_STATE_DIR=relative/state"}, ""},
		{"missing secret file", []string{"HIOPS_AUDIT_HMAC_KEY_FILE=/nonexistent/hiops/secret"}, ""},
		{"transition bad object store sig", []string{"HIOPS_TRANSITION_OBJECT_STORE_SIGNATURE=v9"}, ""},
		{"transition bad software object store sig", []string{"HIOPS_TRANSITION_SOFTWARE_OBJECT_STORE_SIGNATURE=sigv1"}, ""},
		{"transition object store enabled without endpoint", []string{"HIOPS_TRANSITION_OBJECT_STORE_ENABLED=true"}, ""},
		{"transition software object store enabled without endpoint", []string{"HIOPS_TRANSITION_SOFTWARE_OBJECT_STORE_ENABLED=true"}, ""},
		{"transition negative import day count", []string{"HIOPS_TRANSITION_IMPORT_DAY_COUNT=-1"}, ""},
		{"transition malformed upstreams json", []string{"HIOPS_TRANSITION_UPSTREAMS=[1,2]"}, ""},
		{"transition malformed registries file", []string{"HIOPS_TRANSITION_KITTING_REGISTRIES_FILE=" + badRegJSON}, "not-json-secret"},
		{"transition malformed stack status json", []string{"HIOPS_TRANSITION_STACK_STATUS_REGISTRATIONS={}"}, ""},
		{"transition malformed stack ops json", []string{"HIOPS_TRANSITION_STACK_OPS_COMMANDS={}"}, ""},
		{"transition invalid installed env", []string{"HIOPS_TRANSITION_INSTALLED_ENVIRONMENT=  padded  "}, ""},
		{"transition invalid installed app", []string{"HIOPS_TRANSITION_INSTALLED_APP_ID=bad\napp"}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := conf.Load("", tc.env)
			if err == nil {
				t.Fatalf("expected validation error for %s", tc.name)
			}
			if tc.secret != "" && strings.Contains(err.Error(), tc.secret) {
				t.Fatalf("validation error leaked secret %q: %v", tc.secret, err)
			}
		})
	}
}

func TestKeyringRotationConfigFilesAndSummary(t *testing.T) {
	dir := t.TempDir()
	k1 := strings.Repeat("a1", 32)
	k2 := strings.Repeat("b2", 32)
	k1File := filepath.Join(dir, "cred.k1")
	k2File := filepath.Join(dir, "cred.k2")
	ak1File := filepath.Join(dir, "audit.k1")
	ak2File := filepath.Join(dir, "audit.k2")
	for p, v := range map[string]string{
		k1File:  k1,
		k2File:  k2,
		ak1File: "audit-secret-k1",
		ak2File: "audit-secret-k2",
	} {
		if err := os.WriteFile(p, []byte(v+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}

	cfg, sec, err := conf.Load("", []string{
		"HIOPS_SECURITY_CREDENTIAL_KEY_FILE=" + k2File,
		"HIOPS_SECURITY_CREDENTIAL_KEY_ID=k2",
		"HIOPS_SECURITY_CREDENTIAL_KEY_PREVIOUS_FILE=" + k1File,
		"HIOPS_SECURITY_CREDENTIAL_KEY_PREVIOUS_ID=k1",
		"HIOPS_AUDIT_HMAC_KEY_FILE=" + ak2File,
		"HIOPS_AUDIT_HMAC_KEY_ID=ak2",
		"HIOPS_AUDIT_HMAC_KEY_PREVIOUS_FILE=" + ak1File,
		"HIOPS_AUDIT_HMAC_KEY_PREVIOUS_ID=ak1",
	})
	if err != nil {
		t.Fatalf("Load dual-key config: %v", err)
	}
	summary := cfg.Summary(sec)
	if !strings.Contains(summary, "active=k2,keys=2") || !strings.Contains(summary, "active=ak2,keys=2") {
		t.Fatalf("Summary missing keyring counts:\n%s", summary)
	}
	if strings.Contains(summary, k1) || strings.Contains(summary, k2) || strings.Contains(summary, "audit-secret") {
		t.Fatalf("Summary leaked key material:\n%s", summary)
	}

	// Direct previous-key env vars must be rejected.
	for _, envVar := range []string{
		"HIOPS_SECURITY_CREDENTIAL_KEY_PREVIOUS=" + k1,
		"HIOPS_AUDIT_HMAC_KEY_PREVIOUS=secret",
		"HIOPS_AUDIT_GM_HMAC_KEY_PREVIOUS=secret",
	} {
		if _, _, err := conf.Load("", []string{envVar}); err == nil {
			t.Fatalf("expected error for direct secret env %s", envVar)
		}
	}

	// Direct JSON keyring file in security.credential_key_file and audit.hmac_key_file.
	jsonCred := filepath.Join(dir, "cred-ring.json")
	jsonAudit := filepath.Join(dir, "audit-ring.json")
	if err := os.WriteFile(jsonCred, []byte(`{"active":"k2","legacy":"k1","keys":{"k1":"`+k1+`","k2":"`+k2+`"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(jsonAudit, []byte(`{"active":"ak2","legacy":"ak1","keys":{"ak1":"audit-secret-k1","ak2":"audit-secret-k2"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	cfg2, sec2, err := conf.Load("", []string{
		"HIOPS_SECURITY_CREDENTIAL_KEY_FILE=" + jsonCred,
		"HIOPS_AUDIT_HMAC_KEY_FILE=" + jsonAudit,
	})
	if err != nil {
		t.Fatalf("Load JSON keyring files: %v", err)
	}
	if !strings.Contains(cfg2.Summary(sec2), "active=k2,keys=2") {
		t.Fatalf("unexpected JSON keyring summary:\n%s", cfg2.Summary(sec2))
	}
}
