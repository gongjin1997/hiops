package httpx_test

import (
	"hiops/internal/httpx"
	"net/http"
	"testing"
)

func TestHeaderOrCompat(t *testing.T) {
	h := http.Header{}
	h.Set(httpx.LegacyHeaderPrefix+"Software-Install", "1")
	if got := h.Get(httpx.CanonicalSoftwareInstallHeader); got != "" {
		t.Fatalf("retired header negotiated a capability: %q", got)
	}
	h.Set(httpx.CanonicalSoftwareInstallHeader, "2")
	if got := h.Get(httpx.CanonicalSoftwareInstallHeader); got != "2" {
		t.Fatalf("canonical header precedence = %q, want 2", got)
	}
}

func TestEnvironmentHeaderValues(t *testing.T) {
	t.Run("canonical only", func(t *testing.T) {
		h := http.Header{}
		h.Set(httpx.CanonicalEnvHeader, "env-a")
		got := h.Values(httpx.CanonicalEnvHeader)
		if len(got) != 1 || got[0] != "env-a" {
			t.Fatalf("got %v, want [env-a]", got)
		}
	})
	t.Run("legacy only", func(t *testing.T) {
		h := http.Header{}
		h.Set(httpx.LegacyHeaderPrefix+"Environment", "env-b")
		got := h.Values(httpx.CanonicalEnvHeader)
		if len(got) != 0 {
			t.Fatalf("got %v, old selector not accepted", got)
		}
	})
	t.Run("matching canonical and legacy", func(t *testing.T) {
		h := http.Header{}
		h.Set(httpx.CanonicalEnvHeader, "env-c")
		h.Set(httpx.LegacyHeaderPrefix+"Environment", "env-c")
		got := h.Values(httpx.CanonicalEnvHeader)
		if len(got) != 1 || got[0] != "env-c" {
			t.Fatalf("got %v, want [env-c]", got)
		}
	})
	t.Run("legacy value cannot override the explicit scope", func(t *testing.T) {
		h := http.Header{}
		h.Set(httpx.CanonicalEnvHeader, "env-c")
		h.Set(httpx.LegacyHeaderPrefix+"Environment", "env-d")
		got := h.Values(httpx.CanonicalEnvHeader)
		if len(got) != 1 || got[0] != "env-c" {
			t.Fatalf("got %v, want only env-c", got)
		}
	})
}
