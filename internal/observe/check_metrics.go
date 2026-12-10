package observe

import (
	"context"
	"database/sql"
	"net/http"
	"strconv"
	"strings"
	"time"

	"hiops/internal/httpx"
)

// CheckMetricsSchema defines minute-level service check metrics rolled up from
// periodic, manual, delivery, and stack check runs (方案 5.1, P4-16).
const CheckMetricsSchema = `
CREATE TABLE IF NOT EXISTS observe_check_minute_stats (
 project_id text NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
 minute timestamptz NOT NULL,
 check_id text NOT NULL,
 check_name text NOT NULL DEFAULT '',
 runs bigint NOT NULL DEFAULT 0,
 passed bigint NOT NULL DEFAULT 0,
 failed bigint NOT NULL DEFAULT 0,
 timed_out bigint NOT NULL DEFAULT 0,
 total_duration_ms bigint NOT NULL DEFAULT 0,
 max_duration_ms bigint NOT NULL DEFAULT 0,
 PRIMARY KEY (project_id, minute, check_id)
);
CREATE INDEX IF NOT EXISTS observe_check_minute_stats_retention
 ON observe_check_minute_stats (minute);
`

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

// CheckMetricsReport is returned by GET /api/v1/environments/{project}/check-metrics.
type CheckMetricsReport struct {
	Hours    int                  `json:"hours"`
	Checks   []CheckMetricSummary `json:"checks"`
	Timeline []CheckMetricPoint   `json:"timeline"`
}

func recordCheckRunMetricsTx(ctx context.Context, tx *sql.Tx, run CheckRun) error {
	if run.ProjectID == "" {
		return nil
	}
	finishedAt := time.Now().UTC()
	if run.FinishedAt != nil && !run.FinishedAt.IsZero() {
		finishedAt = run.FinishedAt.UTC()
	}
	minute := finishedAt.Truncate(time.Minute)

	type agg struct {
		name      string
		passed    int64
		failed    int64
		timedOut  int64
		totalDur  int64
		maxDur    int64
		hasResult bool
	}
	byCheck := make(map[string]*agg)
	for _, r := range run.Results {
		cid := strings.TrimSpace(r.CheckID)
		if cid == "" {
			cid = strings.TrimSpace(run.CheckID)
		}
		if cid == "" {
			continue
		}
		a, ok := byCheck[cid]
		if !ok {
			a = &agg{name: r.CheckName}
			byCheck[cid] = a
		}
		if a.name == "" {
			a.name = r.CheckName
		}
		a.hasResult = true
		switch r.Verdict {
		case VerdictPassed:
			a.passed++
		case VerdictTimeout:
			a.timedOut++
		case VerdictFailed:
			a.failed++
		}
		dur := r.DurationMS
		if dur < 0 {
			dur = 0
		}
		a.totalDur += dur
		if dur > a.maxDur {
			a.maxDur = dur
		}
	}
	if len(byCheck) == 0 && strings.TrimSpace(run.CheckID) != "" {
		a := &agg{}
		switch run.Status {
		case VerdictPassed:
			a.passed = 1
		case VerdictTimeout:
			a.timedOut = 1
		case VerdictFailed:
			a.failed = 1
		}
		byCheck[strings.TrimSpace(run.CheckID)] = a
	}

	for cid, a := range byCheck {
		runsCount := int64(1)
		var passedInc, failedInc, timeoutInc int64
		if a.hasResult {
			// Record run-level outcome when this is a single-check run, or item-level rollup.
			if a.failed == 0 && a.timedOut == 0 && a.passed > 0 {
				passedInc = 1
			} else if a.failed == 0 && a.timedOut > 0 {
				timeoutInc = 1
			} else if a.failed > 0 {
				failedInc = 1
			}
		} else {
			passedInc, failedInc, timeoutInc = a.passed, a.failed, a.timedOut
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO observe_check_minute_stats
 (project_id, minute, check_id, check_name, runs, passed, failed, timed_out, total_duration_ms, max_duration_ms)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
ON CONFLICT (project_id, minute, check_id) DO UPDATE SET
 check_name = CASE WHEN EXCLUDED.check_name <> '' THEN EXCLUDED.check_name ELSE observe_check_minute_stats.check_name END,
 runs = observe_check_minute_stats.runs + EXCLUDED.runs,
 passed = observe_check_minute_stats.passed + EXCLUDED.passed,
 failed = observe_check_minute_stats.failed + EXCLUDED.failed,
 timed_out = observe_check_minute_stats.timed_out + EXCLUDED.timed_out,
 total_duration_ms = observe_check_minute_stats.total_duration_ms + EXCLUDED.total_duration_ms,
 max_duration_ms = GREATEST(observe_check_minute_stats.max_duration_ms, EXCLUDED.max_duration_ms)`,
			run.ProjectID, minute, cid, a.name, runsCount, passedInc, failedInc, timeoutInc, a.totalDur, a.maxDur); err != nil {
			return err
		}
	}
	return nil
}

// QueryCheckMetrics reads aggregated service check metrics over the last hours (1..168).
func (s *Service) QueryCheckMetrics(ctx context.Context, project, checkID string, hours int) (CheckMetricsReport, error) {
	if hours < 1 || hours > 168 {
		hours = 24
	}
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return CheckMetricsReport{}, err
	}
	defer tx.Rollback()

	checkID = strings.TrimSpace(checkID)
	rows, err := tx.QueryContext(ctx, `SELECT
 check_id,
 COALESCE(MAX(NULLIF(check_name, '')), check_id) AS check_name,
 SUM(runs) AS runs,
 SUM(passed) AS passed,
 SUM(failed) AS failed,
 SUM(timed_out) AS timed_out,
 round((SUM(passed)::numeric * 100.0) / GREATEST(SUM(runs), 1), 2)::double precision AS pass_rate,
 round(SUM(total_duration_ms)::numeric / GREATEST(SUM(runs), 1), 2)::double precision AS average_ms,
 MAX(max_duration_ms) AS max_duration_ms
FROM observe_check_minute_stats
WHERE project_id=$1
  AND minute >= date_trunc('minute', now()) - ($2::integer * interval '1 hour')
  AND ($3='' OR check_id=$3)
GROUP BY check_id
ORDER BY SUM(runs) DESC, check_id ASC`, project, hours, checkID)
	if err != nil {
		return CheckMetricsReport{}, err
	}
	checks := []CheckMetricSummary{}
	for rows.Next() {
		var item CheckMetricSummary
		if err := rows.Scan(&item.CheckID, &item.CheckName, &item.Runs, &item.Passed, &item.Failed, &item.TimedOut,
			&item.PassRate, &item.AverageMs, &item.MaxDurationMs); err != nil {
			rows.Close()
			return CheckMetricsReport{}, err
		}
		checks = append(checks, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return CheckMetricsReport{}, err
	}
	rows.Close()

	tRows, err := tx.QueryContext(ctx, `SELECT
 date_trunc('hour', minute) AS hour,
 SUM(runs) AS runs,
 SUM(passed) AS passed,
 SUM(failed) AS failed,
 SUM(timed_out) AS timed_out
FROM observe_check_minute_stats
WHERE project_id=$1
  AND minute >= date_trunc('minute', now()) - ($2::integer * interval '1 hour')
  AND ($3='' OR check_id=$3)
GROUP BY 1
ORDER BY 1 ASC`, project, hours, checkID)
	if err != nil {
		return CheckMetricsReport{}, err
	}
	timeline := []CheckMetricPoint{}
	for tRows.Next() {
		var pt CheckMetricPoint
		if err := tRows.Scan(&pt.Hour, &pt.Runs, &pt.Passed, &pt.Failed, &pt.TimedOut); err != nil {
			tRows.Close()
			return CheckMetricsReport{}, err
		}
		timeline = append(timeline, pt)
	}
	if err := tRows.Err(); err != nil {
		tRows.Close()
		return CheckMetricsReport{}, err
	}
	tRows.Close()

	if err := tx.Commit(); err != nil {
		return CheckMetricsReport{}, err
	}
	return CheckMetricsReport{Hours: hours, Checks: checks, Timeline: timeline}, nil
}

func (s *Service) handleReadCheckMetrics(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	hours := 24
	if raw := strings.TrimSpace(r.URL.Query().Get("hours")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 168 {
			httpx.Fail(w, http.StatusBadRequest, "统计周期须为 1 至 168 小时")
			return
		}
		hours = n
	}
	report, err := s.QueryCheckMetrics(r.Context(), r.PathValue("project"), r.URL.Query().Get("checkId"), hours)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, report)
}
