package catalog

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
	GroupsKind       = "modelgroup"
	ModelsKind       = "model"
	ColumnsKind      = "modelcolumns"
	TypesKind        = "association"
	AssociationsKind = "modelassociation"
	TopologyKind     = "businessmodel"
	SystemApp        = "cmdb_system"
)

// TableForKind maps a CMDB document kind to its dedicated split table and reports whether
// that table carries a kind discriminator column (P4-12).
func TableForKind(kind string) (table string, hasKindCol bool) {
	switch kind {
	case ModelsKind:
		return "cmdb_models", false
	case GroupsKind:
		return "cmdb_model_groups", false
	case ColumnsKind:
		return "cmdb_model_columns", false
	case TypesKind:
		return "cmdb_association_types", false
	case AssociationsKind:
		return "cmdb_associations", false
	case TopologyKind:
		return "cmdb_topology_levels", false
	case bizCatalog:
		return "cmdb_topology_nodes", false
	case "cmdb_dynamic_group_t":
		return "cmdb_dynamic_groups", false
	case processCatalog, hostProcessCatalog:
		return "cmdb_processes", true
	case SystemUserKind:
		return "cmdb_accounts", false
	case SystemUserHost:
		return "cmdb_account_hosts", false
	default:
		return "cmdb_instances", true
	}
}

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

type Predicate struct {
	Table      string
	Conditions []string
	Args       []any
	Lock       bool // 读出来要改，锁住这些行
}

func Where(kind string) Predicate {
	table, hasKind := TableForKind(kind)
	if hasKind {
		return Predicate{Table: table, Conditions: []string{"kind=$1"}, Args: []any{kind}}
	}
	return Predicate{Table: table, Conditions: []string{"TRUE"}, Args: nil}
}
func (p *Predicate) Add(expression string, value any) {
	p.Args = append(p.Args, value)
	p.Conditions = append(p.Conditions, strings.ReplaceAll(expression, "?", fmt.Sprintf("$%d", len(p.Args))))
}
func (p *Predicate) Match(key, value string) { p.Add("payload->>'"+key+"'=?", value) }

func (p Predicate) SQL() string { return strings.Join(p.Conditions, " AND ") }

// All 读出全部符合条件的记录，不截断。
func All(ctx context.Context, q Reader, p Predicate, sort string) ([]Doc, error) {
	statement := "SELECT payload FROM " + p.Table + " WHERE " + p.SQL() + " ORDER BY " + sort
	if p.Lock {
		statement += " FOR UPDATE"
	}
	rows, err := q.QueryContext(ctx, statement, p.Args...)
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

func First(ctx context.Context, q Reader, p Predicate) (Doc, error) {
	d, err := ScanDocument(q.QueryRowContext(ctx, "SELECT payload FROM "+p.Table+" WHERE "+p.SQL()+" ORDER BY seq LIMIT 1", p.Args...))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return d, err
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
	table, hasKind := TableForKind(kind)
	if hasKind {
		_, err = tx.ExecContext(ctx, `INSERT INTO `+table+`(kind,id,payload) VALUES($1,$2,$3)
ON CONFLICT(kind,id) DO UPDATE SET payload=EXCLUDED.payload`, kind, d.Str("id"), string(payload))
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO `+table+`(id,payload) VALUES($1,$2)
ON CONFLICT(id) DO UPDATE SET payload=EXCLUDED.payload`, d.Str("id"), string(payload))
	return err
}

func NewID(compact bool) string {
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
