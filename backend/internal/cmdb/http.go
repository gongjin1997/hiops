// Package cmdb wires the asset management domain: hosts, topology, processes,
// dynamic groups, models, region rules and node inventory.
package cmdb

import (
	"context"
	"database/sql"
	"strings"

	"hiops/internal/cmdb/host"
)

// SeedAssetCatalog idempotently seeds built-in CMDB asset models, columns,
// groups, associations, topology, and idle group for an environment inside the
// caller's transaction (K01).
func SeedAssetCatalog(ctx context.Context, tx *sql.Tx, envID, appID, actor string) (bool, error) {
	if strings.TrimSpace(appID) == "" {
		appID = envID
	}
	if strings.TrimSpace(actor) == "" {
		actor = "system"
	}
	return host.SeedAssetCatalog(ctx, tx, envID, appID, actor)
}
