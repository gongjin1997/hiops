package httpx_test

import (
	"hiops/internal/httpx"
	"net/http"
	"testing"
)

func TestHeaderOrCompat(t *testing.T) {
	h := http.Header{}
	h.Set(httpx.LegacySoftwareInstallHeader, "1")
	if got := httpx.HeaderOrCompat(h, httpx.CanonicalSoftwareInstallHeader, httpx.LegacySoftwareInstallHeader); got != "1" {
		t.Fatalf("compat header fallback = %q, want 1", got)
	}
	h.Set(httpx.CanonicalSoftwareInstallHeader, "2")
	if got := httpx.HeaderOrCompat(h, httpx.CanonicalSoftwareInstallHeader, httpx.LegacySoftwareInstallHeader); got != "2" {
		t.Fatalf("canonical header precedence = %q, want 2", got)
	}
}

func TestEnvironmentHeaderValues(t *testing.T) {
	t.Run("canonical only", func(t *testing.T) {
		h := http.Header{}
		h.Set(httpx.CanonicalEnvHeader, "env-a")
		got := httpx.EnvironmentHeaderValues(h)
		if len(got) != 1 || got[0] != "env-a" {
			t.Fatalf("got %v, want [env-a]", got)
		}
	})
	t.Run("legacy only", func(t *testing.T) {
		h := http.Header{}
		h.Set(httpx.LegacyEnvHeader, "env-b")
		got := httpx.EnvironmentHeaderValues(h)
		if len(got) != 1 || got[0] != "env-b" {
			t.Fatalf("got %v, want [env-b]", got)
		}
	})
	t.Run("matching canonical and legacy", func(t *testing.T) {
		h := http.Header{}
		h.Set(httpx.CanonicalEnvHeader, "env-c")
		h.Set(httpx.LegacyEnvHeader, "env-c")
		got := httpx.EnvironmentHeaderValues(h)
		if len(got) != 1 || got[0] != "env-c" {
			t.Fatalf("got %v, want [env-c]", got)
		}
	})
	t.Run("conflicting canonical and legacy rejected as multiple values", func(t *testing.T) {
		h := http.Header{}
		h.Set(httpx.CanonicalEnvHeader, "env-c")
		h.Set(httpx.LegacyEnvHeader, "env-d")
		got := httpx.EnvironmentHeaderValues(h)
		if len(got) != 2 {
			t.Fatalf("got %v, want 2 conflicting values", got)
		}
	})
}
