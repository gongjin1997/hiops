package legacyconfig

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

type dbQuery interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

type dbWrite interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

type auditColumns struct {
	createdBy, lastUpdatedBy     *string
	createdTime, lastUpdatedTime *time.Time
}

type configRecord struct {
	id, name, code, description, configType, appid, config, version *string
	auditColumns
}

type configHistory struct {
	configRecord
	cid *string
}

type envRecord struct {
	id, name, code, description, appid, configList *string
	version, isPushed                              *int32
	auditColumns
}

const configColumns = `id,name,code,description,type,appid,config,version,created_by,created_time,last_updated_by,last_updated_time`
const envColumns = `id,name,code,description,appid,config_list,version,is_pushed,created_by,created_time,last_updated_by,last_updated_time`

func (row *configRecord) columns() []any {
	return []any{&row.id, &row.name, &row.code, &row.description, &row.configType, &row.appid, &row.config, &row.version,
		&row.createdBy, &row.createdTime, &row.lastUpdatedBy, &row.lastUpdatedTime}
}

func (row *envRecord) columns() []any {
	return []any{&row.id, &row.name, &row.code, &row.description, &row.appid, &row.configList, &row.version, &row.isPushed,
		&row.createdBy, &row.createdTime, &row.lastUpdatedBy, &row.lastUpdatedTime}
}

type conditions struct {
	sql  strings.Builder
	args []any
}

func (c *conditions) bind(v any) string {
	c.args = append(c.args, v)
	return fmt.Sprintf("$%d", len(c.args))
}

func (c *conditions) equal(column string, v any) {
	fmt.Fprintf(&c.sql, " AND %s = %s", column, c.bind(v))
}

func (c *conditions) text(column string, v *string) {
	if value(v) != "" {
		c.equal(column, v)
	}
}

func readConfigs(ctx context.Context, db dbQuery, filter configRecord) ([]configRecord, error) {
	var c conditions
	c.text("id", filter.id)
	c.text("name", filter.name)
	c.text("code", filter.code)
	c.text("description", filter.description)
	c.text("type", filter.configType)
	c.text("config", filter.config)
	if filter.version != nil {
		// The deployed mapper binds config to the version predicate.
		c.equal("version", filter.config)
	}
	c.text("created_by", filter.createdBy)
	c.text("last_updated_by", filter.lastUpdatedBy)

	rows, err := db.QueryContext(ctx, `SELECT `+configColumns+` FROM config_cfg WHERE true`+c.sql.String()+` ORDER BY created_time DESC,id DESC`, c.args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]configRecord, 0)
	for rows.Next() {
		var row configRecord
		if err := rows.Scan(row.columns()...); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

func listConfigHistory(ctx context.Context, db dbQuery, filter auditColumns) ([]configHistory, error) {
	// ConfigCfgHistoryVo has accessors only for the base audit fields.
	var c conditions
	c.text("created_by", filter.createdBy)
	c.text("last_updated_by", filter.lastUpdatedBy)
	return readConfigHistory(ctx, db, `true`+c.sql.String(), c.args...)
}

func latestConfigHistory(ctx context.Context, db dbQuery, id *string) ([]configHistory, error) {
	return readConfigHistory(ctx, db, `(c_id,version,last_updated_time) IN (
SELECT c_id,version,max(last_updated_time) FROM config_cfg_history WHERE c_id=$1 GROUP BY c_id,version)`, id)
}

func readConfigHistory(ctx context.Context, db dbQuery, where string, args ...any) ([]configHistory, error) {
	rows, err := db.QueryContext(ctx, `SELECT `+configColumns+`,c_id FROM config_cfg_history WHERE `+where+` ORDER BY last_updated_time DESC,id DESC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]configHistory, 0)
	for rows.Next() {
		var row configHistory
		if err := rows.Scan(append(row.columns(), &row.cid)...); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

func insertConfig(ctx context.Context, db dbWrite, r configRecord) error {
	_, err := db.ExecContext(ctx, `INSERT INTO config_cfg(`+configColumns+`) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`,
		r.id, r.name, r.code, r.description, r.configType, r.appid, r.config, r.version, r.createdBy, r.createdTime, r.lastUpdatedBy, r.lastUpdatedTime)
	return err
}

func updateConfig(ctx context.Context, db dbWrite, r configRecord) error {
	_, err := db.ExecContext(ctx, `UPDATE config_cfg SET name=$1,appid=$2,description=$3,config=$4,last_updated_by=$5,last_updated_time=$6,version=$7 WHERE id=$8`,
		r.name, r.appid, r.description, r.config, r.lastUpdatedBy, r.lastUpdatedTime, r.version, r.id)
	return err
}

func insertConfigHistory(ctx context.Context, db dbWrite, id string, r configRecord, actor string) error {
	_, err := db.ExecContext(ctx, `INSERT INTO config_cfg_history(`+configColumns+`,c_id) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)`,
		id, r.name, r.code, r.description, r.configType, r.appid, r.config, r.version, r.createdBy, r.createdTime, actor, r.lastUpdatedTime, r.id)
	return err
}

func readEnvs(ctx context.Context, db dbQuery, filter envRecord, pageNum, pageSize int32) ([]envRecord, error) {
	var c conditions
	c.text("id", filter.id)
	c.text("name", filter.name)
	c.text("code", filter.code)
	c.text("description", filter.description)
	c.text("config_list", filter.configList)
	if value(filter.isPushed) != 0 {
		// OGNL treats a numeric zero as equal to the empty string.
		c.equal("is_pushed", filter.isPushed)
	}
	c.text("created_by", filter.createdBy)
	c.text("last_updated_by", filter.lastUpdatedBy)

	where := " FROM config_env WHERE true" + c.sql.String()
	query := `SELECT ` + envColumns + where + ` ORDER BY last_updated_time DESC,id DESC`
	if pageSize > 0 {
		var total int64
		rows, err := db.QueryContext(ctx, `SELECT count(*)`+where, c.args...)
		if err != nil {
			return nil, err
		}
		if rows.Next() {
			err = rows.Scan(&total)
		}
		rows.Close()
		if err != nil {
			return nil, err
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
		if total == 0 {
			return []envRecord{}, nil
		}
		pages := (total-1)/int64(pageSize) + 1
		page := min(int64(pageNum), pages)
		query += " LIMIT " + c.bind(pageSize) + " OFFSET " + c.bind((page-1)*int64(pageSize))
	}
	rows, err := db.QueryContext(ctx, query, c.args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]envRecord, 0)
	for rows.Next() {
		var row envRecord
		if err := rows.Scan(row.columns()...); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

func insertEnv(ctx context.Context, db dbWrite, r envRecord) error {
	_, err := db.ExecContext(ctx, `INSERT INTO config_env(`+envColumns+`) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`,
		r.id, r.name, r.code, r.description, r.appid, r.configList, r.version, r.isPushed, r.createdBy, r.createdTime, r.lastUpdatedBy, r.lastUpdatedTime)
	return err
}

func updateEnv(ctx context.Context, db dbWrite, r envRecord) error {
	_, err := db.ExecContext(ctx, `UPDATE config_env SET name=$1,description=$2,config_list=$3,is_pushed=$4,last_updated_by=$5,last_updated_time=$6,version=$7 WHERE id=$8`,
		r.name, r.description, r.configList, r.isPushed, r.lastUpdatedBy, r.lastUpdatedTime, r.version, r.id)
	return err
}

func insertEnvHistory(ctx context.Context, db dbWrite, id string, r envRecord, actor string) error {
	configList := joinConfigIDs(splitConfigIDs(r.configList))
	_, err := db.ExecContext(ctx, `INSERT INTO config_env_history(`+envColumns+`,e_id) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)`,
		id, r.name, r.code, r.description, r.appid, configList, r.version, r.isPushed, r.createdBy, r.createdTime, actor, r.lastUpdatedTime, r.id)
	return err
}
