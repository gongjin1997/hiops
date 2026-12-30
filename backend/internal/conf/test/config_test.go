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
	gmKeyFile := writeSecret(t, "gm.key", "super-secret-gm-key\n")
	adminFile := writeSecret(t, "admin.pass", "InitAdminPass!23\n")
	dbURLFile := writeSecret(t, "db.url", "postgres://hiops:SecretDBPass99@127.0.0.1:5432/hiops?sslmode=disable\n")

	yamlPath := filepath.Join(dir, "hiops.yaml")
	yamlBody := `
server:
  listen: "127.0.0.1:18080"
  secure_cookie: true
database:
  url_file: "` + dbURLFile + `"
  max_open_conns: 32
  max_idle_conns: 8
security:
  initial_admin_password_file: "` + adminFile + `"
  credential_key_file: "` + credFile + `"
delivery:
  kit_root: "/srv/kits"
software:
  package_root: "/srv/software"
  stage_dir: "/srv/stage"
audit:
  gm_hmac_enabled: true
  gm_hmac_key_file: "` + gmKeyFile + `"
`
	if err := os.WriteFile(yamlPath, []byte(yamlBody), 0600); err != nil {
		t.Fatal(err)
	}

	cfg, sec, err := conf.Load(yamlPath, []string{
		"HIOPS_SERVER_LISTEN=127.0.0.1:19090",
		"HIOPS_DATABASE_MAX_OPEN_CONNS=40",
	})
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if cfg.Server.Listen != "127.0.0.1:19090" {
		t.Fatalf("env override failed: listen=%q", cfg.Server.Listen)
	}
	if cfg.Database.MaxOpenConns != 40 || cfg.Delivery.KitRoot != "/srv/kits" {
		t.Fatalf("unexpected startup config: maxOpen=%d kitRoot=%q", cfg.Database.MaxOpenConns, cfg.Delivery.KitRoot)
	}
	if sec.CredentialKey != strings.Repeat("a1", 32) ||
		sec.AuditGMHMACKey != "super-secret-gm-key" ||
		sec.InitialAdminPassword != "InitAdminPass!23" {
		t.Fatal("secret files were not loaded cleanly")
	}

	summary := cfg.Summary(sec)
	for _, secret := range []string{"SecretDBPass99", "super-secret-gm-key", "InitAdminPass!23", strings.Repeat("a1", 32)} {
		if strings.Contains(summary, secret) {
			t.Fatalf("config summary leaked secret %q:\n%s", secret, summary)
		}
	}
	if !strings.Contains(summary, "127.0.0.1:19090") || !strings.Contains(summary, "postgres://hiops:xxxxx@127.0.0.1:5432/hiops") {
		t.Fatalf("unexpected summary output:\n%s", summary)
	}
}

func TestSummaryWarnsWithoutAuditKey(t *testing.T) {
	dir := t.TempDir()
	yamlWarn := filepath.Join(dir, "warn.yaml")
	if err := os.WriteFile(yamlWarn, []byte("server:\n  listen: \"127.0.0.1:17880\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, sec, err := conf.Load(yamlWarn, nil)
	if err != nil {
		t.Fatalf("Load warn yaml failed: %v", err)
	}
	summary := cfg.Summary(sec)
	if !strings.Contains(summary, "audit.hmac_key_file") {
		t.Fatalf("expected warning for missing audit HMAC key, got:\n%s", summary)
	}
}

func TestLoadRejectsUnknownEnvAndDirectSecretsAndPasswordInDatabaseURL(t *testing.T) {
	if _, _, err := conf.Load("", []string{"HIOPS_NOT_A_REAL_OPTION=1"}); err == nil || !strings.Contains(err.Error(), "HIOPS_NOT_A_REAL_OPTION") {
		t.Fatalf("expected unknown HIOPS_ env error, got: %v", err)
	}
	if _, _, err := conf.Load("", []string{"HIOPS_SERVER_PORT=8080"}); err == nil || !strings.Contains(err.Error(), "HIOPS_SERVER_PORT") {
		t.Fatalf("expected typo HIOPS_SERVER_PORT error, got: %v", err)
	}
	for envKey, wantHint := range conf.SecretDirectHintsForTest() {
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
	_, sec, err := conf.Load("", nil)
	if err != nil {
		t.Fatalf("empty Load should succeed before required check: %v", err)
	}
	if err := conf.ValidateRequiredForRun(sec); err == nil || !strings.Contains(err.Error(), "HIOPS_DATABASE_URL_FILE") || !strings.Contains(err.Error(), "HIOPS_SECURITY_CREDENTIAL_KEY_FILE") {
		t.Fatalf("expected missing required fields error, got: %v", err)
	}
	dbFile := writeSecret(t, "db.url", "postgres://hiops:pass@127.0.0.1:5432/hiops?sslmode=disable")
	credFile := writeSecret(t, "cred.key", strings.Repeat("ab", 32))
	_, sec, err = conf.Load("", []string{
		"HIOPS_DATABASE_URL_FILE=" + dbFile,
		"HIOPS_SECURITY_CREDENTIAL_KEY_FILE=" + credFile,
	})
	if err != nil {
		t.Fatalf("valid Load failed: %v", err)
	}
	if err := conf.ValidateRequiredForRun(sec); err != nil {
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

	cases := []struct {
		name   string
		env    []string
		secret string
	}{
		{"bad listen", []string{"HIOPS_SERVER_LISTEN=not-a-host-port"}, ""},
		{"bad credential key", []string{"HIOPS_SECURITY_CREDENTIAL_KEY_FILE=" + badCred}, "short-secret-value"},
		{"gm hmac without key", []string{"HIOPS_AUDIT_GM_HMAC_ENABLED=true"}, ""},
		{"bad bool", []string{"HIOPS_SERVER_SECURE_COOKIE=maybe"}, ""},
		{"bad systemd scope", []string{"HIOPS_AGENT_SYSTEMD_SCOPE=global"}, ""},
		{"bad upgrade digest", []string{"HIOPS_UPGRADE_DIGEST=not-hex"}, ""},
		{"relative upgrade state dir", []string{"HIOPS_UPGRADE_STATE_DIR=relative/state"}, ""},
		{"missing secret file", []string{"HIOPS_AUDIT_HMAC_KEY_FILE=/nonexistent/hiops/secret"}, ""},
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
	if err := os.WriteFile(jsonCred, []byte(`{"active":"k2","keys":{"k1":"`+k1+`","k2":"`+k2+`"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(jsonAudit, []byte(`{"active":"ak2","keys":{"ak1":"audit-secret-k1","ak2":"audit-secret-k2"}}`), 0600); err != nil {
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

func TestConfigRecognizesOnlyRegisteredOverrides(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	err := os.WriteFile(path, []byte("agent:\n  supervisor_state: /srv/initial\n  report_inventory: true\nserver:\n  listen: 127.0.0.1:19100\n"), 0600)
	if err != nil {
		t.Fatal(err)
	}
	env := []string{
		"HIOPS_CONFIG_FILE=" + path,
		"HIOPS_SERVER_LISTEN=  ",
		"HIOPS_AGENT_REPORT_INVENTORY=0",
		"HIOPS_AGENT_SUPERVISOR_STATE=/srv/state",
		"HIOPS_AGENT_SUPERVISOR_RELEASES=/srv/releases",
		"HIOPS_AGENT_SUPERVISOR_TRUST=/srv/trust",
		"HIOPS_DATABASE_MAX_OPEN_CONNS=31",
		"HIOPS_DATABASE_MAX_OPEN_CONNS=32",
		"HIOPS_SOFTWARE_STAGE_DIR=/srv/stage",
		"OTHER=x", "HIOPS_TEST_UNIT_CONFIG=on",
	}
	cfg, _, err := conf.Load("", env)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Agent.SupervisorState != "/srv/state" || cfg.Agent.SupervisorReleases != "/srv/releases" || cfg.Agent.SupervisorTrust != "/srv/trust" ||
		cfg.Agent.ReportInventory || cfg.Server.Listen != "127.0.0.1:19100" || cfg.Database.MaxOpenConns != 32 || cfg.Software.StageDir != "/srv/stage" {
		t.Fatal("override failed or blank listen masked YAML")
	}
	const typo = "HIOPS_AGENT_SUPERVISOR_SATTE"
	if _, _, err = conf.Load("", append(env, typo+"=/srv/ignored")); err == nil || !strings.Contains(err.Error(), typo) {
		t.Fatalf("unregistered supervisor option ignored: %v", err)
	}
}
