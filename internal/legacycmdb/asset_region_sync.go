package legacycmdb

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"net/http"
	"net/netip"
	"strings"
	"time"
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
	out, err := s.refreshHostPerception(r, names, true)
	if err != nil {
		out = failure(err)
	}
	writeJSON(w, r, out)
}

func (s service) refreshReportedHostPerception(r *http.Request, names []string) {
	if s.hostIntelligence != nil && len(names) != 0 {
		if _, err := s.refreshHostPerception(r, names, false); err != nil {
			log.Print("CMDB 新增主机感知未写入，可从环境资产页重新同步")
		}
	}
}

func (s service) refreshHostPerception(r *http.Request, names []string, useLocalHierarchy bool) (result, error) {
	perceived, err := s.collectHostIntelligence(r, names)
	if err != nil {
		return result{}, err
	}
	if !useLocalHierarchy && len(perceived) == 0 {
		return success(nil), nil
	}
	return assetWrite(s, r, func(ctx context.Context, tx *sql.Tx, app, actor string) (result, error) {
		return writeHostPerception(ctx, tx, app, actor, names, perceived, useLocalHierarchy)
	})
}

func writeHostPerception(ctx context.Context, tx *sql.Tx, app, actor string, names []string, perceived map[string]perceivedAssetHost, useLocalHierarchy bool) (result, error) {
	fields, err := hostPerceptionFields(ctx, tx, app, perceived)
	if err != nil {
		return result{}, err
	}
	synced := 0
	for _, name := range names {
		p := where(hostKind)
		p.match("appid", app)
		p.match("host_name", name)
		row, err := first(ctx, tx, p)
		if err != nil {
			return result{}, err
		}
		if row == nil {
			continue
		}
		perception := perceived[name]
		fromProvider := perception.data != nil && perception.id == row.str("id") &&
			perception.address == row.str("host_innerip")
		if fromProvider {
			applyHostIntelligence(row, perception.data, fields)
		} else if !useLocalHierarchy {
			continue
		}
		// A registered host may already carry authoritative identifiers
		// brought in through the CMDB master-data pipeline.
		identity := []string{row.str("enterprise_id"), row.str("region_code"), row.str("security_area")}
		if identity[2] == "" {
			identity[2] = row.str("security_area_code")
		}
		var area doc
		if identity[0] != "" && identity[1] != "" && identity[2] != "" {
			area, err = migrationArea(ctx, tx, app, identity)
			if err != nil {
				return result{}, err
			}
		}
		if area != nil {
			row["group_id"], row["group_name"] = area["inst_id"], area["obj_name"]
		} else if !fromProvider {
			continue
		}
		assetChanges(row, actor, false)
		if err := persist(ctx, tx, hostKind, row, true); err != nil {
			return result{}, err
		}
		synced++
	}
	if synced == 0 && len(names) != 0 && useLocalHierarchy {
		return result{}, invalid("没有可从当前环境主数据匹配的主机区域")
	}
	return success(nil), nil
}

type perceivedAssetHost struct {
	id, address string
	data        map[string]any
}

func (s service) collectHostIntelligence(r *http.Request, names []string) (map[string]perceivedAssetHost, error) {
	if s.hostIntelligence == nil {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	app, actor := requestApp(r), r.Header.Get("userid")
	if !hasText(app) || !hasText(actor) {
		return nil, invalid("主机感知需要已认证的本地应用和用户")
	}
	perceived := make(map[string]perceivedAssetHost, len(names))
	for _, name := range names {
		p := where(hostKind)
		p.match("appid", app)
		p.match("host_name", name)
		row, err := first(ctx, s.db, p)
		if err != nil {
			return nil, err
		}
		if row == nil {
			continue
		}
		perception, err := s.lookupHostPerception(ctx, app, actor, row)
		if err != nil {
			return nil, err
		}
		if perception.data != nil {
			perceived[name] = perception
		}
	}
	return perceived, nil
}

func (s service) lookupHostPerception(ctx context.Context, app, actor string, host doc) (perceivedAssetHost, error) {
	name, address := host.str("host_name"), host.str("host_innerip")
	reply, err := s.hostIntelligence(ctx, app, actor, name)
	if err != nil {
		return perceivedAssetHost{}, invalid("Gaia 主机感知查询失败，未写入本批更新")
	}
	for _, key := range []string{"hostname", "host_name"} {
		if observed, ok := reply[key].(string); ok && observed != "" && observed != name {
			return perceivedAssetHost{}, invalid("Gaia 感知回执与登记主机名不匹配")
		}
	}
	for _, key := range []string{"host_innerip", "host_ip"} {
		if observed, ok := reply[key].(string); ok && observed != "" && !sameInventoryAddress(observed, address) {
			return perceivedAssetHost{}, invalid("Gaia 感知回执与登记主机地址不匹配")
		}
	}
	return perceivedAssetHost{id: host.str("id"), address: address, data: reply}, nil
}

func sameInventoryAddress(a, b string) bool {
	first, err := netip.ParseAddr(a)
	second, secondErr := netip.ParseAddr(b)
	return err == nil && secondErr == nil && first.Unmap() == second.Unmap()
}

func hostPerceptionFields(ctx context.Context, tx *sql.Tx, app string, perceived map[string]perceivedAssetHost) ([]string, error) {
	if len(perceived) == 0 {
		return nil, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT coalesce(payload->>'propertyId',payload->>'property_id') FROM legacy_cmdb_documents
 WHERE kind=$1 AND coalesce(payload->>'uniqueId',payload->>'unique_id') IN ('m_host','host')
 AND lower(payload->>'source') IN ('01','perceptual')
 AND coalesce(payload->>'appid',payload->>'appId') IN ($2,$3)
 AND nullif(coalesce(payload->>'propertyId',payload->>'property_id'),'') IS NOT NULL`, columns, app, systemApp)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	fields := []string{}
	for rows.Next() {
		var name string
		if err = rows.Scan(&name); err != nil {
			return nil, err
		}
		switch name {
		case "id", "appid", "appId", "host_name", "host_innerip", "group_id", "group_name", "created_by", "created_date", "last_updated_by", "last_updated_date":
			continue
		}
		fields = append(fields, name)
	}
	return fields, rows.Err()
}

func applyHostIntelligence(row doc, data map[string]any, fields []string) {
	for _, key := range fields {
		if value, ok := data[key]; ok {
			row[key] = value
		}
	}
	for _, key := range []string{"enterprise_id", "region_code", "security_area"} {
		if value, ok := data[key].(string); ok && value != "" {
			row[key] = value
		}
	}
	for source, target := range map[string]string{"cpu_core": "cpu", "memory_size": "memory_size"} {
		if value := data[source]; value != nil {
			row[target] = fmt.Sprint(value)
		}
	}
}
