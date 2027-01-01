package cli_test

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"hiops/cmd/hiops/cli"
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
	clearHiopsEnv(t)
	oldMask := syscall.Umask(0077)
	t.Cleanup(func() { syscall.Umask(oldMask) })
	dir := t.TempDir()
	t.Setenv("HIOPS_SOFTWARE_STAGE_DIR", dir)
	t.Setenv("TMPDIR", "")
	t.Setenv("HIOPS_DATABASE_URL", "")
	t.Setenv("DATABASE_URL", "")
	var out bytes.Buffer
	if err := cli.Run([]string{"api"}, &out); err == nil || !strings.Contains(err.Error(), "HIOPS_DATABASE_URL") {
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
	clearHiopsEnv(t)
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
	if _, err := cli.ConfiguredPlatform(cfg, sec); err != nil {
		t.Fatalf("cli.ConfiguredPlatform failed: %v", err)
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
	clearHiopsEnv(t)
	dbFile := writeTempSecret(t, "db.url", "postgres://hiops:super-db-pass@127.0.0.1:5432/hiops?sslmode=disable")
	credFile := writeTempSecret(t, "cred.key", strings.Repeat("a1", 32))
	gmFile := writeTempSecret(t, "gm.key", "secret-gm-key-value")
	yamlPath := filepath.Join(t.TempDir(), "hiops.yaml")
	body := "server:\n  listen: \"127.0.0.1:18888\"\n  secure_cookie: true\ndatabase:\n  url_file: \"" + dbFile + "\"\nsecurity:\n  credential_key_file: \"" + credFile + "\"\naudit:\n  gm_hmac_enabled: true\n  gm_hmac_key_file: \"" + gmFile + "\"\n"
	if err := os.WriteFile(yamlPath, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := cli.Run([]string{"admin", "config", "check", "--config", yamlPath}, &out); err != nil {
		t.Fatalf("hiops admin config check failed: %v", err)
	}
	text := out.String()
	for _, want := range []string{
		"Hand Infra OPS 启动配置摘要",
		"127.0.0.1:18888",
		"audit.gm_hmac_enabled=true",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("summary missing %q:\n%s", want, text)
		}
	}
	for _, secret := range []string{"super-db-pass", "secret-gm-key-value", strings.Repeat("a1", 32)} {
		if strings.Contains(text, secret) {
			t.Fatalf("summary leaked secret %q:\n%s", secret, text)
		}
	}
}

func TestAdminConfigCheckFailsWhenRequiredFieldsMissing(t *testing.T) {
	clearHiopsEnv(t)
	t.Setenv("HIOPS_DATABASE_URL", "")
	t.Setenv("HIOPS_DATABASE_URL_FILE", "")
	t.Setenv("HIOPS_SECURITY_CREDENTIAL_KEY_FILE", "")
	emptyYAML := filepath.Join(t.TempDir(), "empty.yaml")
	if err := os.WriteFile(emptyYAML, []byte("server:\n  listen: \"127.0.0.1:18888\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := cli.Run([]string{"admin", "config", "check", "--config", emptyYAML}, &out); err == nil {
		t.Fatal("expected admin config check to fail when database and credential_key are missing")
	}

	// Missing credential key alone must also fail.
	dbFile := writeTempSecret(t, "db.url", "postgres://hiops:pass@127.0.0.1:5432/hiops?sslmode=disable")
	onlyDBYAML := filepath.Join(t.TempDir(), "only-db.yaml")
	if err := os.WriteFile(onlyDBYAML, []byte("database:\n  url_file: \""+dbFile+"\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := cli.Run([]string{"admin", "config", "check", "--config", onlyDBYAML}, &out); err == nil || !strings.Contains(err.Error(), "HIOPS_SECURITY_CREDENTIAL_KEY_FILE") {
		t.Fatalf("expected missing credential key error, got: %v", err)
	}
	// Issue 11: serve, api, and worker startup MUST also refuse to start without credential_key_file.
	for _, mode := range []string{"serve", "api", "worker"} {
		out.Reset()
		if err := cli.Run([]string{mode, "--config", onlyDBYAML}, &out); err == nil || !strings.Contains(err.Error(), "HIOPS_SECURITY_CREDENTIAL_KEY_FILE") {
			t.Fatalf("expected %s startup without credential key to fail with config hint, got: %v", mode, err)
		}
	}
}
