package cmdb

import (
	"context"
	"database/sql"
	"hiops/internal/cmdb/catalog"
)

// ReportECSDeploymentHosts records the original reporting result independently
// of the successful VM and enrolled-node receipts. Conflicting inventory
// leaves the whole cohort untouched.
func ReportECSDeploymentHosts(ctx context.Context, tx *sql.Tx, app, actor string, hosts []DeploymentHost) (bool, error) {
	locked, err := TryLockIACInstallCatalog(ctx, tx, app)
	if err != nil || !locked {
		return false, err
	}
	agents := make([]BasementAgent, 0, len(hosts))
	for _, host := range hosts {
		id, err := IACInstallAsset(ctx, tx, app, host.Name, host.Address)
		if catalog.IsBusinessError(err) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		agents = append(agents, BasementAgent{ID: id, Name: host.Name, Address: host.Address})
	}
	if err := ReportBasementAgents(ctx, tx, app, actor, agents); err != nil {
		if catalog.IsBusinessError(err) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}
