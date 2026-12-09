package delivery

import (
	"context"
	"database/sql"
	_ "embed"
	"fmt"
	"hiops/internal/httpx"
	"net/http"
	"strconv"
	"strings"
	"time"
)

//go:embed preparation.sql
var PreparationSchema string

const ConfigPrefix = httpx.LegacyPrefix + "/model/api/deploy/config"
const ServicePrefix = Prefix + "/service"
const ParameterPrefix = httpx.LegacyPrefix + "/model/api/deploy/parameter/version"

func (s service) registerPreparation(mux *http.ServeMux, wrap func(http.Handler) http.Handler, opts Options) {
	mount(mux, wrap, ConfigPrefix, []route{
		{"GET", "", false, s.listDictionary}, {"POST", "", true, s.saveDictionary},
		{"PUT", "", true, s.saveDictionary}, {"DELETE", "", false, s.deleteDictionary},
	}, s, opts.Storage)
	s.registerDictionaryBooks(mux, wrap, opts)
	mount(mux, wrap, ServicePrefix, []route{
		{"GET", "/log", false, s.serviceLog}, {"POST", "/init", false, s.initServiceLog},
		{"POST", "/cancel", false, s.cancelServiceLog}, {"POST", "/suspend", false, s.suspendServiceLog},
	}, s, opts.Storage)
	s.registerDeliveryParameters(mux, wrap, opts)
}

type preparationField struct {
	column, key string
}

func prepRows(ctx context.Context, tx *sql.Tx, fields []preparationField, table, where string, args ...any) ([]object, error) {
	columns := make([]string, len(fields))
	for i, field := range fields {
		columns[i] = field.column
	}
	rows, err := tx.QueryContext(ctx, "SELECT "+strings.Join(columns, ",")+" FROM "+table+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []object{}
	values := make([]any, len(fields))
	binds := make([]any, len(fields))
	for i := range fields {
		binds[i] = &values[i]
	}
	for rows.Next() {
		if err = rows.Scan(binds...); err != nil {
			return nil, err
		}
		item := object{}
		for i, f := range fields {
			switch v := values[i].(type) {
			case time.Time:
				item[f.key] = date(&v)
			case nil:
				if strings.HasSuffix(f.column, "_time") || strings.HasSuffix(f.column, "_at") || f.column == "batch_id" && table == "legacy_deploy_service_log" {
					item[f.key] = nil
				} else {
					item[f.key] = ""
				}
			default:
				item[f.key] = v
			}
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func pagedPreparation(tx *sql.Tx, r *http.Request, fields []preparationField, table, order string, filters []preparationField) (result, error) {
	return pagedPreparationWhere(tx, r, fields, table, "true", order, filters)
}

func pagedPreparationWhere(tx *sql.Tx, r *http.Request, fields []preparationField, table, baseWhere, order string, filters []preparationField) (result, error) {
	q := r.URL.Query()
	page, pageErr := strconv.ParseInt(strings.TrimSpace(q.Get("pageNum")), 10, 32)
	size, sizeErr := strconv.ParseInt(strings.TrimSpace(q.Get("pageSize")), 10, 32)
	if pageErr != nil || sizeErr != nil {
		return systemError(), nil
	}
	if page < 1 || size < 1 {
		return bad("分页参数异常"), nil
	}
	if strings.TrimSpace(baseWhere) == "" {
		baseWhere = "true"
	}
	where := " WHERE " + baseWhere
	var args []any
	for _, f := range filters {
		if value := strings.Join(q[f.key], ","); value != "" {
			args = append(args, value)
			where += fmt.Sprintf(" AND %s$%d", f.column, len(args))
		}
	}
	var total int64
	if err := tx.QueryRowContext(r.Context(), "SELECT count(*) FROM "+table+where, args...).Scan(&total); err != nil {
		return result{}, err
	}
	pages := (total + size - 1) / size
	if pages > 0 && page > pages {
		page = pages
	}
	where += order + fmt.Sprintf(" LIMIT $%d OFFSET $%d", len(args)+1, len(args)+2)
	items, err := prepRows(r.Context(), tx, fields, table, where, append(args, size, (page-1)*size)...)
	return success(object{"pageNum": page, "pageSize": size, "total": total, "totalPage": pages, "list": items}), err
}

func lockPreparation(ctx context.Context, tx *sql.Tx, scope string) error {
	_, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "legacy-delivery/"+scope)
	return err
}
