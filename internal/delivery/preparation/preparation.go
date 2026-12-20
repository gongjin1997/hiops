package preparation

import (
	"context"
	"database/sql"
	_ "embed"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
)

//go:embed preparation.sql
var PreparationSchema string

const ConfigPrefix = httpx.LegacyPrefix + "/model/api/deploy/config"

type service struct {
	wire.Service
}

func Register(mux *http.ServeMux, base wire.Service, wrap func(http.Handler) http.Handler, opts wire.Options) {
	s := service{Service: base}
	wire.Mount(mux, wrap, ConfigPrefix, []wire.Route{
		{Method: "GET", Suffix: "", Body: false, Invoke: s.listDictionary},
		{Method: "POST", Suffix: "", Body: true, Invoke: s.saveDictionary},
		{Method: "PUT", Suffix: "", Body: true, Invoke: s.saveDictionary},
		{Method: "DELETE", Suffix: "", Body: false, Invoke: s.deleteDictionary},
	}, base, opts.Storage)
	s.registerDictionaryBooks(mux, wrap, opts)
}

func Rows(ctx context.Context, tx *sql.Tx, fields []wire.PreparationField, table, where string, args ...any) ([]wire.Object, error) {
	columns := make([]string, len(fields))
	for i, field := range fields {
		columns[i] = field.Column
	}
	rows, err := tx.QueryContext(ctx, "SELECT "+strings.Join(columns, ",")+" FROM "+table+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []wire.Object{}
	values := make([]any, len(fields))
	binds := make([]any, len(fields))
	for i := range fields {
		binds[i] = &values[i]
	}
	for rows.Next() {
		if err = rows.Scan(binds...); err != nil {
			return nil, err
		}
		item := wire.Object{}
		for i, f := range fields {
			switch v := values[i].(type) {
			case time.Time:
				item[f.Key] = wire.Date(&v)
			case nil:
				if strings.HasSuffix(f.Column, "_time") || strings.HasSuffix(f.Column, "_at") || f.Column == "batch_id" && table == "delivery_service_logs" {
					item[f.Key] = nil
				} else {
					item[f.Key] = ""
				}
			default:
				item[f.Key] = v
			}
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func Paged(tx *sql.Tx, r *http.Request, fields []wire.PreparationField, table, order string, filters []wire.PreparationField) (wire.Result, error) {
	return PagedWhere(tx, r, fields, table, "true", order, filters)
}

func PagedWhere(tx *sql.Tx, r *http.Request, fields []wire.PreparationField, table, baseWhere, order string, filters []wire.PreparationField) (wire.Result, error) {
	q := r.URL.Query()
	page, pageErr := strconv.ParseInt(strings.TrimSpace(q.Get("pageNum")), 10, 32)
	size, sizeErr := strconv.ParseInt(strings.TrimSpace(q.Get("pageSize")), 10, 32)
	if pageErr != nil || sizeErr != nil {
		return wire.SystemError(), nil
	}
	if page < 1 || size < 1 {
		return wire.Bad("分页参数异常"), nil
	}
	if strings.TrimSpace(baseWhere) == "" {
		baseWhere = "true"
	}
	where := " WHERE " + baseWhere
	var args []any
	for _, f := range filters {
		if value := strings.Join(q[f.Key], ","); value != "" {
			args = append(args, value)
			where += fmt.Sprintf(" AND %s$%d", f.Column, len(args))
		}
	}
	var total int64
	if err := tx.QueryRowContext(r.Context(), "SELECT count(*) FROM "+table+where, args...).Scan(&total); err != nil {
		return wire.Result{}, err
	}
	pages := (total + size - 1) / size
	if pages > 0 && page > pages {
		page = pages
	}
	where += order + fmt.Sprintf(" LIMIT $%d OFFSET $%d", len(args)+1, len(args)+2)
	items, err := Rows(r.Context(), tx, fields, table, where, append(args, size, (page-1)*size)...)
	if table == dictionaryTable {
		for _, item := range items {
			if protectedDictionaryIdentity(item) {
				return wire.Bad("字典项标识含受保护内容"), nil
			}
			redactDictionaryRow(item)
		}
	}
	return wire.Success(wire.Object{"pageNum": page, "pageSize": size, "total": total, "totalPage": pages, "list": items}), err
}

func Lock(ctx context.Context, tx *sql.Tx, scope string) error {
	_, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "legacy-delivery/"+scope)
	return err
}
