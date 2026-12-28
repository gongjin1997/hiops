package jobsapi

import (
	"context"
	"database/sql"

	"hiops/internal/agentproto"
)

// CommandRegistration is the private, verified input for a command. Its
// content and parameter definitions must not be copied into public receipts.
type CommandRegistration struct {
	ID, Name, Kind, User, Content string
	Rules                         []byte
}

// ResolveCommandRegistration follows the agent's registry key: environment,
// content digest, language and registered account. A newer revision for a
// different account must never change the identity of the selected script.
func ResolveCommandRegistration(ctx context.Context, tx *sql.Tx, envID, digest, id, name, kind, account string) (CommandRegistration, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id,coalesce(script_name,''),coalesce(type,'shell'),
 coalesce(execute_user,''),coalesce(content,''),coalesce(param_rules,'{}'::jsonb)
 FROM ops_scripts WHERE appid=$1 AND lower(sha256)=$2 AND script_status='approved'
 AND ($3='' OR coalesce(execute_user,'') IN ('',$3))
 ORDER BY (coalesce(execute_user,'')=$3) DESC,registry_revision DESC,created_date DESC,id DESC FOR SHARE`, envID, digest, account)
	if err != nil {
		return CommandRegistration{}, err
	}
	defer rows.Close()
	kind = agentproto.CanonicalScriptType(kind)
	seen := map[[2]string]bool{}
	var selected CommandRegistration
	for rows.Next() {
		var row CommandRegistration
		if err := rows.Scan(&row.ID, &row.Name, &row.Kind, &row.User, &row.Content, &row.Rules); err != nil {
			return CommandRegistration{}, err
		}
		row.Kind = agentproto.CanonicalScriptType(row.Kind)
		key := [2]string{row.User, row.Kind}
		if seen[key] || kind != "" && row.Kind != kind {
			continue
		}
		seen[key] = true
		if id != "" && id != row.ID || name != "" && name != row.Name {
			continue
		}
		if selected.ID != "" {
			return CommandRegistration{}, sql.ErrNoRows
		}
		selected = row
		if row.User == account && kind != "" {
			break
		}
	}
	if err := rows.Err(); err != nil {
		return CommandRegistration{}, err
	}
	if selected.ID == "" {
		return CommandRegistration{}, sql.ErrNoRows
	}
	return selected, nil
}
