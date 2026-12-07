package main

import (
	"os"
	"strings"
	"testing"
)

func TestServiceConfigurationErrorReleasesStagingDirectory(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("LIVEOPS_DOWNLOAD_STAGE", dir)
	t.Setenv("TMPDIR", "")
	t.Setenv("LIVEOPS_IMPORT_DAY_COUNT", "-1")
	t.Setenv("DATABASE_URL", "postgres://local@127.0.0.1:1/unused")
	previous := os.Args
	os.Args = []string{"liveops", "api"}
	t.Cleanup(func() { os.Args = previous })
	if err := run(); err == nil || !strings.Contains(err.Error(), "LIVEOPS_IMPORT_DAY_COUNT") {
		t.Fatal("expected the startup configuration error", err)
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

func TestStartupRejectsBadConfigWorkKey(t *testing.T) {
	t.Setenv("LIVEOPS_CONFIG_WORK_KEY", "fixture-invalid")
	options, client, err := configuredPlatform(nil, "")
	if err == nil || !strings.Contains(err.Error(), "LIVEOPS_CONFIG_WORK_KEY") ||
		strings.Contains(err.Error(), "fixture-invalid") || options.ConfigCenter.WorkKey != "" || client != nil {
		t.Fatalf("unexpected error for inaccessible work key: %v", err)
	}
}

func TestStartupConfigEnvironmentWorkKeys(t *testing.T) {
	for _, tc := range []struct {
		name, legacy, installed, config string
		expected                        string
		rejected                        bool
	}{
		{"legacy only", "fixture-main-key", "", "", "fixture-main-key", false},
		{"mapped installed", "", "alternate", `{"alternate":"fixture-alt-key1"}`, "fixture-alt-key1", false},
		{"consistent", "fixture-main-key", "", `{"main":"fixture-main-key"}`, "fixture-main-key", false},
		{"same explicit key", "fixture-main-key", "", `{"two":"fixture-main-key"}`, "fixture-main-key", false},
		{"no implicit default", "", "", `{"other":"fixture-alt-key1"}`, "", false},
		{"conflicting sources", "fixture-main-key", "", `{"main":"fixture-alt-key1"}`, "", true},
		{"repeated environment", "", "", `{"main":"fixture-alt-key1","main":"fixture-alt-key1"}`, "", true},
		{"wrong length", "", "", `{"do-not-leak":"invalid-secret"}`, "", true},
		{"trailing text", "", "", `{"main":"fixture-alt-key1"} {}`, "", true},
		{"null", "", "", "null", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("LIVEOPS_CONFIG_WORK_KEY", tc.legacy)
			t.Setenv("LIVEOPS_INSTALLED_ENVIRONMENT", tc.installed)
			t.Setenv("LIVEOPS_CONFIG_ENV_WORK_KEYS", tc.config)
			options, _, err := configuredPlatform(nil, "")
			if tc.rejected {
				if err == nil || !strings.Contains(err.Error(), "LIVEOPS_CONFIG_ENV_WORK_KEYS") ||
					strings.Contains(err.Error(), "fixture-alt-key1") || strings.Contains(err.Error(), "invalid-secret") ||
					strings.Contains(err.Error(), "do-not-leak") {
					t.Fatal("missing startup failure or the error exposed deployment settings")
				}
				return
			}
			if err != nil || options.ConfigCenter.WorkKey != tc.expected {
				t.Fatalf("incorrect installed work key selection: %v", err)
			}
		})
	}
}
