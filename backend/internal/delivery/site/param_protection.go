package site

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"

	"github.com/lib/pq"

	"hiops/internal/delivery/version"
)

// MaskSnapshotParamsTx updates only display metadata. A version that is
// no longer ready still protects its own parameters.
func MaskSnapshotParamsTx(ctx context.Context, tx *sql.Tx, product string, ids []string, entries []RedactedParamEntry) error {
	if len(entries) == 0 {
		return nil
	}
	display := FrozenParameters{Entries: entries}
	return display.applyDefinitions(ctx, tx, product, ids)
}

// Only a new snapshot loads defaults, and each default belongs to one
// version even when the current plan happens to have a single target.
func (f *FrozenParameters) applyDefinitions(ctx context.Context, tx *sql.Tx, product string, ids []string) error {
	protected := map[string]bool{}
	for _, e := range f.Entries {
		if strings.TrimSpace(e.Key) == "" {
			return errors.New("缺少参数名")
		}
		if e.Sensitive {
			protected[paramLookupKey(e.Scope, e.ServiceName, e.Key)] = true
		}
	}
	replaced := map[string]bool{}
	rows, err := tx.QueryContext(ctx, `SELECT p.version_id,p.scope,p.service_name,p.param_key,p.param_type,p.sensitive,
 CASE WHEN $3 AND v.status='ready' THEN p.default_value ELSE '' END
 FROM delivery_version_params p JOIN delivery_product_versions v ON v.id=p.version_id
 WHERE v.product=$1 AND v.id=ANY($2::text[])
 ORDER BY p.version_id,p.scope,p.service_name,p.param_key`, product, pq.Array(ids), f.Plain != nil)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var d version.ParamDefinition
		if err := rows.Scan(&id, &d.Scope, &d.Service, &d.Key, &d.Type, &d.Sensitive, &d.DefaultValue); err != nil {
			return err
		}
		key := paramLookupKey(d.Scope, d.Service, d.Key)
		if d.IsSensitive() {
			protected[key] = true
		}
		if value, used := parameterValue(f.Plain[key], d); used {
			entry := RedactedParamEntry{VersionID: id, Scope: d.Scope, ServiceName: d.Service, Key: d.Key, Value: value}
			f.Plain[entry.SnapshotKey()] = value
			f.Entries = append(f.Entries, entry)
			replaced[key] = true
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	f.Entries = slices.DeleteFunc(f.Entries, func(e RedactedParamEntry) bool {
		return e.VersionID == "" && replaced[e.SnapshotKey()]
	})
	for i := range f.Entries {
		e := &f.Entries[i]
		if protected[paramLookupKey(e.Scope, e.ServiceName, e.Key)] {
			e.Sensitive = true
			e.Value = "已设置"
		}
	}
	return nil
}
