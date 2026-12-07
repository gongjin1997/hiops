package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hiops/internal/conf"
)

func writeTempSecret(t *testing.T, name, value string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(value), 0600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestServiceConfigurationErrorReleasesStagingDirectory(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HIOPS_SOFTWARE_STAGE_DIR", dir)
	t.Setenv("TMPDIR", "")
	t.Setenv("HIOPS_DATABASE_URL", "")
	t.Setenv("DATABASE_URL", "")
	var out bytes.Buffer
	if err := run([]string{"api"}, &out); err == nil || !strings.Contains(err.Error(), "HIOPS_DATABASE_URL") {
		t.Fatal("expected the startup database configuration error", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "transfer-") {
			t.Fatal("startup left a staging workspace")
		}
	}
}

func TestAdminConfigCheckOutputsRedactedSummary(t *testing.T) {
	credFile := writeTempSecret(t, "cred.key", strings.Repeat("a1", 32))
	sm4File := writeTempSecret(t, "sm4.key", strings.Repeat("b2", 16))
	gmFile := writeTempSecret(t, "gm.key", "secret-gm-key-value")
	yamlPath := filepath.Join(t.TempDir(), "hiops.yaml")
	body := "server:\n  listen: \"127.0.0.1:18888\"\n  secure_cookie: true\ndatabase:\n  url: \"postgres://hiops:super-db-pass@127.0.0.1:5432/hiops?sslmode=disable\"\nsecurity:\n  credential_key_file: \"" + credFile + "\"\n  sm4_work_key_file: \"" + sm4File + "\"\n  encrypt_algorithm: \"sm4\"\naudit:\n  gm_hmac_enabled: true\n  gm_hmac_key_file: \"" + gmFile + "\"\n  operation_log_days: 30\n"
	if err := os.WriteFile(yamlPath, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := run([]string{"admin", "config", "check", "--config", yamlPath}, &out); err != nil {
		t.Fatalf("hiops admin config check failed: %v", err)
	}
	text := out.String()
	if !strings.Contains(text, "Hand Infra OPS 配置摘要") || !strings.Contains(text, "127.0.0.1:18888") || !strings.Contains(text, "audit.operation_log_days=30") {
		t.Fatalf("unexpected config summary:\n%s", text)
	}
	for _, secret := range []string{"super-db-pass", "secret-gm-key-value", strings.Repeat("a1", 32), strings.Repeat("b2", 16)} {
		if strings.Contains(text, secret) {
			t.Fatalf("summary leaked secret %q:\n%s", secret, text)
		}
	}
}

func TestStartupConfigEnvironmentWorkKeys(t *testing.T) {
	for _, tc := range []struct {
		name, workKey, envKeys string
		expected               string
		rejected               bool
	}{
		{"work key only", "fixture-main-key", "", "fixture-main-key", false},
		{"consistent", "fixture-main-key", `{"main":"fixture-main-key"}`, "fixture-main-key", false},
		{"same explicit key", "fixture-main-key", `{"two":"fixture-main-key"}`, "fixture-main-key", false},
		{"no implicit default", "", `{"other":"fixture-alt-key1"}`, "", false},
		{"conflicting sources", "fixture-main-key", `{"main":"fixture-alt-key1"}`, "", true},
		{"repeated environment", "", `{"main":"fixture-alt-key1","main":"fixture-alt-key1"}`, "", true},
		{"wrong length", "", `{"do-not-leak":"invalid-secret"}`, "", true},
		{"trailing text", "", `{"main":"fixture-alt-key1"} {}`, "", true},
		{"null", "", "null", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var env []string
			if tc.workKey != "" {
				env = append(env, "HIOPS_SECURITY_CONFIG_WORK_KEY_FILE="+writeTempSecret(t, "work.key", tc.workKey))
			}
			if tc.envKeys != "" {
				env = append(env, "HIOPS_SECURITY_CONFIG_ENV_WORK_KEYS_FILE="+writeTempSecret(t, "env.json", tc.envKeys))
			}
			cfg, sec, err := conf.Load("", env)
			if err == nil {
				var optsErr error
				var opts any
				o, e := configuredPlatform(cfg, sec)
				opts, optsErr = o.ConfigCenter.WorkKey, e
				err = optsErr
				if !tc.rejected && err == nil && opts != tc.expected {
					t.Fatalf("incorrect installed work key selection: got %q want %q", opts, tc.expected)
				}
			}
			if tc.rejected {
				if err == nil || strings.Contains(err.Error(), "fixture-alt-key1") ||
					strings.Contains(err.Error(), "invalid-secret") || strings.Contains(err.Error(), "do-not-leak") {
					t.Fatalf("missing startup failure or leaked secret: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}
