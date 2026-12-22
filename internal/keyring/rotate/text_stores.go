package rotate

import (
	"context"
	"database/sql"
	"encoding/base64"
	"fmt"
	"strings"

	"hiops/internal/keyring"
)

// textStore describes a credential kept as base64 text (optionally behind a prefix) in a
// text column or a jsonb field, rather than as raw bytea (F-11). Rows are walked in id
// order; rows already sealed with the active key are left as they are.
type textStore struct {
	name    string
	table   string
	control bool   // control-plane table (root schema); otherwise per environment
	columns string // id first, then the value, then any columns the owner needs
	where   string // rows that hold a sealed value
	prefix  string
	update  string                                              // $1 id, $2 new text value
	owner   func(sc envScope, id string, extra []string) string // extra: the columns after the value
}

var textStores = []textStore{
	{
		name: "ops_execution_accounts", table: "ops_execution_accounts", control: true,
		columns: "id, secret_enc, env_id", where: "secret_enc LIKE 'sealed:%'", prefix: "sealed:",
		update: `UPDATE ops_execution_accounts SET secret_enc=$2 WHERE id=$1`,
		owner:  func(_ envScope, id string, c []string) string { return "ops_account:" + c[0] + ":" + id },
	},
	{
		name: "delivery_site_param_values", table: "delivery_site_param_values", control: true,
		columns: "id, value_text, env_id, product, param_key", where: "sensitive AND value_text LIKE 'sealed:%'", prefix: "sealed:",
		update: `UPDATE delivery_site_param_values SET value_text=$2 WHERE id=$1`,
		owner:  func(_ envScope, _ string, c []string) string { return c[0] + ":" + c[1] + ":" + c[2] },
	},
	{
		name: "delivery_v2_param_snapshots", table: "delivery_v2_param_snapshots", control: true,
		columns: "id, values_enc", where: "values_enc LIKE 'sealed:%'", prefix: "sealed:",
		update: `UPDATE delivery_v2_param_snapshots SET values_enc=$2 WHERE id=$1`,
		owner:  func(_ envScope, id string, _ []string) string { return "delivery_param_snapshot:" + id },
	},
	{
		name: "cmdb_accounts", table: "cmdb_accounts",
		columns: "id, payload->>'credentialSealed'", where: "coalesce(payload->>'credentialSealed','')<>''",
		update: `UPDATE cmdb_accounts SET payload=jsonb_set(payload,'{credentialSealed}',to_jsonb($2::text)) WHERE id=$1`,
		owner:  func(sc envScope, id string, _ []string) string { return "cmdb_account/" + sc.envID + "/" + id },
	},
}

type textRow struct {
	id     string
	sealed []byte
	owner  string
	bad    error
}

// scanTextStore reads up to limit rows after id `after` (limit <= 0: all rows).
func scanTextStore(ctx context.Context, tx *sql.Tx, st textStore, sc envScope, after string, limit int, forUpdate bool) ([]textRow, error) {
	q := `SELECT ` + st.columns + ` FROM ` + st.table + ` WHERE (` + st.where + `) AND id > $1 ORDER BY id`
	args := []any{after}
	if limit > 0 {
		q += ` LIMIT $2`
		args = append(args, limit)
	}
	if forUpdate {
		q += ` FOR UPDATE`
	}
	rows, err := tx.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	n := strings.Count(st.columns, ",") + 1
	var out []textRow
	for rows.Next() {
		vals := make([]sql.NullString, n)
		ptrs := make([]any, n)
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		cols := make([]string, n)
		for i, v := range vals {
			cols[i] = v.String
		}
		row := textRow{id: cols[0], owner: st.owner(sc, cols[0], cols[2:])}
		row.sealed, row.bad = base64.StdEncoding.DecodeString(strings.TrimPrefix(cols[1], st.prefix))
		out = append(out, row)
	}
	return out, rows.Err()
}

func rotateTextStore(ctx context.Context, db *sql.DB, sc envScope, st textStore, kr *keyring.Keyring, batch int) (int64, error) {
	var total int64
	after := ""
	for {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		tx, err := beginScopedTx(ctx, db, sc.schema, false)
		if err != nil {
			return total, err
		}
		if ok, err := tableExists(ctx, tx, st.table); err != nil || !ok {
			_ = tx.Rollback()
			return total, err
		}
		rows, err := scanTextStore(ctx, tx, st, sc, after, batch, true)
		if err != nil {
			_ = tx.Rollback()
			return total, err
		}
		var n int64
		for _, row := range rows {
			after = row.id
			if row.bad != nil {
				_ = tx.Rollback()
				return total, fmt.Errorf("表 %s.%s 记录 id=%s 凭据格式无效，轮换已停止: %w", sc.schema, st.table, row.id, row.bad)
			}
			if kr.HasActiveHeader(row.sealed) {
				continue
			}
			plain, err := kr.Open(row.owner, row.sealed)
			if err != nil {
				_ = tx.Rollback()
				return total, fmt.Errorf("表 %s.%s 记录 id=%s 凭据无法解开，轮换已停止: %w", sc.schema, st.table, row.id, err)
			}
			next := st.prefix + base64.StdEncoding.EncodeToString(kr.Seal(row.owner, plain))
			clear(plain)
			if _, err := tx.ExecContext(ctx, st.update, row.id, next); err != nil {
				_ = tx.Rollback()
				return total, err
			}
			n++
		}
		if err := tx.Commit(); err != nil {
			return total, err
		}
		total += n
		if len(rows) < batch {
			return total, nil
		}
	}
}

// verifyTextStore checks every row of st without changing anything.
func verifyTextStore(ctx context.Context, tx *sql.Tx, sc envScope, st textStore, kr *keyring.Keyring) (checked, active, legacy int64, fails []VerifyFailure, err error) {
	ok, err := tableExists(ctx, tx, st.table)
	if err != nil || !ok {
		return 0, 0, 0, nil, err
	}
	rows, err := scanTextStore(ctx, tx, st, sc, "", 0, false)
	if err != nil {
		return 0, 0, 0, nil, err
	}
	scope := "platform"
	if !st.control {
		scope = "env:" + sc.envID
	}
	for _, row := range rows {
		checked++
		if row.bad == nil {
			var plain []byte
			plain, row.bad = kr.Open(row.owner, row.sealed)
			clear(plain)
		}
		switch {
		case row.bad != nil:
			// Owners can contain names, so they stay out of the report.
			fails = append(fails, VerifyFailure{Scope: scope, Store: st.name, RowID: row.id, Error: "无法解开凭据"})
		case kr.HasActiveHeader(row.sealed):
			active++
		default:
			legacy++
		}
	}
	return checked, active, legacy, fails, nil
}
