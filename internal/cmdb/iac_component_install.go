package cmdb

import (
	"context"
	"database/sql"
	"net/netip"
	"strings"

	"hiops/internal/cmdb/catalog"
	"hiops/internal/cmdb/host"
)

// LockIACInstallCatalog uses the same application lock as managed host
// writes. An installation acquires it before the platform node locks.
func LockIACInstallCatalog(ctx context.Context, tx *sql.Tx, app string) error {
	return catalog.CatalogLock(ctx, tx, app)
}

// TryLockIACInstallCatalog protects a claim without waiting for a writer
// that may be waiting for the node row already held by the claim.
func TryLockIACInstallCatalog(ctx context.Context, tx *sql.Tx, app string) (bool, error) {
	var locked bool
	err := tx.QueryRowContext(ctx, "SELECT pg_try_advisory_xact_lock(hashtext($1))", catalog.CatalogLockKey(app)).Scan(&locked)
	return locked, err
}

// IACInstallAsset identifies an existing managed host or an available
// registration. A matching name or address owned by a different host is a
// business error even when the stored address uses IPv4-mapped notation.
func IACInstallAsset(ctx context.Context, tx *sql.Tx, app, name, address string) (string, error) {
	ip, err := netip.ParseAddr(address)
	if err != nil || !ip.Is4() {
		return "", catalog.Invalid("受管主机地址无效")
	}
	row, err := matchingManagedHost(ctx, tx, app, name, address)
	if err != nil {
		return "", err
	}
	if row == nil && (len(name) > 32 || !catalog.HostNamePattern.MatchString(name)) {
		return "", catalog.Invalid("主机名称无法用于首次 CMDB 登记")
	}
	return row.Str("id"), nil
}

// ReportIACInstallAsset writes authenticated installation health while the
// caller holds the catalog lock and the original node authorization.
func ReportIACInstallAsset(ctx context.Context, tx *sql.Tx, app, actor, id, name, address, master string, updateMaster bool) error {
	input := catalog.Doc{"status": true, "agent": true, "agent_status": "true"}
	if id != "" {
		if updateMaster {
			input["pip"] = master
		}
		input["id"] = id
		_, err := host.UpdateManagedHost(ctx, tx, app, actor, input, false)
		return err
	}
	input["host_name"], input["host_innerip"], input["pip"] = name, address, master
	_, err := host.SaveManagedHost(ctx, tx, app, actor, input)
	return err
}

// matchingManagedHost finds the one host with this name and address. A row that
// shares only one of them belongs to another host and is a conflict.
func matchingManagedHost(ctx context.Context, tx *sql.Tx, app string, name, address string) (catalog.Doc, error) {
	// Managed hosts accept IPv6 text variants. Compare canonical addresses as
	// well as names while accepting only one exact identity in the application.
	p := catalog.Where(catalog.HostKind)
	p.Match("appid", app)
	p.Add("lower(payload->>'host_name')=?", strings.ToLower(name))
	matches, err := catalog.Many(ctx, tx, p, "seq", 2, 0)
	if err != nil {
		return nil, err
	}
	// pg_input_is_valid protects this comparison from malformed legacy rows.
	rows, err := tx.QueryContext(ctx, `SELECT payload FROM cmdb_instances WHERE kind=$1 AND payload->>'appid'=$2
		AND lower(payload->>'host_name') IS DISTINCT FROM $3
		AND CASE WHEN pg_input_is_valid(payload->>'host_innerip','inet')
			THEN host((payload->>'host_innerip')::inet)::inet IN ($4::inet,$5::inet) ELSE false END
		ORDER BY seq LIMIT 1`, catalog.HostKind, app, strings.ToLower(name), address, deploymentMappedAddress(address))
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
	if len(matches) != 1 || row.Str("host_name") != name || err != nil || addr.Unmap().String() != address {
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
