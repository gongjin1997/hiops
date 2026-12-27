package cli_test

import (
	"strings"
	"testing"
	"time"

	"hiops/cmd/hiops/cli"
	"hiops/internal/conf"
)

func TestStartupRejectsMalformedSecurityConfig(t *testing.T) {
	badCred := writeTempSecret(t, "bad-cred", "secret-too-short")
	badWork := writeTempSecret(t, "bad-work", "fixture-invalid")

	cases := []struct {
		name   string
		env    []string
		secret string
	}{
		{
			name:   "bad credential key",
			env:    []string{"HIOPS_SECURITY_CREDENTIAL_KEY_FILE=" + badCred},
			secret: "secret-too-short",
		},
		{
			name:   "bad config work key",
			env:    []string{"HIOPS_SECURITY_CONFIG_WORK_KEY_FILE=" + badWork},
			secret: "fixture-invalid",
		},
		{
			name: "guomi hmac enabled without key",
			env:  []string{"HIOPS_AUDIT_GM_HMAC_ENABLED=true"},
		},
		{
			name: "unknown HIOPS env rejected",
			env:  []string{"HIOPS_UNKNOWN_SETTING=1"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, sec, err := conf.Load("", tc.env)
			if err == nil {
				_, err = configuredPlatform(cfg, sec)
			}
			if err == nil {
				t.Fatalf("expected startup rejection for %s", tc.name)
			}
			if tc.secret != "" && strings.Contains(err.Error(), tc.secret) {
				t.Fatalf("startup error leaked secret %q: %v", tc.secret, err)
			}
		})
	}

	t.Run("valid hardened startup config", func(t *testing.T) {
		credFile := writeTempSecret(t, "cred.key", strings.Repeat("a1", 32))
		gmFile := writeTempSecret(t, "gm.key", "gm-audit-key")
		cfg, sec, err := conf.Load("", []string{
			"HIOPS_SECURITY_CREDENTIAL_KEY_FILE=" + credFile,
			"HIOPS_AUDIT_GM_HMAC_ENABLED=true",
			"HIOPS_AUDIT_GM_HMAC_KEY_FILE=" + gmFile,
		})
		if err != nil {
			t.Fatalf("valid startup config rejected by conf.Load: %v", err)
		}
		opts, err := configuredPlatform(cfg, sec)
		if err != nil {
			t.Fatalf("valid startup config rejected: %v", err)
		}
		if opts.AuditSigner == nil || opts.AuditSigner.Algorithm() != "HmacSM3" {
			t.Fatalf("options not populated cleanly: signer=%v", opts.AuditSigner)
		}
	})
}

// F-06: startup migrates the schema before serving, so a short connect-style
// deadline would abort an upgrade on a large database.
func TestStartupTimeoutFitsSchemaMigration(t *testing.T) {
	if cli.StartupTimeout < 10*time.Minute {
		t.Fatalf("StartupTimeout = %s, want at least 10m for schema migration", cli.StartupTimeout)
	}
}
