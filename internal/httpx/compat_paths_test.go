package httpx

import (
	"net/http"
	"testing"
)

func TestHeaderOrCompat(t *testing.T) {
	h := http.Header{}
	h.Set(LegacySoftwareInstallHeader, "1")
	if got := HeaderOrCompat(h, CanonicalSoftwareInstallHeader, LegacySoftwareInstallHeader); got != "1" {
		t.Fatalf("compat header fallback = %q, want 1", got)
	}
	h.Set(CanonicalSoftwareInstallHeader, "2")
	if got := HeaderOrCompat(h, CanonicalSoftwareInstallHeader, LegacySoftwareInstallHeader); got != "2" {
		t.Fatalf("canonical header precedence = %q, want 2", got)
	}
}

func TestEnvironmentHeaderValues(t *testing.T) {
	t.Run("canonical only", func(t *testing.T) {
		h := http.Header{}
		h.Set(CanonicalEnvHeader, "env-a")
		got := EnvironmentHeaderValues(h)
		if len(got) != 1 || got[0] != "env-a" {
			t.Fatalf("got %v, want [env-a]", got)
		}
	})
	t.Run("legacy only", func(t *testing.T) {
		h := http.Header{}
		h.Set(LegacyEnvHeader, "env-b")
		got := EnvironmentHeaderValues(h)
		if len(got) != 1 || got[0] != "env-b" {
			t.Fatalf("got %v, want [env-b]", got)
		}
	})
	t.Run("matching canonical and legacy", func(t *testing.T) {
		h := http.Header{}
		h.Set(CanonicalEnvHeader, "env-c")
		h.Set(LegacyEnvHeader, "env-c")
		got := EnvironmentHeaderValues(h)
		if len(got) != 1 || got[0] != "env-c" {
			t.Fatalf("got %v, want [env-c]", got)
		}
	})
	t.Run("conflicting canonical and legacy rejected as multiple values", func(t *testing.T) {
		h := http.Header{}
		h.Set(CanonicalEnvHeader, "env-c")
		h.Set(LegacyEnvHeader, "env-d")
		got := EnvironmentHeaderValues(h)
		if len(got) != 2 {
			t.Fatalf("got %v, want 2 conflicting values", got)
		}
	})
}
