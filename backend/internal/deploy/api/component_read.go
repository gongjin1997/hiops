package api

import (
	"database/sql"
	"encoding/json"
	"net/http"

	"github.com/lib/pq"

	"hiops/internal/httpx"
)

const liveComponent = `environment_id=$1 AND app_id=$2 AND deleted_at IS NULL`
const componentColumns = `id,name,code,category,description,disabled,revision,updated_by,updated_at`

func (c componentScope) read(r *http.Request) (ComponentRecord, error) {
	var item ComponentRecord
	var raw []byte
	err := c.db.QueryRowContext(r.Context(), `SELECT `+componentColumns+`,steps FROM deploy_components WHERE `+liveComponent+` AND id=$3`, c.env, c.app, r.PathValue("id")).Scan(
		&item.ID, &item.Name, &item.Code, &item.Category, &item.Description, &item.Disabled, &item.Revision, &item.UpdatedBy, &item.UpdatedAt, &raw)
	if err == nil {
		if err = json.Unmarshal(raw, &item.Steps); err == nil {
			readStoredSteps(item.Steps)
		}
	}
	return item, err
}

// 列表和插入选择器只取本页的步骤名称，完整配置只从单个组件读取。
func (c componentScope) list(r *http.Request, pg httpx.PageParams, usable bool) (ComponentList, error) {
	out := ComponentList{Items: []ComponentSummary{}, Page: pg.Page, PageSize: pg.PageSize}
	ctx := r.Context()
	tx, err := c.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	const filter = ` FROM deploy_components WHERE ` + liveComponent + ` AND (NOT $3 OR NOT disabled)
 AND ($4='' OR strpos(lower(name),lower($4))>0 OR strpos(lower(code),lower($4))>0)`
	if err := tx.QueryRowContext(ctx, `SELECT count(*)`+filter, c.env, c.app, usable, pg.Query).Scan(&out.Total); err != nil {
		return out, err
	}
	if pg.Offset() >= out.Total {
		return out, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT `+componentColumns+`,
 ARRAY(SELECT COALESCE(NULLIF(step->>'name',''),step->>'type') FROM jsonb_array_elements(steps) step)`+
		filter+` ORDER BY seq DESC LIMIT $5 OFFSET $6`, c.env, c.app, usable, pg.Query, pg.PageSize, pg.Offset())
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var item ComponentSummary
		if err := rows.Scan(&item.ID, &item.Name, &item.Code, &item.Category, &item.Description, &item.Disabled, &item.Revision, &item.UpdatedBy, &item.UpdatedAt, pq.Array(&item.StepNames)); err != nil {
			return out, err
		}
		out.Items = append(out.Items, item)
	}
	return out, rows.Err()
}
