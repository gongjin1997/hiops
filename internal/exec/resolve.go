package exec

import (
	"context"
	"database/sql"
)

// ResolveHostChannelsTx determines the concrete execution channel (Go Agent vs Salt)
// for each target in a batch inside an open transaction. A host with a unique active
// enrolled Go Agent is always routed to ChannelAgent; otherwise, when allowSalt is true,
// it is routed to ChannelSalt so the Salt backend can validate its binding and master.
func ResolveHostChannelsTx(ctx context.Context, tx *sql.Tx, project string, targets []Target, allowSalt bool) ([]Target, error) {
	out := make([]Target, len(targets))
	for i, target := range targets {
		resolved := target
		if resolved.Environment == "" {
			resolved.Environment = project
		}
		if resolved.Channel != "" {
			out[i] = resolved
			continue
		}
		rows, err := tx.QueryContext(ctx, `SELECT id,environment,token_hash FROM nodes
 WHERE project_id=$1 AND name=$2 AND ($3='' OR address=$3) AND disabled_at IS NULL LIMIT 2 FOR SHARE`,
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
