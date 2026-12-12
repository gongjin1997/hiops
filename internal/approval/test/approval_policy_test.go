package approval_test

import (
	"testing"

	"hiops/internal/approval"
)

func TestHighRiskOperationCatalogMetadata(t *testing.T) {
	if len(approval.AllHighRiskOperations) < 4 {
		t.Fatalf("expected built-in high-risk operation catalog, got %d", len(approval.AllHighRiskOperations))
	}
}
