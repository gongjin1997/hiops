package wire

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
	"hiops/internal/audit"
	"hiops/internal/httpx"
)

const FoundationAPI = httpx.LegacyPrefix + "/foundation/api/"

func LegacyInputs(r *http.Request) (Object, error) {
	if err := r.ParseForm(); err != nil {
		return nil, RuleArgumentError("请求参数无效")
	}
	values := Object{}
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
	var payload Object
	if err := d.Decode(&payload); err != nil && !errors.Is(err, io.EOF) {
		return nil, RuleArgumentError("请求体格式错误")
	}
	for k, v := range payload {
		values[k] = v
	}
	return values, nil
}

type FoundationAction func(*sql.Tx, *http.Request, Object) (Object, error)

func (s Service) FoundationRoute(mux *http.ServeMux, wrap func(http.Handler) http.Handler, method, path string, read bool, fn FoundationAction) {
	var h http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		r.Body = http.MaxBytesReader(w, r.Body, 16<<20)
		in, err := LegacyInputs(r)
		var res Object
		if err == nil {
			res, err = s.FoundationTx(r, path, read, in, fn)
		}
		if err != nil {
			res = Object{"code": "201", "msg": FoundationMessage(err)}
		}
		_ = json.NewEncoder(w).Encode(res)
	})
	if wrap != nil {
		h = wrap(h)
	}
	mux.Handle(method+" "+FoundationAPI+path, h)
}

func (s Service) FoundationTx(r *http.Request, operation string, read bool, in Object, fn FoundationAction) (Object, error) {
	opts := &sql.TxOptions{ReadOnly: read}
	if read {
		opts.Isolation = sql.LevelRepeatableRead
	}
	tx, err := s.DB.BeginTx(r.Context(), opts)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	out, err := fn(tx, r, in)
	if err != nil {
		return nil, err
	}
	if !read && r.PathValue("project") != "" {
		target := Str(in["id"])
		if target == "" {
			target = Str(in["name"])
		}
		if err = audit.Record(r.Context(), tx, r.PathValue("project"), Actor(r), "foundation."+operation, target); err != nil {
			return nil, err
		}
	}
	if out == nil {
		out = Object{}
	}
	out["code"] = "200"
	return out, tx.Commit()
}

func FoundationMessage(err error) string {
	var invalid RuleArgumentError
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

func FoundationRows(ctx context.Context, tx *sql.Tx, query string, args ...any) ([]json.RawMessage, error) {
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

func FoundationList(tx *sql.Tx, r *http.Request, in Object, fields, source, order string, filters []PreparationField, paged bool) (Object, error) {
	ctx := r.Context()
	var predicates []string
	var args []any
	for _, f := range filters {
		if v := Str(in[f.Key]); v != "" {
			args = append(args, v)
			predicates = append(predicates, fmt.Sprintf("%s=$%d", f.Column, len(args)))
		}
	}
	if len(predicates) > 0 {
		source += " WHERE " + strings.Join(predicates, " AND ")
	}
	query := "SELECT " + fields + " " + source + " ORDER BY " + order
	out := Object{}
	if paged {
		number, _ := strconv.ParseInt(Str(in["pageNum"]), 10, 32)
		size, _ := strconv.ParseInt(Str(in["pageSize"]), 10, 32)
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
		out["pageInfo"] = Object{"total": total, "pageSize": size, "pageNum": number}
		query += fmt.Sprintf(" LIMIT $%d OFFSET $%d", len(args)+1, len(args)+2)
		args = append(args, size, (number-1)*size)
	}
	rows, err := FoundationRows(ctx, tx, query, args...)
	out["data"] = rows
	return out, err
}
