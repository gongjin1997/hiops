package site

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"

	"github.com/lib/pq"

	"hiops/internal/delivery/version"
	"hiops/internal/store"
)

// MaskSnapshotParamsTx updates only display metadata. A version that is
// no longer ready still protects its own parameters.
func MaskSnapshotParamsTx(ctx context.Context, tx *sql.Tx, product string, ids []string, entries []RedactedParamEntry) error {
	if len(entries) == 0 {
		return nil
	}
	display := FrozenParameters{Entries: entries}
	return display.applyDefinitions(ctx, tx, product, ids, nil)
}

// Only a new snapshot loads defaults, and each default belongs to one
// version even when the current plan happens to have a single target.
func (f *FrozenParameters) applyDefinitions(ctx context.Context, tx *sql.Tx, product string, ids []string, targets map[ParameterTarget]bool) error {
	used := make(map[version.ServiceKey]bool, len(targets))
	for t, active := range targets {
		if active {
			used[version.ServiceKey{VersionID: t.VersionID, Name: t.ServiceName}] = true
		}
	}
	protected := map[string]bool{}
	for _, e := range f.Entries {
		if strings.TrimSpace(e.Key) == "" {
			return errors.New("缺少参数名")
		}
		if e.Sensitive {
			protected[paramLookupKey(e.Scope, e.ServiceName, e.Key)] = true
		}
	}
	// 同一次回滚可能引用多个版本，同名参数在某个版本限定目标，在另一个版本共用。
	// 只把这些键拆为版本值，其余手填参数仍只封存一次。
	type definition struct {
		id, key string
		param   version.ParamDefinition
	}
	var definitions []definition
	split := map[string]bool{}
	err := store.EachRow(ctx, tx, func(rows *sql.Rows) error {
		var id string
		var d version.ParamDefinition
		if err := rows.Scan(&id, &d.Scope, &d.Service, &d.Key, &d.TargetKind, &d.Type, &d.Sensitive, &d.DefaultValue); err != nil {
			return err
		}
		key := paramLookupKey(d.Scope, d.Service, d.Key)
		if d.IsSensitive() {
			protected[key] = true
		}
		if f.Plain != nil {
			if targets != nil && d.Scope == "service" && !used[version.ServiceKey{VersionID: id, Name: d.Service}] {
				return nil
			}
			definitions = append(definitions, definition{id, key, d})
			if d.TargetKind != "" {
				split[key] = true
			}
		}
		return nil
	}, `SELECT p.version_id,p.scope,p.service_name,p.param_key,p.target_kind,p.param_type,p.sensitive,
 CASE WHEN $3 AND v.status='ready' THEN p.default_value ELSE '' END
 FROM delivery_version_params p JOIN delivery_product_versions v ON v.id=p.version_id
 WHERE v.product=$1 AND v.id=ANY($2::text[])
 ORDER BY p.version_id,p.scope,p.service_name,p.param_key`, product, pq.Array(ids), f.Plain != nil)
	if err != nil {
		return err
	}
	if f.Plain != nil {
		replaced := map[string]bool{}
		for _, item := range definitions {
			d, key := item.param, item.key
			if d.TargetKind != "" && targets != nil && !targets[ParameterTarget{item.id, d.Service, d.TargetKind}] {
				continue
			}
			saved, present := f.Plain[key]
			value, used := parameterValue(saved, d)
			if !used && !(split[key] && present) {
				continue
			}
			entry := RedactedParamEntry{VersionID: item.id, TargetKind: d.TargetKind, Scope: d.Scope, ServiceName: d.Service, Key: d.Key, Value: value}
			f.Plain[entry.SnapshotKey()] = value
			f.Entries = append(f.Entries, entry)
			replaced[key] = true
		}
		for key := range split {
			delete(f.Plain, key)
		}
		f.Entries = slices.DeleteFunc(f.Entries, func(e RedactedParamEntry) bool {
			return e.VersionID == "" && (replaced[e.SnapshotKey()] || split[e.SnapshotKey()])
		})
	}
	for i := range f.Entries {
		e := &f.Entries[i]
		if protected[paramLookupKey(e.Scope, e.ServiceName, e.Key)] {
			e.Sensitive = true
			e.Value = "已设置"
		}
	}
	return nil
}
