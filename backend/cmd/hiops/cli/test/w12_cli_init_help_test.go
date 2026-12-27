package cli_test

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hiops/cmd/hiops/cli"
	"hiops/internal/conf"
)

// TestW12CLIHelpAndVersion verifies W12 #3 / E04:
// --help, help, subcommand --help, and version output Chinese help and never fail with "flag: help requested".
func TestW12CLIHelpAndVersion(t *testing.T) {
	cases := [][]string{
		{"--help"},
		{"-h"},
		{"help"},
		{"serve", "--help"},
		{"migrate", "--help"},
		{"admin", "--help"},
		{"admin", "init", "--help"},
		{"admin", "config", "check", "--help"},
		{"admin", "reset-password", "--help"},
		{"admin", "key", "rotate", "--help"},
		{"admin", "verify", "--help"},
	}
	for _, args := range cases {
		var buf bytes.Buffer
		err := cli.Run(args, &buf)
		if err != nil {
			t.Errorf("hiops %v returned unexpected error: %v", args, err)
			continue
		}
		out := buf.String()
		if strings.Contains(out, "flag: help requested") {
			t.Errorf("hiops %v printed raw Go flag error: %q", args, out)
		}
		if !strings.Contains(out, "用法") {
			t.Errorf("hiops %v missing Chinese usage header in output: %q", args, out)
		}
	}

	var verBuf bytes.Buffer
	if err := cli.Run([]string{"version"}, &verBuf); err != nil {
		t.Fatalf("hiops version returned error: %v", err)
	}
	verOut := verBuf.String()
	if !strings.Contains(verOut, "版本") || !strings.Contains(verOut, "数据库结构版本") {
		t.Fatalf("hiops version output missing version/schema info: %q", verOut)
	}
}

// TestW12AdminInitAllowsMissingInitialAdminPasswordFile verifies W12 #2:
// Setting HIOPS_SECURITY_INITIAL_ADMIN_PASSWORD_FILE to a not-yet-created path must not
// fail config loading during `hiops admin init`.
func TestW12AdminInitAllowsMissingInitialAdminPasswordFile(t *testing.T) {
	tmp := t.TempDir()
	dbFile := filepath.Join(tmp, "db.url")
	if err := os.WriteFile(dbFile, []byte("postgres://user:pass@127.0.0.1:5432/hiops?sslmode=disable\n"), 0600); err != nil {
		t.Fatal(err)
	}
	targetPassFile := filepath.Join(tmp, "initial-admin.pass")

	env := []string{
		"HIOPS_DATABASE_URL_FILE=" + dbFile,
		"HIOPS_SECURITY_INITIAL_ADMIN_PASSWORD_FILE=" + targetPassFile,
	}
	cfg, sec, err := conf.LoadWithOptions("", env, conf.LoadOptions{AllowMissingInitialAdminPasswordFile: true})
	if err != nil {
		t.Fatalf("LoadWithOptions(AllowMissingInitialAdminPasswordFile=true) failed: %v", err)
	}
	if cfg.Security.InitialAdminPasswordFile != targetPassFile {
		t.Fatalf("InitialAdminPasswordFile = %q, want %q", cfg.Security.InitialAdminPasswordFile, targetPassFile)
	}
	if sec.InitialAdminPassword != "" {
		t.Fatalf("expected empty InitialAdminPassword before file exists, got %q", sec.InitialAdminPassword)
	}

	// Verify `hiops migrate` also tolerates a not-yet-created HIOPS_SECURITY_INITIAL_ADMIN_PASSWORD_FILE
	// (it should proceed past config loading and fail only on DB connection, not on missing password file).
	t.Setenv("HIOPS_DATABASE_URL_FILE", dbFile)
	t.Setenv("HIOPS_SECURITY_INITIAL_ADMIN_PASSWORD_FILE", targetPassFile)
	// Use a bogus unreachable port so migrate does not touch any real DB.
	badDBFile := filepath.Join(tmp, "bad-db.url")
	if err := os.WriteFile(badDBFile, []byte("postgres://user:pass@127.0.0.1:1/hiops?sslmode=disable&connect_timeout=1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HIOPS_DATABASE_URL_FILE", badDBFile)
	var out bytes.Buffer
	migErr := cli.Run([]string{"migrate"}, &out)
	if migErr == nil {
		t.Fatal("expected migrate against closed port to fail connecting to DB")
	}
	if strings.Contains(migErr.Error(), "initial_admin_password_file") {
		t.Fatalf("hiops migrate must not reject missing initial_admin_password_file before admin init, got: %v", migErr)
	}
}
