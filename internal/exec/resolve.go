package exec

import (
	"context"
	"database/sql"

	"github.com/lib/pq"

	"hiops/internal/cmdb/hostref"
)

// ResolveHostChannelsTx binds every target to exactly one enrolled agent.
// Jobs are atomic: report the first problem in input order, never a partial job.
func ResolveHostChannelsTx(ctx context.Context, tx *sql.Tx, project string, targets []Target) ([]Target, error) {
	matches, err := ResolveHostBatchTx(ctx, tx, project, targets)
	if err != nil {
		return nil, err
	}
	out := make([]Target, len(matches))
	for i, match := range matches {
		if match.Err != nil {
			return nil, match.Err
		}
		out[i] = match.Target
	}
	return out, nil
}

// HostMatch lets service checks report an unregistered host immediately while
// other hosts are checked. Jobs and deployments must use ResolveHostChannelsTx.
type HostMatch struct {
	Target Target
	Err    error
}

const wantedHosts = `unnest($1::text[],$2::text[]) WITH ORDINALITY AS w(name,address,ord)`

// ResolveHostBatchTx checks the CMDB and locks matching nodes in a stable order
// within the caller's environment transaction. Ordinality preserves duplicates,
// explicit addresses and the input order independently of the row lock order.
func ResolveHostBatchTx(ctx context.Context, tx *sql.Tx, project string, targets []Target) ([]HostMatch, error) {
	matches := make([]HostMatch, len(targets))
	if len(targets) == 0 {
		return matches, nil
	}
	names, addresses := make([]string, len(targets)), make([]string, len(targets))
	for i, t := range targets {
		names[i], addresses[i] = t.HostName, t.Address
	}
	var hasCMDB bool
	if err := tx.QueryRowContext(ctx, `SELECT to_regclass('cmdb_instances') IS NOT NULL`).Scan(&hasCMDB); err != nil {
		return nil, err
	}
	if hasCMDB {
		rows, err := tx.QueryContext(ctx, `SELECT w.ord-1 FROM `+wantedHosts+`
 JOIN cmdb_instances h ON h.kind='cmdb_host_t' AND h.payload->>'host_name'=w.name
 AND (w.address='' OR h.payload->>'host_innerip'=w.address)
 GROUP BY w.ord HAVING bool_and(`+hostref.Retired("h")+`)`, pq.Array(names), pq.Array(addresses))
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var i int
			if err := rows.Scan(&i); err != nil {
				return nil, err
			}
			matches[i].Err = ErrHostRetired
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	rows, err := tx.QueryContext(ctx, `SELECT w.ord-1,n.id,coalesce(n.address,''),n.environment,n.token_hash,n.disabled_at IS NOT NULL,`+hostref.NodeRetired("n")+`
 FROM `+wantedHosts+` JOIN node_agents n ON n.project_id=$3 AND n.name=w.name AND (w.address='' OR n.address=w.address)
 ORDER BY n.id FOR SHARE OF n`, pq.Array(names), pq.Array(addresses), project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type counts struct{ retired, current, enabled int }
	found := make([]counts, len(targets))
	for rows.Next() {
		var i int
		var n Target
		var disabled, retired bool
		if err := rows.Scan(&i, &n.NodeID, &n.Address, &n.NodeEnvironment, &n.CredentialHash, &disabled, &retired); err != nil {
			return nil, err
		}
		if retired {
			found[i].retired++
			continue
		}
		found[i].current++
		if !disabled {
			found[i].enabled++
			matches[i].Target = n
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i, t := range targets {
		n := matches[i].Target
		count := found[i]
		switch {
		case matches[i].Err == ErrHostRetired || count.retired > 0 && count.current == 0:
			matches[i] = HostMatch{Err: ErrHostRetired}
		case count.enabled != 1 || n.CredentialHash == "" || t.HostName == "" ||
			t.Channel != "" && t.Channel != ChannelAgent ||
			t.NodeID != "" && t.NodeID != n.NodeID ||
			t.NodeEnvironment != "" && t.NodeEnvironment != n.NodeEnvironment ||
			t.CredentialHash != "" && t.CredentialHash != n.CredentialHash:
			matches[i] = HostMatch{Err: ErrHostUnregistered}
		default:
			n.HostID, n.HostName, n.Environment, n.Channel = t.HostID, t.HostName, t.Environment, ChannelAgent
			if n.HostID == "" {
				n.HostID = n.NodeID
			}
			if n.Environment == "" {
				n.Environment = project
			}
			matches[i].Target = n
		}
	}
	return matches, nil
}
