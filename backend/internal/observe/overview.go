package observe

import (
	"database/sql"
	"net/http"
	"strconv"

	"hiops/internal/cmdb/hostref"
	"hiops/internal/environment"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/ops/executions"
	"hiops/internal/store"
)

type EnvironmentOverview struct {
	executions.Overview
	Online   int64                 `json:"online"`
	Nodes    int64                 `json:"nodes"`
	Timezone string                `json:"timezone"`
	Business BusinessMetricsReport `json:"business" required:"true"`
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
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE `+hostref.AgentResponding("n")+`),count(*)
 FROM node_agents n WHERE n.environment_id=$1 AND NOT `+hostref.NodeRetired("n"), p).Scan(&out.Online, &out.Nodes); err != nil {
			return err
		}
		var err error
		out.Overview, err = executions.OverviewTx(ctx, tx, p, days, loc)
		if err != nil {
			return err
		}
		out.Business, err = queryBusinessMetricsTx(ctx, tx, p)
		return err
	})
	if err != nil {
		httpx.ReadError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}
