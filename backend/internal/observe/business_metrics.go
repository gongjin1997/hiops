package observe

import (
	"context"
	"database/sql"
	"net/http"
	"sort"
	"time"

	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/store"
)

// VersionDistributionItem reports live version distribution per (env, product, service, version)
// from delivery_live_inventory (P5-12 / P6-05).
type VersionDistributionItem struct {
	EnvID         string `json:"envId"`
	Product       string `json:"product"`
	ServiceName   string `json:"serviceName"`
	Version       string `json:"version"`
	TargetKind    string `json:"targetKind"`
	InstanceCount int64  `json:"instanceCount"`
	TotalReplicas int64  `json:"totalReplicas"`
}

// EnvQueueBreakdown summarizes pending/unconfirmed/manual-intervention counts per environment.
type EnvQueueBreakdown struct {
	EnvID                   string  `json:"envId"`
	PendingExecutions       int64   `json:"pendingExecutions"`
	RunningExecutions       int64   `json:"runningExecutions"`
	AvgPendingWaitSeconds   float64 `json:"avgPendingWaitSeconds"`
	MaxPendingWaitSeconds   float64 `json:"maxPendingWaitSeconds"`
	UnconfirmedCount        int64   `json:"unconfirmedCount"`
	ManualInterventionCount int64   `json:"manualInterventionCount"`
	FailedPrecheckCount     int64   `json:"failedPrecheckCount"`
}

// FailedPrecheckSummary reports one latest failed precheck run.
type FailedPrecheckSummary struct {
	ProjectID   string    `json:"projectId,omitempty"`
	ID          string    `json:"id"`
	EnvID       string    `json:"envId"`
	Product     string    `json:"product" label:"产品编码"`
	ProductName string    `json:"productName,omitempty" label:"产品名称" desc:"取版本清单里的名称，没有写时不返回"`
	VersionID   string    `json:"versionId"`
	Version     string    `json:"version,omitempty" label:"版本号" desc:"版本已不可用时不返回"`
	FailedCount int       `json:"failedCount"`
	CreatedAt   time.Time `json:"createdAt"`
}

// BusinessMetricsReport exposes business-level operational dimensions required by P5-12 & P6-05:
// pending execution count & wait latency, unconfirmed count, manual intervention count,
// failed prechecks, and live version distribution across environments and services.
type BusinessMetricsReport struct {
	EnvID                     string                    `json:"envId,omitempty"`
	PendingExecutions         int64                     `json:"pendingExecutions"`
	RunningExecutions         int64                     `json:"runningExecutions"`
	AvgPendingWaitSeconds     float64                   `json:"avgPendingWaitSeconds"`
	MaxPendingWaitSeconds     float64                   `json:"maxPendingWaitSeconds"`
	UnconfirmedCount          int64                     `json:"unconfirmedCount"`
	ManualInterventionCount   int64                     `json:"manualInterventionCount"`
	FailedPrecheckCount       int64                     `json:"failedPrecheckCount"`
	OpenIncidentsCount        int64                     `json:"openIncidentsCount"`
	FailedPrechecks           []FailedPrecheckSummary   `json:"failedPrechecks"`
	VersionDistribution       []VersionDistributionItem `json:"versionDistribution"`
	EnvironmentQueueBreakdown []EnvQueueBreakdown       `json:"environmentQueueBreakdown"`
	CollectedAt               time.Time                 `json:"collectedAt"`
}

// QueryBusinessMetrics computes real-time business dimensions for one environment (envID != "")
// or aggregated across all environments on the platform (envID == "").
func (s *Service) QueryBusinessMetrics(ctx context.Context, envID string) (report BusinessMetricsReport, err error) {
	err = store.ReadSnapshot(ctx, s.DB, func(tx *sql.Tx) error {
		var readErr error
		report, readErr = queryBusinessMetricsTx(ctx, tx, envID)
		return readErr
	})
	if err != nil {
		return BusinessMetricsReport{}, err
	}
	return report, nil
}

func queryBusinessMetricsTx(ctx context.Context, tx *sql.Tx, envID string) (BusinessMetricsReport, error) {
	rep := BusinessMetricsReport{
		EnvID:                     envID,
		FailedPrechecks:           []FailedPrecheckSummary{},
		VersionDistribution:       []VersionDistributionItem{},
		EnvironmentQueueBreakdown: []EnvQueueBreakdown{},
		CollectedAt:               time.Now().UTC(),
	}

	byEnv := queueMetrics{}
	if err := byEnv.readExecutions(ctx, tx, &rep); err != nil {
		return rep, err
	}
	if err := byEnv.readPrechecks(ctx, tx, &rep); err != nil {
		return rep, err
	}
	if err := readDistribution(ctx, tx, &rep); err != nil {
		return rep, err
	}
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM observe_incidents WHERE ($1='' OR environment_id=$1)`+activeEnvFilter(envID, "observe_incidents.environment_id")+` AND state IN ('open','acknowledged')`, envID).Scan(&rep.OpenIncidentsCount); err != nil {
		return rep, err
	}
	for _, b := range byEnv {
		rep.EnvironmentQueueBreakdown = append(rep.EnvironmentQueueBreakdown, *b)
	}
	sort.Slice(rep.EnvironmentQueueBreakdown, func(i, j int) bool {
		return rep.EnvironmentQueueBreakdown[i].EnvID < rep.EnvironmentQueueBreakdown[j].EnvID
	})
	return rep, nil
}

func activeEnvFilter(envID, col string) string {
	if envID != "" {
		return ""
	}
	return " AND NOT EXISTS (SELECT 1 FROM env_environments e WHERE e.id=" + col + " AND e.deleted_at IS NOT NULL)"
}

type queueMetrics map[string]*EnvQueueBreakdown

// Queue totals and environment rows use the same grouped snapshot. Each
// pending run contributes its age once, regardless of the number of targets.
func (q queueMetrics) readExecutions(ctx context.Context, tx *sql.Tx, report *BusinessMetricsReport) error {
	rows, err := tx.QueryContext(ctx, `WITH scoped AS (
 SELECT id, environment_id, status, created_at FROM exec_runs
 WHERE ($1='' OR environment_id=$1)`+activeEnvFilter(report.EnvID, "exec_runs.environment_id")+`
), runs AS (
 SELECT environment_id,
  count(*) FILTER (WHERE status='pending') AS pending,
  count(*) FILTER (WHERE status='running') AS running,
  coalesce(avg(extract(epoch FROM now()-created_at)) FILTER (WHERE status='pending'), 0)::double precision AS avg_wait,
  coalesce(max(extract(epoch FROM now()-created_at)) FILTER (WHERE status='pending'), 0)::double precision AS max_wait,
  count(*) FILTER (WHERE status='unconfirmed') AS unconfirmed,
  count(*) FILTER (WHERE status='manual_intervention') AS manual
 FROM scoped
 GROUP BY environment_id
), targets AS (
 SELECT r.environment_id,
  count(*) FILTER (WHERE t.status='unconfirmed') AS unconfirmed,
  count(*) FILTER (WHERE t.status='manual_intervention') AS manual
 FROM exec_targets t JOIN scoped r ON r.id=t.run_id
 WHERE r.status NOT IN ('unconfirmed','manual_intervention')
  AND t.status IN ('unconfirmed','manual_intervention')
 GROUP BY r.environment_id
)
SELECT r.environment_id, r.pending, r.running, r.avg_wait, r.max_wait,
 r.unconfirmed+coalesce(t.unconfirmed,0), r.manual+coalesce(t.manual,0)
FROM runs r LEFT JOIN targets t USING (environment_id)`, report.EnvID)
	if err != nil {
		return err
	}
	defer rows.Close()
	var totalWait float64
	for rows.Next() {
		var b EnvQueueBreakdown
		if err := rows.Scan(&b.EnvID, &b.PendingExecutions, &b.RunningExecutions, &b.AvgPendingWaitSeconds, &b.MaxPendingWaitSeconds, &b.UnconfirmedCount, &b.ManualInterventionCount); err != nil {
			return err
		}
		q[b.EnvID] = &b
		if b.PendingExecutions > 0 {
			totalWait += b.AvgPendingWaitSeconds * float64(b.PendingExecutions)
			if report.PendingExecutions == 0 || report.MaxPendingWaitSeconds < b.MaxPendingWaitSeconds {
				report.MaxPendingWaitSeconds = b.MaxPendingWaitSeconds
			}
		}
		report.PendingExecutions += b.PendingExecutions
		report.RunningExecutions += b.RunningExecutions
		report.UnconfirmedCount += b.UnconfirmedCount
		report.ManualInterventionCount += b.ManualInterventionCount
	}
	if report.PendingExecutions > 0 {
		report.AvgPendingWaitSeconds = totalWait / float64(report.PendingExecutions)
	}
	return rows.Err()
}

// Keep all environment counts, even if the newest 100 failures belong to
// just one environment. Resolve project links only for the displayed rows.
func (q queueMetrics) readPrechecks(ctx context.Context, tx *sql.Tx, report *BusinessMetricsReport) error {
	project := "''"
	if report.EnvID != "" {
		project = "coalesce(" + precheckProjectSQL + ",'')"
	}
	rows, err := tx.QueryContext(ctx, `WITH failed AS MATERIALIZED (
 SELECT r.id, r.environment_id, r.product, r.version_id, r.failed_count, r.created_at
 FROM delivery_current_prechecks r
 WHERE NOT r.gate_satisfied AND ($1='' OR r.environment_id=$1)`+activeEnvFilter(report.EnvID, "r.environment_id")+`
), latest AS (
 SELECT * FROM failed ORDER BY created_at DESC,id DESC LIMIT 100
)
SELECT latest.id,latest.environment_id,latest.product,coalesce(v.name,''),latest.version_id,coalesce(v.version,''),latest.failed_count,latest.created_at,`+project+`,0 AS total
FROM latest LEFT JOIN delivery_product_versions v ON v.id=latest.version_id AND v.product=latest.product AND v.status='ready'
UNION ALL
SELECT '',environment_id,'','','','',0,now(),'',count(*) FROM failed GROUP BY environment_id
ORDER BY total,created_at DESC,id DESC`, report.EnvID)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var fp FailedPrecheckSummary
		var total int64
		if err := rows.Scan(&fp.ID, &fp.EnvID, &fp.Product, &fp.ProductName, &fp.VersionID, &fp.Version, &fp.FailedCount, &fp.CreatedAt, &fp.ProjectID, &total); err != nil {
			return err
		}
		if total == 0 {
			report.FailedPrechecks = append(report.FailedPrechecks, fp)
			continue
		}
		if q[fp.EnvID] == nil {
			q[fp.EnvID] = &EnvQueueBreakdown{EnvID: fp.EnvID}
		}
		q[fp.EnvID].FailedPrecheckCount = total
		report.FailedPrecheckCount += total
	}
	return rows.Err()
}

func readDistribution(ctx context.Context, tx *sql.Tx, rep *BusinessMetricsReport) error {
	envID := rep.EnvID
	rows, err := tx.QueryContext(ctx, `SELECT
 environment_id,
 coalesce(product,''),
 service_name,
 version,
 target_kind,
 COUNT(*) AS instance_count,
 COALESCE(SUM(CASE WHEN target_kind='container' THEN GREATEST(running_replicas,0) ELSE 1 END), 0) AS total_replicas
FROM delivery_live_inventory
WHERE ($1='' OR environment_id=$1)`+activeEnvFilter(envID, "delivery_live_inventory.environment_id")+`
GROUP BY environment_id, coalesce(product,''), service_name, version, target_kind
ORDER BY environment_id ASC, coalesce(product,'') ASC, service_name ASC, version ASC, target_kind ASC`, envID)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var it VersionDistributionItem
		if err := rows.Scan(&it.EnvID, &it.Product, &it.ServiceName, &it.Version, &it.TargetKind, &it.InstanceCount, &it.TotalReplicas); err != nil {
			return err
		}
		rep.VersionDistribution = append(rep.VersionDistribution, it)
	}
	return rows.Err()
}

func (s *Service) handleEnvBusinessMetrics(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, perm.LevelRead); !ok {
		return
	}
	rep, err := s.QueryBusinessMetrics(r.Context(), r.PathValue("environment"))
	if err != nil {
		httpx.ReadError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, rep)
}

func (s *Service) handlePlatformBusinessMetrics(w http.ResponseWriter, r *http.Request) {
	if s.ActorAuth != nil {
		if _, ok := s.ActorAuth(w, r); !ok {
			return
		}
	}
	rep, err := s.QueryBusinessMetrics(r.Context(), "")
	if err != nil {
		httpx.ReadError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, rep)
}
