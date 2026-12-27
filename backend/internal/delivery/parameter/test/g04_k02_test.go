package parameter_test

import (
	"testing"

	"hiops/internal/delivery/parameter"
)

func TestK02ValidateAppScope(t *testing.T) {
	if got, ok := parameter.ValidateAppScope("main", "main"); !ok || got != "main" {
		t.Fatalf("expected current env allowed, got %q %v", got, ok)
	}
	if got, ok := parameter.ValidateAppScope("main", "all"); !ok || got != "ALL" {
		t.Fatalf("expected ALL normalized and allowed, got %q %v", got, ok)
	}
	if got, ok := parameter.ValidateAppScope("main", "other-env"); ok || got != "" {
		t.Fatalf("expected foreign app rejected, got %q %v", got, ok)
	}
}
