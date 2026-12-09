package exec

import (
	"context"
	"database/sql"
)

// ResolveHostChannelsTx determines the concrete execution channel (Go Agent vs Salt)
// for each target in a batch inside an open transaction. Retired host assets or nodes
// are always rejected with ErrHostRetired (方案 6.1). A host with a unique active
// enrolled Go Agent is routed to ChannelAgent; otherwise, when allowSalt is true,
// it is routed to ChannelSalt so the Salt backend can validate its binding and master.
func ResolveHostChannelsTx(ctx context.Context, tx *sql.Tx, project string, targets []Target, allowSalt bool) ([]Target, error) {
	var hasCMDB bool
	_ = tx.QueryRowContext(ctx, `SELECT to_regclass('legacy_cmdb_documents') IS NOT NULL`).Scan(&hasCMDB)
	out := make([]Target, len(targets))
	for i, target := range targets {
		resolved := target
		if resolved.Environment == "" {
			resolved.Environment = project
		}
		if hasCMDB && resolved.HostName != "" {
			var cmdbRetired bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(
				SELECT 1 FROM legacy_cmdb_documents
				WHERE kind='cmdb_host_t'
				  AND payload->>'host_name'=$1
				  AND ($2='' OR payload->>'host_innerip'=$2)
				  AND (coalesce(payload->>'lifecycle_status','')='retired' OR coalesce(payload->>'retired_at','')<>'')
			)`, resolved.HostName, resolved.Address).Scan(&cmdbRetired); err != nil {
				return nil, err
			}
			if cmdbRetired {
				return nil, ErrHostRetired
			}
		}
		var nodeRetired bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(
			SELECT 1 FROM nodes n
			WHERE n.project_id=$1 AND n.name=$2 AND ($3='' OR n.address=$3)
			  AND (n.retired_at IS NOT NULL OR EXISTS(SELECT 1 FROM inventory_assets a WHERE a.project_id=$1 AND a.node_id=n.id AND a.retired_at IS NOT NULL))
		)`, project, resolved.HostName, resolved.Address).Scan(&nodeRetired); err != nil {
			return nil, err
		}
		if nodeRetired {
			return nil, ErrHostRetired
		}
		if resolved.Channel != "" {
			out[i] = resolved
			continue
		}
		rows, err := tx.QueryContext(ctx, `SELECT id,environment,token_hash FROM nodes
 WHERE project_id=$1 AND name=$2 AND ($3='' OR address=$3) AND disabled_at IS NULL AND retired_at IS NULL LIMIT 2 FOR SHARE`,
			project, resolved.HostName, resolved.Address)
		if err != nil {
			return nil, err
		}
		count := 0
		for rows.Next() {
			if err = rows.Scan(&resolved.NodeID, &resolved.NodeEnvironment, &resolved.CredentialHash); err != nil {
				rows.Close()
				return nil, err
			}
			count++
		}
		if err = rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		if err = rows.Close(); err != nil {
			return nil, err
		}
		switch {
		case count == 1:
			resolved.Channel = ChannelAgent
			if resolved.HostID == "" {
				resolved.HostID = resolved.NodeID
			}
		case count == 0 && allowSalt:
			resolved.Channel = ChannelSalt
			resolved.NodeEnvironment = project
		default:
			return nil, ErrHostUnregistered
		}
		out[i] = resolved
	}
	return out, nil
}
