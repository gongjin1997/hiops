package migration

import (
	"context"
	"database/sql"
	"hiops/internal/cmdb/catalog"
	"net/http"
	"strings"
)

func (s service) SyncMigratedHostRegions(w http.ResponseWriter, r *http.Request) {
	var requested []string
	if err := catalog.DecodeJSON(w, r, &requested); err != nil || requested == nil || len(requested) > 1000 {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	names := make([]string, 0, len(requested))
	seen := make(map[string]bool, len(requested))
	for _, raw := range requested {
		name := strings.TrimSpace(raw)
		if name != "" && len(name) <= 253 && !seen[name] {
			seen[name] = true
			names = append(names, name)
		}
	}
	out, err := catalog.AssetWriteDB(s.DB, r, func(ctx context.Context, tx *sql.Tx, app, actor string) (catalog.Result, error) {
		return syncLocalHostRegionsTx(ctx, tx, app, actor, names)
	})
	if err != nil {
		out = catalog.Failure(err)
	}
	catalog.WriteJSON(w, r, out)
}

func syncLocalHostRegionsTx(ctx context.Context, tx *sql.Tx, app, actor string, names []string) (catalog.Result, error) {
	synced := 0
	for _, name := range names {
		p := catalog.Where(catalog.HostKind)
		p.Match("appid", app)
		p.Match("host_name", name)
		row, err := catalog.First(ctx, tx, p)
		if err != nil {
			return catalog.Result{}, err
		}
		if row == nil {
			continue
		}
		identity := []string{row.Str("enterprise_id"), row.Str("region_code"), row.Str("security_area")}
		if identity[2] == "" {
			identity[2] = row.Str("security_area_code")
		}
		var area catalog.Doc
		if identity[0] != "" && identity[1] != "" && identity[2] != "" {
			area, err = migrationArea(ctx, tx, app, identity)
			if err != nil {
				return catalog.Result{}, err
			}
		}
		if area == nil {
			continue
		}
		row["group_id"], row["group_name"] = area["inst_id"], area["obj_name"]
		catalog.AssetChanges(row, actor, false)
		if err := catalog.Persist(ctx, tx, catalog.HostKind, row, true); err != nil {
			return catalog.Result{}, err
		}
		synced++
	}
	if synced == 0 && len(names) != 0 {
		return catalog.Result{}, catalog.Invalid("没有可从当前环境主数据匹配的主机区域")
	}
	return catalog.Success(nil), nil
}
