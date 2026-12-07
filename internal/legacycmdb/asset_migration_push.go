package legacycmdb

import (
	"context"
	"database/sql"
	"net/http"
	"strings"
)

func pushMigratedHost(ctx context.Context, tx *sql.Tx, app, actor string, input doc) (bool, error) {
	hostname, address := input.str("host_name"), input.str("host_innerip")
	if !hasText(hostname) || !hasText(address) {
		return false, invalid("缺少主机名、主机ip或者格式不正确!")
	}
	if input.str("appid") != "" && input.str("appid") != app {
		return false, invalid("主机所属应用与当前应用不匹配")
	}
	data := doc{"host_name": hostname, "host_innerip": address, "appid": app}
	for key, val := range input {
		switch key {
		case "id", "appid", "created_by", "created_date", "last_updated_by", "last_updated_date",
			"enterprise", "region_code", "security_area", "group_id", "group_name":
			continue
		}
		if val != nil && !strings.HasPrefix(key, "_") {
			data[key] = val
		}
	}
	identity := []string{input.str("enterprise"), input.str("region_code"), input.str("security_area")}
	if identity[0] != "" || identity[1] != "" || identity[2] != "" {
		if identity[0] == "" || identity[1] == "" || identity[2] == "" {
			return false, invalid("缺少企业、区域、安全域或者格式不正确!")
		}
		area, err := migrationArea(ctx, tx, app, identity)
		if err != nil {
			return false, err
		}
		if area == nil {
			return false, invalid("企业、区域、安全域匹配不上!")
		}
		data["group_id"], data["group_name"] = area["inst_id"], area["obj_name"]
	}
	current, err := findHostMatch(ctx, tx, app, hostname, address)
	if err != nil {
		return false, err
	}
	if current == nil {
		_, err := saveManagedHost(ctx, tx, app, actor, data)
		return err == nil, err
	}
	if current.str("host_name") != hostname || current.str("host_innerip") != address {
		return false, invalid("The host(host_name or host_innerip) already exists!")
	}
	data["id"] = current["id"]
	_, err = updateManagedHost(ctx, tx, app, actor, data, false)
	return false, err
}

func (s service) migrationPush(w http.ResponseWriter, r *http.Request) {
	assetHandler(s, w, r, func(body doc) (result, error) {
		value, exists := body["data"]
		if !exists {
			return success(nil), nil
		}
		raw, ok := value.([]any)
		if !ok {
			return result{}, invalid("同步主机列表无效")
		}
		var newHosts, pushedNames []string
		out, err := assetWrite(s, r, func(ctx context.Context, tx *sql.Tx, app, actor string) (result, error) {
			names := make([]string, 0, len(raw))
			for _, value := range raw {
				input, ok := value.(map[string]any)
				if !ok {
					continue
				}
				created, err := pushMigratedHost(ctx, tx, app, actor, input)
				// The released receiver continues with the next item on a
				// validation failure. Database faults abort the batch.
				if err != nil && !IsBusinessError(err) {
					return result{}, err
				}
				if err == nil {
					name := doc(input).str("host_name")
					names = append(names, name)
					pushedNames = append(pushedNames, name)
					if created {
						newHosts = append(newHosts, name)
					}
				}
			}
			if project := r.PathValue("project"); project != "" && len(names) != 0 {
				if _, err := refreshAssetHosts(ctx, tx, project, app, actor, names); err != nil {
					return result{}, err
				}
			}
			return success(nil), nil
		})
		if err == nil {
			s.refreshReportedHostPerception(r, newHosts)
			s.refreshSaltHosts(r, pushedNames)
		}
		return out, err
	})
}
