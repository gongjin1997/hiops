package host

import (
	"context"
	"database/sql"
	"fmt"
	"net"
	"time"

	"hiops/internal/cmdb/catalog"
)

var managedHosts = catalog.NewAssetCatalog(catalog.HostKind, "host", "appid", "host_name host_innerip group_id", "", nil)

func HostRecord(ctx context.Context, q catalog.Reader, app, id string) (catalog.Doc, error) {
	return catalog.CatalogRow(ctx, q, managedHosts, app, id)
}

// FindHostMatch finds the host in use with this name or address. Retired hosts are
// left out (A-01), so a retired machine's name and address can be registered again.
func FindHostMatch(ctx context.Context, q catalog.Reader, app, hostname, address string) (catalog.Doc, error) {
	p := catalog.Where(catalog.HostKind)
	p.Match("appid", app)
	p.Conditions = append(p.Conditions, "lower(coalesce(payload->>'lifecycle_status',''))<>'retired' AND coalesce(payload->>'retired_at','')=''")
	if hostname != "" && address != "" {
		p.Args = append(p.Args, hostname, address)
		p.Conditions = append(p.Conditions, fmt.Sprintf("(payload->>'host_name'=$%d OR payload->>'host_innerip'=$%d)", len(p.Args)-1, len(p.Args)))
	} else if hostname != "" {
		p.Match("host_name", hostname)
	} else if address != "" {
		p.Match("host_innerip", address)
	} else {
		return nil, nil
	}
	return catalog.First(ctx, q, p)
}

func SaveManagedHost(ctx context.Context, tx *sql.Tx, app, actor string, in catalog.Doc) (catalog.Doc, error) {
	return SaveManagedHostWithSource(ctx, tx, app, app, actor, in, catalog.FieldSourceManual)
}

func SaveManagedHostWithSource(ctx context.Context, tx *sql.Tx, project, app, actor string, in catalog.Doc, source string) (catalog.Doc, error) {
	hostname, address := in.Str("host_name"), in.Str("host_innerip")
	if net.ParseIP(address) == nil {
		return nil, catalog.NewRejected(400, "required param host_innerip is blank or is not valid.")
	}
	if hostname == "" || catalog.JavaLength(hostname) > 32 {
		return nil, catalog.NewRejected(400, "required param host_name is blank contains more than 32 characters.")
	}
	if !catalog.HostNamePattern.MatchString(hostname) {
		return nil, catalog.NewRejected(400, "required param host_name is not valid.")
	}
	existing, err := FindHostMatch(ctx, tx, app, hostname, address)
	if err != nil {
		return nil, err
	}
	if existing != nil {
		return nil, catalog.Invalid("The host(host_name or host_innerip) already exists!")
	}
	in["id"], in["appid"] = catalog.NewID(true), app
	if in.Str("lifecycle_status") == "" {
		in["lifecycle_status"] = catalog.HostLifecycleActive
	}
	if in.Str("channel_type") == "" {
		in["channel_type"] = catalog.ComputeHostChannelType(in)
	}
	if catalog.HostInt64(in["revision"]) < 1 {
		in["revision"] = 1
	}
	if err := catalog.NormalizeHostMasterDataRefs(ctx, tx, app, in); err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	keys := make([]string, 0, len(in))
	for k := range in {
		keys = append(keys, k)
	}
	catalog.RecordHostFieldSources(in, keys, source, now)
	if project == "" {
		project = app
	}
	if _, _, _, err := catalog.ApplyRegionRulesToHostTx(ctx, tx, project, in, now); err != nil {
		return nil, err
	}
	catalog.AssetChanges(in, actor, true)
	return in, catalog.Persist(ctx, tx, catalog.HostKind, in, true)
}

func UpdateManagedHost(ctx context.Context, tx *sql.Tx, app, actor string, change catalog.Doc, binding bool) (catalog.Doc, error) {
	id := change.Str("id")
	if !catalog.HasText(id) {
		return nil, catalog.Invalid("required params id is blank.")
	}
	current, err := HostRecord(ctx, tx, app, id)
	if err != nil {
		return nil, err
	}
	if current == nil {
		return nil, catalog.Invalid("invalid params, property is not exists.")
	}
	if v := change.Str("appid"); v != "" && v != app {
		return nil, catalog.Invalid("bad request params, appid can't update.")
	}
	if v := change.Str("host_innerip"); v != "" && v != current.Str("host_innerip") {
		return nil, catalog.Invalid("bad request params, hostInnerip can't update.")
	}
	if binding {
		if value, ok := change["service_group"]; ok {
			current["service_group"] = value
		}
	} else {
		changedKeys := make([]string, 0, len(change))
		for key, value := range change {
			switch key {
			case "id", "appid", "host_innerip", "created_by", "created_date", "last_updated_by", "last_updated_date", catalog.FieldSourcesKey,
				"lifecycle_status", "retired_at", "retired_by", "retire_reason":
				continue
			}
			if value != nil {
				current[key] = value
				changedKeys = append(changedKeys, key)
			}
		}
		catalog.RecordHostFieldSources(current, changedKeys, catalog.FieldSourceManual, time.Now().UTC())
		if err := catalog.NormalizeHostMasterDataRefs(ctx, tx, app, current); err != nil {
			return nil, err
		}
	}
	catalog.AssetChanges(current, actor, false)
	return current, catalog.Persist(ctx, tx, catalog.HostKind, current, true)
}
