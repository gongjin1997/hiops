package exec

import (
	"context"
	"database/sql"

	"hiops/internal/cmdb/hostref"
)

// ResolveHostChannelsTx binds each target in a batch to its enrolled hiops-agent
// inside an open transaction. Retired host assets or nodes are always rejected
// with ErrHostRetired (方案 6.1); a retired machine whose name was given to a new
// one does not count. A host without exactly one active node is ErrHostUnregistered.
func ResolveHostChannelsTx(ctx context.Context, tx *sql.Tx, project string, targets []Target) ([]Target, error) {
	var hasCMDB bool
	_ = tx.QueryRowContext(ctx, `SELECT to_regclass('cmdb_instances') IS NOT NULL`).Scan(&hasCMDB)
	out := make([]Target, len(targets))
	for i, target := range targets {
		resolved := target
		if resolved.Environment == "" {
			resolved.Environment = project
		}
		if hasCMDB && resolved.HostName != "" {
			var cmdbRetired bool
			if err := tx.QueryRowContext(ctx, `SELECT `+hostref.OnlyRetired("$1::text", "$2::text"), resolved.HostName, resolved.Address).Scan(&cmdbRetired); err != nil {
				return nil, err
			}
			if cmdbRetired {
				return nil, ErrHostRetired
			}
		}
		var nodeRetired bool
		if err := tx.QueryRowContext(ctx, `SELECT coalesce(bool_and(`+hostref.NodeRetired("n")+`),false) FROM node_agents n
			WHERE n.project_id=$1 AND n.name=$2 AND ($3='' OR n.address=$3)`, project, resolved.HostName, resolved.Address).Scan(&nodeRetired); err != nil {
			return nil, err
		}
		if nodeRetired {
			return nil, ErrHostRetired
		}
		if resolved.Channel != "" {
			out[i] = resolved
			continue
		}
		rows, err := tx.QueryContext(ctx, `SELECT id,environment,token_hash FROM node_agents n
 WHERE project_id=$1 AND name=$2 AND ($3='' OR address=$3) AND disabled_at IS NULL AND NOT `+hostref.NodeRetired("n")+` LIMIT 2 FOR SHARE`, project, resolved.HostName, resolved.Address)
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
		if count != 1 {
			return nil, ErrHostUnregistered
		}
		resolved.Channel = ChannelAgent
		if resolved.HostID == "" {
			resolved.HostID = resolved.NodeID
		}
		out[i] = resolved
	}
	return out, nil
}
