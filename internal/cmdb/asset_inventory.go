package cmdb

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
		len(snapshot.Processes) > agentproto.MaxInventoryEntries || len(snapshot.Accounts) > agentproto.MaxInventoryEntries {
		return ErrInvalidInventory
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
func ProjectNodeInventory(ctx context.Context, tx *sql.Tx, project, scope, id, name, address string, snapshot agentproto.InventorySnapshot) error {
	if name == "" || address == "" {
		return nil
	}
	// A transfer can precede the first target-node heartbeat. Write only
	// inventory fields into the exact name/address host in this application.
	// Manual host fields and rows with only one matching identifier remain intact.
	_, err := tx.ExecContext(ctx, `WITH observation AS (
 SELECT jsonb_build_object('status',true,'agent',true,'agent_status','true','os_info',$5::text,'uname',$6::text,'cpu',$7::int)
 || CASE WHEN $8::bigint>0 THEN jsonb_build_object('memory_size',$8::bigint) ELSE '{}'::jsonb END AS fields
 ) UPDATE legacy_cmdb_documents h SET payload=h.payload||o.fields FROM observation o
 WHERE h.kind=$1 AND h.payload->>'appid'=$2 AND h.payload->>'host_name'=$3 AND h.payload->>'host_innerip'=$4
 AND NOT (h.payload @> o.fields)
 AND EXISTS(SELECT 1 FROM nodes WHERE id=$9 AND project_id=$10 AND disabled_at IS NULL AND name=$3 AND address=$4)
 AND NOT EXISTS(SELECT 1 FROM nodes WHERE id<>$9 AND project_id=$10 AND disabled_at IS NULL AND name=$3 AND address=$4)`,
		hostKind, scope, name, address, snapshot.OS, snapshot.Arch, snapshot.CPUCount, snapshot.MemoryBytes, id, project)
	return err
}

var ErrInvalidInventory = errors.New("节点资产数据无效")

func inventoryText(value string, maximum int) bool {
	return strings.TrimSpace(value) != "" && len(value) <= maximum &&
		utf8.ValidString(value) && !strings.ContainsAny(value, "\x00\r\n")
}
