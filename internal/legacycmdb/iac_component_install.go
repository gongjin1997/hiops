package legacycmdb

import (
	"context"
	"database/sql"
	"net/netip"
)

// LockIACInstallCatalog uses the same application lock as managed host
// writes. An installation acquires it before the platform node locks.
func LockIACInstallCatalog(ctx context.Context, tx *sql.Tx, app string) error {
	return catalogLock(ctx, tx, app)
}

// TryLockIACInstallCatalog protects a claim without waiting for a writer
// that may be waiting for the node row already held by the claim.
func TryLockIACInstallCatalog(ctx context.Context, tx *sql.Tx, app string) (bool, error) {
	var locked bool
	err := tx.QueryRowContext(ctx, "SELECT pg_try_advisory_xact_lock(hashtext($1))", catalogLockKey(app)).Scan(&locked)
	return locked, err
}

// IACInstallAsset identifies an existing managed host or an available
// registration. A matching name or address owned by a different host is a
// business error even when the stored address uses IPv4-mapped notation.
func IACInstallAsset(ctx context.Context, tx *sql.Tx, app, name, address string) (string, error) {
	ip, err := netip.ParseAddr(address)
	if err != nil || !ip.Is4() {
		return "", invalid("受管主机地址无效")
	}
	row, err := matchingDeploymentHost(ctx, tx, app, DeploymentHost{Name: name, Address: address})
	if err != nil {
		return "", err
	}
	if row == nil && (len(name) > 32 || !cmdbHostName.MatchString(name)) {
		return "", invalid("主机名称无法用于首次 CMDB 登记")
	}
	return row.str("id"), nil
}

// ReportIACInstallAsset writes authenticated installation health while the
// caller holds the catalog lock and the original node authorization.
func ReportIACInstallAsset(ctx context.Context, tx *sql.Tx, app, actor, id, name, address, master string, updateMaster bool) error {
	input := doc{"status": true, "agent": true, "agent_status": "true"}
	if id != "" {
		if updateMaster {
			input["pip"] = master
		}
		input["id"] = id
		_, err := updateManagedHost(ctx, tx, app, actor, input, false)
		return err
	}
	input["host_name"], input["host_innerip"], input["pip"] = name, address, master
	_, err := saveManagedHost(ctx, tx, app, actor, input)
	return err
}
