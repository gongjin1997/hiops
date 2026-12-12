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
	if _, e := time.LoadLocation(zone); e != nil || len(zone) > 128 {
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
	var total, active, online, nodes, configs, artifacts int64
	e = tx.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM release_records WHERE project_id=$1),(SELECT count(*) FROM release_records WHERE project_id=$1 AND status IN('queued','running')),
 (SELECT count(*) FROM node_agents WHERE project_id=$1 AND disabled_at IS NULL AND last_seen>=now()-interval '2 minutes'),(SELECT count(*) FROM node_agents WHERE project_id=$1)`, p).Scan(&total, &active, &online, &nodes)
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
	daysData, e := store.ProjectRows(ctx, tx, `WITH counts AS(SELECT (created_at AT TIME ZONE $2)::date AS day,count(*) AS total,count(*) FILTER(WHERE status='succeeded') AS done,count(*) FILTER(WHERE status='failed') AS failed FROM release_records WHERE project_id=$1 AND created_at>=((((CURRENT_TIMESTAMP AT TIME ZONE $2)::date-($3::int-1))::timestamp) AT TIME ZONE $2) GROUP BY 1)
 SELECT to_char(d.day,'YYYY-MM-DD') AS day,COALESCE(c.total,0) AS total,COALESCE(c.done,0) AS done,COALESCE(c.failed,0) AS failed FROM generate_series((CURRENT_TIMESTAMP AT TIME ZONE $2)::date-($3::int-1),(CURRENT_TIMESTAMP AT TIME ZONE $2)::date,interval '1 day') d(day) LEFT JOIN counts c ON c.day=d.day::date ORDER BY d.day`, p, zone, days)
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
		"total":            total,
		"active":           active,
		"online":           online,
		"nodes":            nodes,
		"configs":          configs,
		"artifacts":        artifacts,
		"days":             daysData,
		"timezone":         zone,
		"business":         business,
		"recentDeliveries": recentDeliveries,
	})
}
