package observe

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"hiops/internal/httpx"
	"hiops/internal/store"
)

// ProjectOverview handles GET /api/v1/environments/{project}/overview.
func (s *Service) ProjectOverview(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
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
	zone := r.URL.Query().Get("timezone")
	if zone == "" {
		zone = "UTC"
	}
	loc, e := time.LoadLocation(zone)
	if e != nil || len(zone) > 128 {
		httpx.Fail(w, 400, "时区无效")
		return
	}
	ctx, p := r.Context(), r.PathValue("project")
	tx, e := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	defer tx.Rollback()
	var online, nodes, configs, artifacts int64
	e = tx.QueryRowContext(ctx, `SELECT
 (SELECT count(*) FROM node_agents WHERE project_id=$1 AND disabled_at IS NULL AND last_seen>=now()-interval '2 minutes'),(SELECT count(*) FROM node_agents WHERE project_id=$1)`, p).Scan(&online, &nodes)
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	e = store.WithEnvironmentTablesIfScoped(ctx, tx, p, func() error {
		var hasConfigTable, hasArtifactsTable bool
		if err := tx.QueryRowContext(ctx, `SELECT to_regclass('config_files') IS NOT NULL, to_regclass('software_artifacts') IS NOT NULL`).Scan(&hasConfigTable, &hasArtifactsTable); err != nil {
			return err
		}
		if hasConfigTable {
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM config_files WHERE project_id=$1 OR (project_id='' AND appid=$1)`, p).Scan(&configs); err != nil {
				return err
			}
		}
		if hasArtifactsTable {
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM software_artifacts WHERE (project_id=$1 OR (project_id='' AND app_id=$1)) AND artifact_type <> 'software_version'`, p).Scan(&artifacts); err != nil {
				return err
			}
		}
		return nil
	})
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	trend, e := s.Trends.OverviewTx(ctx, tx, p, days, loc)
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	business, e := queryBusinessMetricsTx(ctx, tx, p)
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	recentDeliveries := []json.RawMessage{}
	var hasDeliveryV2 bool
	if tx.QueryRowContext(ctx, `SELECT to_regclass('delivery_v2_projects') IS NOT NULL`).Scan(&hasDeliveryV2) == nil && hasDeliveryV2 {
		if rows, derr := store.ProjectRows(ctx, tx, `SELECT id, name, product, scenario, target_version AS "targetVersion", status, updated_at AS "updatedAt" FROM delivery_v2_projects WHERE env_id=$1 ORDER BY updated_at DESC LIMIT 10`, p); derr == nil {
			recentDeliveries = rows
		}
	}
	if e = tx.Commit(); e != nil {
		httpx.InternalError(w, e)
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
		"timezone":         zone,
		"business":         business,
		"recentDeliveries": recentDeliveries,
	})
}
