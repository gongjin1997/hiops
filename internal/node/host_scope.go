package node

import (
	"context"
	"database/sql"
	"net/http"
	"strings"

	"github.com/lib/pq"

	"hiops/internal/cmdb/hostref"
	"hiops/internal/httpx"
)

type hostScopeQuerier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// Match each supplied reference once. Exact IDs take precedence over names and
// addresses, even when an ID happens to be the name of a replacement host.
var scopeNodes = `SELECT DISTINCT ON (m.ref) m.ref, ` + hostref.NodeRetired("n") + ` AS retired, n.disabled_at IS NOT NULL AS disabled
 FROM node_agents n CROSS JOIN LATERAL (VALUES (n.id,0),(n.name,1),(n.address,2)) m(ref,priority)
 JOIN unnest($1::text[]) AS wanted(ref) ON wanted.ref=m.ref
 WHERE n.project_id=$2 AND (n.id=ANY($1) OR n.name=ANY($1) OR n.address=ANY($1))
 ORDER BY m.ref,m.priority,retired,disabled,n.id`

const scopeInventory = `SELECT DISTINCT ON (m.ref) m.ref, a.retired_at IS NOT NULL AS retired, false
 FROM cmdb_inventory_assets a CROSS JOIN LATERAL (VALUES (a.id,0),(a.name,1),(a.external_key,2),
 (a.node_id,2),(a.attrs->>'ip',2),(a.attrs->>'address',2)) m(ref,priority)
 JOIN unnest($1::text[]) AS wanted(ref) ON wanted.ref=m.ref
 WHERE a.project_id=$2
 ORDER BY m.ref,m.priority,retired,a.id`

var scopeCMDB = `SELECT DISTINCT ON (m.ref) m.ref, ` + hostref.Retired("h") + ` AS retired, false
 FROM cmdb_instances h CROSS JOIN LATERAL (VALUES (h.id,0),(h.payload->>'host_name',1),(h.payload->>'host_innerip',2)) m(ref,priority)
 JOIN unnest($1::text[]) AS wanted(ref) ON wanted.ref=m.ref
 WHERE h.kind='cmdb_host_t'
 ORDER BY m.ref,m.priority,retired,h.id`

// Keep the caller's order for both the fallback query and the final field error.
// A match with a disabled or retired node must never fall back to an active asset.
func readHostScope(ctx context.Context, q hostScopeQuerier, reasons map[string]string, refs []string, query string, args ...any) ([]string, error) {
	rows, err := q.QueryContext(ctx, query, append([]any{pq.Array(refs)}, args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var ref string
		var retired, disabled bool
		if err := rows.Scan(&ref, &retired, &disabled); err != nil {
			return nil, err
		}
		switch {
		case retired:
			reasons[ref] = "已退服"
		case disabled:
			reasons[ref] = "已停用"
		default:
			reasons[ref] = ""
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var missing []string
	for _, ref := range refs {
		if _, ok := reasons[ref]; !ok {
			missing = append(missing, ref)
		}
	}
	return missing, nil
}

// RequireHostsInEnvironment verifies every host against the environment's
// nodes, then its inventory, then (if given) its own CMDB. It reports all
// invalid references together so the caller can reject the whole operation.
func RequireHostsInEnvironment(ctx context.Context, q hostScopeQuerier, envID string, hosts []string, envQ ...hostScopeQuerier) error {
	envID = strings.TrimSpace(envID)
	if envID == "" || len(hosts) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(hosts))
	refs := make([]string, 0, len(hosts))
	for _, raw := range hosts {
		ref := strings.TrimSpace(raw)
		if ref != "" && !seen[ref] {
			refs = append(refs, ref)
			seen[ref] = true
		}
	}
	if len(refs) == 0 {
		return nil
	}
	reasons := make(map[string]string, len(refs))
	missing, err := readHostScope(ctx, q, reasons, refs, scopeNodes, envID)
	if err != nil {
		return err
	}
	if len(missing) > 0 {
		missing, err = readHostScope(ctx, q, reasons, missing, scopeInventory, envID)
		if err != nil {
			return err
		}
	}
	if len(missing) > 0 && len(envQ) > 0 && envQ[0] != nil {
		var hasTable bool
		if err := envQ[0].QueryRowContext(ctx, `SELECT to_regclass('cmdb_instances') IS NOT NULL`).Scan(&hasTable); err != nil {
			return err
		}
		if hasTable {
			if _, err := readHostScope(ctx, envQ[0], reasons, missing, scopeCMDB); err != nil {
				return err
			}
		}
	}
	var problems []string
	for _, ref := range refs {
		reason, ok := reasons[ref]
		if !ok {
			reason = "不存在或不属于当前环境"
		}
		if reason != "" {
			problems = append(problems, ref+"（"+reason+"）")
		}
	}
	if len(problems) > 0 {
		return &httpx.ReleaseError{
			Status:  http.StatusUnprocessableEntity,
			Message: "以下目标主机不属于当前环境或不可用：" + strings.Join(problems, "、"),
		}
	}
	return nil
}
