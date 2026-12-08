package delivery

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/lib/pq"
	"hiops/internal/httpx"
)

const foundationAPI = httpx.LegacyPrefix + "/foundation/api/"

func legacyInputs(r *http.Request) (object, error) {
	if err := r.ParseForm(); err != nil {
		return nil, ruleArgumentError("请求参数无效")
	}
	values := object{}
	for k, v := range r.Form {
		values[k] = strings.Join(v, ",")
	}
	var body io.Reader = r.Body
	if raw := r.Form.Get("body"); raw != "" {
		body = strings.NewReader(raw)
	}
	delete(values, "body")
	if body == nil {
		return values, nil
	}
	d := json.NewDecoder(body)
	d.UseNumber()
	var payload object
	if err := d.Decode(&payload); err != nil && !errors.Is(err, io.EOF) {
		return nil, ruleArgumentError("请求体格式错误")
	}
	for k, v := range payload {
		values[k] = v
	}
	return values, nil
}

type foundationAction func(*sql.Tx, *http.Request, object) (object, error)

func (s service) foundationRoute(mux *http.ServeMux, wrap func(http.Handler) http.Handler, method, path string, read bool, fn foundationAction) {
	var h http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		r.Body = http.MaxBytesReader(w, r.Body, 16<<20)
		in, err := legacyInputs(r)
		var result object
		if err == nil {
			result, err = s.foundationTx(r, path, read, in, fn)
		}
		if err != nil {
			result = object{"code": "201", "msg": foundationMessage(err)}
		}
		_ = json.NewEncoder(w).Encode(result)
	})
	if wrap != nil {
		h = wrap(h)
	}
	mux.Handle(method+" "+foundationAPI+path, h)
}
func (s service) foundationTx(r *http.Request, operation string, read bool, in object, fn foundationAction) (object, error) {
	opts := &sql.TxOptions{ReadOnly: read}
	if read {
		opts.Isolation = sql.LevelRepeatableRead
	}
	tx, err := s.db.BeginTx(r.Context(), opts)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	out, err := fn(tx, r, in)
	if err != nil {
		return nil, err
	}
	if !read && r.PathValue("project") != "" {
		target := str(in["id"])
		if target == "" {
			target = str(in["name"])
		}
		if _, err = tx.ExecContext(r.Context(), "INSERT INTO audit_events(project_id,actor,action,target) VALUES($1,$2,$3,$4)", r.PathValue("project"), actor(r), "foundation."+operation, target); err != nil {
			return nil, err
		}
	}
	if out == nil {
		out = object{}
	}
	out["code"] = "200"
	return out, tx.Commit()
}
func foundationMessage(err error) string {
	var invalid ruleArgumentError
	if errors.As(err, &invalid) {
		return invalid.Error()
	}
	if errors.Is(err, sql.ErrNoRows) {
		return "记录不存在"
	}
	var pg *pq.Error
	if errors.As(err, &pg) {
		switch pg.Code {
		case "23505":
			return "名称或编号已存在"
		case "23503":
			return "引用的记录不存在或正在使用"
		}
	}
	return "业务数据操作失败"
}
func foundationRows(ctx context.Context, tx *sql.Tx, query string, args ...any) ([]json.RawMessage, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []json.RawMessage{}
	for rows.Next() {
		var j []byte
		if err = rows.Scan(&j); err != nil {
			return nil, err
		}
		items = append(items, json.RawMessage(bytes.Clone(j)))
	}
	return items, rows.Err()
}
func foundationList(tx *sql.Tx, r *http.Request, in object, fields, source, order string, filters []preparationField, paged bool) (object, error) {
	ctx := r.Context()
	var predicates []string
	var args []any
	for _, f := range filters {
		if v := str(in[f.key]); v != "" {
			args = append(args, v)
			predicates = append(predicates, fmt.Sprintf("%s=$%d", f.column, len(args)))
		}
	}
	if len(predicates) > 0 {
		source += " WHERE " + strings.Join(predicates, " AND ")
	}
	query := "SELECT " + fields + " " + source + " ORDER BY " + order
	out := object{}
	if paged {
		number, _ := strconv.ParseInt(str(in["pageNum"]), 10, 32)
		size, _ := strconv.ParseInt(str(in["pageSize"]), 10, 32)
		if number < 1 {
			number = 1
		}
		if size < 1 {
			size = 15
		}
		var total int64
		if err := tx.QueryRowContext(ctx, "SELECT count(*) "+source, args...).Scan(&total); err != nil {
			return nil, err
		}
		out["pageInfo"] = object{"total": total, "pageSize": size, "pageNum": number}
		query += fmt.Sprintf(" LIMIT $%d OFFSET $%d", len(args)+1, len(args)+2)
		args = append(args, size, (number-1)*size)
	}
	rows, err := foundationRows(ctx, tx, query, args...)
	out["data"] = rows
	return out, err
}
