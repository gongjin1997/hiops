// Package rotate re-encrypts every stored secret with the active credential
// key, and checks that every stored secret opens.
package rotate

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"hiops/internal/keyring"

	"github.com/lib/pq"
)

const (
	DefaultBatchSize = 100
	platformScope    = "platform"
	maxFailures      = 20
)

// StoreCount reports the rotated or checked values of one sealed column.
type StoreCount struct {
	Scope   string `json:"scope"`
	Store   string `json:"store"`
	Rotated int64  `json:"rotated,omitempty"`
	Checked int64  `json:"checked,omitempty"`
	Active  int64  `json:"active,omitempty"`
	Old     int64  `json:"old,omitempty"`
}

// RotateReport summarizes a rotation.
type RotateReport struct {
	ActiveKeyID  string       `json:"activeKeyId"`
	TotalRotated int64        `json:"totalRotated"`
	Stores       []StoreCount `json:"stores"`
}

// VerifyFailure names a value that does not open. Owners can contain names,
// so they stay out of it.
type VerifyFailure struct {
	Scope string
	Store string
	RowID string
}

// VerifyReport summarizes a check of every stored secret.
type VerifyReport struct {
	ActiveKeyID string
	Checked     int64
	Active      int64 // sealed with the active key
	Old         int64 // sealed with a previous key
	Failed      int64
	InFlight    map[string]int64 // unfinished work that holds sealed input
	Stores      []StoreCount
	Failures    []VerifyFailure // the first few
}

func (r VerifyReport) OK() bool { return r.Failed == 0 }

// ValidateBatchSize checks a batch size given on the command line.
func ValidateBatchSize(batch int) error {
	if batch < 1 || batch > 10000 {
		return errors.New("--batch 必须介于 1 与 10000 之间")
	}
	return nil
}

// RotateAll re-encrypts everything not yet sealed with the active key, one
// transaction per batch, so an interrupted run continues where it stopped. A
// value that does not open stops the run and is named in the error.
func RotateAll(ctx context.Context, db *sql.DB, kr *keyring.Keyring, batch int) (RotateReport, error) {
	report := RotateReport{ActiveKeyID: kr.Active()}
	err := eachColumn(ctx, db, func(sc scope, col sealedColumn) error {
		n, err := rotateColumn(ctx, db, kr, sc, col, batch)
		report.TotalRotated += n
		report.Stores = append(report.Stores, StoreCount{Scope: sc.name, Store: col.name, Rotated: n})
		return err
	})
	return report, err
}

// VerifyAll opens every stored secret without changing anything.
func VerifyAll(ctx context.Context, db *sql.DB, kr *keyring.Keyring) (VerifyReport, error) {
	report := VerifyReport{ActiveKeyID: kr.Active(), InFlight: map[string]int64{}}
	err := eachColumn(ctx, db, func(sc scope, col sealedColumn) error {
		count := StoreCount{Scope: sc.name, Store: col.name}
		err := inScope(ctx, db, sc, true, func(tx *sql.Tx) error {
			return col.scan(ctx, tx, sc.env, page{}, func(v sealedValue) error {
				count.Checked++
				plain, err := v.open(kr)
				clear(plain)
				switch {
				case err != nil:
					report.Failed++
					if len(report.Failures) < maxFailures {
						report.Failures = append(report.Failures, VerifyFailure{Scope: sc.name, Store: col.name, RowID: v.row()})
					}
				case kr.HasActiveHeader(v.sealed):
					count.Active++
				default:
					count.Old++
				}
				return nil
			})
		})
		report.Checked += count.Checked
		report.Active += count.Active
		report.Old += count.Old
		report.Stores = append(report.Stores, count)
		return err
	})
	if err != nil {
		return report, err
	}
	for _, work := range inFlight {
		var n int64
		if err := db.QueryRowContext(ctx, work.query).Scan(&n); err != nil {
			return report, err
		}
		if n > 0 {
			report.InFlight[work.name] = n
		}
	}
	return report, nil
}

// scope is the platform or one environment, each with its own schema.
type scope struct {
	name   string // in reports
	env    string
	schema string // empty: the platform
}

func eachColumn(ctx context.Context, db *sql.DB, visit func(scope, sealedColumn) error) error {
	scopes := []scope{{name: platformScope}}
	rows, err := db.QueryContext(ctx, `SELECT environment_id, namespace FROM env_storages ORDER BY environment_id`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var sc scope
		if err := rows.Scan(&sc.env, &sc.schema); err != nil {
			return err
		}
		sc.name = "env:" + sc.env
		scopes = append(scopes, sc)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, sc := range scopes {
		for _, col := range sealedColumns {
			if col.env != (sc.schema != "") {
				continue
			}
			if err := visit(sc, col); err != nil {
				return err
			}
		}
	}
	return nil
}

func inScope(ctx context.Context, db *sql.DB, sc scope, readOnly bool, fn func(*sql.Tx) error) error {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: readOnly})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if sc.schema != "" {
		if _, err := tx.ExecContext(ctx, `SET LOCAL search_path TO `+pq.QuoteIdentifier(sc.schema)); err != nil {
			return err
		}
	}
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func rotateColumn(ctx context.Context, db *sql.DB, kr *keyring.Keyring, sc scope, col sealedColumn, batch int) (int64, error) {
	var total int64
	next := page{limit: batch, skip: keyring.Header(kr.Active())}
	for {
		var rows []sealedValue
		var changed int64
		err := inScope(ctx, db, sc, false, func(tx *sql.Tx) error {
			err := col.scan(ctx, tx, sc.env, next, func(v sealedValue) error {
				rows = append(rows, v)
				return nil
			})
			if err != nil || len(rows) == 0 {
				return err
			}
			// Published revisions are otherwise immutable.
			if _, err := tx.ExecContext(ctx, `SET LOCAL hiops.key_rotate_rewrap = 'on'`); err != nil {
				return err
			}
			for _, v := range rows {
				if kr.HasActiveHeader(v.sealed) {
					continue
				}
				plain, err := v.open(kr)
				if err != nil {
					return fmt.Errorf("[%s] %s 记录 %s 无法解开，轮换已停止: %w", sc.name, col.name, v.row(), err)
				}
				sealed := kr.Seal(v.owner, plain)
				clear(plain)
				if err := col.store(ctx, tx, v.id, sealed); err != nil {
					return err
				}
				changed++
			}
			return nil
		})
		if err != nil {
			return total, err
		}
		total += changed
		if len(rows) < batch {
			return total, nil
		}
		next.after = rows[len(rows)-1].id
	}
}

// page selects the rows to read. The zero page is every row, unlocked.
type page struct {
	after []string // key of the last row already seen
	limit int      // also locks the rows for the update
	skip  []byte   // leaves out bytea values that start with this header
}

type sealedValue struct {
	id     []string
	owner  string
	sealed []byte
	bad    error // the stored text is not a sealed value
}

func (v sealedValue) row() string { return strings.Join(v.id, "/") }

func (v sealedValue) open(kr *keyring.Keyring) ([]byte, error) {
	if v.bad != nil {
		return nil, v.bad
	}
	return kr.Open(v.owner, v.sealed)
}

func (col sealedColumn) scan(ctx context.Context, tx *sql.Tx, env string, p page, visit func(sealedValue) error) error {
	columns := slices.Concat(col.id, col.extra)
	q := `SELECT coalesce(` + strings.Join(columns, `::text, ''), coalesce(`) + `::text, ''), ` + col.value +
		` FROM ` + col.table + ` WHERE octet_length(` + col.value + `) > 0`
	if col.where != "" {
		q += ` AND ` + col.where
	}
	var args []any
	arg := func(v any) string {
		args = append(args, v)
		return "$" + strconv.Itoa(len(args))
	}
	if len(p.after) > 0 {
		after := make([]string, len(p.after))
		for i, v := range p.after {
			after[i] = arg(v)
		}
		q += ` AND (` + strings.Join(col.id, ", ") + `) > (` + strings.Join(after, ", ") + `)`
	}
	if len(p.skip) > 0 && col.text == nil {
		q += ` AND substring(` + col.value + ` FROM 1 FOR ` + strconv.Itoa(len(p.skip)) + `) IS DISTINCT FROM ` + arg(p.skip)
	}
	q += ` ORDER BY ` + strings.Join(col.id, ", ")
	if p.limit > 0 {
		// Wait for a concurrent edit. Skipping a locked row would report success with an old value left.
		q += ` LIMIT ` + strconv.Itoa(p.limit) + ` FOR UPDATE`
	}
	rows, err := tx.QueryContext(ctx, q, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		text := make([]string, len(columns))
		var raw []byte
		dst := make([]any, 0, len(columns)+1)
		for i := range text {
			dst = append(dst, &text[i])
		}
		if err := rows.Scan(append(dst, &raw)...); err != nil {
			return err
		}
		v := sealedValue{id: text[:len(col.id)], owner: col.owner(env, text), sealed: raw}
		if col.text != nil {
			v.sealed, v.bad = col.text.decode(string(raw))
		}
		if err := visit(v); err != nil {
			return err
		}
	}
	return rows.Err()
}

func (col sealedColumn) store(ctx context.Context, tx *sql.Tx, id []string, sealed []byte) error {
	args := []any{sealed}
	if col.text != nil {
		args[0] = col.text.encode(sealed)
	}
	set := col.set
	if set == "" {
		set = col.value + ` = $1`
	}
	where := make([]string, len(id))
	for i, v := range id {
		args = append(args, v)
		where[i] = col.id[i] + ` = $` + strconv.Itoa(len(args))
	}
	_, err := tx.ExecContext(ctx, `UPDATE `+col.table+` SET `+set+` WHERE `+strings.Join(where, " AND "), args...)
	return err
}

func (f *textForm) encode(sealed []byte) string { return f.prefix + f.encoding.EncodeToString(sealed) }

func (f *textForm) decode(text string) ([]byte, error) {
	body, ok := strings.CutPrefix(text, f.prefix)
	if !ok {
		return nil, errors.New("密文格式无效")
	}
	return f.encoding.DecodeString(body)
}
