package delivery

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

	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
	"hiops/internal/store"
)

const (
	SpecificationHistoryPrefix = httpx.LegacyPrefix + "/model/api/deploy/specification/history"
	ExpansionPrefix            = httpx.LegacyPrefix + "/model/api/deploy/expansion"
	specificationHistoryTable  = "deploy_specification_history"
	defaultSpecificationType   = "默认规格"
)

func (s service) registerSpecificationV535(mux *http.ServeMux, wrap func(http.Handler) http.Handler, opts Options) {
	// 1.9.13.535 changed /view from POST to GET; keep legacy POST intact and mount GET as well.
	mountExact(mux, wrap, http.MethodGet, SpecificationPrefix+"/view", s.viewSpecificationsV535)
	mountExact(mux, wrap, http.MethodPost, SpecificationPrefix+"/change/specification", s.changeSpecificationType)
	mountExact(mux, wrap, http.MethodPost, SpecificationPrefix+"/saveas/specification", s.saveAsSpecificationType)
	mountExact(mux, wrap, http.MethodDelete, SpecificationPrefix+"/delete/specification", s.deleteSpecificationType)
	mountExact(mux, wrap, http.MethodGet, SpecificationHistoryPrefix, s.querySpecificationHistory)
	mountExact(mux, wrap, http.MethodGet, SpecificationHistoryPrefix+"/mapping/prev", func(w http.ResponseWriter, r *http.Request) {
		s.prevSpecificationByMapping(w, r, opts)
	})
	mountExact(mux, wrap, http.MethodGet, ExpansionPrefix+"/iac/template/query", s.queryExpansionIACTemplates)
}

func specV535Enabled(ctx context.Context, tx *sql.Tx) bool {
	var ok bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM information_schema.columns
 WHERE table_schema=current_schema() AND table_name=$1 AND column_name='specification_type'
)`, specificationTable).Scan(&ok); err != nil {
		return false
	}
	return ok
}

func specHistoryTableExists(ctx context.Context, tx *sql.Tx) bool {
	var ok bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM information_schema.tables
 WHERE table_schema=current_schema() AND table_name=$1
)`, specificationHistoryTable).Scan(&ok); err != nil {
		return false
	}
	return ok
}

func recordSpecificationHistory(ctx context.Context, tx *sql.Tx, sourceID, historyID, historyType, operator string) error {
	if sourceID == "" || historyType == "" || !specHistoryTableExists(ctx, tx) {
		return nil
	}
	rows, err := specificationRows(ctx, tx, " WHERE id=$1", sourceID)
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
	_, err = tx.ExecContext(ctx, `INSERT INTO `+specificationHistoryTable+` (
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
	if !specV535Enabled(ctx, tx) {
		return out, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT template_match, coalesce(nullif(specification_type,''),$1)
 FROM `+specificationTable+` ORDER BY template_match, 2`, defaultSpecificationType)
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
					templateMatch = strings.TrimSpace(str(body["templateMatch"]))
				}
				if specType == "" {
					specType = strings.TrimSpace(str(body["specificationType"]))
				}
			}
		}
	}
	return templateMatch, specType
}

func (s service) viewSpecificationsV535(w http.ResponseWriter, r *http.Request) {
	templateMatch := strings.TrimSpace(r.URL.Query().Get("templateMatch"))
	if templateMatch == "" {
		wire.Write(w, r, bad("templateMatch不能为空"))
		return
	}
	writePreparationTx(s, w, r, func(tx *sql.Tx) (result, error) {
		suffix := " WHERE template_match=$1 ORDER BY parameter_name,id"
		if specV535Enabled(r.Context(), tx) {
			suffix = " WHERE template_match=$1 AND enable_tag='1' ORDER BY parameter_name,id"
		}
		rows, err := specificationRows(r.Context(), tx, suffix, templateMatch)
		if err != nil {
			return result{}, err
		}
		values := make([]object, 0, len(rows)*5)
		for _, row := range rows {
			values = append(values, row.parameters()...)
		}
		return result{Code: "200", Message: "查询成功", Data: values}, nil
	})
}

func (s service) changeSpecificationType(w http.ResponseWriter, r *http.Request) {
	templateMatch, specType := extractSpecActionParams(w, r)
	if templateMatch == "" {
		wire.Write(w, r, bad("服务模板不能为空"))
		return
	}
	if specType == "" {
		wire.Write(w, r, bad("规格类型不能为空"))
		return
	}
	writePreparationTx(s, w, r, func(tx *sql.Tx) (result, error) {
		ctx := r.Context()
		if !specV535Enabled(ctx, tx) {
			return bad("当前环境尚未启用多规格切换"), nil
		}
		if err := lockCatalog(ctx, tx); err != nil {
			return result{}, err
		}
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM `+specificationTable+
			` WHERE template_match=$1 AND specification_type=$2`, templateMatch, specType).Scan(&count); err != nil {
			return result{}, err
		}
		if count == 0 {
			return bad("不能切换到空规格"), nil
		}
		if _, err := tx.ExecContext(ctx, `UPDATE `+specificationTable+` SET enable_tag='0',last_updated_by=coalesce(nullif($2,''),last_updated_by),last_updated_time=clock_timestamp() WHERE template_match=$1`,
			templateMatch, actor(r)); err != nil {
			return result{}, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE `+specificationTable+` SET enable_tag='1',last_updated_by=coalesce(nullif($3,''),last_updated_by),last_updated_time=clock_timestamp() WHERE template_match=$1 AND specification_type=$2`,
			templateMatch, specType, actor(r)); err != nil {
			return result{}, err
		}
		return success(nil), nil
	})
}

func (s service) saveAsSpecificationType(w http.ResponseWriter, r *http.Request) {
	templateMatch, specType := extractSpecActionParams(w, r)
	if templateMatch == "" {
		wire.Write(w, r, bad("服务模板不能为空"))
		return
	}
	if specType == "" {
		wire.Write(w, r, bad("规格类型不能为空"))
		return
	}
	writePreparationTx(s, w, r, func(tx *sql.Tx) (result, error) {
		ctx := r.Context()
		if !specV535Enabled(ctx, tx) {
			return bad("当前环境尚未启用多规格另存"), nil
		}
		if err := lockCatalog(ctx, tx); err != nil {
			return result{}, err
		}
		allRows, err := specificationRows(ctx, tx, " WHERE template_match=$1 ORDER BY id", templateMatch)
		if err != nil {
			return result{}, err
		}
		if len(allRows) == 0 {
			return bad("服务下无任何规格类型参数信息，不能另存"), nil
		}
		var enabled []specificationRow
		for _, row := range allRows {
			if row.specType == specType {
				return bad("服务下已存在该规格类型，不能另存为"), nil
			}
			if row.enableTag == "1" {
				enabled = append(enabled, row)
			}
		}
		if len(enabled) == 0 {
			return bad("服务下无任何生效规格参数信息，不能另存"), nil
		}
		historyID, err := wire.NewID()
		if err != nil {
			return systemError(), nil
		}
		op := actor(r)
		for _, src := range enabled {
			newID, err := wire.NewID()
			if err != nil {
				return systemError(), nil
			}
			_, err = tx.ExecContext(ctx, `INSERT INTO `+specificationTable+` (
 id,created_by,last_updated_by,service_name,app_id,template_match,parameter_name,
 cpu_apply,cpu_limit,memory_apply,memory_limit,node_apply,description,enable_tag,specification_type,
 created_time,last_updated_time
) VALUES($1,$2,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,'0',$13,clock_timestamp(),clock_timestamp())`,
				newID, op, src.service, src.application.String, src.template.String, src.parameter,
				src.cpu, src.cpuLimit, src.memory, src.memoryLimit, src.nodes, src.description.String, specType)
			if err != nil {
				return result{}, err
			}
			if err := recordSpecificationHistory(ctx, tx, newID, historyID, "saveas", op); err != nil {
				return result{}, err
			}
		}
		return success(nil), nil
	})
}

func (s service) deleteSpecificationType(w http.ResponseWriter, r *http.Request) {
	templateMatch, specType := extractSpecActionParams(w, r)
	if templateMatch == "" {
		wire.Write(w, r, bad("服务模板不能为空"))
		return
	}
	if specType == "" {
		wire.Write(w, r, bad("规格类型不能为空"))
		return
	}
	writePreparationTx(s, w, r, func(tx *sql.Tx) (result, error) {
		ctx := r.Context()
		if !specV535Enabled(ctx, tx) {
			return bad("当前环境尚未启用多规格删除"), nil
		}
		if err := lockCatalog(ctx, tx); err != nil {
			return result{}, err
		}
		rows, err := specificationRows(ctx, tx, " WHERE template_match=$1 AND specification_type=$2 ORDER BY id", templateMatch, specType)
		if err != nil {
			return result{}, err
		}
		if len(rows) == 0 {
			return bad("服务下不存在此规格参数信息"), nil
		}
		for _, row := range rows {
			if row.enableTag == "1" {
				return bad("不允许删除生效规格信息"), nil
			}
		}
		historyID, err := wire.NewID()
		if err != nil {
			return systemError(), nil
		}
		op := actor(r)
		for _, row := range rows {
			if err := recordSpecificationHistory(ctx, tx, row.id, historyID, "delete_type", op); err != nil {
				return result{}, err
			}
			if _, err := tx.ExecContext(ctx, "DELETE FROM "+specificationTable+" WHERE id=$1", row.id); err != nil {
				return result{}, err
			}
		}
		return success(nil), nil
	})
}

func (s service) querySpecificationHistory(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	pageNum, err1 := strconv.Atoi(strings.TrimSpace(q.Get("pageNum")))
	pageSize, err2 := strconv.Atoi(strings.TrimSpace(q.Get("pageSize")))
	if err1 != nil || pageNum < 1 {
		wire.Write(w, r, bad("pageNum不能为空"))
		return
	}
	if err2 != nil || pageSize < 1 {
		wire.Write(w, r, bad("pageSize不能为空"))
		return
	}
	if pageSize > 200 {
		pageSize = 200
	}
	writePreparationTx(s, w, r, func(tx *sql.Tx) (result, error) {
		ctx := r.Context()
		if !specHistoryTableExists(ctx, tx) {
			return success(object{"list": []object{}, "total": 0, "pageNum": pageNum, "pageSize": pageSize}), nil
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
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM "+specificationHistoryTable+where, args...).Scan(&total); err != nil {
			return result{}, err
		}
		offset := (pageNum - 1) * pageSize
		listArgs := append(append([]any(nil), args...), pageSize, offset)
		query := fmt.Sprintf(`SELECT id,source_id,project_id,history_id,history_type,service_name,app_id,template_match,parameter_name,
 cpu_apply,cpu_limit,memory_apply,memory_limit,node_apply,enable_tag,specification_type,
 created_by,created_time,last_updated_by,last_updated_time,description
 FROM %s %s ORDER BY created_time DESC, id DESC LIMIT $%d OFFSET $%d`,
			specificationHistoryTable, where, len(args)+1, len(args)+2)
		rows, err := tx.QueryContext(ctx, query, listArgs...)
		if err != nil {
			return result{}, err
		}
		defer rows.Close()
		list := make([]object, 0)
		for rows.Next() {
			var id, sourceID, projectID, historyID, historyType, serviceName, appID, templateMatch, parameterName string
			var cpuApply, cpuLimit, memApply, memLimit, enableTag, specType, createdBy, updatedBy, desc string
			var nodeApply int64
			var createdTime, updatedTime *time.Time
			if err := rows.Scan(&id, &sourceID, &projectID, &historyID, &historyType, &serviceName, &appID, &templateMatch, &parameterName,
				&cpuApply, &cpuLimit, &memApply, &memLimit, &nodeApply, &enableTag, &specType,
				&createdBy, &createdTime, &updatedBy, &updatedTime, &desc); err != nil {
				return result{}, err
			}
			list = append(list, object{
				"id": id, "sourceId": sourceID, "projectId": projectID, "historyId": historyID, "historyType": historyType,
				"serviceName": serviceName, "appId": appID, "templateMatch": templateMatch, "parameterName": parameterName,
				"cpuApply": cpuApply, "cpuLimit": cpuLimit, "memoryApply": memApply, "memoryLimit": memLimit,
				"nodeApply": nodeApply, "enableTag": enableTag, "specificationType": specType,
				"createdBy": createdBy, "createdTime": date(createdTime), "lastUpdatedBy": updatedBy, "lastUpdatedTime": date(updatedTime),
				"description": desc,
			})
		}
		if err := rows.Err(); err != nil {
			return result{}, err
		}
		return success(object{"list": list, "total": total, "pageNum": pageNum, "pageSize": pageSize}), nil
	})
}

func (s service) prevSpecificationByMapping(w http.ResponseWriter, r *http.Request, opts Options) {
	q := r.URL.Query()
	rawMappings := strings.TrimSpace(q.Get("mapping"))
	if rawMappings == "" {
		wire.Write(w, r, bad("mapping不能为空"))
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
	// B-class live IaC CCE lookup hook (IacStackUtil.queryMatchCceList) when configured;
	// gracefully falls back to local deploy_specification_history snapshot when offline.
	if opts.QueryIACPrevSpecs != nil {
		if liveOut, err := opts.QueryIACPrevSpecs(r.Context(), mappings, projectID); err == nil && liveOut != nil {
			wire.Write(w, r, success(liveOut))
			return
		}
	}
	writePreparationTx(s, w, r, func(tx *sql.Tx) (result, error) {
		ctx := r.Context()
		out := object{}
		allList := make([]object, 0)
		sumList := make([]object, 0, len(mappings))
		hasHistory := specHistoryTableExists(ctx, tx)
		for _, m := range mappings {
			items := make([]object, 0)
			if hasHistory {
				var rows *sql.Rows
				var err error
				if projectID != "" {
					rows, err = tx.QueryContext(ctx, `SELECT id,service_name,app_id,template_match,parameter_name,cpu_apply,cpu_limit,memory_apply,memory_limit,node_apply,enable_tag,specification_type,history_type,created_time
 FROM `+specificationHistoryTable+` WHERE template_match=$1 AND project_id=$2 ORDER BY created_time DESC,id DESC LIMIT 50`, m, projectID)
				} else {
					rows, err = tx.QueryContext(ctx, `SELECT id,service_name,app_id,template_match,parameter_name,cpu_apply,cpu_limit,memory_apply,memory_limit,node_apply,enable_tag,specification_type,history_type,created_time
 FROM `+specificationHistoryTable+` WHERE template_match=$1 ORDER BY created_time DESC,id DESC LIMIT 50`, m)
				}
				if err != nil {
					return result{}, err
				}
				for rows.Next() {
					var id, svc, appID, tm, param, ca, cl, ma, ml, et, st, ht string
					var na int64
					var ct *time.Time
					if err := rows.Scan(&id, &svc, &appID, &tm, &param, &ca, &cl, &ma, &ml, &na, &et, &st, &ht, &ct); err != nil {
						rows.Close()
						return result{}, err
					}
					items = append(items, object{
						"id": id, "serviceName": svc, "appId": appID, "templateMatch": tm, "parameterName": param,
						"cpuApply": ca, "cpuLimit": cl, "memoryApply": ma, "memoryLimit": ml, "nodeApply": na,
						"enableTag": et, "specificationType": st, "historyType": ht, "createdTime": date(ct),
					})
				}
				rows.Close()
			}
			// Fallback to current enabled specifications if no history snapshot exists yet.
			if len(items) == 0 {
				specRows, err := specificationRows(ctx, tx, " WHERE template_match=$1 ORDER BY parameter_name,id", m)
				if err != nil {
					return result{}, err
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
					svcName = str(it["serviceName"])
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
			sumList = append(sumList, object{
				"templateMatch": m,
				"serviceName":   svcName,
				"itemCount":     len(items),
				"nodeApplySum":  totalNodes,
				"source":        "local-history",
			})
		}
		out["list"] = allList
		out["sum"] = sumList
		return success(out), nil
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
	writePreparationTx(s, w, r, func(tx *sql.Tx) (result, error) {
		ctx := r.Context()
		results := make([]object, 0)
		seen := map[string]bool{}
		addEntry := func(name, serviceName, appID, templateMatch, source string) {
			key := name + "|" + templateMatch
			if name == "" || seen[key] {
				return
			}
			seen[key] = true
			results = append(results, object{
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
		rows, err := tx.QueryContext(ctx, `SELECT service_name,app_id,template_match FROM `+catalogTable+` ORDER BY service_name,template_match`)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return result{}, err
		}
		if rows != nil {
			for rows.Next() {
				var svc, appID, tm string
				if err := rows.Scan(&svc, &appID, &tm); err == nil {
					if matchFilter(tm) || matchFilter(svc) {
						addEntry(tm, svc, appID, tm, "service_catalog")
					}
				}
			}
			rows.Close()
		}
		// 2. Match against IaC / component templates stored in deployment document table when present.
		var hasDocTable bool
		_ = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM information_schema.tables WHERE table_schema=current_schema() AND table_name='`+store.LegacyTablePrefix+`deployment_doc')`).Scan(&hasDocTable)
		if hasDocTable {
			docRows, err := tx.QueryContext(ctx, `SELECT coalesce(payload->>'name', payload->>'amName', id), coalesce(payload->>'appId',''), family
 FROM `+store.LegacyTablePrefix+`deployment_doc WHERE family IN ('ops_component_template_t','dp_appmodel_new_t') ORDER BY seq DESC LIMIT 200`)
			if err == nil {
				for docRows.Next() {
					var name, appID, fam string
					if err := docRows.Scan(&name, &appID, &fam); err == nil && matchFilter(name) {
						addEntry(name, "", appID, name, fam)
					}
				}
				docRows.Close()
			}
		}
		sort.SliceStable(results, func(i, j int) bool {
			return str(results[i]["templateName"]) < str(results[j]["templateName"])
		})
		return success(results), nil
	})
}
