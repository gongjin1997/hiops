package legacycmdb

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

const (
	groups       = "modelgroup"
	models       = "model"
	columns      = "modelcolumns"
	types        = "association"
	associations = "modelassociation"
	topology     = "businessmodel"
	systemApp    = "cmdb_system"
)

// Schema stores the original document families as independently keyed rows.
const Schema = `
CREATE TABLE legacy_cmdb_documents (
 kind text NOT NULL,
 id text NOT NULL,
 seq bigint GENERATED ALWAYS AS IDENTITY,
 payload jsonb NOT NULL,
 PRIMARY KEY(kind,id),
 CHECK (jsonb_typeof(payload) = 'object'),
 CHECK ((payload->>'id') IS NOT DISTINCT FROM id)
);
CREATE INDEX legacy_cmdb_seq_idx ON legacy_cmdb_documents(kind,seq);
CREATE INDEX legacy_cmdb_unique_idx ON legacy_cmdb_documents(kind,(payload->>'uniqueId'),(payload->>'appid'));
CREATE INDEX legacy_cmdb_type_idx ON legacy_cmdb_documents(kind,(payload->>'appId'),(payload->>'asstId'));
CREATE INDEX legacy_cmdb_src_idx ON legacy_cmdb_documents(kind,(payload->>'appId'),(payload->>'srcModel'));
CREATE INDEX legacy_cmdb_dest_idx ON legacy_cmdb_documents(kind,(payload->>'appId'),(payload->>'destModel'));
`

type doc map[string]any

func (d doc) str(key string) string { v, _ := d[key].(string); return v }
func (d doc) shown(key string) string {
	if d[key] == nil {
		return "null"
	}
	return d.str(key)
}

type reader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

type predicate struct {
	conditions []string
	args       []any
}

func where(kind string) predicate { return predicate{[]string{"kind=$1"}, []any{kind}} }
func (p *predicate) add(expression string, value any) {
	p.args = append(p.args, value)
	p.conditions = append(p.conditions, strings.ReplaceAll(expression, "?", fmt.Sprintf("$%d", len(p.args))))
}
func (p *predicate) match(key, value string) { p.add("payload->>'"+key+"'=?", value) }
func (p *predicate) optional(key, value string) {
	if hasText(value) {
		p.match(key, value)
	}
}
func (p predicate) sql() string { return strings.Join(p.conditions, " AND ") }

func many(ctx context.Context, q reader, p predicate, sort string, limit, offset int) ([]doc, error) {
	p.args = append(p.args, limit, offset)
	statement := fmt.Sprintf("SELECT payload FROM legacy_cmdb_documents WHERE %s ORDER BY %s LIMIT $%d OFFSET $%d",
		p.sql(), sort, len(p.args)-1, len(p.args))
	rows, err := q.QueryContext(ctx, statement, p.args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]doc, 0)
	for rows.Next() {
		d, err := scanDocument(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func scanDocument(row interface{ Scan(...any) error }) (doc, error) {
	var payload []byte
	if err := row.Scan(&payload); err != nil {
		return nil, err
	}
	var d doc
	decoder := json.NewDecoder(strings.NewReader(string(payload)))
	decoder.UseNumber()
	err := decoder.Decode(&d)
	return d, err
}

func first(ctx context.Context, q reader, p predicate) (doc, error) {
	d, err := scanDocument(q.QueryRowContext(ctx, "SELECT payload FROM legacy_cmdb_documents WHERE "+p.sql()+" ORDER BY seq LIMIT 1", p.args...))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return d, err
}

func byID(ctx context.Context, q reader, kind, id string) (doc, error) {
	p := where(kind)
	p.add("id=?", id)
	return first(ctx, q, p)
}

func persist(ctx context.Context, tx *sql.Tx, kind string, d doc, replace bool) error {
	fields := make(doc, len(d))
	for k, v := range d {
		if v != nil {
			fields[k] = v
		}
	}
	payload, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	update := "legacy_cmdb_documents.payload || EXCLUDED.payload"
	if replace {
		update = "EXCLUDED.payload"
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO legacy_cmdb_documents(kind,id,payload) VALUES($1,$2,$3)
ON CONFLICT(kind,id) DO UPDATE SET payload=`+update, kind, d.str("id"), string(payload))
	return err
}

func remove(ctx context.Context, tx *sql.Tx, kind, id string) error {
	_, err := tx.ExecContext(ctx, "DELETE FROM legacy_cmdb_documents WHERE kind=$1 AND id=$2", kind, id)
	return err
}

func newID(compact bool) string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	s := hex.EncodeToString(b[:])
	if compact {
		return s
	}
	return s[:8] + "-" + s[8:12] + "-" + s[12:16] + "-" + s[16:20] + "-" + s[20:]
}
