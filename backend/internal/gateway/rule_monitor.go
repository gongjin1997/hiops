package gateway

import (
	"context"
	"database/sql"
	"errors"
	"hiops/internal/iam/perm"
	"net/http"
	"net/url"
	"strings"
	"time"

	"hiops/internal/environment"
	"hiops/internal/httpx"
)

// An unfinished call contributes to CallCount without a fabricated result.
// ElapsedCount is the denominator of AvgElapsedMs, including recorded zeroes.
type CallMetrics struct {
	CallCount    int      `json:"callCount" label:"调用数"`
	SuccessCount int      `json:"successCount" label:"成功数"`
	FailureCount int      `json:"failureCount" label:"失败数"`
	ElapsedCount int      `json:"elapsedCount" label:"耗时样本数"`
	AvgElapsedMs *float64 `json:"avgElapsedMs,omitempty" label:"平均耗时（毫秒）"`
}

type DailyCallMetrics struct {
	Day string `json:"day" label:"现场日期"`
	CallMetrics
}

type RuleMonitor struct {
	RuleID   string `json:"ruleId" label:"接口编号"`
	Timezone string `json:"timezone" label:"现场时区"`
	CallMetrics
	Trend []DailyCallMetrics `json:"trend" label:"每日趋势"`
}

func (s *NativeService) monitorLocation(ctx context.Context) (*time.Location, error) {
	site, err := environment.LoadSiteSettings(ctx, s.DB)
	if err != nil {
		return nil, err
	}
	zone := strings.TrimSpace(site.Timezone)
	if zone != "" && zone != "Local" && len(zone) <= 128 {
		if loc, err := time.LoadLocation(zone); err == nil {
			return loc, nil
		}
	}
	return time.LoadLocation(environment.DefaultSiteTimezone)
}

func monitorTime(q url.Values, key string) (*time.Time, bool) {
	if !q.Has(key) {
		return nil, true
	}
	v, err := time.Parse(time.RFC3339, strings.TrimSpace(q.Get(key)))
	if len(q[key]) != 1 || err != nil || v.Year() < 1 {
		return nil, false
	}
	return &v, true
}

func (s *NativeService) getRuleMonitor(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, perm.LevelRead); !ok {
		return
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	from, validFrom := monitorTime(q, "from")
	to, validTo := monitorTime(q, "to")
	if err != nil || !validFrom || !validTo || (from != nil && to != nil && from.After(*to)) {
		httpx.Fail(w, http.StatusBadRequest, "请使用带时区的起止时间，结束时间不能早于开始时间")
		return
	}
	ctx, id := r.Context(), r.PathValue("id")
	if !validGatewayPathID(id) {
		httpx.Fail(w, 404, "接口规则不存在")
		return
	}
	loc, err := s.monitorLocation(ctx)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	var result RuleMonitor
	err = s.runEnvTx(ctx, tx, r.PathValue("environment"), false, func(_ string) error {
		var present bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM gateway_rules WHERE rule_kind='api' AND id=$1)`, id).Scan(&present); err != nil {
			return err
		}
		if !present {
			return sql.ErrNoRows
		}
		var queryErr error
		result, queryErr = loadRuleMonitor(ctx, tx, id, loc.String(), from, to, nil)
		return queryErr
	})
	if errors.Is(err, ErrEnvNotInitialized) || errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, 404, "接口规则不存在")
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	httpx.WriteJSON(w, http.StatusOK, result)
}

// Use the same created_at interval and rule as GET /calls. Delivery of a
// response by the proxy may mark an HTTP error as outcome=success. Grouping
// sets compute the overall mean directly, without averaging daily means.
// For the fixed charts, discard old day buckets only after computing totals.
func loadRuleMonitor(ctx context.Context, tx *sql.Tx, id, zone string, from, to *time.Time, chartStart *time.Time) (RuleMonitor, error) {
	result := RuleMonitor{RuleID: id, Timezone: zone, Trend: []DailyCallMetrics{}}
	rows, err := tx.QueryContext(ctx, `
 WITH calls AS (
  SELECT (created_at AT TIME ZONE $2)::date AS day,elapsed_ms,
    CASE WHEN status>=400 OR outcome IN ('fail','error','denied','rate_limited') THEN 'failed'
         WHEN status BETWEEN 200 AND 399 OR outcome='success' THEN 'succeeded' END AS result
  FROM gateway_calls
  WHERE rule_id=$1 AND ($3::timestamptz IS NULL OR created_at >= $3)
                   AND ($4::timestamptz IS NULL OR created_at <= $4)
 )
 SELECT to_char(day,'YYYY-MM-DD'),count(*),
  count(*) FILTER (WHERE result='succeeded'), count(*) FILTER (WHERE result='failed'),
  count(*) FILTER (WHERE elapsed_ms>=0),avg(elapsed_ms) FILTER (WHERE elapsed_ms>=0)
 FROM calls
 GROUP BY GROUPING SETS ((day),())
 HAVING grouping(day)=1 OR $5::timestamptz IS NULL OR day>=($5 AT TIME ZONE $2)::date
 ORDER BY day`, id, zone, from, to, chartStart)
	if err != nil {
		return result, err
	}
	defer rows.Close()
	for rows.Next() {
		var day *string
		var m CallMetrics
		if err := rows.Scan(&day, &m.CallCount, &m.SuccessCount, &m.FailureCount, &m.ElapsedCount, &m.AvgElapsedMs); err != nil {
			return result, err
		}
		if day == nil {
			result.CallMetrics = m
		} else {
			result.Trend = append(result.Trend, DailyCallMetrics{Day: *day, CallMetrics: m})
		}
	}
	return result, rows.Err()
}

func ruleHistory(ctx context.Context, tx *sql.Tx, id string, today time.Time) (*MonitorStats, error) {
	start := time.Date(today.Year(), today.Month()-11, 1, 0, 0, 0, 0, today.Location())
	totals, err := loadRuleMonitor(ctx, tx, id, today.Location().String(), nil, nil, &start)
	if err != nil {
		return nil, err
	}
	stats := newMonitorStats(today)
	stats.HistoryCount = totals.CallCount
	stats.HistorySuccessCount = totals.SuccessCount
	for _, bucket := range totals.Trend {
		date := strings.ReplaceAll(bucket.Day, "-", "")
		if date == today.Format("20060102") {
			stats.TodayCount = bucket.CallCount
			stats.SuccessCount = bucket.SuccessCount
		}
		if _, ok := stats.SevenDayChart.counts[date]; ok {
			stats.SevenDayChart.add(date, bucket.CallCount)
		}
		month := date[:6] + "01"
		if _, ok := stats.OneYearChart.counts[month]; ok {
			stats.OneYearChart.add(month, bucket.CallCount)
		}
	}
	return stats, nil
}
