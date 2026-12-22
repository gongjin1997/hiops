package collect

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"hiops/internal/agentproto"
	"hiops/internal/cmdb/catalog"
)

const nodeAssetInventory = "node_asset_inventory"

// InventoryRetentionSchema creates the deduplicated node asset snapshot history table
// and the host-lookup expression index for fast inventory projection (Migration v130, PerEnvironment: true).
const InventoryRetentionSchema = `
CREATE TABLE IF NOT EXISTS cmdb_inventory_snapshots (
 id bigserial PRIMARY KEY,
 node_id text NOT NULL,
 app_id text NOT NULL DEFAULT '',
 registered_name text NOT NULL DEFAULT '',
 registered_address text NOT NULL DEFAULT '',
 content_digest text NOT NULL,
 snapshot jsonb NOT NULL,
 observed_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS cmdb_inventory_snapshots_node_time_idx
 ON cmdb_inventory_snapshots (node_id, observed_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS cmdb_inventory_snapshots_time_idx
 ON cmdb_inventory_snapshots (observed_at, id);
CREATE INDEX IF NOT EXISTS legacy_cmdb_host_lookup_idx
 ON legacy_cmdb_documents (kind, (payload->>'appid'), (payload->>'host_name'), (payload->>'host_innerip'))
 WHERE kind = 'cmdb_host_t';
`

func RecordNodeInventory(ctx context.Context, tx *sql.Tx, scope, id, name, address string, snapshot agentproto.InventorySnapshot) error {
	if scope == "" || id == "" || !InventoryText(snapshot.Hostname, 253) ||
		!InventoryText(snapshot.OS, 32) || !InventoryText(snapshot.Arch, 32) ||
		snapshot.CPUCount < 1 || snapshot.CPUCount > 65536 || snapshot.MemoryBytes < 0 ||
		snapshot.DiskBytes < 0 || len(snapshot.Disks) > 256 || len(snapshot.Interfaces) > 128 ||
		len(snapshot.Processes) > agentproto.MaxInventoryEntries || len(snapshot.Accounts) > agentproto.MaxInventoryEntries {
		return ErrInvalidInventory
	}
	for _, d := range snapshot.Disks {
		if !InventoryText(d.MountPoint, 512) || d.TotalBytes < 0 || d.FreeBytes < 0 {
			return ErrInvalidInventory
		}
	}
	for _, iface := range snapshot.Interfaces {
		if !InventoryText(iface.Name, 64) || len(iface.Addresses) > 64 {
			return ErrInvalidInventory
		}
	}
	for _, process := range snapshot.Processes {
		if !InventoryText(process, 256) {
			return ErrInvalidInventory
		}
	}
	for _, account := range snapshot.Accounts {
		if !InventoryText(account.Name, 64) || account.UID < 0 || account.GID < 0 ||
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
		if seen[key] || !InventoryText(files.Application, 128) || !InventoryText(files.Environment, 80) ||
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
	h := sha256.New()
	h.Write([]byte(scope))
	h.Write([]byte{0})
	h.Write([]byte(name))
	h.Write([]byte{0})
	h.Write([]byte(address))
	h.Write([]byte{0})
	h.Write(snapshotJSON)
	digest := hex.EncodeToString(h.Sum(nil))

	now := time.Now().UTC()
	nowStr := now.Format(time.RFC3339Nano)
	var prevDigest string
	prevErr := tx.QueryRowContext(ctx, `SELECT coalesce(payload->>'snapshotDigest', '')
FROM cmdb_instances WHERE kind=$1 AND id=$2 FOR UPDATE`, nodeAssetInventory, id).Scan(&prevDigest)
	if prevErr != nil && !errors.Is(prevErr, sql.ErrNoRows) {
		return prevErr
	}
	if prevErr == nil && prevDigest != "" && prevDigest == digest {
		// Snapshot content is unchanged: refresh observedAt for freshness checks without
		// rewriting the full JSON payload or appending a duplicate history snapshot (P4-17).
		_, err = tx.ExecContext(ctx, `UPDATE cmdb_instances
SET payload = jsonb_set(payload, '{observedAt}', to_jsonb($3::text), true)
WHERE kind=$1 AND id=$2`, nodeAssetInventory, id, nowStr)
		return err
	}
	if err := catalog.Persist(ctx, tx, nodeAssetInventory, catalog.Doc{
		"id": id, "appid": scope, "registeredName": name, "registeredAddress": address,
		"observedAt": nowStr, "snapshotDigest": digest, "snapshot": json.RawMessage(snapshotJSON),
	}, true); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO cmdb_inventory_snapshots
(node_id, app_id, registered_name, registered_address, content_digest, snapshot, observed_at)
VALUES ($1,$2,$3,$4,$5,$6::jsonb,$7)`,
		id, scope, name, address, digest, snapshotJSON, now)
	return err
}

// ProjectNodeInventory applies a freshly authenticated inventory report to
// the matching CMDB host and reports whether the environment has one.
// Collected fields are merged by provenance so manual edits are never overwritten,
// and enabled region rules are applied automatically.
func ProjectNodeInventory(ctx context.Context, tx *sql.Tx, project, scope, id, name, address string, snapshot agentproto.InventorySnapshot) (bool, error) {
	lockHosts := func(cond string, args ...any) ([]catalog.Doc, error) {
		rows, err := tx.QueryContext(ctx, `SELECT payload FROM cmdb_instances
 WHERE kind=$1 AND payload->>'appid'=$2 AND `+cond+`
 ORDER BY id FOR UPDATE`, append([]any{catalog.HostKind, scope}, args...)...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var hosts []catalog.Doc
		for rows.Next() {
			var raw []byte
			if err = rows.Scan(&raw); err != nil {
				return nil, err
			}
			var h catalog.Doc
			if err = json.Unmarshal(raw, &h); err != nil {
				return nil, err
			}
			hosts = append(hosts, h)
		}
		return hosts, rows.Err()
	}
	// A-05: a host already linked to this node is found by the node's id, so a
	// renamed node or a new address still reaches the same host.
	hosts, err := lockHosts(`payload->>'go_node_id'=$3`, id)
	if err != nil {
		return false, err
	}
	if len(hosts) == 0 {
		if name == "" || address == "" {
			return false, nil
		}
		var uniqueNode bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM node_agents WHERE id=$1 AND project_id=$2 AND disabled_at IS NULL AND name=$3 AND address=$4)
 AND NOT EXISTS(SELECT 1 FROM node_agents WHERE id<>$1 AND project_id=$2 AND disabled_at IS NULL AND name=$3 AND address=$4)`, id, project, name, address).Scan(&uniqueNode); err != nil {
			return false, err
		}
		if !uniqueNode {
			return false, nil
		}
		// A-01: a retired host keeps its name and address on record, but the machine
		// that reports now is not that host any more.
		if hosts, err = lockHosts(`payload->>'host_name'=$3 AND payload->>'host_innerip'=$4
 AND lower(coalesce(payload->>'lifecycle_status',''))<>'retired' AND coalesce(payload->>'retired_at','')=''`, name, address); err != nil {
			return false, err
		}
	}
	if len(hosts) == 0 {
		return false, nil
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
		if wantCh := catalog.ComputeHostChannelType(host); host.Str("channel_type") != wantCh {
			host["channel_type"] = wantCh
			changed = true
		}
		if host.Str("lifecycle_status") == "" {
			host["lifecycle_status"] = catalog.HostLifecycleActive
			changed = true
		}
		if merged, _ := catalog.MergeCollectedHostFields(host, collected, now); merged {
			changed = true
		}
		if _, ruleChanged, _, err := catalog.ApplyRegionRulesToHostTx(ctx, tx, project, host, now); err != nil {
			return false, err
		} else if ruleChanged {
			changed = true
		}
		if changed {
			if err := catalog.Persist(ctx, tx, catalog.HostKind, host, true); err != nil {
				return false, err
			}
		}
	}
	return true, nil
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

const InvalidInventoryMessage = "节点资产数据无效"

var ErrInvalidInventory = errors.New(InvalidInventoryMessage)

func InventoryText(value string, maximum int) bool {
	return strings.TrimSpace(value) != "" && len(value) <= maximum &&
		utf8.ValidString(value) && !strings.ContainsAny(value, "\x00\r\n")
}
