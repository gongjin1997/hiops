package site

import (
	"context"
	"database/sql"

	"github.com/lib/pq"

	"hiops/internal/delivery/version"
)

// MaskSnapshotParamsTx applies the union of the plan's version declarations
// to the display copy only. Saved values and older snapshots can predate a
// change of classification. Some historical plans only have version labels.
func MaskSnapshotParamsTx(ctx context.Context, tx *sql.Tx, envID, product string, ids, labels []string, entries []ParamSnapshotEntry) error {
	if len(entries) == 0 {
		return nil
	}
	protected := make(map[string]bool)
	if len(ids) != 0 || len(labels) != 0 {
		rows, err := tx.QueryContext(ctx, `SELECT p.scope,p.service_name,p.param_key,p.param_type,p.sensitive
 FROM delivery_version_params p JOIN delivery_product_versions v ON v.id=p.version_id
 WHERE v.product=$2 AND (v.scope='platform' OR (v.scope='env_local' AND v.env_id=$1))
 AND (v.id=ANY($3::text[]) OR v.version=ANY($4::text[]))`,
			envID, product, pq.Array(ids), pq.Array(labels))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var d version.ParamDefinition
			if err := rows.Scan(&d.Scope, &d.Service, &d.Key, &d.Type, &d.Sensitive); err != nil {
				return err
			}
			if d.IsSensitive() {
				protected[paramLookupKey(d.Scope, d.Service, d.Key)] = true
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
	}
	for i := range entries {
		p := &entries[i]
		if p.Sensitive || protected[paramLookupKey(p.Scope, p.ServiceName, p.Key)] {
			p.Sensitive = true
			p.Value = "已设置"
		}
	}
	return nil
}
