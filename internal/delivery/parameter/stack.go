package parameter

import (
	"context"
	"database/sql"

	"github.com/lib/pq"
	"hiops/internal/delivery/wire"
	"hiops/internal/keyring"
)

// StackDefault is a read-only projection for stack admission. A NULL
// value means the selected source must not be used, even as a fallback.
type StackDefault struct {
	ID, Name, Key, Version string
	Value                  sql.NullString
}

// ReadStackDefaults preserves ReadDeploymentGlobalDefaults' current-row,
// raw spelling and normalized-key precedence without opening protected data.
func ReadStackDefaults(ctx context.Context, tx *sql.Tx, app string, keys []string) ([]StackDefault, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	const query = `SELECT DISTINCT ON (translate(key_name,'.-','__') COLLATE "C")
 id,key_name,translate(key_name,'.-','__'),xmin::text,
 CASE WHEN coalesce(encrypt_tag,'') IN ('','0','false') THEN
 CASE WHEN NOT starts_with(key_value,$3) AND NOT starts_with(key_value,$4) AND NOT starts_with(key_value,$5)
 THEN key_value END END
 FROM delivery_parameter_versions
 WHERE parameter_type='global' AND version_tag='last' AND appid=$1 AND key_value IS NOT NULL
 AND translate(key_name,'.-','__') COLLATE "C"=ANY($2::text[])
 ORDER BY translate(key_name,'.-','__') COLLATE "C",key_name COLLATE "C",last_updated_time DESC NULLS LAST,id`
	rows, err := tx.QueryContext(ctx, query, app, pq.Array(keys), wire.ProtectedGlobalPrefix, keyring.AESValuePrefix, keyring.SM4ValuePrefix)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []StackDefault
	for rows.Next() {
		var item StackDefault
		if err = rows.Scan(&item.ID, &item.Name, &item.Key, &item.Version, &item.Value); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}
