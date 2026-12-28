package observe

import (
	"database/sql"
	"hiops/internal/iam/perm"
	"net/http"
	"strconv"

	"hiops/internal/cmdb/hostref"
	"hiops/internal/environment"
	"hiops/internal/httpx"
	"hiops/internal/store"
)

// ProjectOverview handles GET /api/v1/environments/{environment}/overview.
func (s *Service) ProjectOverview(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, perm.LevelRead); !ok {
		return
	}
	days := 7
	if v := r.URL.Query().Get("days"); v != "" {
		n, e := strconv.Atoi(v)
		if e != nil || (n != 7 && n != 14) {
			httpx.Fail(w, 400, "统计周期可选 7 或 14 天")
			return
		}
		days = n
	}
	ctx, p := r.Context(), r.PathValue("environment")
	loc, ok := environment.QuerySiteLocation(w, r, s.DB)
	if !ok {
		return
	}
	tx, e := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if e != nil {
		httpx.ReadError(w, r, e)
		return
	}
	defer tx.Rollback()
	var online, nodes, configs, artifacts int64
	e = tx.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE `+hostref.AgentResponding("n")+`),count(*)
 FROM node_agents n WHERE n.environment_id=$1 AND NOT `+hostref.NodeRetired("n"), p).Scan(&online, &nodes)
	if e != nil {
		httpx.ReadError(w, r, e)
		return
	}
	e = store.WithEnvironmentTablesIfScoped(ctx, tx, p, func() error {
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM config_files WHERE environment_id=$1`, p).Scan(&configs); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM software_artifacts WHERE environment_id=$1`, p).Scan(&artifacts); err != nil {
			return err
		}
		return nil
	})
	if e != nil {
		httpx.ReadError(w, r, e)
		return
	}
	trend, e := s.Trends.OverviewTx(ctx, tx, p, days, loc)
	if e != nil {
		httpx.ReadError(w, r, e)
		return
	}
	business, e := queryBusinessMetricsTx(ctx, tx, p)
	if e != nil {
		httpx.ReadError(w, r, e)
		return
	}
	recentDeliveries, e := store.ProjectRows(ctx, tx, `SELECT id, name, product, scenario, target_version AS "targetVersion", status, updated_at AS "updatedAt" FROM delivery_v2_projects WHERE environment_id=$1 ORDER BY updated_at DESC LIMIT 10`, p)
	if e != nil {
		httpx.ReadError(w, r, e)
		return
	}
	if e = tx.Commit(); e != nil {
		httpx.ReadError(w, r, e)
		return
	}
	httpx.WriteJSON(w, 200, map[string]any{
		"total":            trend.ReleaseTotal,
		"active":           trend.ReleaseActive,
		"online":           online,
		"nodes":            nodes,
		"configs":          configs,
		"artifacts":        artifacts,
		"days":             trend.Days,
		"timezone":         loc.String(),
		"business":         business,
		"recentDeliveries": recentDeliveries,
	})
}
