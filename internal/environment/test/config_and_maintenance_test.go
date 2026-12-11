package environment_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"hiops/internal/environment"
)

func TestConfigEnvironmentWorkKeysAndMaintenanceOptions(t *testing.T) {
	keys, err := environment.ParseConfigEnvironmentWorkKeys(`{"main":"1234567890123456","staging":"abcdef0123456789"}`)
	if err != nil {
		t.Fatalf("ParseConfigEnvironmentWorkKeys valid failed: %v", err)
	}
	if len(keys) != 2 || keys["main"] != "1234567890123456" {
		t.Fatalf("unexpected keys: %+v", keys)
	}
	if _, err := environment.ParseConfigEnvironmentWorkKeys(`{" leading":"1234567890123456"}`); err == nil {
		t.Fatal("expected whitespace-padded environment ID to be rejected")
	}
	if _, err := environment.ParseConfigEnvironmentWorkKeys(`{"bad\nid":"1234567890123456"}`); err == nil {
		t.Fatal("expected control-char environment ID to be rejected")
	}
	if _, err := environment.ParseConfigEnvironmentWorkKeys(`{"main":"short"}`); err == nil {
		t.Fatal("expected short work key to be rejected")
	}

	workKey := ""
	if err := environment.BindInstalledConfigWorkKey("main", "main", &workKey, keys); err != nil {
		t.Fatalf("BindInstalledConfigWorkKey failed: %v", err)
	}
	if workKey != "1234567890123456" {
		t.Fatalf("expected workKey bound from env map, got %q", workKey)
	}
	if got := environment.ConfigWorkKeyForEnvironment("main", "staging", workKey, keys); got != "abcdef0123456789" {
		t.Fatalf("expected staging work key, got %q", got)
	}
	if got := environment.ConfigWorkKeyForEnvironment("main", "other", workKey, keys); got != "" {
		t.Fatalf("expected unregistered env to get empty work key (no fallback leak), got %q", got)
	}

	m, err := environment.ParseMaintenanceOptions("Asia/Shanghai", "30", "12")
	if err != nil || m.LogDays != 30 || m.ArchiveMonths != 12 {
		t.Fatalf("ParseMaintenanceOptions valid failed: %+v err=%v", m, err)
	}
	if _, err := environment.ParseMaintenanceOptions("Invalid/Zone", "30", "12"); err == nil {
		t.Fatal("expected invalid timezone to be rejected")
	}
	if _, err := environment.ParseMaintenanceOptions("UTC", "-1", "12"); err == nil {
		t.Fatal("expected negative logDays to be rejected")
	}
}

func TestBusinessEnvironmentSelector(t *testing.T) {
	if !environment.ValidPageEnvironment("prod-1") || environment.ValidPageEnvironment("bad\x00id") || environment.ValidPageEnvironment("") {
		t.Fatal("ValidPageEnvironment check mismatch")
	}
	if !environment.ValidConfigEnvironmentID("prod-1") || environment.ValidConfigEnvironmentID(" prod-1") || environment.ValidConfigEnvironmentID("prod\n1") {
		t.Fatal("ValidConfigEnvironmentID check mismatch")
	}
	req := httptest.NewRequest(http.MethodGet, "/test?viewEnvironment=prod-1", nil)
	env, ok := environment.RequestedBusinessEnvironment(req)
	if !ok || env != "prod-1" {
		t.Fatalf("expected explicit query selector prod-1, got %q ok=%t", env, ok)
	}
	environment.RemovePageSelector(req)
	if _, ok := environment.RequestedBusinessEnvironment(req); ok {
		t.Fatal("expected page selector removed from request")
	}
}
