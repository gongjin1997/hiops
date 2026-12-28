package host

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"hiops/internal/audit"
	"hiops/internal/cmdb/catalog"
	"hiops/internal/cmdb/hostref"
	"hiops/internal/store"
)

const hostTaken = "主机名或 IP 地址在当前环境已存在"

func hostRevision(host catalog.Doc) int { return max(1, int(catalog.HostInt64(host["revision"]))) }

// HostRecord 按编号读一台主机，没有时返回 nil。
func HostRecord(ctx context.Context, q catalog.Reader, app, id string) (catalog.Doc, error) {
	d, err := catalog.ScanDocument(q.QueryRowContext(ctx, `SELECT payload FROM cmdb_instances
 WHERE kind=$1 AND id=$2 AND payload->>'appid'=$3`, catalog.HostKind, id, app))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return d, err
}

// 已退役主机的名称和地址可以重新登记。
func hostTakenByOther(ctx context.Context, q catalog.Reader, app, name, address, self string) (bool, error) {
	var taken bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM cmdb_instances h
 WHERE h.payload->>'appid'=$1 AND h.id<>$4 AND `+hostref.InUse("h")+`
 AND (h.payload->>'host_name'=$2 OR h.payload->>'host_innerip'=$3))`, app, name, address, self).Scan(&taken)
	return taken, err
}

// finishHost 补齐经过 readEdit 和归属校验的新主机。导入和单台登记共用字段来源和归类逻辑。
func finishHost(scope catalog.Scope, at places, in catalog.Doc, now time.Time) {
	in["id"], in["appid"], in["revision"] = store.UID(), scope.App, 1
	in["channel_type"] = catalog.ComputeHostChannelType(in)
	at.master.Normalize(in)
	keys := make([]string, 0, len(in))
	for key := range in {
		if !slices.Contains(fixedFields, key) {
			keys = append(keys, key)
		}
	}
	catalog.RecordHostFieldSources(in, keys, catalog.FieldSourceManual, now)
	at.classify(in, now)
	catalog.AssetChanges(in, scope.Actor.ID, true)
}

// 系统字段不标为手工填写。
var fixedFields = []string{"id", "appid", catalog.FieldSourcesKey, "revision", "channel_type", "lifecycle_status"}

func creationAudit(scope catalog.Scope, host catalog.Doc) audit.Event {
	return scope.AuditEvent("cmdb.host.create", host.Str("id"), map[string]any{"name": host.Str("host_name"), "address": host.Str("host_innerip")})
}

func insertHost(ctx context.Context, tx *sql.Tx, scope catalog.Scope, host catalog.Doc) error {
	if err := catalog.Persist(ctx, tx, catalog.HostKind, host); err != nil {
		return err
	}
	return audit.RecordEnv(ctx, tx, creationAudit(scope, host))
}

// insertHosts 在资产目录锁内一次写入所有经校验的新主机，保留表格顺序和逐台审计。
func insertHosts(ctx context.Context, tx *sql.Tx, scope catalog.Scope, hosts []catalog.Doc) error {
	events := make([]audit.Event, len(hosts))
	for i, host := range hosts {
		events[i] = creationAudit(scope, host)
	}
	payload, err := json.Marshal(hosts)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO cmdb_instances(kind,id,payload)
 SELECT $1,doc->>'id',doc FROM jsonb_array_elements($2::jsonb) WITH ORDINALITY AS rows(doc,ord) ORDER BY ord`, catalog.HostKind, string(payload)); err != nil {
		return err
	}
	return audit.RecordEnvBatch(ctx, tx, events)
}
