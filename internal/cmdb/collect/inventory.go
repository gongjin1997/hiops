package collect

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"hiops/internal/agentproto"
	"hiops/internal/store"
)

const nodeAssetInventory = store.LegacyTablePrefix + "node_asset_inventory"

func RecordNodeInventory(ctx context.Context, tx *sql.Tx, scope, id, name, address string, snapshot agentproto.InventorySnapshot) error {
	if scope == "" || id == "" || !inventoryText(snapshot.Hostname, 253) ||
		!inventoryText(snapshot.OS, 32) || !inventoryText(snapshot.Arch, 32) ||
		snapshot.CPUCount < 1 || snapshot.CPUCount > 65536 || snapshot.MemoryBytes < 0 ||
		snapshot.DiskBytes < 0 || len(snapshot.Disks) > 256 || len(snapshot.Interfaces) > 128 ||
		len(snapshot.Processes) > agentproto.MaxInventoryEntries || len(snapshot.Accounts) > agentproto.MaxInventoryEntries {
		return ErrInvalidInventory
	}
	for _, d := range snapshot.Disks {
		if !inventoryText(d.MountPoint, 512) || d.TotalBytes < 0 || d.FreeBytes < 0 {
			return ErrInvalidInventory
		}
	}
	for _, iface := range snapshot.Interfaces {
		if !inventoryText(iface.Name, 64) || len(iface.Addresses) > 64 {
			return ErrInvalidInventory
		}
	}
	for _, process := range snapshot.Processes {
		if !inventoryText(process, 256) {
			return ErrInvalidInventory
		}
	}
	for _, account := range snapshot.Accounts {
		if !inventoryText(account.Name, 64) || account.UID < 0 || account.GID < 0 ||
			len(account.Home) > 512 || strings.ContainsAny(account.Home, "\x00\r\n") || !utf8.ValidString(account.Home) {
			return ErrInvalidInventory
		}
	}
	if len(snapshot.ManagedFiles) > 128 {
		return ErrInvalidInventory
	}
	seen := map[[2]string]bool{}
	for _, files := range snapshot.ManagedFiles {
		key := [2]string{files.Application, files.Environment}
		if seen[key] || !inventoryText(files.Application, 128) || !inventoryText(files.Environment, 80) ||
			files.Status != "present" && files.Status != "absent" && files.Status != "unavailable" ||
			files.ArtifactBytes < 0 || files.ConfigurationBytes < 0 ||
			files.Status == "present" && files.ArtifactBytes == 0 {
			return ErrInvalidInventory
		}
		seen[key] = true
	}
	snapshotJSON, err := json.Marshal(snapshot)
	if err != nil {
		return err
	}
	return persist(ctx, tx, nodeAssetInventory, doc{
		"id": id, "appid": scope, "registeredName": name, "registeredAddress": address,
		"observedAt": time.Now().UTC().Format(time.RFC3339Nano), "snapshot": json.RawMessage(snapshotJSON),
	}, true)
}

// ProjectNodeInventory applies a freshly authenticated inventory report to
// the matching CMDB host, if the environment already contains that host.
// Collected fields are merged by provenance so manual edits are never overwritten,
// and enabled region rules are applied automatically.
func ProjectNodeInventory(ctx context.Context, tx *sql.Tx, project, scope, id, name, address string, snapshot agentproto.InventorySnapshot) error {
	if name == "" || address == "" {
		return nil
	}
	var uniqueNode bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM nodes WHERE id=$1 AND project_id=$2 AND disabled_at IS NULL AND name=$3 AND address=$4)
 AND NOT EXISTS(SELECT 1 FROM nodes WHERE id<>$1 AND project_id=$2 AND disabled_at IS NULL AND name=$3 AND address=$4)`,
		id, project, name, address).Scan(&uniqueNode); err != nil {
		return err
	}
	if !uniqueNode {
		return nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT payload FROM legacy_cmdb_documents
 WHERE kind=$1 AND payload->>'appid'=$2 AND payload->>'host_name'=$3 AND payload->>'host_innerip'=$4
 ORDER BY id FOR UPDATE`, hostKind, scope, name, address)
	if err != nil {
		return err
	}
	var hosts []doc
	for rows.Next() {
		var raw []byte
		if err = rows.Scan(&raw); err != nil {
			rows.Close()
			return err
		}
		var h doc
		if err = json.Unmarshal(raw, &h); err != nil {
			rows.Close()
			return err
		}
		hosts = append(hosts, h)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	if len(hosts) == 0 {
		return nil
	}
	collected := collectedHostFieldsFromSnapshot(snapshot)
	now := time.Now().UTC()
	for _, host := range hosts {
		changed := false
		if host["status"] != true || host["agent"] != true || host["agent_status"] != "true" {
			host["status"], host["agent"], host["agent_status"] = true, true, "true"
			changed = true
		}
		if host.Str("go_node_id") != id {
			host["go_node_id"] = id
			changed = true
		}
		if wantCh := computeHostChannelType(host); host.Str("channel_type") != wantCh {
			host["channel_type"] = wantCh
			changed = true
		}
		if host.Str("lifecycle_status") == "" {
			host["lifecycle_status"] = HostLifecycleActive
			changed = true
		}
		if merged, _ := MergeCollectedHostFields(host, collected, now); merged {
			changed = true
		}
		if _, ruleChanged, _, err := ApplyRegionRulesToHostTx(ctx, tx, project, host, now); err != nil {
			return err
		} else if ruleChanged {
			changed = true
		}
		if changed {
			if err := persist(ctx, tx, hostKind, host, true); err != nil {
				return err
			}
		}
	}
	return nil
}

func collectedHostFieldsFromSnapshot(snapshot agentproto.InventorySnapshot) map[string]any {
	collected := map[string]any{
		"os_info": snapshot.OS,
		"uname":   snapshot.Arch,
		"cpu":     snapshot.CPUCount,
	}
	if snapshot.MemoryBytes > 0 {
		collected["memory_size"] = snapshot.MemoryBytes
	}
	if snapshot.DiskBytes > 0 {
		collected["disk_size"] = snapshot.DiskBytes
	}
	if len(snapshot.Disks) > 0 {
		raw, _ := json.Marshal(snapshot.Disks)
		var disks []any
		if json.Unmarshal(raw, &disks) == nil {
			collected["disks"] = disks
		}
	}
	if len(snapshot.Interfaces) > 0 {
		raw, _ := json.Marshal(snapshot.Interfaces)
		var ifaces []any
		if json.Unmarshal(raw, &ifaces) == nil {
			collected["interfaces"] = ifaces
		}
	}
	if len(snapshot.Processes) > 0 {
		collected["processes_count"] = len(snapshot.Processes)
	}
	if len(snapshot.Accounts) > 0 {
		collected["accounts_count"] = len(snapshot.Accounts)
	}
	return collected
}

var ErrInvalidInventory = errors.New("节点资产数据无效")

func inventoryText(value string, maximum int) bool {
	return strings.TrimSpace(value) != "" && len(value) <= maximum &&
		utf8.ValidString(value) && !strings.ContainsAny(value, "\x00\r\n")
}
