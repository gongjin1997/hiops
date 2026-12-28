package parameter

import (
	"context"
	"database/sql"

	"github.com/lib/pq"

	"hiops/internal/keyring"
	"hiops/internal/recordformat"
)

// StackDefault is a read-only projection for stack admission. A NULL
// value means the selected source must not be used, even as a fallback.
type StackDefault struct {
	Key   string
	Value sql.NullString
}

// ReadStackDefaults picks the first raw key for each normalized spelling.
// A protected winner must still shadow any lower priority ordinary value.
func ReadStackDefaults(ctx context.Context, tx *sql.Tx, app string, keys []string) ([]StackDefault, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	const query = `SELECT DISTINCT ON (translate(key_name,'.-','__') COLLATE "C")
 translate(key_name,'.-','__'),
 CASE WHEN NOT sensitive AND key_value !~ $3 AND NOT starts_with(key_value,$4) AND NOT starts_with(key_value,$5)
 THEN key_value END
 FROM delivery_parameters
 WHERE parameter_type='global' AND appid=$1 AND translate(key_name,'.-','__') COLLATE "C"=ANY($2::text[])
 ORDER BY translate(key_name,'.-','__') COLLATE "C",key_name COLLATE "C"`
	rows, err := tx.QueryContext(ctx, query, app, pq.Array(keys), recordformat.ProtectedPattern(), keyring.AESValuePrefix, keyring.SM4ValuePrefix)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []StackDefault
	for rows.Next() {
		var item StackDefault
		if err = rows.Scan(&item.Key, &item.Value); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}
