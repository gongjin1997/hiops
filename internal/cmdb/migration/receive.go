package migration

import (
	"context"
	"database/sql"
	"net/http"
	"strings"
)

func migrationSource(ctx context.Context, tx *sql.Tx, model, app, identity, parent string) (doc, error) {
	if isMasterDataModel(model) {
		return findMasterDataNode(ctx, tx, model, app, identity, parent)
	}
	p := where(instanceKind(model))
	p.Match("appid", app)
	p.Optional("belong", parent)
	p.Add("(payload->>'inst_id'=? OR payload->>'account_id'=? OR payload->>'obj_name'=?)", identity)
	rows, err := many(ctx, tx, p, "seq", 2, 0)
	if err != nil || len(rows) != 1 {
		return nil, err
	}
	return rows[0], nil
}

func migrationArea(ctx context.Context, tx *sql.Tx, app string, fields []string) (doc, error) {
	parent := ""
	var row doc
	for i, model := range []string{"m_tenant", "m_region", "m_security_area"} {
		var err error
		row, err = migrationSource(ctx, tx, model, app, fields[i], parent)
		if err != nil || row == nil {
			return nil, err
		}
		parent = row.Str("inst_id")
		if parent == "" {
			return nil, nil
		}
	}
	return row, nil
}

func migrationTarget(ctx context.Context, tx *sql.Tx, app string, in doc) (string, doc, string, error) {
	fields := strings.Split(in.Str("value"), "/")
	for i := range fields {
		fields[i] = strings.TrimSpace(fields[i])
	}
	switch in.Str("type") {
	case "host":
		if len(fields) != 2 || fields[0] == "" || fields[1] == "" {
			return "", nil, "缺少主机名、主机ip或者格式不正确!", nil
		}
		p := where(hostKind)
		p.Match("appid", app)
		p.Match("host_name", fields[0])
		p.Match("host_innerip", fields[1])
		row, err := first(ctx, tx, p)
		return hostKind, row, "主机不存在!", err
	case "security_area":
		if len(fields) != 3 || fields[0] == "" || fields[1] == "" || fields[2] == "" {
			return "", nil, "缺少企业、区域、安全域或者格式不正确!", nil
		}
		row, err := migrationArea(ctx, tx, app, fields)
		return instanceKind("m_security_area"), row, "企业、区域、安全域匹配不上!", err
	default:
		return "", nil, "", nil
	}
}

func (s service) migrationReceive(w http.ResponseWriter, r *http.Request) {
	var input []doc
	if err := decodeJSON(w, r, &input); err != nil || input == nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	out, err := assetWrite(s, r, func(ctx context.Context, tx *sql.Tx, app, actor string) (result, error) {
		failures := []doc{}
		for _, item := range input {
			kind, target, missing, err := migrationTarget(ctx, tx, app, item)
			if err != nil {
				return result{}, err
			}
			if missing == "" {
				continue
			}
			properties, ok := item["properties"].(map[string]any)
			switch {
			case target == nil:
				item["error"] = missing
				failures = append(failures, item)
				continue
			case !ok:
				item["error"] = "迁移属性格式不正确!"
				failures = append(failures, item)
				continue
			}
			if kind == instanceKind("m_security_area") {
				if err := updateMasterDataNodeProps(ctx, tx, app, target.Str("inst_id"), properties); err != nil {
					return result{}, err
				}
				continue
			}
			for key, value := range properties {
				switch key {
				case "id", "appid", "model_id", "inst_id", "host_name", "host_innerip", "belong",
					"created_by", "created_date", "last_updated_by", "last_updated_date":
					continue
				}
				if value != nil && !strings.HasPrefix(key, "_") {
					target[key] = value
				}
			}
			assetChanges(target, actor, false)
			if err := persist(ctx, tx, kind, target, true); err != nil {
				return result{}, err
			}
		}
		return success(failures), nil
	})
	if err != nil {
		out = failure(err)
	}
	writeJSON(w, r, out)
}
