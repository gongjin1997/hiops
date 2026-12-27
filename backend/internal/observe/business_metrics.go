package observe

import (
	"context"
	"database/sql"
	"net/http"
	"sort"
	"time"

	"hiops/internal/httpx"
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
	Product     string    `json:"product"`
	VersionID   string    `json:"versionId"`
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
func (s *Service) QueryBusinessMetrics(ctx context.Context, envID string) (BusinessMetricsReport, error) {
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return BusinessMetricsReport{}, err
	}
	defer tx.Rollback()

	report, err := queryBusinessMetricsTx(ctx, tx, envID)
	if err != nil {
		return BusinessMetricsReport{}, err
	}
	if err := tx.Commit(); err != nil {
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

	var hasExecRuns, hasExecTargets, hasPrechecks, hasLiveInv, hasIncidents, hasProjects, hasPlanItems, hasEnvs bool
	if err := tx.QueryRowContext(ctx, `SELECT
 to_regclass('exec_runs') IS NOT NULL,
 to_regclass('exec_targets') IS NOT NULL,
 to_regclass('delivery_precheck_runs') IS NOT NULL,
 to_regclass('delivery_live_inventory') IS NOT NULL,
 to_regclass('observe_incidents') IS NOT NULL,
 to_regclass('delivery_v2_projects') IS NOT NULL,
 to_regclass('delivery_v2_plan_items') IS NOT NULL,
 to_regclass('env_environments') IS NOT NULL`).Scan(&hasExecRuns, &hasExecTargets, &hasPrechecks, &hasLiveInv, &hasIncidents, &hasProjects, &hasPlanItems, &hasEnvs); err != nil {
		return rep, err
	}

	activeEnvFilter := func(col string) string {
		if envID != "" || !hasEnvs {
			return ""
		}
		return " AND NOT EXISTS (SELECT 1 FROM env_environments e WHERE e.id=" + col + " AND e.deleted_at IS NOT NULL)"
	}

	byEnv := map[string]*EnvQueueBreakdown{}
	getEnv := func(id string) *EnvQueueBreakdown {
		if b, ok := byEnv[id]; ok {
			return b
		}
		b := &EnvQueueBreakdown{EnvID: id}
		byEnv[id] = b
		return b
	}

	if hasExecRuns {
		if err := tx.QueryRowContext(ctx, `SELECT
 COUNT(*) FILTER (WHERE status='pending'),
 COUNT(*) FILTER (WHERE status='running'),
 COALESCE(AVG(EXTRACT(EPOCH FROM (now() - created_at))) FILTER (WHERE status='pending'), 0)::double precision,
 COALESCE(MAX(EXTRACT(EPOCH FROM (now() - created_at))) FILTER (WHERE status='pending'), 0)::double precision,
 COUNT(*) FILTER (WHERE status='unconfirmed'),
 COUNT(*) FILTER (WHERE status='manual_intervention')
FROM exec_runs
WHERE ($1='' OR environment_id=$1)`+activeEnvFilter("exec_runs.environment_id"), envID).Scan(
			&rep.PendingExecutions,
			&rep.RunningExecutions,
			&rep.AvgPendingWaitSeconds,
			&rep.MaxPendingWaitSeconds,
			&rep.UnconfirmedCount,
			&rep.ManualInterventionCount,
		); err != nil {
			return rep, err
		}

		rows, err := tx.QueryContext(ctx, `SELECT
 environment_id,
 COUNT(*) FILTER (WHERE status='pending'),
 COUNT(*) FILTER (WHERE status='running'),
 COALESCE(AVG(EXTRACT(EPOCH FROM (now() - created_at))) FILTER (WHERE status='pending'), 0)::double precision,
 COALESCE(MAX(EXTRACT(EPOCH FROM (now() - created_at))) FILTER (WHERE status='pending'), 0)::double precision,
 COUNT(*) FILTER (WHERE status='unconfirmed'),
 COUNT(*) FILTER (WHERE status='manual_intervention')
FROM exec_runs
WHERE ($1='' OR environment_id=$1)`+activeEnvFilter("exec_runs.environment_id")+`
GROUP BY environment_id
ORDER BY environment_id ASC`, envID)
		if err != nil {
			return rep, err
		}
		for rows.Next() {
			var id string
			var b EnvQueueBreakdown
			if err := rows.Scan(&id, &b.PendingExecutions, &b.RunningExecutions, &b.AvgPendingWaitSeconds, &b.MaxPendingWaitSeconds, &b.UnconfirmedCount, &b.ManualInterventionCount); err != nil {
				rows.Close()
				return rep, err
			}
			cur := getEnv(id)
			cur.PendingExecutions = b.PendingExecutions
			cur.RunningExecutions = b.RunningExecutions
			cur.AvgPendingWaitSeconds = b.AvgPendingWaitSeconds
			cur.MaxPendingWaitSeconds = b.MaxPendingWaitSeconds
			cur.UnconfirmedCount = b.UnconfirmedCount
			cur.ManualInterventionCount = b.ManualInterventionCount
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return rep, err
		}
		rows.Close()

		// Also include target-level unconfirmed / manual_intervention if any step target is stuck while run isn't yet terminal,
		// keeping top-level totals and per-environment breakdown consistent in the same snapshot.
		if hasExecTargets {
			tRows, err := tx.QueryContext(ctx, `SELECT
 r.environment_id,
 COUNT(*) FILTER (WHERE t.status='unconfirmed'),
 COUNT(*) FILTER (WHERE t.status='manual_intervention')
FROM exec_targets t
JOIN exec_runs r ON r.id=t.run_id
WHERE ($1='' OR r.environment_id=$1)`+activeEnvFilter("r.environment_id")+`
  AND r.status NOT IN ('unconfirmed','manual_intervention')
  AND t.status IN ('unconfirmed','manual_intervention')
GROUP BY r.environment_id
ORDER BY r.environment_id ASC`, envID)
			if err != nil {
				return rep, err
			}
			for tRows.Next() {
				var id string
				var targetUnconf, targetManual int64
				if err := tRows.Scan(&id, &targetUnconf, &targetManual); err != nil {
					tRows.Close()
					return rep, err
				}
				rep.UnconfirmedCount += targetUnconf
				rep.ManualInterventionCount += targetManual
				cur := getEnv(id)
				cur.UnconfirmedCount += targetUnconf
				cur.ManualInterventionCount += targetManual
			}
			if err := tRows.Err(); err != nil {
				tRows.Close()
				return rep, err
			}
			tRows.Close()
		}
	}

	if hasPrechecks {
		project := "''"
		if hasProjects && hasPlanItems && envID != "" {
			project = "coalesce(" + precheckProjectSQL + ",'')"
		}
		rows, err := tx.QueryContext(ctx, `WITH precheck_runs AS (
 SELECT id, environment_id, product, version_id, gate_satisfied, failed_count, created_at,
        CASE WHEN jsonb_typeof(services)='array' THEN services ELSE '[]'::jsonb END AS services
 FROM delivery_precheck_runs
 WHERE ($1='' OR environment_id=$1)`+activeEnvFilter("delivery_precheck_runs.environment_id")+`
), latest AS (
 SELECT r.id, r.environment_id, r.product, r.version_id, r.gate_satisfied, r.failed_count, r.created_at, r.services
 FROM precheck_runs r
 WHERE NOT EXISTS (
  SELECT 1 FROM precheck_runs n
  WHERE n.environment_id=r.environment_id
    AND n.version_id=r.version_id
    AND (r.version_id<>'' OR n.product=r.product)
    AND (n.created_at,n.id)>(r.created_at,r.id)
    AND (
     jsonb_array_length(n.services)=0
     OR (jsonb_array_length(r.services)>0 AND n.services @> r.services)
    )
 )
)
SELECT id, environment_id, product, version_id, failed_count, created_at, `+project+`
FROM latest
WHERE gate_satisfied=false
ORDER BY created_at DESC, id DESC LIMIT 100`, envID)
		if err != nil {
			return rep, err
		}
		for rows.Next() {
			var fp FailedPrecheckSummary
			if err := rows.Scan(&fp.ID, &fp.EnvID, &fp.Product, &fp.VersionID, &fp.FailedCount, &fp.CreatedAt, &fp.ProjectID); err != nil {
				rows.Close()
				return rep, err
			}
			rep.FailedPrechecks = append(rep.FailedPrechecks, fp)
			rep.FailedPrecheckCount++
			getEnv(fp.EnvID).FailedPrecheckCount++
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return rep, err
		}
		rows.Close()
	}

	if hasLiveInv {
		rows, err := tx.QueryContext(ctx, `SELECT
 environment_id,
 coalesce(product,''),
 service_name,
 version,
 target_kind,
 COUNT(*) AS instance_count,
 COALESCE(SUM(CASE WHEN target_kind='container' THEN GREATEST(running_replicas,0) ELSE 1 END), 0) AS total_replicas
FROM delivery_live_inventory
WHERE ($1='' OR environment_id=$1)`+activeEnvFilter("delivery_live_inventory.environment_id")+`
GROUP BY environment_id, coalesce(product,''), service_name, version, target_kind
ORDER BY environment_id ASC, coalesce(product,'') ASC, service_name ASC, version ASC, target_kind ASC`, envID)
		if err != nil {
			return rep, err
		}
		for rows.Next() {
			var it VersionDistributionItem
			if err := rows.Scan(&it.EnvID, &it.Product, &it.ServiceName, &it.Version, &it.TargetKind, &it.InstanceCount, &it.TotalReplicas); err != nil {
				rows.Close()
				return rep, err
			}
			rep.VersionDistribution = append(rep.VersionDistribution, it)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return rep, err
		}
		rows.Close()
	}

	if hasIncidents {
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM observe_incidents WHERE ($1='' OR environment_id=$1)`+activeEnvFilter("observe_incidents.environment_id")+` AND state IN ('open','acknowledged')`, envID).Scan(&rep.OpenIncidentsCount); err != nil {
			return rep, err
		}
	}

	for _, b := range byEnv {
		rep.EnvironmentQueueBreakdown = append(rep.EnvironmentQueueBreakdown, *b)
	}
	sort.Slice(rep.EnvironmentQueueBreakdown, func(i, j int) bool {
		return rep.EnvironmentQueueBreakdown[i].EnvID < rep.EnvironmentQueueBreakdown[j].EnvID
	})
	return rep, nil
}

func (s *Service) handleEnvBusinessMetrics(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	rep, err := s.QueryBusinessMetrics(r.Context(), r.PathValue("environment"))
	if err != nil {
		httpx.InternalError(w, err)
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
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, rep)
}
