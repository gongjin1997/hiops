package app

import (
	"context"
	"errors"
	"strings"

	"hiops/internal/cmdb"
	"hiops/internal/node/salt"
)

const maxCMDBSaltScanTargets = 64

// scanCMDBSaltHosts probes and collects read-only OS/CPU/Memory/Disk inventory
// from registered Salt 3008.6 Minions bound to the specified environment and
// application. All Salt HTTPS calls occur strictly outside any DB transaction.
func (s *Server) scanCMDBSaltHosts(ctx context.Context, project, app, actor string, names []string) ([]cmdb.SaltHostObservation, error) {
	if project == "" || app == "" || actor == "" || len(names) == 0 {
		return nil, nil
	}
	root := s.platformServer()
	if root.options.Delivery.CredentialKey == "" {
		return nil, nil
	}
	var role string
	if err := root.DB.QueryRowContext(ctx, `SELECT m.role FROM memberships m JOIN users u ON u.id=m.user_id
 WHERE m.project_id=$1 AND m.user_id=$2 AND u.account_status='active'`, project, actor).Scan(&role); err != nil || ranks[role] < ranks["operator"] {
		return nil, nil
	}
	targetSrv := root
	if project != root.legacyProject() {
		scope, err := root.legacyEnvironment(ctx, project)
		if err != nil {
			return nil, err
		}
		targetSrv = scope.server
	}
	if app != targetSrv.legacyAppID() {
		return nil, nil
	}
	tx, err := targetSrv.agentControlDB().BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	var targets []salt.SaltTarget
	seen := make(map[string]bool, len(names))
	err = targetSrv.withSaltFileTables(ctx, tx, func(control string) error {
		for _, raw := range names {
			name := strings.TrimSpace(raw)
			if name == "" || seen[name] || !validSaltSelector(name) {
				continue
			}
			seen[name] = true
			if len(targets) >= maxCMDBSaltScanTargets {
				break
			}
			found, e := salt.SaltTargets(ctx, tx, control, project, app, name)
			if errors.Is(e, salt.ErrSaltTargetAmbiguous) {
				continue
			}
			if e != nil {
				return e
			}
			if len(found) == 1 && found[0].Name == name {
				targets = append(targets, found[0])
			}
		}
		return nil
	})
	_ = tx.Rollback()
	if err != nil || len(targets) == 0 {
		return nil, err
	}

	backend := targetSrv.registeredSalt()
	observations := make([]cmdb.SaltHostObservation, 0, len(targets))
	for _, target := range targets {
		if ctx.Err() != nil {
			break
		}
		online, pingErr := backend.Ping(ctx, target)
		if pingErr != nil || !online {
			continue
		}
		observation := cmdb.SaltHostObservation{
			AssetID:  target.AssetID,
			HostName: target.Name,
			HostIP:   target.IP,
			MinionID: target.Minion,
			MasterID: target.Master.ID,
			MasterIP: target.Master.Address(),
			Online:   true,
		}
		if inv, scanErr := backend.ScanHostInventory(ctx, target); scanErr == nil {
			observation.OSInfo = inv.OSInfo
			observation.Uname = inv.Uname
			observation.Arch = inv.Arch
			observation.CPU = inv.CPU
			if inv.MemoryMB > 0 {
				observation.MemoryBytes = inv.MemoryMB * 1024 * 1024
			}
			observation.DiskGB = inv.DiskGB
		}
		observations = append(observations, observation)
	}
	return observations, nil
}
