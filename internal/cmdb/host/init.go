package host

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"hiops/internal/cmdb/catalog"
	"hiops/internal/cmdb/collect"
)

const assetMigrationFlag = "cmdb_margation_flag_t"
const assetScanJobCatalog = "cmdb_job_entity_t"

//go:embed asset_initial_data.json
var assetInitialData []byte

// SeedAssetCatalog idempotently seeds built-in CMDB models, groups, fields,
// association types, associations, business models, scan job catalog, and idle
// group into the current environment transaction (K01).
// Returns seeded=true if initialization ran and seeded=false if already done.
func SeedAssetCatalog(ctx context.Context, tx *sql.Tx, project, app, actor string) (bool, error) {
	if !catalog.HasText(app) {
		return false, catalog.Invalid("缺少环境应用标识")
	}
	if !catalog.HasText(actor) {
		actor = "system"
	}
	if err := catalog.CatalogLock(ctx, tx, "cmdb-published-fixtures"); err != nil {
		return false, err
	}
	previous, err := catalog.First(ctx, tx, assetInitializationScope(app))
	if err != nil {
		return false, err
	}
	if assetInitialized(previous) {
		return false, nil
	}
	var fixture map[string][]catalog.Doc
	if err := json.Unmarshal(assetInitialData, &fixture); err != nil {
		return false, err
	}
	seeds := []struct {
		key, kind, owner, identity string
	}{
		{"models", catalog.ModelsKind, "appid", "uniqueId"},
		{"modelgroups", catalog.GroupsKind, "appid", "uniqueId"},
		{"fields", catalog.ColumnsKind, "appid", "propertyId"},
		{"associationTypes", catalog.TypesKind, "appId", "asstId"},
		{"associations", catalog.AssociationsKind, "appId", "uniqueId"},
		{"businessmodels", catalog.TopologyKind, "appId", "objId"},
		{"scanJobCatalog", assetScanJobCatalog, "appid", "name"},
	}
	for _, seed := range seeds {
		for _, row := range fixture[seed.key] {
			q := catalog.Where(seed.kind)
			q.Match(seed.owner, catalog.SystemApp)
			q.Match(seed.identity, row.Str(seed.identity))
			if seed.kind == catalog.ColumnsKind {
				q.Match("uniqueId", row.Str("uniqueId"))
			}
			old, err := catalog.First(ctx, tx, q)
			if err != nil {
				return false, err
			}
			if old != nil {
				continue
			}
			now := catalog.Stamp()
			row["id"], row[seed.owner] = catalog.NewID(true), catalog.SystemApp
			row["createdBy"], row["lastUpdatedBy"], row["createdDate"], row["lastUpdatedDate"] = "system", "system", now, now
			if err := catalog.Persist(ctx, tx, seed.kind, row, true); err != nil {
				return false, err
			}
		}
	}
	if err := seedIdleAssetGroup(ctx, tx); err != nil {
		return false, err
	}
	if err := assignLegacyAccountIDs(ctx, tx, app); err != nil {
		return false, err
	}
	if err := restoreLegacyAssetAccounts(ctx, tx, app); err != nil {
		return false, err
	}

	if previous == nil {
		previous = catalog.Doc{"id": catalog.NewID(true), "appid": app}
	}
	if project != "" {
		observed, err := collect.RefreshAssetHosts(ctx, tx, project, app, actor, nil)
		if err != nil {
			return false, err
		}
		previous["native_inventory_hosts"] = observed
		previous["native_inventory_at"] = catalog.Stamp()
	}
	previous["sync_status"], previous["last_updated_date"] = 1, catalog.Stamp()
	if err := catalog.Persist(ctx, tx, assetMigrationFlag, previous, true); err != nil {
		return false, err
	}
	return true, nil
}

func seedIdleAssetGroup(ctx context.Context, tx *sql.Tx) error {
	return catalog.SeedIdleMasterDataGroup(ctx, tx)
}

func assignLegacyAccountIDs(ctx context.Context, tx *sql.Tx, app string) error {
	p := catalog.Where(catalog.SystemUserKind)
	p.Match("appid", app)
	p.Conditions = append(p.Conditions, "coalesce(payload->>'system_user_oid','')=''")
	rows, err := catalog.Many(ctx, tx, p, "seq", catalog.SearchLimit, 0)
	if err != nil {
		return err
	}
	for _, row := range rows {
		row["system_user_oid"] = catalog.NewID(false)
		if err := catalog.Persist(ctx, tx, catalog.SystemUserKind, row, true); err != nil {
			return err
		}
	}
	return nil
}

func assetInitializationScope(app string) catalog.Predicate {
	p := catalog.Where(assetMigrationFlag)
	p.Add("(payload->>'appid'=? OR NOT jsonb_exists(payload,'appid'))", app)
	return p
}

func assetInitialized(row catalog.Doc) bool {
	if row == nil {
		return false
	}
	value := row["sync_status"]
	if value == nil {
		value = row["syncStatus"]
	}
	switch catalog.JavaValue(value) {
	case "", "0", "false":
		return false
	default:
		return true
	}
}
