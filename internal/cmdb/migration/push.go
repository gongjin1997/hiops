package migration

import (
	"context"
	"database/sql"
	"hiops/internal/cmdb/catalog"
	"hiops/internal/cmdb/collect"
	"hiops/internal/cmdb/host"
	"net/http"
	"strings"
)

func pushMigratedHost(ctx context.Context, tx *sql.Tx, app, actor string, input catalog.Doc) (bool, error) {
	hostname, address := input.Str("host_name"), input.Str("host_innerip")
	if !catalog.HasText(hostname) || !catalog.HasText(address) {
		return false, catalog.Invalid("缺少主机名、主机ip或者格式不正确!")
	}
	if input.Str("appid") != "" && input.Str("appid") != app {
		return false, catalog.Invalid("主机所属应用与当前应用不匹配")
	}
	data := catalog.Doc{"host_name": hostname, "host_innerip": address, "appid": app}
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
	identity := []string{input.Str("enterprise"), input.Str("region_code"), input.Str("security_area")}
	if identity[0] != "" || identity[1] != "" || identity[2] != "" {
		if identity[0] == "" || identity[1] == "" || identity[2] == "" {
			return false, catalog.Invalid("缺少企业、区域、安全域或者格式不正确!")
		}
		area, err := migrationArea(ctx, tx, app, identity)
		if err != nil {
			return false, err
		}
		if area == nil {
			return false, catalog.Invalid("企业、区域、安全域匹配不上!")
		}
		data["group_id"], data["group_name"] = area["inst_id"], area["obj_name"]
	}
	current, err := host.FindHostMatch(ctx, tx, app, hostname, address)
	if err != nil {
		return false, err
	}
	if current == nil {
		_, err := host.SaveManagedHost(ctx, tx, app, actor, data)
		return err == nil, err
	}
	if current.Str("host_name") != hostname || current.Str("host_innerip") != address {
		return false, catalog.Invalid("The host(host_name or host_innerip) already exists!")
	}
	data["id"] = current["id"]
	_, err = host.UpdateManagedHost(ctx, tx, app, actor, data, false)
	return false, err
}

func (s service) MigrationPush(w http.ResponseWriter, r *http.Request) {
	catalog.AssetHandler(w, r, func(body catalog.Doc) (catalog.Result, error) {
		value, exists := body["data"]
		if !exists {
			return catalog.Success(nil), nil
		}
		raw, ok := value.([]any)
		if !ok {
			return catalog.Result{}, catalog.Invalid("同步主机列表无效")
		}
		var pushedNames []string
		out, err := catalog.AssetWriteDB(s.DB, r, func(ctx context.Context, tx *sql.Tx, app, actor string) (catalog.Result, error) {
			names := make([]string, 0, len(raw))
			for _, value := range raw {
				input, ok := value.(map[string]any)
				if !ok {
					continue
				}
				_, err := pushMigratedHost(ctx, tx, app, actor, input)
				// The released receiver continues with the next item on a
				// validation failure. Database faults abort the batch.
				if err != nil && !catalog.IsBusinessError(err) {
					return catalog.Result{}, err
				}
				if err == nil {
					name := catalog.Doc(input).Str("host_name")
					names = append(names, name)
					pushedNames = append(pushedNames, name)
				}
			}
			if project := r.PathValue("project"); project != "" && len(names) != 0 {
				if _, err := collect.RefreshAssetHosts(ctx, tx, project, app, actor, names); err != nil {
					return catalog.Result{}, err
				}
			}
			return catalog.Success(nil), nil
		})
		if err == nil {
			s.Collector.RefreshSaltHosts(r, pushedNames)
		}
		return out, err
	})
}
