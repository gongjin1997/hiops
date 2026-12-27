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
	defs, err := snapshotDefinitionsTx(ctx, tx, envID, product, ids, labels, false)
	if err != nil {
		return err
	}
	maskSnapshotEntries(entries, defs)
	return nil
}

func snapshotDefinitionsTx(ctx context.Context, tx *sql.Tx, envID, product string, ids, labels []string, includeDefaults bool) (map[string][]version.ParamDefinition, error) {
	if len(ids) == 0 && len(labels) == 0 {
		return nil, nil
	}
	// Historical declarations still protect the display even when a
	// version is no longer ready. Read values only when freezing a new run.
	rows, err := tx.QueryContext(ctx, `SELECT p.version_id,p.scope,p.service_name,p.param_key,p.param_type,p.sensitive,
 CASE WHEN $5 AND v.status='ready' THEN p.default_value ELSE '' END
 FROM delivery_version_params p JOIN delivery_product_versions v ON v.id=p.version_id
 WHERE v.product=$2 AND (v.scope='platform' OR (v.scope='env_local' AND v.env_id=$1))
 AND (v.id=ANY($3::text[]) OR v.version=ANY($4::text[]))
 ORDER BY p.version_id,p.scope,p.service_name,p.param_key`, envID, product, pq.Array(ids), pq.Array(labels), includeDefaults)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	defs := make(map[string][]version.ParamDefinition)
	for rows.Next() {
		var id string
		var d version.ParamDefinition
		if err := rows.Scan(&id, &d.Scope, &d.Service, &d.Key, &d.Type, &d.Sensitive, &d.DefaultValue); err != nil {
			return nil, err
		}
		defs[id] = append(defs[id], d)
	}
	return defs, rows.Err()
}

func maskSnapshotEntries(entries []ParamSnapshotEntry, defs map[string][]version.ParamDefinition) {
	protected := make(map[string]bool)
	for _, params := range defs {
		for _, d := range params {
			if d.IsSensitive() {
				protected[paramLookupKey(d.Scope, d.Service, d.Key)] = true
			}
		}
	}
	for _, p := range entries {
		if p.Sensitive {
			protected[paramLookupKey(p.Scope, p.ServiceName, p.Key)] = true
		}
	}
	for i := range entries {
		p := &entries[i]
		if protected[paramLookupKey(p.Scope, p.ServiceName, p.Key)] {
			p.Sensitive = true
			p.Value = "已设置"
		}
	}
}
