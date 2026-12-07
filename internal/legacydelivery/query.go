package legacydelivery

import (
	"database/sql"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

func (s service) list(tx *sql.Tx, r *http.Request, _ object) (result, error) {
	q := r.URL.Query()
	page, e1 := strconv.ParseInt(strings.TrimSpace(q.Get("pageNum")), 10, 32)
	size, e2 := strconv.ParseInt(strings.TrimSpace(q.Get("pageSize")), 10, 32)
	if e1 != nil || e2 != nil {
		return systemError(), nil
	}
	if page <= 0 || size <= 0 {
		return bad("分页参数异常"), nil
	}
	where := " WHERE true"
	var args []any
	for _, f := range []struct{ key, expr string }{{"id", "id="}, {"name", "name="}, {"nameFuzzy", "name ~ "}, {"type", "type="}, {"status", "status="}} {
		if values := q[f.key]; len(values) > 0 && strings.Join(values, ",") != "" {
			args = append(args, strings.Join(values, ","))
			where += fmt.Sprintf(" AND %s$%d", f.expr, len(args))
		}
	}
	var total int64
	if err := tx.QueryRowContext(r.Context(), "SELECT count(*) FROM legacy_deploy_project"+where, args...).Scan(&total); err != nil {
		return result{}, err
	}
	pages := (total + size - 1) / size
	if pages > 0 && page > pages {
		page = pages
	}
	stmt := projectSelect + where + fmt.Sprintf(" ORDER BY created_time DESC LIMIT $%d OFFSET $%d", len(args)+1, len(args)+2)
	args = append(args, size, (page-1)*size)
	rows, err := tx.QueryContext(r.Context(), stmt, args...)
	if err != nil {
		return result{}, err
	}
	defer rows.Close()
	data := []object{}
	for rows.Next() {
		var p project
		if err = p.scan(rows); err != nil {
			return result{}, err
		}
		data = append(data, p.view())
	}
	return success(object{"pageNum": page, "pageSize": size, "totalPage": pages, "total": total, "list": data}), rows.Err()
}
func (s service) yearStatistic(tx *sql.Tx, r *http.Request, _ object) (result, error) {
	year := time.Now().Year()
	if value := r.URL.Query().Get("year"); value != "" {
		n, err := strconv.ParseInt(strings.TrimSpace(value), 10, 32)
		if err != nil {
			return systemError(), nil
		}
		year = int(n)
	}
	begin := time.Date(year, 1, 1, 0, 0, 0, 0, time.Local)
	end := begin.AddDate(1, 0, 0)
	rows, err := tx.QueryContext(r.Context(), `SELECT service_name,count(project_id) FROM (SELECT DISTINCT project_id,service_name FROM legacy_deploy_service_log WHERE created_time >= $1 AND created_time < $2) t GROUP BY service_name`, begin, end)
	if err != nil {
		return result{}, err
	}
	defer rows.Close()
	items := []object{}
	for rows.Next() {
		var name *string
		var count int
		if err = rows.Scan(&name, &count); err != nil {
			return result{}, err
		}
		row := object{"deployTime": count}
		if name != nil {
			row["serviceName"] = *name
		}
		items = append(items, row)
	}
	return success(items), rows.Err()
}
