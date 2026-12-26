package deploy_test

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"testing"

	"hiops/internal/deploy/contract"
	"hiops/internal/software"
	"hiops/internal/testkit"
)

func modelDB(t *testing.T) *sql.DB {
	t.Helper()
	db := testkit.Postgres(t)
	if _, err := db.Exec(contract.SplitSchema + software.UnifiedArtifactSchema); err != nil {
		t.Fatal(err)
	}
	return db
}

func modelSourceTestDigest(content string) string {
	digest := sha256.Sum256([]byte(content))
	return hex.EncodeToString(digest[:])
}
