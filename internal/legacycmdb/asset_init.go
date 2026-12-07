package legacycmdb

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"net/http"
)

const assetMigrationFlag = "cmdb_margation_flag_t"
const assetScanJobCatalog = "cmdb_job_entity_t"

func (s service) resetAssetInitialization(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodHead {
		writeJSON(w, r, success(nil))
		return
	}
	out, err := assetWrite(s, r, func(ctx context.Context, tx *sql.Tx, app, _ string) (result, error) {
		// Keep the published status document and its other fields so the
		// initialization route can run again with its original identity.
		if _, err := tx.ExecContext(ctx, `UPDATE legacy_cmdb_documents
 SET payload=CASE WHEN jsonb_exists(payload,'syncStatus')
 THEN (payload - 'lastUpdatedDate') || jsonb_build_object('syncStatus',0)
 ELSE payload END || jsonb_build_object('sync_status',0,'last_updated_date',$3::text)
 WHERE kind=$1 AND (payload->>'appid'=$2 OR NOT jsonb_exists(payload,'appid'))`, assetMigrationFlag, app, stamp()); err != nil {
			return result{}, err
		}
		return success(nil), nil
	})
	if err != nil {
		out = failure(err)
	}
	writeJSON(w, r, out)
}

//go:embed asset_initial_data.json
var assetInitialData []byte

func (s service) initializeAssets(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodHead {
		writeJSON(w, r, success(nil))
		return
	}
	ctx, app := r.Context(), requestApp(r)
	if !hasText(app) {
		writeJSON(w, r, failure(invalid("required params appid is blank")))
		return
	}
	scope := assetInitializationScope(app)
	existing, err := first(ctx, s.db, scope)
	if err != nil {
		writeJSON(w, r, failure(err))
		return
	}
	if assetInitialized(existing) {
		writeJSON(w, r, success(nil))
		return
	}
	if s.refreshMasters != nil {
		if environment := r.PathValue("project"); environment != "" {
			if err := s.refreshMasters(ctx, environment); err != nil {
				writeJSON(w, r, failure(err))
				return
			}
		}
	}
	var fixture map[string][]doc
	if err := json.Unmarshal(assetInitialData, &fixture); err != nil {
		writeJSON(w, r, failure(err))
		return
	}
	out, err := assetWrite(s, r, func(ctx context.Context, tx *sql.Tx, app, actor string) (result, error) {
		if err := catalogLock(ctx, tx, "cmdb-published-fixtures"); err != nil {
			return result{}, err
		}
		previous, err := first(ctx, tx, assetInitializationScope(app))
		if err != nil {
			return result{}, err
		}
		if assetInitialized(previous) {
			return success(nil), nil
		}
		seeds := []struct {
			key, kind, owner, identity string
		}{
			{"models", models, "appid", "uniqueId"},
			{"modelgroups", groups, "appid", "uniqueId"},
			{"fields", columns, "appid", "propertyId"},
			{"associationTypes", types, "appId", "asstId"},
			{"associations", associations, "appId", "uniqueId"},
			{"businessmodels", topology, "appId", "objId"},
			{"scanJobCatalog", assetScanJobCatalog, "appid", "name"},
		}
		for _, seed := range seeds {
			for _, row := range fixture[seed.key] {
				q := where(seed.kind)
				q.match(seed.owner, systemApp)
				q.match(seed.identity, row.str(seed.identity))
				if seed.kind == columns {
					q.match("uniqueId", row.str("uniqueId"))
				}
				old, err := first(ctx, tx, q)
				if err != nil {
					return result{}, err
				}
				if old != nil {
					continue
				}
				now := stamp()
				row["id"], row[seed.owner] = newID(true), systemApp
				row["createdBy"], row["lastUpdatedBy"], row["createdDate"], row["lastUpdatedDate"] = "system", "system", now, now
				if err := persist(ctx, tx, seed.kind, row, true); err != nil {
					return result{}, err
				}
			}
		}
		header := where(headerCatalog)
		header.match("appid", systemApp)
		existing, err := first(ctx, tx, header)
		if err != nil {
			return result{}, err
		}
		if existing == nil {
			row := doc{"id": newID(true), "appid": systemApp, "headerRows": workbookColumns, "header_rows": workbookColumns}
			if err := persist(ctx, tx, headerCatalog, row, true); err != nil {
				return result{}, err
			}
		}
		if err := seedIdleAssetGroup(ctx, tx); err != nil {
			return result{}, err
		}
		if err := assignLegacyAccountIDs(ctx, tx, app); err != nil {
			return result{}, err
		}
		if err := restoreLegacyAssetAccounts(ctx, tx, app); err != nil {
			return result{}, err
		}

		if previous == nil {
			previous = doc{"id": newID(true), "appid": app}
		}
		if project := r.PathValue("project"); project != "" {
			observed, err := refreshAssetHosts(ctx, tx, project, app, actor, nil)
			if err != nil {
				return result{}, err
			}
			previous["native_inventory_hosts"] = observed
			previous["native_inventory_at"] = stamp()
		}
		previous["sync_status"], previous["last_updated_date"] = 1, stamp()
		return success(nil), persist(ctx, tx, assetMigrationFlag, previous, true)
	})
	if err != nil {
		out = failure(err)
	}
	writeJSON(w, r, out)
}

func seedIdleAssetGroup(ctx context.Context, tx *sql.Tx) error {
	tenant := where(instanceKind("m_tenant"))
	tenant.match("appid", systemApp)
	tenant.match("account_id", "free_group")
	existing, err := first(ctx, tx, tenant)
	if err != nil || existing != nil {
		return err
	}
	group := where(bizCatalog)
	group.match("appid", systemApp)
	group.match("objId", "m_tenant")
	group.match("objName", "空闲分组")
	existing, err = first(ctx, tx, group)
	if err != nil {
		return err
	}
	id := newID(false)
	if existing != nil {
		id = existing.str("instId")
	}
	if id == "" {
		id = newID(false)
	}
	if existing == nil {
		if err := persist(ctx, tx, bizCatalog, doc{"id": newID(true), "instId": id, "objId": "m_tenant", "objName": "空闲分组", "appid": systemApp, "type": 1, "groupType": 0}, true); err != nil {
			return err
		}
	}
	return persist(ctx, tx, instanceKind("m_tenant"), doc{"id": newID(true), "inst_id": id, "obj_id": "m_tenant", "obj_name": "空闲分组",
		"model_id": "m_tenant", "inst_name": "企业", "account_id": "free_group", "appid": systemApp, "source_type": "enterprise",
		"association_type": "m_region_bk_mainline_m_tenant"}, true)
}

func assignLegacyAccountIDs(ctx context.Context, tx *sql.Tx, app string) error {
	p := where(systemUser)
	p.match("appid", app)
	p.conditions = append(p.conditions, "coalesce(payload->>'system_user_oid','')=''")
	rows, err := many(ctx, tx, p, "seq", searchLimit, 0)
	if err != nil {
		return err
	}
	for _, row := range rows {
		row["system_user_oid"] = newID(false)
		if err := persist(ctx, tx, systemUser, row, true); err != nil {
			return err
		}
	}
	return nil
}

func assetInitializationScope(app string) predicate {
	p := where(assetMigrationFlag)
	p.add("(payload->>'appid'=? OR NOT jsonb_exists(payload,'appid'))", app)
	return p
}

func assetInitialized(row doc) bool {
	if row == nil {
		return false
	}
	value := row["sync_status"]
	if value == nil {
		value = row["syncStatus"]
	}
	switch javaValue(value) {
	case "", "0", "false":
		return false
	default:
		return true
	}
}
