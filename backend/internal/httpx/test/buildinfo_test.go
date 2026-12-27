package httpx_test

import (
	"testing"

	"hiops/internal/httpx"
)

func TestRuntimeBuildInfoDefaultsAndOverride(t *testing.T) {
	origVer, origTime := httpx.BuildVersion, httpx.BuildTime
	t.Cleanup(func() {
		httpx.BuildVersion = origVer
		httpx.BuildTime = origTime
	})

	httpx.BuildVersion = ""
	httpx.BuildTime = ""
	ver, _ := httpx.RuntimeBuildInfo()
	if ver != "dev" {
		t.Fatalf("empty BuildVersion fallback = %q, want %q", ver, "dev")
	}

	httpx.BuildVersion = "1.2.3"
	httpx.BuildTime = "2026-12-12T00:00:00Z"
	ver, builtAt := httpx.RuntimeBuildInfo()
	if ver != "1.2.3" || builtAt != "2026-12-12T00:00:00Z" {
		t.Fatalf("RuntimeBuildInfo() = (%q, %q), want (1.2.3, 2026-12-12T00:00:00Z)", ver, builtAt)
	}
}
