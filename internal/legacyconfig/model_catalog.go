package legacyconfig

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"liveops/internal/legacymodel"
)

// ModelCatalogSchema preserves the published model, detail and history tables.
const ModelCatalogSchema = `
CREATE TABLE config_model (
    id varchar(64) NOT NULL,
    name varchar(255),
    version varchar(64),
    source varchar(64),
    app_id varchar(64),
    created_by varchar(64),
    created_time timestamp,
    last_updated_by varchar(64),
    last_updated_time timestamp,
    description varchar(255),
    CONSTRAINT config_model_pkey PRIMARY KEY (id)
) ;
CREATE TABLE config_model_detail (
    id varchar(64) NOT NULL,
    detail text,
    created_by varchar(64),
    created_time timestamp,
    last_updated_by varchar(64),
    last_updated_time timestamp,
    description varchar(255),
    CONSTRAINT config_model_detail_pkey PRIMARY KEY (id)
) ;
CREATE TABLE config_model_history (
    id varchar(64) NOT NULL,
    model_id varchar(64),
    name varchar(255),
    version varchar(64),
    source varchar(64),
    detail text,
    app_id varchar(64),
    created_by varchar(64),
    created_time timestamp,
    last_updated_by varchar(64),
    last_updated_time timestamp,
    description varchar(255),
    CONSTRAINT config_model_history_pkey PRIMARY KEY (id)
) ;
CREATE INDEX config_model_key_idx ON config_model(name,source);
CREATE INDEX config_model_app_idx ON config_model(app_id,last_updated_time DESC,id);
CREATE INDEX config_model_history_model_idx ON config_model_history(model_id,last_updated_time DESC,id);
`

var modelVersionPattern = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

type modelObject map[string]any

func modelRows(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, statement string, params ...any) ([]modelObject, error) {
	rows, err := q.QueryContext(ctx, statement, params...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	data := []modelObject{}
	for rows.Next() {
		var raw []byte
		if err = rows.Scan(&raw); err != nil {
			return nil, err
		}
		line := modelObject{}
		decoder := json.NewDecoder(strings.NewReader(string(raw)))
		decoder.UseNumber()
		if err = decoder.Decode(&line); err != nil {
			return nil, err
		}
		data = append(data, line)
	}
	return data, rows.Err()
}

func modelWire(row modelObject) modelObject {
	out := modelObject{}
	for key, val := range row {
		parts := strings.Split(key, "_")
		name := parts[0]
		for _, part := range parts[1:] {
			if part != "" {
				name += strings.ToUpper(part[:1]) + part[1:]
			}
		}
		if name == "createdTime" || name == "lastUpdatedTime" {
			if str, ok := val.(string); ok && len(str) >= 19 {
				val = strings.Replace(str[:19], "T", " ", 1)
			}
		}
		out[name] = val
	}
	return out
}

func modelSnapshot(ctx context.Context, tx *sql.Tx, table string, values modelObject, conflict string) error {
	raw, err := json.Marshal(values)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO "+table+" SELECT (jsonb_populate_record(NULL::"+table+",$1::jsonb)).* "+conflict, string(raw))
	return err
}

func modelAttr(object modelObject, key string) string {
	if value, ok := object[key].(string); ok {
		return value
	}
	return ""
}

func (s service) listConfigModels(r *http.Request) response {
	return s.queryConfigModels(r, false)
}

func (s service) configModelHistory(r *http.Request) response {
	return s.queryConfigModels(r, true)
}

func (s service) queryConfigModels(r *http.Request, history bool) response {
	app, problem := appID(r)
	if problem != nil {
		return *problem
	}
	query := r.URL.Query()
	table := "config_model"
	if history {
		table = "config_model_history"
	}
	predicates := []string{"app_id=$1"}
	args := []any{app}
	for _, field := range []struct{ key, column string }{{"id", "id"}, {"name", "name"}, {"version", "version"}, {"source", "source"}, {"modelId", "model_id"}} {
		if field.key == "modelId" && !history {
			continue
		}
		if val := query.Get(field.key); val != "" {
			args = append(args, val)
			predicates = append(predicates, fmt.Sprintf("%s=$%d", field.column, len(args)))
		}
	}
	if val := query.Get("keyword"); val != "" && !history {
		args = append(args, val)
		predicates = append(predicates, fmt.Sprintf("(position($%[1]d in coalesce(name,''))>0 OR position($%[1]d in coalesce(version,''))>0)", len(args)))
	}
	pageNum, pageSize := 1, 10
	for _, item := range []struct {
		key   string
		value *int
	}{{"pageNum", &pageNum}, {"pageSize", &pageSize}} {
		if raw := query.Get(item.key); raw != "" {
			number, err := strconv.Atoi(raw)
			if err != nil || number < 1 || number > 10000 {
				return fail(item.key + "参数不合法")
			}
			*item.value = number
		}
	}
	tx, err := s.db.BeginTx(r.Context(), &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return databaseFailure()
	}
	defer tx.Rollback()
	where := " WHERE " + strings.Join(predicates, " AND ")
	var total int
	if err := tx.QueryRowContext(r.Context(), "SELECT count(*) FROM "+table+where, args...).Scan(&total); err != nil {
		return databaseFailure()
	}
	args = append(args, pageSize, (pageNum-1)*pageSize)
	rows, err := modelRows(r.Context(), tx, "SELECT to_jsonb(x) FROM "+table+" x"+where+
		fmt.Sprintf(" ORDER BY last_updated_time DESC NULLS LAST,id LIMIT $%d OFFSET $%d", len(args)-1, len(args)), args...)
	if err != nil {
		return databaseFailure()
	}
	for i, row := range rows {
		rows[i] = modelWire(row)
	}
	if err := tx.Commit(); err != nil {
		return databaseFailure()
	}
	return success(modelObject{"list": rows, "pageNum": pageNum, "pageSize": pageSize, "total": total, "totalPage": (total + pageSize - 1) / pageSize})
}

func (s service) configModelDetail(r *http.Request) response {
	app, problem := appID(r)
	if problem != nil {
		return *problem
	}
	id := r.URL.Query().Get("modelId")
	if id == "" {
		id = r.URL.Query().Get("id")
	}
	if id == "" {
		return fail("模型id不能为空")
	}
	query := "SELECT to_jsonb(m)||jsonb_build_object('model_detail',to_jsonb(d)) FROM config_model m LEFT JOIN config_model_detail d ON d.id=m.id WHERE m.id=$1 AND m.app_id=$2"
	rows, err := modelRows(r.Context(), s.db, query, id, app)
	if err != nil {
		return databaseFailure()
	}
	if len(rows) == 0 {
		return fail("配置模型不存在")
	}
	if detail, ok := rows[0]["model_detail"].(map[string]any); ok {
		rows[0]["model_detail"] = modelWire(detail)
	}
	return success(modelWire(rows[0]))
}

func (s service) createConfigModel(r *http.Request) response {
	return s.writeConfigModel(r, false)
}

func (s service) updateConfigModel(r *http.Request) response {
	return s.writeConfigModel(r, true)
}

func (s service) writeConfigModel(r *http.Request, update bool) response {
	app, problem := appID(r)
	if problem != nil {
		return *problem
	}
	body, problem := readBody(r)
	if problem != nil {
		return *problem
	}
	body = matchBodyFields(body, "id", "name", "version", "source", "description", "detail", "saveHistory")
	id, name, version, source := modelAttr(body, "id"), modelAttr(body, "name"), modelAttr(body, "version"), modelAttr(body, "source")
	description, detail := jsonString(body["description"]), jsonString(body["detail"])
	if update && (strings.TrimSpace(id) == "" || javaStringLength(id) > 64) {
		return fail("修改id不能为空")
	}
	if !metadataName.MatchString(name) || javaStringLength(name) > 255 {
		return fail("name不能为空且只能包含中文、英文、数字和._-")
	}
	if !modelVersionPattern.MatchString(version) || len(version) > 64 {
		return fail("版本不能为空且只能包含英文、数字和._-")
	}
	if strings.TrimSpace(source) == "" || javaStringLength(source) > 64 {
		return fail("来源字段不能为空")
	}
	if javaStringLength(value(description)) > 255 {
		return fail("描述长度不能超过255个字符")
	}
	history, err := bodyBool(body["saveHistory"])
	if err != nil {
		return unreadableBody()
	}
	ctx, actor := r.Context(), r.Header.Get("userid")
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return databaseFailure()
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(17461403)"); err != nil {
		return databaseFailure()
	}
	if !update {
		id, err = legacymodel.NewID()
		if err != nil {
			return systemFailure()
		}
	}
	var duplicate bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM config_model WHERE name=$1 AND source=$2 AND id<>$3)", name, source, id).Scan(&duplicate); err != nil {
		return databaseFailure()
	}
	if duplicate {
		return legacyError("配置模型已存在")
	}
	if update {
		if err := updateModelWithHistory(ctx, tx, app, id, name, version, source, description, detail, actor, history != nil && *history); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return fail("配置模型不存在")
			}
			return databaseFailure()
		}
	} else {
		record := modelObject{"id": id, "app_id": app, "name": name, "version": version, "source": source, "description": description,
			"created_by": actor, "created_time": time.Now().UTC(), "last_updated_by": actor, "last_updated_time": time.Now().UTC()}

		if err := modelSnapshot(ctx, tx, "config_model", record, ""); err != nil {
			return databaseFailure()
		}
		if err := saveModelDetails(ctx, tx, id, detail, actor); err != nil {
			return databaseFailure()
		}
	}
	if err := tx.Commit(); err != nil {
		return databaseFailure()
	}
	if update {
		return success(nil)
	}
	return success(id)
}

func saveModelDetails(ctx context.Context, tx *sql.Tx, id string, detail *string, actor string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO config_model_detail(id,detail,created_by,created_time,last_updated_by,last_updated_time)
 VALUES($1,$2,$3,now(),$3,now()) ON CONFLICT(id) DO UPDATE
 SET detail=coalesce(EXCLUDED.detail,config_model_detail.detail),last_updated_by=EXCLUDED.last_updated_by,last_updated_time=now()`,
		id, detail, actor)
	return err
}

func updateModelWithHistory(ctx context.Context, tx *sql.Tx, app, id, name, version, source string, description, detail *string, actor string, archive bool) error {
	update, err := tx.ExecContext(ctx, `UPDATE config_model
 SET name=$3,version=$4,source=$5,description=coalesce($6,description),last_updated_by=$7,last_updated_time=now()
 WHERE id=$1 AND app_id=$2`, id, app, name, version, source, description, actor)
	if err != nil {
		return err
	}
	count, err := update.RowsAffected()
	if err != nil {
		return err
	}
	if count == 0 {
		return sql.ErrNoRows
	}
	if err := saveModelDetails(ctx, tx, id, detail, actor); err != nil {
		return err
	}
	if !archive {
		return nil
	}
	historyID, err := legacymodel.NewID()
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO config_model_history
 (id,model_id,name,version,source,detail,app_id,created_by,created_time,last_updated_by,last_updated_time,description)
 SELECT $1,m.id,m.name,m.version,m.source,d.detail,m.app_id,$3,now(),$3,now(),m.description
 FROM config_model m JOIN config_model_detail d ON d.id=m.id WHERE m.id=$2`, historyID, id, actor)
	return err
}

func (s service) deleteConfigModel(r *http.Request) response {
	app, problem := appID(r)
	if problem != nil {
		return *problem
	}
	id := r.URL.Query().Get("id")
	if strings.TrimSpace(id) == "" {
		return fail("id不能为空")
	}
	ctx := r.Context()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return databaseFailure()
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(17461403)"); err != nil {
		return databaseFailure()
	}
	var owned bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM config_model WHERE id=$1 AND app_id=$2)", id, app).Scan(&owned); err != nil {
		return databaseFailure()
	}
	if !owned {
		return fail("配置模型不存在")
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM config_model_deploy WHERE model_id=$1 AND app_id=$2", id, app); err != nil {
		return databaseFailure()
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM config_model_detail WHERE id IN (SELECT id FROM config_model WHERE id=$1 AND app_id=$2)", id, app); err != nil {
		return databaseFailure()
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM config_model_history WHERE model_id=$1 AND app_id=$2", id, app); err != nil {
		return databaseFailure()
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM config_model WHERE id=$1 AND app_id=$2", id, app); err != nil {
		return databaseFailure()
	}
	if err := tx.Commit(); err != nil {
		return databaseFailure()
	}
	return success(nil)
}
