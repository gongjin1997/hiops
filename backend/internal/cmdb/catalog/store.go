package catalog

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"

	"github.com/lib/pq"
)

const SystemApp = "cmdb_system"

type Doc map[string]any

func (d Doc) Str(key string) string { v, _ := d[key].(string); return v }
func (d Doc) Shown(key string) string {
	if d[key] == nil {
		return "null"
	}
	return d.Str(key)
}

type Reader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// HostRows 按应用读取主机。nil 表示全部，显式空集合不查询。order 由调用方指定固定的排序和行锁。
func HostRows(ctx context.Context, q Reader, app string, ids []string, order string) ([]Doc, error) {
	stmt := "SELECT payload FROM cmdb_instances WHERE kind=$1 AND payload->>'appid'=$2"
	args := []any{HostKind, app}
	if ids != nil {
		if len(ids) == 0 {
			return []Doc{}, nil
		}
		stmt += " AND id=ANY($3)"
		args = append(args, pq.Array(ids))
	}
	rows, err := q.QueryContext(ctx, stmt+" ORDER BY "+order, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Doc, 0)
	for rows.Next() {
		d, err := ScanDocument(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func ScanDocument(row interface{ Scan(...any) error }) (Doc, error) {
	var payload []byte
	if err := row.Scan(&payload); err != nil {
		return nil, err
	}
	var d Doc
	decoder := json.NewDecoder(strings.NewReader(string(payload)))
	decoder.UseNumber()
	err := decoder.Decode(&d)
	return d, err
}

func HostRevision(host Doc) int { return max(1, int(HostInt64(host["revision"]))) }

// SaveHost 与主机编辑、批量归类共用同一个修订号。
func SaveHost(ctx context.Context, tx *sql.Tx, actor string, host Doc) error {
	host["revision"] = HostRevision(host) + 1
	AssetChanges(host, actor, false)
	return Persist(ctx, tx, HostKind, host)
}

func Persist(ctx context.Context, tx *sql.Tx, kind string, d Doc) error {
	fields := make(Doc, len(d))
	for k, v := range d {
		if v != nil {
			fields[k] = v
		}
	}
	payload, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO cmdb_instances(kind,id,payload) VALUES($1,$2,$3)
ON CONFLICT(kind,id) DO UPDATE SET payload=EXCLUDED.payload`, kind, d.Str("id"), string(payload))
	return err
}
