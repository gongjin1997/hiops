package node

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"hiops/internal/cmdb/hostref"

	"hiops/internal/httpx"
)

type hostScopeQuerier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// RequireHostsInEnvironment verifies that every host reference in hosts exists in envID
// and is neither disabled nor retired (任务书 Z4 第 2 条). When envQ is supplied (the
// environment-scoped DB/Tx), Salt minion bindings and environment CMDB host records in
// envQ are also recognized as valid hosts of envID (after checking node_agents and
// cmdb_inventory_assets in q for disabled/retired state). Any offending hosts are returned
// together in a 422 ReleaseError so callers reject cross-environment, missing, disabled,
// or retired targets without any approval workflow.
func RequireHostsInEnvironment(ctx context.Context, q hostScopeQuerier, envID string, hosts []string, envQ ...hostScopeQuerier) error {
	envID = strings.TrimSpace(envID)
	if envID == "" || len(hosts) == 0 {
		return nil
	}
	var envScoped hostScopeQuerier
	if len(envQ) > 0 {
		envScoped = envQ[0]
	}
	seen := make(map[string]bool, len(hosts))
	var problems []string
	for _, raw := range hosts {
		ref := strings.TrimSpace(raw)
		if ref == "" || seen[ref] {
			continue
		}
		seen[ref] = true

		var nodeID string
		var disabled, retired bool
		err := q.QueryRowContext(ctx, `
SELECT id, (disabled_at IS NOT NULL), `+hostref.NodeRetired("n")+` AS retired
FROM node_agents n
WHERE project_id=$1 AND (id=$2 OR name=$2 OR address=$2)
ORDER BY CASE WHEN id=$2 THEN 0 WHEN name=$2 THEN 1 ELSE 2 END, retired, id
LIMIT 1`, envID, ref).Scan(&nodeID, &disabled, &retired)
		if err == nil {
			switch {
			case retired:
				problems = append(problems, fmt.Sprintf("%s（已退服）", ref))
			case disabled:
				problems = append(problems, fmt.Sprintf("%s（已停用）", ref))
			}
			continue
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}

		// Fallback to CMDB inventory assets scoped to envID (for Salt or registered asset refs).
		var assetRetired bool
		err = q.QueryRowContext(ctx, `
SELECT (retired_at IS NOT NULL)
FROM cmdb_inventory_assets
WHERE project_id=$1
  AND (id=$2 OR name=$2 OR external_key=$2 OR node_id=$2 OR coalesce(attrs->>'ip','')=$2 OR coalesce(attrs->>'address','')=$2)
ORDER BY CASE WHEN id=$2 THEN 0 WHEN name=$2 THEN 1 ELSE 2 END, retired_at IS NOT NULL, id
LIMIT 1`, envID, ref).Scan(&assetRetired)
		if err == nil {
			if assetRetired {
				problems = append(problems, fmt.Sprintf("%s（已退服）", ref))
			}
			continue
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}

		// Fallback to environment-scoped Salt bindings and CMDB host instances when envQ is provided.
		if envScoped != nil {
			var hasSaltTbl, hasCMDBTbl bool
			if err := envScoped.QueryRowContext(ctx, `SELECT to_regclass('node_salt_minion_bindings') IS NOT NULL, to_regclass('cmdb_instances') IS NOT NULL`).Scan(&hasSaltTbl, &hasCMDBTbl); err != nil {
				return err
			}
			// 台账里有这台主机时以台账为准：退役主机就算还留着 Salt 绑定也不能用。
			var known, usable bool
			if hasCMDBTbl {
				if err := envScoped.QueryRowContext(ctx, `
SELECT count(*)>0, coalesce(bool_or(`+hostref.InUse("h")+`),false) FROM cmdb_instances h
WHERE kind='cmdb_host_t' AND (id=$1 OR payload->>'host_name'=$1 OR payload->>'host_innerip'=$1)`, ref).Scan(&known, &usable); err != nil {
					return err
				}
			}
			if known && !usable {
				problems = append(problems, fmt.Sprintf("%s（已退服）", ref))
				continue
			}
			if !known && hasSaltTbl {
				if err := envScoped.QueryRowContext(ctx, `
SELECT EXISTS(
  SELECT 1 FROM node_salt_minion_bindings
  WHERE host_name=$1 OR host_ip=$1 OR asset_id=$1 OR minion_id=$1
)`, ref).Scan(&usable); err != nil {
					return err
				}
			}
			if usable {
				continue
			}
		}

		problems = append(problems, fmt.Sprintf("%s（不存在或不属于当前环境）", ref))
	}
	if len(problems) > 0 {
		return &httpx.ReleaseError{
			Status:  http.StatusUnprocessableEntity,
			Message: "以下目标主机不属于当前环境或不可用：" + strings.Join(problems, "、"),
		}
	}
	return nil
}
