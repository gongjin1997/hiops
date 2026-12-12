package saltscan

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"hiops/internal/node/salt"
	"hiops/internal/store"
)

const maxCMDBSaltScanTargets = 64

// Observation holds read-only inventory collected from an online registered Salt Minion
// outside any CMDB mutation transaction.
type Observation struct {
	AssetID     string
	HostName    string
	HostIP      string
	MinionID    string
	MasterID    int64
	MasterIP    string
	Online      bool
	OSInfo      string
	Uname       string
	Arch        string
	CPU         int
	MemoryBytes int64
	DiskGB      int64
}

// TargetScope provides environment-scoped Salt lookup and backend access for one project.
type TargetScope struct {
	AppID          string
	AgentControlDB *sql.DB
	WithSaltTables func(ctx context.Context, tx *sql.Tx, fn func(control string) error) error
	Backend        *salt.SaltBackend
}

// Scanner probes and collects read-only OS/CPU/Memory/Disk inventory from registered Salt Minions.
type Scanner struct {
	RootDB            *sql.DB
	CredentialKey     string
	ValidSaltSelector func(string) bool
	OpenTargetScope   func(ctx context.Context, project string) (TargetScope, error)
}

// ScanHosts collects inventory from registered Salt Minions bound to project/app.
// All Salt HTTPS calls occur strictly outside any DB transaction.
func (s Scanner) ScanHosts(ctx context.Context, project, app, actor string, names []string) ([]Observation, error) {
	if project == "" || app == "" || actor == "" || len(names) == 0 {
		return nil, nil
	}
	if s.CredentialKey == "" {
		return nil, nil
	}
	var isAdmin bool
	var role string
	if err := s.RootDB.QueryRowContext(ctx, `SELECT u.is_admin, coalesce(m.role,'')
 FROM iam_users u LEFT JOIN iam_memberships m ON m.project_id=$1 AND m.user_id=u.id
 WHERE u.id=$2 AND u.account_status='active'`, project, actor).Scan(&isAdmin, &role); err != nil || (!isAdmin && store.RoleRanks[role] < store.RoleRanks["operator"]) {
		return nil, nil
	}
	scope, err := s.OpenTargetScope(ctx, project)
	if err != nil {
		return nil, err
	}
	if app != scope.AppID {
		return nil, nil
	}
	tx, err := scope.AgentControlDB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	var targets []salt.SaltTarget
	seen := make(map[string]bool, len(names))
	err = scope.WithSaltTables(ctx, tx, func(control string) error {
		for _, raw := range names {
			name := strings.TrimSpace(raw)
			if name == "" || seen[name] || (s.ValidSaltSelector != nil && !s.ValidSaltSelector(name)) {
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

	observations := make([]Observation, 0, len(targets))
	for _, target := range targets {
		if ctx.Err() != nil {
			break
		}
		online, pingErr := scope.Backend.Ping(ctx, target)
		if pingErr != nil || !online {
			continue
		}
		observation := Observation{
			AssetID:  target.AssetID,
			HostName: target.Name,
			HostIP:   target.IP,
			MinionID: target.Minion,
			MasterID: target.Master.ID,
			MasterIP: target.Master.Address(),
			Online:   true,
		}
		if inv, scanErr := scope.Backend.ScanHostInventory(ctx, target); scanErr == nil {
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
