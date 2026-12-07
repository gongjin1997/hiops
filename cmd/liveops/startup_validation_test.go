package main

import (
	"strings"
	"testing"
)

func TestStartupRejectsMalformedSecurityAndOBSConfig(t *testing.T) {
	// Clear optional envs to keep isolated cases deterministic
	for _, k := range []string{
		"LIVEOPS_CREDENTIAL_KEY", "LIVEOPS_CONFIG_WORK_KEY",
		"LIVEOPS_SM4_WORK_KEY", "LIVEOPS_ENCRYPT_ALGORITHM",
		"LIVEOPS_AUDIT_HMAC_KEY", "LIVEOPS_AUDIT_GM_HMAC_ENABLED", "LIVEOPS_AUDIT_GM_HMAC_KEY",
		"LIVEOPS_OBS_ENDPOINT", "LIVEOPS_OBS_BUCKET", "LIVEOPS_OBS_ACCESS_KEY", "LIVEOPS_OBS_SECRET_KEY",
		"LIVEOPS_SOFTWARE_OBS_ENDPOINT", "LIVEOPS_SOFTWARE_OBS_BUCKET", "LIVEOPS_SOFTWARE_OBS_ACCESS_KEY", "LIVEOPS_SOFTWARE_OBS_SECRET_KEY",
	} {
		t.Setenv(k, "")
	}

	cases := []struct {
		name   string
		envs   map[string]string
		secret string
	}{
		{
			name:   "bad credential key",
			envs:   map[string]string{"LIVEOPS_CREDENTIAL_KEY": "secret-too-short"},
			secret: "secret-too-short",
		},
		{
			name:   "bad sm4 work key",
			envs:   map[string]string{"LIVEOPS_SM4_WORK_KEY": "bad-sm4-secret"},
			secret: "bad-sm4-secret",
		},
		{
			name: "sm4 algorithm without sm4 key",
			envs: map[string]string{"LIVEOPS_ENCRYPT_ALGORITHM": "sm4"},
		},
		{
			name: "unknown encrypt algorithm",
			envs: map[string]string{"LIVEOPS_ENCRYPT_ALGORITHM": "des"},
		},
		{
			name: "guomi hmac enabled without key",
			envs: map[string]string{"LIVEOPS_AUDIT_GM_HMAC_ENABLED": "true"},
		},
		{
			name:   "partial delivery obs config",
			envs:   map[string]string{"LIVEOPS_OBS_ENDPOINT": "https://obs.example.test", "LIVEOPS_OBS_ACCESS_KEY": "obs-ak-leak"},
			secret: "obs-ak-leak",
		},
		{
			name:   "partial software obs config",
			envs:   map[string]string{"LIVEOPS_SOFTWARE_OBS_ENDPOINT": "https://sw-obs.example.test", "LIVEOPS_SOFTWARE_OBS_SECRET_KEY": "sw-sk-leak"},
			secret: "sw-sk-leak",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for k, v := range tc.envs {
				t.Setenv(k, v)
			}
			_, _, err := configuredPlatform(nil, "")
			if err == nil {
				t.Fatalf("expected startup rejection for %s", tc.name)
			}
			if tc.secret != "" && strings.Contains(err.Error(), tc.secret) {
				t.Fatalf("startup error leaked secret %q: %v", tc.secret, err)
			}
		})
	}

	// Valid SM4 + Guomi HMAC + CredentialKey + OBS config must be accepted cleanly
	t.Run("valid hardened startup config", func(t *testing.T) {
		t.Setenv("LIVEOPS_CREDENTIAL_KEY", strings.Repeat("a1", 32))
		t.Setenv("LIVEOPS_SM4_WORK_KEY", strings.Repeat("b2", 16))
		t.Setenv("LIVEOPS_ENCRYPT_ALGORITHM", "sm4")
		t.Setenv("LIVEOPS_AUDIT_GM_HMAC_ENABLED", "true")
		t.Setenv("LIVEOPS_AUDIT_GM_HMAC_KEY", "gm-audit-key")
		t.Setenv("LIVEOPS_OBS_ENDPOINT", "https://obs.example.test")
		t.Setenv("LIVEOPS_OBS_BUCKET", "delivery")
		t.Setenv("LIVEOPS_OBS_ACCESS_KEY", "ak")
		t.Setenv("LIVEOPS_OBS_SECRET_KEY", "sk")
		opts, _, err := configuredPlatform(nil, "")
		if err != nil {
			t.Fatalf("valid startup config rejected: %v", err)
		}
		if !opts.EncryptUseSM4 || len(opts.SM4WorkKey) != 16 || opts.AuditSigner == nil || opts.AuditSigner.Algorithm() != "HmacSM3" {
			t.Fatalf("options not populated cleanly: useSM4=%v sm4Len=%d signer=%v", opts.EncryptUseSM4, len(opts.SM4WorkKey), opts.AuditSigner)
		}
	})
}
