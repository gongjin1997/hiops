package host

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	"hiops/internal/cmdb/catalog"
)

func updateSaltPip(host catalog.Doc, masterID int64, remove bool) {
	master := strconv.FormatInt(masterID, 10)
	var parts []string
	seen := map[string]bool{}
	for raw := range strings.SplitSeq(host.Str("pip"), ",") {
		item := strings.TrimSpace(raw)
		if item == "" || seen[item] || remove && item == master {
			continue
		}
		seen[item] = true
		parts = append(parts, item)
	}
	if !remove && !seen[master] {
		parts = append(parts, master)
	}
	if len(parts) > 0 {
		host["pip"] = strings.Join(parts, ",")
	} else {
		delete(host, "pip")
	}
}

// SyncHostSaltChannelTx updates a CMDB host document's Salt execution channel fields
// when a Salt Minion binding is written (masterID > 0) or removed (masterID == 0).
// When binding, it also ensures masterID is present in payload.pip while preserving
// any existing comma-separated master IDs.
func SyncHostSaltChannelTx(ctx context.Context, envTx *sql.Tx, app, hostID string, masterID int64, minionID, actor string) error {
	return updateHostSaltTx(ctx, envTx, app, hostID, masterID, minionID, actor, false)
}

// ClearDeletedSaltMasterTx prunes a deleted master without disturbing another binding.
func ClearDeletedSaltMasterTx(ctx context.Context, envTx *sql.Tx, app, hostID string, masterID int64, actor string) error {
	return updateHostSaltTx(ctx, envTx, app, hostID, masterID, "", actor, true)
}

func updateHostSaltTx(ctx context.Context, envTx *sql.Tx, app, hostID string, masterID int64, minionID, actor string, deleted bool) error {
	if envTx == nil || hostID == "" {
		return nil
	}
	var raw []byte
	err := envTx.QueryRowContext(ctx, `SELECT payload FROM cmdb_instances WHERE kind=$1 AND payload->>'appid'=$2 AND id=$3 FOR UPDATE`,
		catalog.HostKind, app, hostID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var host catalog.Doc
	if err = json.Unmarshal(raw, &host); err != nil {
		return err
	}
	if deleted {
		updateSaltPip(host, masterID, true)
		if catalog.HostInt64(host["salt_master_id"]) == masterID {
			delete(host, "salt_master_id")
			delete(host, "salt_minion_id")
		}
	} else if masterID > 0 && strings.TrimSpace(minionID) != "" {
		host["salt_master_id"] = masterID
		host["salt_minion_id"] = strings.TrimSpace(minionID)
		updateSaltPip(host, masterID, false)
	} else {
		delete(host, "salt_master_id")
		delete(host, "salt_minion_id")
	}
	host["channel_type"] = catalog.ComputeHostChannelType(host)
	if host.Str("lifecycle_status") == "" {
		host["lifecycle_status"] = catalog.HostLifecycleActive
	}
	if actor != "" {
		catalog.AssetChanges(host, actor, false)
	}
	return catalog.Persist(ctx, envTx, catalog.HostKind, host, true)
}
