package observe

import (
	"database/sql"
	"net/http"
	"strconv"
	"time"

	"hiops/internal/cmdb/hostref"
	"hiops/internal/environment"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/ops/executions"
	"hiops/internal/store"
)

type EnvironmentOverview struct {
	executions.Overview
	Online           int64                 `json:"online"`
	Nodes            int64                 `json:"nodes"`
	Configs          int64                 `json:"configs"`
	Artifacts        int64                 `json:"artifacts"`
	Timezone         string                `json:"timezone"`
	Business         BusinessMetricsReport `json:"business" required:"true"`
	RecentDeliveries []OverviewDelivery    `json:"recentDeliveries" required:"true"`
}

type OverviewDelivery struct {
	ID            string    `json:"id"`
	Name          string    `json:"name"`
	Product       string    `json:"product"`
	Scenario      string    `json:"scenario"`
	TargetVersion string    `json:"targetVersion"`
	Status        string    `json:"status"`
	UpdatedAt     time.Time `json:"updatedAt"`
}

// 首页和运行指标从同一份数据读取趋势、预检和版本分布。
func (s *Service) ProjectOverview(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, perm.LevelRead); !ok {
		return
	}
	q, ok := httpx.ReadSingleQuery(w, r, "days", "timezone")
	if !ok {
		return
	}
	days := 7
	if v := q.Get("days"); v != "" {
		n, e := strconv.Atoi(v)
		if e != nil || (n != 7 && n != 14) {
			httpx.Fail(w, 400, "统计周期可选 7 或 14 天")
			return
		}
		days = n
	}
	ctx, p := r.Context(), r.PathValue("environment")
	loc, ok := environment.QuerySiteLocation(w, r, s.DB, q.Get("timezone"))
	if !ok {
		return
	}
	out := EnvironmentOverview{Timezone: loc.String()}
	err := store.ReadSnapshot(ctx, s.DB, func(tx *sql.Tx) error {
		if err := store.InEnvironment(ctx, tx, p, func() error {
			return tx.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE `+hostref.AgentResponding("n")+`),count(*),
    (SELECT count(*) FROM config_files),
    (SELECT count(*) FROM software_artifacts WHERE environment_id=$1)
    FROM node_agents n WHERE n.environment_id=$1 AND NOT `+hostref.NodeRetired("n"), p).Scan(&out.Online, &out.Nodes, &out.Configs, &out.Artifacts)
		}); err != nil {
			return err
		}
		var err error
		out.Overview, err = s.Trends.OverviewTx(ctx, tx, p, days, loc)
		if err != nil {
			return err
		}
		out.Business, err = queryBusinessMetricsTx(ctx, tx, p)
		if err != nil {
			return err
		}
		out.RecentDeliveries, err = store.Rows(ctx, tx, func(r *sql.Rows, d *OverviewDelivery) error {
			return r.Scan(&d.ID, &d.Name, &d.Product, &d.Scenario, &d.TargetVersion, &d.Status, &d.UpdatedAt)
		}, `SELECT id,name,product,scenario,target_version,status,updated_at FROM delivery_v2_projects
  WHERE environment_id=$1 ORDER BY updated_at DESC,id DESC LIMIT 10`, p)
		return err
	})
	if err != nil {
		httpx.ReadError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}
