package scheduler

import (
	"context"
	"database/sql"
	"sort"
	"time"
)

// FailureSummary describes one recent failed, retried-with-error, or reconcile task.
type FailureSummary struct {
	TaskID      int64     `json:"taskId"`
	Env         string    `json:"env"`
	State       string    `json:"state"`
	Attempts    int       `json:"attempts"`
	ExternalRef string    `json:"externalRef,omitempty"`
	LastError   string    `json:"lastError"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

// KindStatus summarizes live queue depth, scheduling lag, running count, and
// recent failures for one background task kind.
type KindStatus struct {
	Name                string           `json:"name"`
	PollIntervalMs      int64            `json:"pollIntervalMs"`
	LeaseMs             int64            `json:"leaseMs"`
	PerEnv              int              `json:"perEnv"`
	QueuedCount         int64            `json:"queuedCount"`
	DueQueuedCount      int64            `json:"dueQueuedCount"`
	RunningCount        int64            `json:"runningCount"`
	ExpiredRunningCount int64            `json:"expiredRunningCount"`
	ReconcileCount      int64            `json:"reconcileCount"`
	MaxLagSeconds       float64          `json:"maxLagSeconds"`
	FailedCount24h      int64            `json:"failedCount24h"`
	RecentFailures      []FailureSummary `json:"recentFailures"`
}

// StatusReport is the response payload for scheduler observability queries.
type StatusReport struct {
	GeneratedAt time.Time    `json:"generatedAt"`
	Kinds       []KindStatus `json:"kinds"`
}

// QueryStatus returns per-kind queue depth, lag, in-flight leases, reconcile
// backlog, 24h failure counts, and up to 10 most recent failures per kind.
func QueryStatus(ctx context.Context, db *sql.DB, registered []Kind) (StatusReport, error) {
	byName := make(map[string]*KindStatus, len(registered))
	for _, k := range registered {
		norm, err := k.normalized()
		if err != nil {
			continue
		}
		byName[norm.Name] = &KindStatus{
			Name:           norm.Name,
			PollIntervalMs: millis(norm.PollInterval),
			LeaseMs:        millis(norm.Lease),
			PerEnv:         norm.PerEnv,
			RecentFailures: []FailureSummary{},
		}
	}

	rows, err := db.QueryContext(ctx, `SELECT
 kind,
 COUNT(*) FILTER (WHERE state='queued') AS queued_count,
 COUNT(*) FILTER (WHERE state='queued' AND run_after <= clock_timestamp()) AS due_queued_count,
 COUNT(*) FILTER (WHERE state='running' AND lease_until >= clock_timestamp()) AS running_count,
 COUNT(*) FILTER (WHERE state='running' AND lease_until < clock_timestamp()) AS expired_running_count,
 COUNT(*) FILTER (WHERE state='reconcile') AS reconcile_count,
 COALESCE(EXTRACT(EPOCH FROM clock_timestamp() - MIN(run_after) FILTER (WHERE state='queued' AND run_after <= clock_timestamp())), 0)::double precision AS max_lag_seconds,
 COUNT(*) FILTER (WHERE (state IN ('failed','reconcile') OR last_error <> '') AND updated_at >= clock_timestamp() - interval '24 hours') AS failed_count_24h
FROM scheduler_tasks
GROUP BY kind`)
	if err != nil {
		return StatusReport{}, err
	}
	for rows.Next() {
		var (
			name                                           string
			queued, dueQueued, running, expired, reconcile int64
			lagSec                                         float64
			failed24h                                      int64
		)
		if err := rows.Scan(&name, &queued, &dueQueued, &running, &expired, &reconcile, &lagSec, &failed24h); err != nil {
			rows.Close()
			return StatusReport{}, err
		}
		if lagSec < 0 {
			lagSec = 0
		}
		st, exists := byName[name]
		if !exists {
			st = &KindStatus{Name: name, RecentFailures: []FailureSummary{}}
			byName[name] = st
		}
		st.QueuedCount = queued
		st.DueQueuedCount = dueQueued
		st.RunningCount = running
		st.ExpiredRunningCount = expired
		st.ReconcileCount = reconcile
		st.MaxLagSeconds = lagSec
		st.FailedCount24h = failed24h
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return StatusReport{}, err
	}
	rows.Close()

	failRows, err := db.QueryContext(ctx, `SELECT kind, id, environment_id, state, attempts, COALESCE(external_ref, ''), last_error, updated_at
FROM (
  SELECT kind, id, environment_id, state, attempts, external_ref, last_error, updated_at,
         row_number() OVER (PARTITION BY kind ORDER BY updated_at DESC, id DESC) AS rn
  FROM scheduler_tasks
  WHERE state IN ('failed', 'reconcile') OR last_error <> ''
) ranked
WHERE rn <= 10
ORDER BY kind ASC, rn ASC`)
	if err != nil {
		return StatusReport{}, err
	}
	for failRows.Next() {
		var kind string
		var f FailureSummary
		if err := failRows.Scan(&kind, &f.TaskID, &f.Env, &f.State, &f.Attempts, &f.ExternalRef, &f.LastError, &f.UpdatedAt); err != nil {
			failRows.Close()
			return StatusReport{}, err
		}
		st, exists := byName[kind]
		if !exists {
			st = &KindStatus{Name: kind, RecentFailures: []FailureSummary{}}
			byName[kind] = st
		}
		st.RecentFailures = append(st.RecentFailures, f)
	}
	if err := failRows.Err(); err != nil {
		failRows.Close()
		return StatusReport{}, err
	}
	failRows.Close()

	out := make([]KindStatus, 0, len(byName))
	for _, st := range byName {
		out = append(out, *st)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return StatusReport{
		GeneratedAt: time.Now().UTC(),
		Kinds:       out,
	}, nil
}
