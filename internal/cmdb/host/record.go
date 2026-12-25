package host

import (
	"context"
	"database/sql"
	"fmt"
	"net"
	"net/http"
	"slices"
	"time"

	"hiops/internal/cmdb/catalog"
	"hiops/internal/cmdb/hostref"
	"hiops/internal/cmdb/region"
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

// SaveManagedHost 登记一台主机，用在组件安装这类没有环境编号的地方。
func SaveManagedHost(ctx context.Context, tx *sql.Tx, app, actor string, in catalog.Doc) (catalog.Doc, error) {
	return SaveManagedHostWithSource(ctx, tx, app, app, actor, in, catalog.FieldSourceManual)
}

// SaveManagedHostWithSource 登记一台主机：查重、统一基础数据、按区域规则归类，再保存。
// 调用方要先拿资产目录的锁，查重才算数。
func SaveManagedHostWithSource(ctx context.Context, tx *sql.Tx, project, app, actor string, in catalog.Doc, source string) (catalog.Doc, error) {
	name, address := in.Str("host_name"), in.Str("host_innerip")
	if net.ParseIP(address) == nil {
		return nil, catalog.Invalid("主机 IP 地址无效")
	}
	if name == "" || catalog.JavaLength(name) > maxHostName || !catalog.HostNamePattern.MatchString(name) {
		return nil, catalog.Invalid("主机名只能由字母、数字、点、下划线和短横线组成，不能超过 32 个字符")
	}
	if other, err := otherHost(ctx, tx, app, name, address, ""); err != nil {
		return nil, err
	} else if other != nil {
		return nil, catalog.NewRejected(http.StatusConflict, hostTaken)
	}
	in["id"], in["appid"], in["revision"] = catalog.NewID(true), app, hostRevision(in)
	if in.Str("lifecycle_status") == "" {
		in["lifecycle_status"] = catalog.HostLifecycleActive
	}
	in["channel_type"] = catalog.ComputeHostChannelType(in)
	if err := normalize(ctx, tx, app, in); err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	keys := make([]string, 0, len(in))
	for key := range in {
		if !slices.Contains(fixedFields, key) || key == "host_innerip" {
			keys = append(keys, key)
		}
	}
	catalog.RecordHostFieldSources(in, keys, source, now)
	if project == "" {
		project = app
	}
	if _, err := region.ApplyTo(ctx, tx, project, in, now); err != nil {
		return nil, err
	}
	catalog.AssetChanges(in, actor, true)
	return in, catalog.Persist(ctx, tx, catalog.HostKind, in, true)
}

func normalize(ctx context.Context, tx *sql.Tx, app string, host catalog.Doc) error {
	master, err := catalog.LoadMasterData(ctx, tx, app)
	if err == nil {
		master.Normalize(host)
	}
	return err
}

// 这些字段有自己的改法，或者由系统维护，UpdateManagedHost 不接受。
var fixedFields = []string{
	"id", "appid", "host_innerip", "created_by", "created_date", "last_updated_by", "last_updated_date",
	catalog.FieldSourcesKey, "revision", "channel_type", "lifecycle_status", "retired_at", "retired_by", "retire_reason",
}

// UpdateManagedHost 按安装结果更新一台主机，change 里没写或者是 nil 的字段不动。
func UpdateManagedHost(ctx context.Context, tx *sql.Tx, app, actor string, change catalog.Doc) (catalog.Doc, error) {
	host, err := HostRecord(ctx, tx, app, change.Str("id"))
	if err != nil {
		return nil, err
	}
	if host == nil {
		return nil, catalog.Invalid(missingHost)
	}
	if address := change.Str("host_innerip"); address != "" && address != host.Str("host_innerip") {
		return nil, catalog.Invalid("主机 IP 地址不能修改")
	}
	var keys []string
	for key, value := range change {
		if value != nil && !slices.Contains(fixedFields, key) {
			host[key] = value
			keys = append(keys, key)
		}
	}
	catalog.RecordHostFieldSources(host, keys, catalog.FieldSourceManual, time.Now().UTC())
	if err = normalize(ctx, tx, app, host); err != nil {
		return nil, err
	}
	catalog.AssetChanges(host, actor, false)
	return host, catalog.Persist(ctx, tx, catalog.HostKind, host, true)
}
