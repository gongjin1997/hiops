package observe

import (
	"context"
	"database/sql"
	"net/http"
	"strconv"
	"strings"
	"time"

	"hiops/internal/agentproto"
	"hiops/internal/environment"
	"hiops/internal/httpx"
	"hiops/internal/store"
)

func resolveOverviewTimezone(ctx context.Context, db *sql.DB, raw string) (string, *time.Location, bool, error) {
	if raw != "" {
		if len(raw) > 128 {
			return "", nil, true, nil
		}
		loc, err := time.LoadLocation(raw)
		if err != nil {
			return "", nil, true, nil
		}
		return raw, loc, false, nil
	}
	site, err := environment.LoadSiteSettings(ctx, db)
	if err != nil {
		return "", nil, false, err
	}
	zone := strings.TrimSpace(site.Timezone)
	if zone != "" && len(zone) <= 128 {
		if loc, loadErr := time.LoadLocation(zone); loadErr == nil {
			return zone, loc, false, nil
		}
	}
	zone = environment.DefaultSiteTimezone
	loc, err := time.LoadLocation(zone)
	if err != nil {
		return "", nil, false, err
	}
	return zone, loc, false, nil
}

// ProjectOverview handles GET /api/v1/environments/{environment}/overview.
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
	ctx, p := r.Context(), r.PathValue("environment")
	zone, loc, invalidZone, e := resolveOverviewTimezone(ctx, s.DB, r.URL.Query().Get("timezone"))
	if invalidZone {
		httpx.Fail(w, 400, "时区无效")
		return
	}
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	tx, e := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	defer tx.Rollback()
	var online, nodes, configs, artifacts int64
	e = tx.QueryRowContext(ctx, `SELECT
 (SELECT count(*) FROM node_agents WHERE environment_id=$1 AND disabled_at IS NULL AND retired_at IS NULL AND last_seen>=now()-`+agentproto.OnlineWindowSQL+`),(SELECT count(*) FROM node_agents WHERE environment_id=$1 AND retired_at IS NULL)`, p).Scan(&online, &nodes)
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	e = store.WithEnvironmentTablesIfScoped(ctx, tx, p, func() error {
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM config_files WHERE environment_id=$1 OR (environment_id='' AND appid=$1)`, p).Scan(&configs); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM software_artifacts WHERE (environment_id=$1 OR (environment_id='' AND app_id=$1))`, p).Scan(&artifacts); err != nil {
			return err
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
	recentDeliveries, e := store.ProjectRows(ctx, tx, `SELECT id, name, product, scenario, target_version AS "targetVersion", status, updated_at AS "updatedAt" FROM delivery_v2_projects WHERE environment_id=$1 ORDER BY updated_at DESC LIMIT 10`, p)
	if e != nil {
		httpx.InternalError(w, e)
		return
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
