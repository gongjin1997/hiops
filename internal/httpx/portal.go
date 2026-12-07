// Package httpx provides shared HTTP helpers, portal viewer contracts, and response formatting.
package httpx

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"strconv"
)

// PortalViewer represents an authenticated portal actor and its selected environment/application scope.
type PortalViewer struct {
	ID, Username, Name, Role, App, Environment string
	Permissions                                []string
}

// PortalAuthorize authenticates and optionally requires administrator privileges for portal endpoints.
type PortalAuthorize func(http.ResponseWriter, *http.Request, bool) (PortalViewer, bool)

// CipherOptions configures credential/config encryption keys for system and operations handlers.
type CipherOptions struct {
	ConfigKey string
	SM4Key    []byte
	UseSM4    bool
}

// JSONMap is a convenient alias for dynamic JSON objects used by compatibility endpoints.
type JSONMap = map[string]any

// SystemPaging holds 1-based page number and page size for system list endpoints.
type SystemPaging struct{ Number, Size int64 }

// SystemPage parses pageNum and pageSize query parameters.
func SystemPage(r *http.Request, require bool) (SystemPaging, bool) {
	p := SystemPaging{Number: 1, Size: 10}
	for key, dest := range map[string]*int64{"pageNum": &p.Number, "pageSize": &p.Size} {
		raw := r.URL.Query().Get(key)
		if raw == "" && !require {
			continue
		}
		value, err := strconv.ParseInt(raw, 10, 32)
		if err != nil || value < 1 {
			return p, false
		}
		*dest = value
	}
	return p, true
}

// SystemFailure formats a standard portal failure envelope.
func SystemFailure(message string) JSONMap {
	return JSONMap{"status": "1001", "message": message}
}

// SystemOK formats a standard portal success envelope.
func SystemOK(msg string, data any) JSONMap {
	return JSONMap{"code": "200", "status": "0000", "message": msg, "data": data}
}

// SystemResult writes a portal JSON response with private, no-store caching.
func SystemResult(w http.ResponseWriter, result any, err error) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "private, no-store")
	if err != nil {
		result = SystemFailure("数据操作失败")
	}
	_ = json.NewEncoder(w).Encode(result)
}

// Succeeded formats a standard basic-ops success envelope.
func Succeeded(data any) JSONMap {
	return JSONMap{"code": "200", "message": "SUCCESS", "data": data}
}

// Failed formats a standard basic-ops failure envelope.
func Failed(message string) JSONMap {
	return JSONMap{"code": "201", "message": message, "data": nil}
}

// RequestDoc decodes a JSON object from an HTTP request body.
func RequestDoc(r *http.Request) (JSONMap, error) {
	var in JSONMap
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 2<<20))
	dec.UseNumber()
	if err := dec.Decode(&in); err != nil {
		return nil, err
	}
	return in, nil
}

// DecodeJSONRows decodes single-column JSON object rows into a slice of maps.
func DecodeJSONRows(rows *sql.Rows) ([]JSONMap, error) {
	defer rows.Close()
	items := []JSONMap{}
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var item JSONMap
		if err := json.Unmarshal(raw, &item); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

// StringVal safely extracts a string value from a JSONMap field.
func StringVal(v any) string { s, _ := v.(string); return s }

// IntVal parses an integer from json.Number, float64, int, or string.
func IntVal(v any) int {
	switch x := v.(type) {
	case json.Number:
		n, _ := x.Int64()
		return int(n)
	case float64:
		return int(x)
	case int:
		return x
	case string:
		n, _ := strconv.Atoi(x)
		return n
	}
	return 0
}

// SystemList executes a repeatable-read count + paged JSON projection query.
func SystemList(ctx context.Context, db *sql.DB, p SystemPaging, projection, source, order string, args ...any) (JSONMap, error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var total int64
	if err = tx.QueryRowContext(ctx, "SELECT count(*) "+source, args...).Scan(&total); err != nil {
		return nil, err
	}
	n := len(args)
	query := "SELECT " + projection + " " + source + " ORDER BY " + order + " LIMIT $" + strconv.Itoa(n+1) + " OFFSET $" + strconv.Itoa(n+2)
	rows, err := tx.QueryContext(ctx, query, append(args, p.Size, (p.Number-1)*p.Size)...)
	if err != nil {
		return nil, err
	}
	list, err := DecodeJSONRows(rows)
	if err != nil {
		return nil, err
	}
	return JSONMap{"status": "0000", "pageNum": p.Number, "pageSize": p.Size, "list": list, "total": total}, tx.Commit()
}
