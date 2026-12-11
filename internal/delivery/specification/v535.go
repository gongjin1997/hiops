package specification

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"hiops/internal/delivery/preparation"
	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
)

const (
	SpecificationHistoryPrefix = httpx.LegacyPrefix + "/model/api/deploy/specification/history"
	ExpansionPrefix            = httpx.LegacyPrefix + "/model/api/deploy/expansion"
	HistoryTable               = "delivery_specification_histories"
	defaultSpecificationType   = "默认规格"
)

func (s service) registerSpecificationV535(mux *http.ServeMux, wrap func(http.Handler) http.Handler, opts wire.Options) {
	// 1.9.13.535 changed /view from POST to GET; keep legacy POST intact and mount GET as well.
	wire.MountExact(mux, wrap, http.MethodGet, SpecificationPrefix+"/view", s.viewSpecificationsV535)
	wire.MountExact(mux, wrap, http.MethodPost, SpecificationPrefix+"/change/specification", s.changeSpecificationType)
	wire.MountExact(mux, wrap, http.MethodPost, SpecificationPrefix+"/saveas/specification", s.saveAsSpecificationType)
	wire.MountExact(mux, wrap, http.MethodDelete, SpecificationPrefix+"/delete/specification", s.deleteSpecificationType)
	wire.MountExact(mux, wrap, http.MethodGet, SpecificationHistoryPrefix, s.querySpecificationHistory)
	wire.MountExact(mux, wrap, http.MethodGet, SpecificationHistoryPrefix+"/mapping/prev", s.prevSpecificationByMapping)
	wire.MountExact(mux, wrap, http.MethodGet, ExpansionPrefix+"/iac/template/query", s.queryExpansionIACTemplates)
}

func V535Enabled(ctx context.Context, tx *sql.Tx) bool {
	var ok bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM information_schema.columns
 WHERE table_schema=current_schema() AND table_name=$1 AND column_name='specification_type'
)`, Table).Scan(&ok); err != nil {
		return false
	}
	return ok
}

func HistoryTableExists(ctx context.Context, tx *sql.Tx) bool {
	var ok bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM information_schema.tables
 WHERE table_schema=current_schema() AND table_name=$1
)`, HistoryTable).Scan(&ok); err != nil {
		return false
	}
	return ok
}

func RecordHistory(ctx context.Context, tx *sql.Tx, sourceID, historyID, historyType, operator string) error {
	if sourceID == "" || historyType == "" || !HistoryTableExists(ctx, tx) {
		return nil
	}
	rows, err := Rows(ctx, tx, " WHERE id=$1", sourceID)
	if err != nil || len(rows) == 0 {
		return err
	}
	row := rows[0]
	id, err := wire.NewID()
	if err != nil {
		return err
	}
	if historyID == "" {
		historyID = id
	}
	specType := row.specType
	if specType == "" {
		specType = defaultSpecificationType
	}
	enableTag := row.enableTag
	if enableTag == "" {
		enableTag = "1"
	}
	createdBy := row.creator.String
	if createdBy == "" {
		createdBy = operator
	}
	updatedBy := operator
	if updatedBy == "" {
		updatedBy = row.editor.String
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO `+HistoryTable+` (
 id,source_id,project_id,history_id,history_type,service_name,app_id,template_match,parameter_name,
 cpu_apply,cpu_limit,memory_apply,memory_limit,node_apply,enable_tag,specification_type,
 created_by,created_time,last_updated_by,last_updated_time,description
) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,clock_timestamp(),$18,clock_timestamp(),$19)`,
		id, sourceID, historyID, historyID, historyType, row.service, row.application.String, row.template.String, row.parameter,
		row.cpu, row.cpuLimit, row.memory, row.memoryLimit, row.nodes, enableTag, specType,
		createdBy, updatedBy, row.description.String)
	return err
}

func specTypeListByTemplate(ctx context.Context, tx *sql.Tx) (map[string][]string, error) {
	out := map[string][]string{}
	if !V535Enabled(ctx, tx) {
		return out, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT template_match, coalesce(nullif(specification_type,''),$1)
 FROM `+Table+` ORDER BY template_match, 2`, defaultSpecificationType)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var tm, st string
		if err := rows.Scan(&tm, &st); err != nil {
			return nil, err
		}
		out[tm] = append(out[tm], st)
	}
	return out, rows.Err()
}

func extractSpecActionParams(w http.ResponseWriter, r *http.Request) (templateMatch, specType string) {
	q := r.URL.Query()
	templateMatch = strings.TrimSpace(q.Get("templateMatch"))
	specType = strings.TrimSpace(q.Get("specificationType"))
	if templateMatch != "" && specType != "" {
		return templateMatch, specType
	}
	if r.Body != nil && r.Body != http.NoBody && r.ContentLength != 0 {
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
		if err == nil && len(strings.TrimSpace(string(raw))) > 0 {
			var body map[string]any
			if json.Unmarshal(raw, &body) == nil {
				if templateMatch == "" {
					templateMatch = strings.TrimSpace(wire.Str(body["templateMatch"]))
				}
				if specType == "" {
					specType = strings.TrimSpace(wire.Str(body["specificationType"]))
				}
			}
		}
	}
	return templateMatch, specType
}

func (s service) viewSpecificationsV535(w http.ResponseWriter, r *http.Request) {
	templateMatch := strings.TrimSpace(r.URL.Query().Get("templateMatch"))
	if templateMatch == "" {
		wire.Write(w, r, wire.Bad("templateMatch不能为空"))
		return
	}
	preparation.WriteTx(s.Service, w, r, func(tx *sql.Tx) (wire.Result, error) {
		suffix := " WHERE template_match=$1 ORDER BY parameter_name,id"
		if V535Enabled(r.Context(), tx) {
			suffix = " WHERE template_match=$1 AND enable_tag='1' ORDER BY parameter_name,id"
		}
		rows, err := Rows(r.Context(), tx, suffix, templateMatch)
		if err != nil {
			return wire.Result{}, err
		}
		values := make([]wire.Object, 0, len(rows)*5)
		for _, row := range rows {
			values = append(values, row.Parameters()...)
		}
		return wire.Result{Code: "200", Message: "查询成功", Data: values}, nil
	})
}

func (s service) changeSpecificationType(w http.ResponseWriter, r *http.Request) {
	templateMatch, specType := extractSpecActionParams(w, r)
	if templateMatch == "" {
		wire.Write(w, r, wire.Bad("服务模板不能为空"))
		return
	}
	if specType == "" {
		wire.Write(w, r, wire.Bad("规格类型不能为空"))
		return
	}
	preparation.WriteTx(s.Service, w, r, func(tx *sql.Tx) (wire.Result, error) {
		ctx := r.Context()
		if !V535Enabled(ctx, tx) {
			return wire.Bad("当前环境尚未启用多规格切换"), nil
		}
		if err := preparation.LockCatalog(ctx, tx); err != nil {
			return wire.Result{}, err
		}
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM `+Table+
			` WHERE template_match=$1 AND specification_type=$2`, templateMatch, specType).Scan(&count); err != nil {
			return wire.Result{}, err
		}
		if count == 0 {
			return wire.Bad("不能切换到空规格"), nil
		}
		if _, err := tx.ExecContext(ctx, `UPDATE `+Table+` SET enable_tag='0',last_updated_by=coalesce(nullif($2,''),last_updated_by),last_updated_time=clock_timestamp() WHERE template_match=$1`,
			templateMatch, wire.Actor(r)); err != nil {
			return wire.Result{}, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE `+Table+` SET enable_tag='1',last_updated_by=coalesce(nullif($3,''),last_updated_by),last_updated_time=clock_timestamp() WHERE template_match=$1 AND specification_type=$2`,
			templateMatch, specType, wire.Actor(r)); err != nil {
			return wire.Result{}, err
		}
		return wire.Success(nil), nil
	})
}

func (s service) saveAsSpecificationType(w http.ResponseWriter, r *http.Request) {
	templateMatch, specType := extractSpecActionParams(w, r)
	if templateMatch == "" {
		wire.Write(w, r, wire.Bad("服务模板不能为空"))
		return
	}
	if specType == "" {
		wire.Write(w, r, wire.Bad("规格类型不能为空"))
		return
	}
	preparation.WriteTx(s.Service, w, r, func(tx *sql.Tx) (wire.Result, error) {
		ctx := r.Context()
		if !V535Enabled(ctx, tx) {
			return wire.Bad("当前环境尚未启用多规格另存"), nil
		}
		if err := preparation.LockCatalog(ctx, tx); err != nil {
			return wire.Result{}, err
		}
		allRows, err := Rows(ctx, tx, " WHERE template_match=$1 ORDER BY id", templateMatch)
		if err != nil {
			return wire.Result{}, err
		}
		if len(allRows) == 0 {
			return wire.Bad("服务下无任何规格类型参数信息，不能另存"), nil
		}
		var enabled []Row
		for _, row := range allRows {
			if row.specType == specType {
				return wire.Bad("服务下已存在该规格类型，不能另存为"), nil
			}
			if row.enableTag == "1" {
				enabled = append(enabled, row)
			}
		}
		if len(enabled) == 0 {
			return wire.Bad("服务下无任何生效规格参数信息，不能另存"), nil
		}
		historyID, err := wire.NewID()
		if err != nil {
			return wire.SystemError(), nil
		}
		op := wire.Actor(r)
		for _, src := range enabled {
			newID, err := wire.NewID()
			if err != nil {
				return wire.SystemError(), nil
			}
			_, err = tx.ExecContext(ctx, `INSERT INTO `+Table+` (
 id,created_by,last_updated_by,service_name,app_id,template_match,parameter_name,
 cpu_apply,cpu_limit,memory_apply,memory_limit,node_apply,description,enable_tag,specification_type,
 created_time,last_updated_time
) VALUES($1,$2,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,'0',$13,clock_timestamp(),clock_timestamp())`,
				newID, op, src.service, src.application.String, src.template.String, src.parameter,
				src.cpu, src.cpuLimit, src.memory, src.memoryLimit, src.nodes, src.description.String, specType)
			if err != nil {
				return wire.Result{}, err
			}
			if err := RecordHistory(ctx, tx, newID, historyID, "saveas", op); err != nil {
				return wire.Result{}, err
			}
		}
		return wire.Success(nil), nil
	})
}

func (s service) deleteSpecificationType(w http.ResponseWriter, r *http.Request) {
	templateMatch, specType := extractSpecActionParams(w, r)
	if templateMatch == "" {
		wire.Write(w, r, wire.Bad("服务模板不能为空"))
		return
	}
	if specType == "" {
		wire.Write(w, r, wire.Bad("规格类型不能为空"))
		return
	}
	preparation.WriteTx(s.Service, w, r, func(tx *sql.Tx) (wire.Result, error) {
		ctx := r.Context()
		if !V535Enabled(ctx, tx) {
			return wire.Bad("当前环境尚未启用多规格删除"), nil
		}
		if err := preparation.LockCatalog(ctx, tx); err != nil {
			return wire.Result{}, err
		}
		rows, err := Rows(ctx, tx, " WHERE template_match=$1 AND specification_type=$2 ORDER BY id", templateMatch, specType)
		if err != nil {
			return wire.Result{}, err
		}
		if len(rows) == 0 {
			return wire.Bad("服务下不存在此规格参数信息"), nil
		}
		for _, row := range rows {
			if row.enableTag == "1" {
				return wire.Bad("不允许删除生效规格信息"), nil
			}
		}
		historyID, err := wire.NewID()
		if err != nil {
			return wire.SystemError(), nil
		}
		op := wire.Actor(r)
		for _, row := range rows {
			if err := RecordHistory(ctx, tx, row.ID, historyID, "delete_type", op); err != nil {
				return wire.Result{}, err
			}
			if _, err := tx.ExecContext(ctx, "DELETE FROM "+Table+" WHERE id=$1", row.ID); err != nil {
				return wire.Result{}, err
			}
		}
		return wire.Success(nil), nil
	})
}

func (s service) querySpecificationHistory(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	pageNum, err1 := strconv.Atoi(strings.TrimSpace(q.Get("pageNum")))
	pageSize, err2 := strconv.Atoi(strings.TrimSpace(q.Get("pageSize")))
	if err1 != nil || pageNum < 1 {
		wire.Write(w, r, wire.Bad("pageNum不能为空"))
		return
	}
	if err2 != nil || pageSize < 1 {
		wire.Write(w, r, wire.Bad("pageSize不能为空"))
		return
	}
	if pageSize > 200 {
		pageSize = 200
	}
	preparation.WriteTx(s.Service, w, r, func(tx *sql.Tx) (wire.Result, error) {
		ctx := r.Context()
		if !HistoryTableExists(ctx, tx) {
			return wire.Success(wire.Object{"list": []wire.Object{}, "total": 0, "pageNum": pageNum, "pageSize": pageSize}), nil
		}
		where := " WHERE true"
		var args []any
		for _, f := range []struct{ col, param string }{
			{"template_match", "templateMatch"},
			{"service_name", "serviceName"},
			{"project_id", "projectId"},
			{"history_type", "historyType"},
			{"specification_type", "specificationType"},
			{"parameter_name", "parameterName"},
		} {
			if v := strings.TrimSpace(q.Get(f.param)); v != "" {
				args = append(args, v)
				where += fmt.Sprintf(" AND %s=$%d", f.col, len(args))
			}
		}
		if kw := strings.TrimSpace(q.Get("keyword")); kw != "" {
			args = append(args, "%"+kw+"%")
			where += fmt.Sprintf(" AND (service_name ILIKE $%[1]d OR template_match ILIKE $%[1]d OR parameter_name ILIKE $%[1]d OR specification_type ILIKE $%[1]d)", len(args))
		}
		var total int64
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM "+HistoryTable+where, args...).Scan(&total); err != nil {
			return wire.Result{}, err
		}
		offset := (pageNum - 1) * pageSize
		listArgs := append(append([]any(nil), args...), pageSize, offset)
		query := fmt.Sprintf(`SELECT id,source_id,project_id,history_id,history_type,service_name,app_id,template_match,parameter_name,
 cpu_apply,cpu_limit,memory_apply,memory_limit,node_apply,enable_tag,specification_type,
 created_by,created_time,last_updated_by,last_updated_time,description
 FROM %s %s ORDER BY created_time DESC, id DESC LIMIT $%d OFFSET $%d`,
			HistoryTable, where, len(args)+1, len(args)+2)
		rows, err := tx.QueryContext(ctx, query, listArgs...)
		if err != nil {
			return wire.Result{}, err
		}
		defer rows.Close()
		list := make([]wire.Object, 0)
		for rows.Next() {
			var id, sourceID, projectID, historyID, historyType, serviceName, appID, templateMatch, parameterName string
			var cpuApply, cpuLimit, memApply, memLimit, enableTag, specType, createdBy, updatedBy, desc string
			var nodeApply int64
			var createdTime, updatedTime *time.Time
			if err := rows.Scan(&id, &sourceID, &projectID, &historyID, &historyType, &serviceName, &appID, &templateMatch, &parameterName,
				&cpuApply, &cpuLimit, &memApply, &memLimit, &nodeApply, &enableTag, &specType,
				&createdBy, &createdTime, &updatedBy, &updatedTime, &desc); err != nil {
				return wire.Result{}, err
			}
			list = append(list, wire.Object{
				"id": id, "sourceId": sourceID, "projectId": projectID, "historyId": historyID, "historyType": historyType,
				"serviceName": serviceName, "appId": appID, "templateMatch": templateMatch, "parameterName": parameterName,
				"cpuApply": cpuApply, "cpuLimit": cpuLimit, "memoryApply": memApply, "memoryLimit": memLimit,
				"nodeApply": nodeApply, "enableTag": enableTag, "specificationType": specType,
				"createdBy": createdBy, "createdTime": wire.Date(createdTime), "lastUpdatedBy": updatedBy, "lastUpdatedTime": wire.Date(updatedTime),
				"description": desc,
			})
		}
		if err := rows.Err(); err != nil {
			return wire.Result{}, err
		}
		return wire.Success(wire.Object{"list": list, "total": total, "pageNum": pageNum, "pageSize": pageSize}), nil
	})
}

func (s service) prevSpecificationByMapping(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	rawMappings := strings.TrimSpace(q.Get("mapping"))
	if rawMappings == "" {
		wire.Write(w, r, wire.Bad("mapping不能为空"))
		return
	}
	projectID := strings.TrimSpace(q.Get("projectId"))
	parts := strings.Split(rawMappings, ",")
	mappings := make([]string, 0, len(parts))
	seen := map[string]bool{}
	for _, p := range parts {
		m := strings.TrimSpace(p)
		if m != "" && !seen[m] {
			seen[m] = true
			mappings = append(mappings, m)
		}
	}
	preparation.WriteTx(s.Service, w, r, func(tx *sql.Tx) (wire.Result, error) {
		ctx := r.Context()
		out := wire.Object{}
		allList := make([]wire.Object, 0)
		sumList := make([]wire.Object, 0, len(mappings))
		hasHistory := HistoryTableExists(ctx, tx)
		for _, m := range mappings {
			items := make([]wire.Object, 0)
			if hasHistory {
				var rows *sql.Rows
				var err error
				if projectID != "" {
					rows, err = tx.QueryContext(ctx, `SELECT id,service_name,app_id,template_match,parameter_name,cpu_apply,cpu_limit,memory_apply,memory_limit,node_apply,enable_tag,specification_type,history_type,created_time
 FROM `+HistoryTable+` WHERE template_match=$1 AND project_id=$2 ORDER BY created_time DESC,id DESC LIMIT 50`, m, projectID)
				} else {
					rows, err = tx.QueryContext(ctx, `SELECT id,service_name,app_id,template_match,parameter_name,cpu_apply,cpu_limit,memory_apply,memory_limit,node_apply,enable_tag,specification_type,history_type,created_time
 FROM `+HistoryTable+` WHERE template_match=$1 ORDER BY created_time DESC,id DESC LIMIT 50`, m)
				}
				if err != nil {
					return wire.Result{}, err
				}
				for rows.Next() {
					var id, svc, appID, tm, param, ca, cl, ma, ml, et, st, ht string
					var na int64
					var ct *time.Time
					if err := rows.Scan(&id, &svc, &appID, &tm, &param, &ca, &cl, &ma, &ml, &na, &et, &st, &ht, &ct); err != nil {
						rows.Close()
						return wire.Result{}, err
					}
					items = append(items, wire.Object{
						"id": id, "serviceName": svc, "appId": appID, "templateMatch": tm, "parameterName": param,
						"cpuApply": ca, "cpuLimit": cl, "memoryApply": ma, "memoryLimit": ml, "nodeApply": na,
						"enableTag": et, "specificationType": st, "historyType": ht, "createdTime": wire.Date(ct),
					})
				}
				if err := rows.Err(); err != nil {
					rows.Close()
					return wire.Result{}, err
				}
				rows.Close()
			}
			// Fallback to current enabled specifications if no history snapshot exists yet.
			if len(items) == 0 {
				specRows, err := Rows(ctx, tx, " WHERE template_match=$1 ORDER BY parameter_name,id", m)
				if err != nil {
					return wire.Result{}, err
				}
				for _, sr := range specRows {
					items = append(items, sr.payload())
				}
			}
			out[m] = items
			allList = append(allList, items...)
			var totalNodes int64
			var svcName string
			for _, it := range items {
				if svcName == "" {
					svcName = wire.Str(it["serviceName"])
				}
				switch n := it["nodeApply"].(type) {
				case int64:
					totalNodes += n
				case int:
					totalNodes += int64(n)
				case float64:
					totalNodes += int64(n)
				}
			}
			sumList = append(sumList, wire.Object{
				"templateMatch": m,
				"serviceName":   svcName,
				"itemCount":     len(items),
				"nodeApplySum":  totalNodes,
				"source":        "local-history",
			})
		}
		out["list"] = allList
		out["sum"] = sumList
		return wire.Success(out), nil
	})
}

func (s service) queryExpansionIACTemplates(w http.ResponseWriter, r *http.Request) {
	nameStrs := strings.TrimSpace(r.URL.Query().Get("nameStrs"))
	var names []string
	if nameStrs != "" {
		for _, part := range strings.Split(nameStrs, ",") {
			if n := strings.TrimSpace(part); n != "" {
				names = append(names, n)
			}
		}
	}
	preparation.WriteTx(s.Service, w, r, func(tx *sql.Tx) (wire.Result, error) {
		ctx := r.Context()
		results := make([]wire.Object, 0)
		seen := map[string]bool{}
		addEntry := func(name, serviceName, appID, templateMatch, source string) {
			key := name + "|" + templateMatch
			if name == "" || seen[key] {
				return
			}
			seen[key] = true
			results = append(results, wire.Object{
				"templateName":  name,
				"serviceName":   serviceName,
				"appId":         appID,
				"templateMatch": templateMatch,
				"source":        source,
			})
		}
		matchFilter := func(candidate string) bool {
			if len(names) == 0 {
				return true
			}
			lc := strings.ToLower(candidate)
			for _, want := range names {
				if strings.Contains(lc, strings.ToLower(want)) {
					return true
				}
			}
			return false
		}
		// 1. Match against registered deploy service catalog entries.
		rows, err := tx.QueryContext(ctx, `SELECT service_name,app_id,template_match FROM `+preparation.CatalogTable+` ORDER BY service_name,template_match`)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return wire.Result{}, err
		}
		if rows != nil {
			for rows.Next() {
				var svc, appID, tm string
				if err := rows.Scan(&svc, &appID, &tm); err != nil {
					rows.Close()
					return wire.Result{}, err
				}
				if matchFilter(tm) || matchFilter(svc) {
					addEntry(tm, svc, appID, tm, "service_catalog")
				}
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return wire.Result{}, err
			}
			rows.Close()
		}
		// 2. Match against IaC / component templates stored in deployment template tables when present.
		var hasDocTable bool
		_ = tx.QueryRowContext(ctx, `SELECT to_regclass('deploy_templates') IS NOT NULL AND to_regclass('deploy_template_versions') IS NOT NULL`).Scan(&hasDocTable)
		if hasDocTable {
			docRows, err := tx.QueryContext(ctx, `SELECT name, app_id, fam FROM (
 SELECT coalesce(payload->>'name', payload->>'amName', id) AS name, coalesce(payload->>'appId','') AS app_id, family AS fam, seq
 FROM deploy_templates
 WHERE family = 'ops_component_template_t'
   AND coalesce(payload->>'status','') <> '已停用'
   AND coalesce((payload->>'disabled')::boolean, false) = false
 UNION ALL
 SELECT coalesce(payload->>'name', payload->>'amName', id) AS name, coalesce(payload->>'appId','') AS app_id, 'dp_appmodel_new_t' AS fam, seq
 FROM deploy_template_versions
 WHERE coalesce(payload->>'status','') <> '已停用'
   AND coalesce((payload->>'disabled')::boolean, false) = false
) t ORDER BY seq DESC LIMIT 200`)
			if err != nil {
				return wire.Result{}, err
			}
			for docRows.Next() {
				var name, appID, fam string
				if err := docRows.Scan(&name, &appID, &fam); err != nil {
					docRows.Close()
					return wire.Result{}, err
				}
				if matchFilter(name) {
					addEntry(name, "", appID, name, fam)
				}
			}
			if err := docRows.Err(); err != nil {
				docRows.Close()
				return wire.Result{}, err
			}
			docRows.Close()
		}
		sort.SliceStable(results, func(i, j int) bool {
			return wire.Str(results[i]["templateName"]) < wire.Str(results[j]["templateName"])
		})
		return wire.Success(results), nil
	})
}
