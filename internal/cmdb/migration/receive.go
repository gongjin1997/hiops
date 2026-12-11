package migration

import (
	"context"
	"database/sql"
	"hiops/internal/cmdb/catalog"
	"net/http"
	"strings"
)

func migrationSource(ctx context.Context, tx *sql.Tx, model, app, identity, parent string) (catalog.Doc, error) {
	if catalog.IsMasterDataModel(model) {
		return catalog.FindMasterDataNode(ctx, tx, model, app, identity, parent)
	}
	p := catalog.Where(catalog.InstanceKind(model))
	p.Match("appid", app)
	p.Optional("belong", parent)
	p.Add("(payload->>'inst_id'=? OR payload->>'account_id'=? OR payload->>'obj_name'=?)", identity)
	rows, err := catalog.Many(ctx, tx, p, "seq", 2, 0)
	if err != nil || len(rows) != 1 {
		return nil, err
	}
	return rows[0], nil
}

func migrationArea(ctx context.Context, tx *sql.Tx, app string, fields []string) (catalog.Doc, error) {
	parent := ""
	var row catalog.Doc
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

func migrationTarget(ctx context.Context, tx *sql.Tx, app string, in catalog.Doc) (string, catalog.Doc, string, error) {
	fields := strings.Split(in.Str("value"), "/")
	for i := range fields {
		fields[i] = strings.TrimSpace(fields[i])
	}
	switch in.Str("type") {
	case "host":
		if len(fields) != 2 || fields[0] == "" || fields[1] == "" {
			return "", nil, "缺少主机名、主机ip或者格式不正确!", nil
		}
		p := catalog.Where(catalog.HostKind)
		p.Match("appid", app)
		p.Match("host_name", fields[0])
		p.Match("host_innerip", fields[1])
		row, err := catalog.First(ctx, tx, p)
		return catalog.HostKind, row, "主机不存在!", err
	case "security_area":
		if len(fields) != 3 || fields[0] == "" || fields[1] == "" || fields[2] == "" {
			return "", nil, "缺少企业、区域、安全域或者格式不正确!", nil
		}
		row, err := migrationArea(ctx, tx, app, fields)
		return catalog.InstanceKind("m_security_area"), row, "企业、区域、安全域匹配不上!", err
	default:
		return "", nil, "", nil
	}
}

func (s service) MigrationReceive(w http.ResponseWriter, r *http.Request) {
	var input []catalog.Doc
	if err := catalog.DecodeJSON(w, r, &input); err != nil || input == nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	out, err := catalog.AssetWriteDB(s.DB, r, func(ctx context.Context, tx *sql.Tx, app, actor string) (catalog.Result, error) {
		failures := []catalog.Doc{}
		for _, item := range input {
			kind, target, missing, err := migrationTarget(ctx, tx, app, item)
			if err != nil {
				return catalog.Result{}, err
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
			if kind == catalog.InstanceKind("m_security_area") {
				if err := catalog.UpdateMasterDataNodeProps(ctx, tx, app, target.Str("inst_id"), properties); err != nil {
					return catalog.Result{}, err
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
			catalog.AssetChanges(target, actor, false)
			if err := catalog.Persist(ctx, tx, kind, target, true); err != nil {
				return catalog.Result{}, err
			}
		}
		return catalog.Success(failures), nil
	})
	if err != nil {
		out = catalog.Failure(err)
	}
	catalog.WriteJSON(w, r, out)
}
