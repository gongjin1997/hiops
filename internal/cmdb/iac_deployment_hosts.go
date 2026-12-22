package cmdb

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/netip"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"hiops/internal/agentproto"
	"hiops/internal/cmdb/catalog"
	"hiops/internal/cmdb/collect"
	cmdbhost "hiops/internal/cmdb/host"
)

// DeploymentHost identifies the enrolled node selected at job admission.
type DeploymentHost struct {
	Name, Address, NodeBinding string
	Cleanup                    bool
}

const (
	DeploymentHostJob       = "iac_deployment_host_job"
	DeploymentHostAsset     = "iac_deployment_host_asset"
	deploymentHostJobKind   = DeploymentHostJob
	deploymentHostAssetKind = DeploymentHostAsset
)

type deploymentHostLease struct {
	DeploymentHost
	Asset string
}

type deploymentHostJob struct {
	ID          string
	Environment string
	App         string
	Actor       string
	Hosts       []deploymentHostLease
}

type deploymentHostAsset struct {
	ID          string
	Environment string
	App         string
	Lease       deploymentHostLease
	Original    catalog.Doc
	Sequence    int64
	Keep        bool
	Jobs        []string
}

// ReserveDeploymentHosts registers hosts and obtains their leases in the
// caller's admission transaction. The caller owns the job's admission state.
func ReserveDeploymentHosts(ctx context.Context, tx *sql.Tx, environment, app, job, actor string, hosts []DeploymentHost) error {
	id, err := deploymentHostJobID(environment, app, job, actor)
	if err != nil {
		return err
	}
	if len(hosts) == 0 {
		return catalog.Invalid("部署主机不能为空")
	}
	request := slices.Clone(hosts)
	names, addresses := map[string]bool{}, map[string]bool{}
	for i, host := range request {
		addr, err := netip.ParseAddr(host.Address)
		if err != nil || addr.Zone() != "" || !catalog.HostNamePattern.MatchString(host.Name) || len(host.Name) > catalog.MaxHostNameLen ||
			!collect.InventoryText(host.NodeBinding, 1024) || names[host.Name] || addresses[addr.Unmap().String()] {
			return catalog.Invalid("部署主机标识重复或无效")
		}
		request[i].Address = addr.Unmap().String()
		names[host.Name], addresses[request[i].Address] = true, true
	}
	slices.SortFunc(request, func(a, b DeploymentHost) int { return strings.Compare(a.Name, b.Name) })
	return deploymentHostMutation(ctx, tx, app, func() error {
		var existing deploymentHostJob
		found, err := loadDeploymentHostRecord(ctx, tx, deploymentHostJobKind, id, &existing)
		if err != nil {
			return err
		}
		if found {
			if existing.Environment != environment || existing.App != app || existing.Actor != actor || len(existing.Hosts) != len(request) {
				return catalog.Invalid("原部署作业的主机租用不一致")
			}
			for i, lease := range existing.Hosts {
				if lease.DeploymentHost != request[i] {
					return catalog.Invalid("原部署作业的主机租用不一致")
				}
				if _, ok, err := DeploymentHostBinding(ctx, tx, environment, app, job, actor, lease.Name); err != nil {
					return err
				} else if !ok {
					return catalog.Invalid("原部署作业的主机绑定已变化")
				}
			}
			return nil
		}
		record := deploymentHostJob{ID: id, Environment: environment, App: app, Actor: actor, Hosts: make([]deploymentHostLease, 0, len(request))}
		for _, host := range request {
			lease, err := reserveDeploymentHost(ctx, tx, environment, app, id, actor, host)
			if err != nil {
				return err
			}
			record.Hosts = append(record.Hosts, lease)
		}
		return saveDeploymentHostRecord(ctx, tx, deploymentHostJobKind, id, record)
	})
}

func reserveDeploymentHost(ctx context.Context, tx *sql.Tx, environment, app, jobID, actor string, host DeploymentHost) (deploymentHostLease, error) {
	row, err := matchingDeploymentHost(ctx, tx, app, host)
	if err != nil {
		return deploymentHostLease{}, err
	}
	var original catalog.Doc
	var sequence int64
	if row == nil {
		row, err = cmdbhost.SaveManagedHost(ctx, tx, app, actor, catalog.Doc{"host_name": host.Name, "host_innerip": host.Address})
		if err != nil {
			return deploymentHostLease{}, err
		}
		original = row
		if err := tx.QueryRowContext(ctx, "SELECT seq FROM cmdb_instances WHERE kind=$1 AND id=$2", catalog.HostKind, row.Str("id")).Scan(&sequence); err != nil {
			return deploymentHostLease{}, err
		}
	}
	assetID := row.Str("id")
	lease := deploymentHostLease{DeploymentHost: host, Asset: assetID}
	var asset deploymentHostAsset
	found, err := loadDeploymentHostRecord(ctx, tx, deploymentHostAssetKind, assetID, &asset)
	if err != nil {
		return deploymentHostLease{}, err
	}
	if found {
		if asset.Environment != environment || asset.App != app || asset.Lease.Asset != assetID ||
			asset.Lease.Name != host.Name || asset.Lease.Address != host.Address || asset.Lease.NodeBinding != host.NodeBinding {
			return deploymentHostLease{}, catalog.Invalid("部署主机已经绑定其他环境、地址或节点")
		}
	} else {
		asset = deploymentHostAsset{ID: assetID, Environment: environment, App: app, Lease: lease,
			Original: original, Sequence: sequence, Keep: original == nil}
	}
	asset.Keep = asset.Keep || !host.Cleanup
	asset.Jobs = append(asset.Jobs, jobID)
	return lease, saveDeploymentHostRecord(ctx, tx, deploymentHostAssetKind, assetID, asset)
}

// DeploymentHostBinding returns the active lease only while the live CMDB
// identity still matches. The caller checks the node fingerprint before use.
func DeploymentHostBinding(ctx context.Context, tx *sql.Tx, environment, app, job, actor, host string) (DeploymentHost, bool, error) {
	id, err := deploymentHostJobID(environment, app, job, actor)
	if err != nil {
		return DeploymentHost{}, false, err
	}
	if tx == nil {
		return DeploymentHost{}, false, catalog.Invalid("缺少部署主机事务")
	}
	var record deploymentHostJob
	found, err := loadDeploymentHostRecord(ctx, tx, deploymentHostJobKind, id, &record)
	if err != nil || !found || record.Environment != environment || record.App != app || record.Actor != actor {
		return DeploymentHost{}, false, err
	}
	for _, lease := range record.Hosts {
		if lease.Name != host {
			continue
		}
		var asset deploymentHostAsset
		found, err := loadDeploymentHostRecord(ctx, tx, deploymentHostAssetKind, lease.Asset, &asset)
		if err != nil || !found || asset.Environment != environment || asset.App != app || !slices.Contains(asset.Jobs, id) ||
			asset.Lease.Name != lease.Name || asset.Lease.Address != lease.Address || asset.Lease.NodeBinding != lease.NodeBinding {
			return DeploymentHost{}, false, err
		}
		row, err := matchingDeploymentHost(ctx, tx, app, lease.DeploymentHost)
		var conflict catalog.Rejected
		if errors.As(err, &conflict) {
			return DeploymentHost{}, false, nil
		}
		if err != nil || row.Str("id") != lease.Asset {
			return DeploymentHost{}, false, err
		}
		return lease.DeploymentHost, true, nil
	}
	return DeploymentHost{}, false, nil
}

// ReleaseDeploymentHosts relinquishes this job's leases. A no-match return
// also covers previously released jobs and historical jobs with no lease.
func ReleaseDeploymentHosts(ctx context.Context, tx *sql.Tx, environment, app, job, actor string) error {
	id, err := deploymentHostJobID(environment, app, job, actor)
	if err != nil {
		return err
	}
	return deploymentHostMutation(ctx, tx, app, func() error {
		var record deploymentHostJob
		found, err := loadDeploymentHostRecord(ctx, tx, deploymentHostJobKind, id, &record)
		if err != nil || !found || record.Environment != environment || record.App != app || record.Actor != actor {
			return err
		}
		for _, lease := range record.Hosts {
			var asset deploymentHostAsset
			found, err := loadDeploymentHostRecord(ctx, tx, deploymentHostAssetKind, lease.Asset, &asset)
			if err != nil {
				return err
			}
			if !found || asset.Environment != environment || asset.App != app || asset.Lease.Asset != lease.Asset ||
				asset.Lease.Name != lease.Name || asset.Lease.Address != lease.Address || asset.Lease.NodeBinding != lease.NodeBinding {
				continue
			}
			index := slices.Index(asset.Jobs, id)
			if index < 0 {
				continue
			}
			asset.Jobs = slices.Delete(asset.Jobs, index, index+1)
			if len(asset.Jobs) > 0 {
				if err := saveDeploymentHostRecord(ctx, tx, deploymentHostAssetKind, lease.Asset, asset); err != nil {
					return err
				}
				continue
			}
			if !asset.Keep && asset.Original != nil {
				if err := deleteUnchangedDeploymentHost(ctx, tx, app, asset); err != nil {
					return err
				}
			}
			if err := catalog.Remove(ctx, tx, deploymentHostAssetKind, lease.Asset); err != nil {
				return err
			}
		}
		return catalog.Remove(ctx, tx, deploymentHostJobKind, id)
	})
}

func matchingDeploymentHost(ctx context.Context, tx *sql.Tx, app string, host DeploymentHost) (catalog.Doc, error) {
	// Managed hosts accept IPv6 text variants. Compare canonical addresses as
	// well as names while accepting only one exact identity in the application.
	p := catalog.Where(catalog.HostKind)
	p.Match("appid", app)
	p.Add("lower(payload->>'host_name')=?", strings.ToLower(host.Name))
	matches, err := catalog.Many(ctx, tx, p, "seq", 2, 0)
	if err != nil {
		return nil, err
	}
	// pg_input_is_valid protects this comparison from malformed legacy rows.
	rows, err := tx.QueryContext(ctx, `SELECT payload FROM cmdb_instances WHERE kind=$1 AND payload->>'appid'=$2
		AND lower(payload->>'host_name') IS DISTINCT FROM $3
		AND CASE WHEN pg_input_is_valid(payload->>'host_innerip','inet')
			THEN host((payload->>'host_innerip')::inet)::inet IN ($4::inet,$5::inet) ELSE false END
		ORDER BY seq LIMIT 1`, catalog.HostKind, app, strings.ToLower(host.Name), host.Address, deploymentMappedAddress(host.Address))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if rows.Next() {
		return nil, catalog.Invalid("部署主机的名称或地址存在冲突")
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(matches) == 0 {
		return nil, nil
	}
	row := matches[0]
	addr, err := netip.ParseAddr(row.Str("host_innerip"))
	if len(matches) != 1 || row.Str("host_name") != host.Name || err != nil || addr.Unmap().String() != host.Address {
		return nil, catalog.Invalid("部署主机的名称或地址存在冲突")
	}
	return row, nil
}

func deploymentMappedAddress(address string) string {
	ip := netip.MustParseAddr(address)
	if !ip.Is4() {
		return address
	}
	return netip.AddrFrom16(ip.As16()).String()
}

func deleteUnchangedDeploymentHost(ctx context.Context, tx *sql.Tx, app string, asset deploymentHostAsset) error {
	lease := asset.Lease
	var seq int64
	var raw []byte
	err := tx.QueryRowContext(ctx, "SELECT seq,payload FROM cmdb_instances WHERE kind=$1 AND id=$2 FOR UPDATE",
		catalog.HostKind, lease.Asset).Scan(&seq, &raw)
	if errors.Is(err, sql.ErrNoRows) || err == nil && seq != asset.Sequence {
		return nil
	}
	if err != nil {
		return err
	}
	var current catalog.Doc
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.UseNumber()
	if err := decoder.Decode(&current); err != nil {
		return err
	}
	if current.Str("appid") != app || current.Str("host_name") != lease.Name || current.Str("host_innerip") != lease.Address {
		return nil
	}
	match, err := matchingDeploymentHost(ctx, tx, app, lease.DeploymentHost)
	var conflict catalog.Rejected
	if errors.As(err, &conflict) || err == nil && match.Str("id") != lease.Asset {
		return nil
	}
	if err != nil {
		return err
	}
	same, err := deploymentHostUnchanged(ctx, tx, app, asset, current)
	if err != nil || !same {
		return err
	}
	var attached bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM (
			SELECT payload FROM cmdb_account_hosts
			UNION ALL SELECT payload FROM cmdb_processes
			UNION ALL SELECT payload FROM cmdb_topology_nodes
			UNION ALL SELECT payload FROM cmdb_dynamic_groups
			UNION ALL SELECT payload FROM cmdb_associations
			UNION ALL SELECT payload FROM cmdb_instances WHERE kind NOT IN ($1,$2,$3,$4,$9)
		) docs
		WHERE (coalesce(payload->>'appid',payload->>'appId')=$5 OR
		     coalesce(payload->>'appid',payload->>'appId') IS NULL)
		AND (payload->>'host_name'=$6 OR payload->>'hostName'=$6 OR payload->>'host_id'=$7 OR
		     payload->>'hostId'=$7 OR payload->>'host_innerip'=$8))`,
		catalog.HostKind, deploymentHostAssetKind, deploymentHostJobKind, collect.NodeAssetInventory, app, lease.Name, lease.Asset, lease.Address,
		catalog.DeletedHostKind).Scan(&attached)
	if err != nil || attached {
		return err
	}
	// Never use the generic host cascade here. Its name-only relation matching
	// could remove another workflow's account, process or service records.
	return catalog.Remove(ctx, tx, catalog.HostKind, lease.Asset)
}

func deploymentHostUnchanged(ctx context.Context, tx *sql.Tx, app string, asset deploymentHostAsset, current catalog.Doc) (bool, error) {
	if reflect.DeepEqual(current, asset.Original) {
		return true, nil
	}
	// Authenticated inventory projection updates only these observation fields.
	// Accept them only with the matching node inventory and exact values.
	p := catalog.Where(collect.NodeAssetInventory)
	p.Match("appid", app)
	p.Match("registeredName", asset.Lease.Name)
	p.Match("registeredAddress", asset.Lease.Address)
	items, err := catalog.Many(ctx, tx, p, "seq", 2, 0)
	if err != nil || len(items) != 1 {
		return false, err
	}
	raw, err := json.Marshal(items[0]["snapshot"])
	if err != nil {
		return false, err
	}
	var snapshot agentproto.InventorySnapshot
	if json.Unmarshal(raw, &snapshot) != nil || snapshot.CPUCount < 1 {
		return false, nil
	}
	projected := catalog.Doc{"status": true, "agent": true, "agent_status": "true", "os_info": snapshot.OS,
		"uname": snapshot.Arch, "cpu": json.Number(strconv.Itoa(snapshot.CPUCount))}
	if snapshot.MemoryBytes > 0 {
		projected["memory_size"] = json.Number(strconv.FormatInt(snapshot.MemoryBytes, 10))
	}
	for field, value := range projected {
		if !reflect.DeepEqual(current[field], value) {
			return false, nil
		}
		delete(current, field)
	}
	return reflect.DeepEqual(current, asset.Original), nil
}

func deploymentHostJobID(environment, app, job, actor string) (string, error) {
	for _, value := range []string{environment, app, job, actor} {
		if !collect.InventoryText(value, 256) {
			return "", catalog.Invalid("部署主机的环境、应用、作业或操作人无效")
		}
	}
	sum := sha256.Sum256([]byte(strings.Join([]string{environment, app, job}, "\x00")))
	return hex.EncodeToString(sum[:]), nil
}

func deploymentHostMutation(ctx context.Context, tx *sql.Tx, app string, mutate func() error) error {
	if tx == nil {
		return catalog.Invalid("缺少部署主机事务")
	}
	if _, err := tx.ExecContext(ctx, "SAVEPOINT cmdb_deployment_hosts"); err != nil {
		return err
	}
	err := catalog.CatalogLock(ctx, tx, app)
	if err == nil {
		err = mutate()
	}
	if err != nil {
		if _, rollbackErr := tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT cmdb_deployment_hosts"); rollbackErr != nil {
			return errors.Join(err, rollbackErr)
		}
	}
	_, releaseErr := tx.ExecContext(ctx, "RELEASE SAVEPOINT cmdb_deployment_hosts")
	return errors.Join(err, releaseErr)
}

func loadDeploymentHostRecord(ctx context.Context, tx *sql.Tx, kind, id string, output any) (bool, error) {
	var raw []byte
	err := tx.QueryRowContext(ctx, "SELECT payload FROM cmdb_instances WHERE kind=$1 AND id=$2", kind, id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.UseNumber()
	return true, decoder.Decode(output)
}

func saveDeploymentHostRecord(ctx context.Context, tx *sql.Tx, kind, id string, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO cmdb_instances(kind,id,payload) VALUES($1,$2,$3::jsonb || jsonb_build_object('id',$2::text))
		ON CONFLICT(kind,id) DO UPDATE SET payload=EXCLUDED.payload`, kind, id, string(raw))
	return err
}
