package cli_test

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"hiops/internal/conf"
	"hiops/internal/software"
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
	oldMask := syscall.Umask(0077)
	t.Cleanup(func() { syscall.Umask(oldMask) })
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

func TestStageDirFromYAMLOnlyUsedByDownloadStage(t *testing.T) {
	stageDir := filepath.Join(t.TempDir(), "yaml-stage")
	if err := os.Mkdir(stageDir, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HIOPS_SOFTWARE_STAGE_DIR", "")
	t.Cleanup(func() { software.SetStagingDirectory("") })

	dbFile := writeTempSecret(t, "db.url", "postgres://hiops:pass@127.0.0.1:5432/hiops?sslmode=disable")
	credFile := writeTempSecret(t, "cred.key", strings.Repeat("a1", 32))
	yamlPath := filepath.Join(t.TempDir(), "hiops.yaml")
	body := "database:\n  url_file: \"" + dbFile + "\"\nsecurity:\n  credential_key_file: \"" + credFile + "\"\nsoftware:\n  stage_dir: \"" + stageDir + "\"\n"
	if err := os.WriteFile(yamlPath, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, sec, err := conf.Load(yamlPath, nil)
	if err != nil {
		t.Fatalf("conf.Load failed: %v", err)
	}
	if _, err := configuredPlatform(cfg, sec); err != nil {
		t.Fatalf("configuredPlatform failed: %v", err)
	}
	workspace, release, err := software.NewDownloadStage()
	if err != nil {
		t.Fatalf("NewDownloadStage failed: %v", err)
	}
	defer release()
	if filepath.Dir(workspace) != stageDir {
		t.Fatalf("expected staging workspace under YAML stage_dir %q, got %q", stageDir, workspace)
	}
}

func TestAdminConfigCheckOutputsRedactedSummary(t *testing.T) {
	dbFile := writeTempSecret(t, "db.url", "postgres://hiops:super-db-pass@127.0.0.1:5432/hiops?sslmode=disable")
	credFile := writeTempSecret(t, "cred.key", strings.Repeat("a1", 32))
	sm4File := writeTempSecret(t, "sm4.key", strings.Repeat("b2", 16))
	gmFile := writeTempSecret(t, "gm.key", "secret-gm-key-value")
	s3AKFile := writeTempSecret(t, "s3.ak", "s3-ak-secret-val")
	s3SKFile := writeTempSecret(t, "s3.sk", "s3-sk-secret-val")
	yamlPath := filepath.Join(t.TempDir(), "hiops.yaml")
	body := "server:\n  listen: \"127.0.0.1:18888\"\n  secure_cookie: true\ndatabase:\n  url_file: \"" + dbFile + "\"\nsecurity:\n  credential_key_file: \"" + credFile + "\"\n  sm4_work_key_file: \"" + sm4File + "\"\n  encrypt_algorithm: \"sm4\"\naudit:\n  gm_hmac_enabled: true\n  gm_hmac_key_file: \"" + gmFile + "\"\n  operation_log_days: 30\ntransition:\n  object_store_endpoint: \"http://127.0.0.1:9000\"\n  object_store_bucket: \"demo-bucket\"\n  object_store_access_key_file: \"" + s3AKFile + "\"\n  object_store_secret_key_file: \"" + s3SKFile + "\"\n  upstreams: '{\"svc\":\"http://127.0.0.1:19999\"}'\n"
	if err := os.WriteFile(yamlPath, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := run([]string{"admin", "config", "check", "--config", yamlPath}, &out); err != nil {
		t.Fatalf("hiops admin config check failed: %v", err)
	}
	text := out.String()
	for _, want := range []string{
		"Hand Infra OPS 配置摘要",
		"127.0.0.1:18888",
		"audit.operation_log_days=30",
		"transition.object_store=已配置",
		"transition.upstreams=已配置",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("summary missing %q:\n%s", want, text)
		}
	}
	for _, secret := range []string{"super-db-pass", "secret-gm-key-value", "s3-ak-secret-val", "s3-sk-secret-val", strings.Repeat("a1", 32), strings.Repeat("b2", 16)} {
		if strings.Contains(text, secret) {
			t.Fatalf("summary leaked secret %q:\n%s", secret, text)
		}
	}
}

func TestAdminConfigCheckFailsWhenRequiredFieldsMissing(t *testing.T) {
	t.Setenv("HIOPS_DATABASE_URL", "")
	t.Setenv("HIOPS_DATABASE_URL_FILE", "")
	t.Setenv("HIOPS_SECURITY_CREDENTIAL_KEY_FILE", "")
	emptyYAML := filepath.Join(t.TempDir(), "empty.yaml")
	if err := os.WriteFile(emptyYAML, []byte("server:\n  listen: \"127.0.0.1:18888\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := run([]string{"admin", "config", "check", "--config", emptyYAML}, &out); err == nil {
		t.Fatal("expected admin config check to fail when database and credential_key are missing")
	}

	// Missing credential key alone must also fail.
	dbFile := writeTempSecret(t, "db.url", "postgres://hiops:pass@127.0.0.1:5432/hiops?sslmode=disable")
	onlyDBYAML := filepath.Join(t.TempDir(), "only-db.yaml")
	if err := os.WriteFile(onlyDBYAML, []byte("database:\n  url_file: \""+dbFile+"\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"admin", "config", "check", "--config", onlyDBYAML}, &out); err == nil || !strings.Contains(err.Error(), "HIOPS_SECURITY_CREDENTIAL_KEY_FILE") {
		t.Fatalf("expected missing credential key error, got: %v", err)
	}
	// Issue 11: serve, api, and worker startup MUST also refuse to start without credential_key_file.
	for _, mode := range []string{"serve", "api", "worker"} {
		out.Reset()
		if err := run([]string{mode, "--config", onlyDBYAML}, &out); err == nil || !strings.Contains(err.Error(), "HIOPS_SECURITY_CREDENTIAL_KEY_FILE") {
			t.Fatalf("expected %s startup without credential key to fail with config hint, got: %v", mode, err)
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
