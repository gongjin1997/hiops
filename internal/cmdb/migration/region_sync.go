package migration

import (
	"context"
	"database/sql"
	"net/http"
	"strings"
)

func (s service) syncMigratedHostRegions(w http.ResponseWriter, r *http.Request) {
	var requested []string
	if err := decodeJSON(w, r, &requested); err != nil || requested == nil || len(requested) > 1000 {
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
	out, err := assetWrite(s, r, func(ctx context.Context, tx *sql.Tx, app, actor string) (result, error) {
		return syncLocalHostRegionsTx(ctx, tx, app, actor, names)
	})
	if err != nil {
		out = failure(err)
	}
	writeJSON(w, r, out)
}

func syncLocalHostRegionsTx(ctx context.Context, tx *sql.Tx, app, actor string, names []string) (result, error) {
	synced := 0
	for _, name := range names {
		p := where(hostKind)
		p.Match("appid", app)
		p.Match("host_name", name)
		row, err := first(ctx, tx, p)
		if err != nil {
			return result{}, err
		}
		if row == nil {
			continue
		}
		identity := []string{row.Str("enterprise_id"), row.Str("region_code"), row.Str("security_area")}
		if identity[2] == "" {
			identity[2] = row.Str("security_area_code")
		}
		var area doc
		if identity[0] != "" && identity[1] != "" && identity[2] != "" {
			area, err = migrationArea(ctx, tx, app, identity)
			if err != nil {
				return result{}, err
			}
		}
		if area == nil {
			continue
		}
		row["group_id"], row["group_name"] = area["inst_id"], area["obj_name"]
		assetChanges(row, actor, false)
		if err := persist(ctx, tx, hostKind, row, true); err != nil {
			return result{}, err
		}
		synced++
	}
	if synced == 0 && len(names) != 0 {
		return result{}, invalid("没有可从当前环境主数据匹配的主机区域")
	}
	return success(nil), nil
}
