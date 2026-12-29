package observe

import (
	"context"
	"database/sql"
	"hiops/internal/iam/perm"
	"hiops/internal/store"
	"net/http"
	"strings"
	"time"

	"hiops/internal/httpx"
)

// CheckMetricSummary summarizes one check's execution metrics over the query window.
type CheckMetricSummary struct {
	CheckID       string  `json:"checkId"`
	CheckName     string  `json:"checkName"`
	Runs          int64   `json:"runs"`
	Passed        int64   `json:"passed"`
	Failed        int64   `json:"failed"`
	TimedOut      int64   `json:"timedOut"`
	PassRate      float64 `json:"passRate"`
	AverageMs     float64 `json:"averageMs"`
	MaxDurationMs int64   `json:"maxDurationMs"`
}

// CheckMetricPoint is one hourly bucket in the check metrics timeline.
type CheckMetricPoint struct {
	Hour     time.Time `json:"hour"`
	Runs     int64     `json:"runs"`
	Passed   int64     `json:"passed"`
	Failed   int64     `json:"failed"`
	TimedOut int64     `json:"timedOut"`
}

// CheckMetricsReport is returned by GET /api/v1/environments/{environment}/check-metrics.
type CheckMetricsReport struct {
	Hours    int                  `json:"hours"`
	Checks   []CheckMetricSummary `json:"checks" required:"true"`
	Timeline []CheckMetricPoint   `json:"timeline" required:"true"`
}

// 每次运行只计一次最终判定。保留各次尝试的总耗时和最长耗时。
func recordCheckRunMetricsTx(ctx context.Context, tx *sql.Tx, run CheckRun, name string) error {
	var total, longest int64
	for _, r := range run.Results {
		total += max(r.DurationMS, 0)
		longest = max(longest, r.DurationMS)
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO observe_check_minute_stats
 (environment_id, minute, check_id, check_name, runs, passed, failed, timed_out, total_duration_ms, max_duration_ms)
VALUES ($1, $2, $3, $4, 1, ($5='passed')::int, ($5='failed')::int, ($5='timeout')::int, $6, $7)
ON CONFLICT (environment_id, minute, check_id) DO UPDATE SET
 check_name = CASE WHEN EXCLUDED.check_name <> '' THEN EXCLUDED.check_name ELSE observe_check_minute_stats.check_name END,
 runs = observe_check_minute_stats.runs + EXCLUDED.runs,
 passed = observe_check_minute_stats.passed + EXCLUDED.passed,
 failed = observe_check_minute_stats.failed + EXCLUDED.failed,
 timed_out = observe_check_minute_stats.timed_out + EXCLUDED.timed_out,
 total_duration_ms = observe_check_minute_stats.total_duration_ms + EXCLUDED.total_duration_ms,
 max_duration_ms = GREATEST(observe_check_minute_stats.max_duration_ms, EXCLUDED.max_duration_ms)`,
		run.EnvID, run.FinishedAt.UTC().Truncate(time.Minute), run.CheckID, name, run.Status, total, longest)
	return err
}

// QueryCheckMetrics 和遥测、节点在线率使用同一个分钟窗口及同一数据库快照。
func (s *Service) QueryCheckMetrics(ctx context.Context, project, checkID string, hours int) (CheckMetricsReport, error) {
	const counts = ` SUM(runs),SUM(passed),SUM(failed),SUM(timed_out) `
	const source = ` FROM observe_check_minute_stats ` + metricWindow + ` AND ($3='' OR check_id=$3) `
	report := CheckMetricsReport{Hours: hours}
	err := store.ReadSnapshot(ctx, s.DB, func(tx *sql.Tx) error {
		args := []any{project, hours, checkID}
		var err error
		report.Checks, err = store.Rows(ctx, tx, func(row *sql.Rows, m *CheckMetricSummary) error {
			return row.Scan(&m.CheckID, &m.CheckName, &m.Runs, &m.Passed, &m.Failed, &m.TimedOut, &m.PassRate, &m.AverageMs, &m.MaxDurationMs)
		}, `SELECT check_id,COALESCE(MAX(NULLIF(check_name,'')),check_id),`+counts+`,
  round(SUM(passed)::numeric*100/GREATEST(SUM(runs),1),2)::double precision,
  round(SUM(total_duration_ms)::numeric/GREATEST(SUM(runs),1),2)::double precision,
  MAX(max_duration_ms) `+source+` GROUP BY check_id ORDER BY SUM(runs) DESC,check_id`, args...)
		if err != nil {
			return err
		}
		report.Timeline, err = store.Rows(ctx, tx, func(row *sql.Rows, p *CheckMetricPoint) error {
			return row.Scan(&p.Hour, &p.Runs, &p.Passed, &p.Failed, &p.TimedOut)
		}, `SELECT date_trunc('hour',minute,'UTC'),`+counts+source+`GROUP BY 1 ORDER BY 1`, args...)
		return err
	})
	return report, err
}

func (s *Service) handleReadCheckMetrics(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, perm.LevelRead); !ok {
		return
	}
	q, ok := httpx.ReadSingleQuery(w, r, "hours", "checkId")
	if !ok {
		return
	}
	hours, ok := readMetricHours(w, q)
	if !ok {
		return
	}
	report, err := s.QueryCheckMetrics(r.Context(), r.PathValue("environment"), strings.TrimSpace(q.Get("checkId")), hours)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, report)
}
