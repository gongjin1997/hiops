package host

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"hiops/internal/audit"
	"hiops/internal/cmdb/catalog"
	"hiops/internal/cmdb/hostref"
)

const hostTaken = "主机名或 IP 地址在当前环境已存在"

func hostRevision(host catalog.Doc) int { return max(1, int(catalog.HostInt64(host["revision"]))) }

// HostRecord 按编号读一台主机，没有时返回 nil。
func HostRecord(ctx context.Context, q catalog.Reader, app, id string) (catalog.Doc, error) {
	p := catalog.Where(catalog.HostKind)
	p.Match("appid", app)
	p.Add("id=?", id)
	return catalog.First(ctx, q, p)
}

// otherHost 找在用的主机里谁占着这个名称或地址，self 不算。已退役的不算，所以退役主机的
// 名称和地址可以再登记。
func otherHost(ctx context.Context, q catalog.Reader, app, name, address, self string) (catalog.Doc, error) {
	p := catalog.Where(catalog.HostKind)
	p.Match("appid", app)
	p.Args = append(p.Args, address)
	p.Add(fmt.Sprintf("(payload->>'host_name'=? OR payload->>'host_innerip'=$%d)", len(p.Args)), name)
	p.Conditions = append(p.Conditions, "NOT "+hostref.Retired("cmdb_instances"))
	p.Add("id<>?", self)
	return catalog.First(ctx, q, p)
}

// finishHost 补齐经过 readEdit 和归属校验的新主机。导入和单台登记共用字段来源和归类逻辑。
func finishHost(scope catalog.Scope, at places, in catalog.Doc, now time.Time) {
	in["id"], in["appid"], in["revision"] = catalog.NewID(true), scope.App, 1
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
	if err := catalog.Persist(ctx, tx, catalog.HostKind, host, true); err != nil {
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
