package gateway

import (
	"context"
	"crypto/rand"
	"database/sql"
	"fmt"

	"hiops/internal/environment"
)

type Parameter struct {
	Type     string `json:"type" label:"来源" desc:"从查询参数、请求头、请求体取值，或附加静态值" required:"true" enum:"query,header,body,static"`
	Source   string `json:"source,omitempty" label:"来源参数名" desc:"从请求中读取的键名，静态附加时不填"`
	Value    string `json:"value,omitempty" label:"静态取值" desc:"只用于静态附加，保留空串和空白"`
	TargetIn string `json:"targetIn" label:"目标位置" desc:"写入上游请求的位置" required:"true" enum:"query,header,body"`
	Target   string `json:"target" label:"目标参数名" desc:"写入上游请求的键名" required:"true"`
}

type database interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}
type Store struct{ db database }

// WithTx lets callers commit unified gateway mutations inside an existing transaction.
func WithTx(tx *sql.Tx) *Store { return &Store{db: tx} }

// Admission and the call record share the transaction. A rejection rolls back
// every counter. Report the last reset when more than one window is exhausted.
func reserveGatewayQuota(ctx context.Context, tx *sql.Tx, r UnifiedRuleView, caller string) (int, error) {
	var retry int
	err := tx.QueryRowContext(ctx, `
WITH site AS (
 SELECT COALESCE((SELECT NULLIF(value #>> '{}','') FROM system_settings WHERE key=$6), $7) AS zone
), periods AS (
 SELECT date_trunc('minute',statement_timestamp()) AS minute,
        date_trunc('hour',statement_timestamp(),zone) AS hour,
        date_trunc('day',statement_timestamp(),zone) AS day, zone
 FROM site
), used AS (
 INSERT INTO gateway_rate_counters AS c(rule_id,caller_key,minute_hits,hour_hits,day_hits,updated_at)
 VALUES ($1,$2,1,($4::integer>0)::int,($5::integer>0)::int,statement_timestamp())
 ON CONFLICT (rule_id,caller_key) DO UPDATE SET
  minute_hits = CASE WHEN c.updated_at >= (SELECT minute FROM periods) THEN c.minute_hits+1 ELSE 1 END,
  hour_hits = CASE WHEN $4>0 AND c.updated_at >= (SELECT hour FROM periods) THEN c.hour_hits+1 ELSE excluded.hour_hits END,
  day_hits = CASE WHEN $5>0 AND c.updated_at >= (SELECT day FROM periods) THEN c.day_hits+1 ELSE excluded.day_hits END,
  updated_at = greatest(c.updated_at,excluded.updated_at)
 RETURNING minute_hits,hour_hits,day_hits
)
SELECT coalesce(ceil(extract(epoch FROM (CASE
 WHEN day_hits>$5 THEN (day AT TIME ZONE zone + interval '1 day') AT TIME ZONE zone
 WHEN hour_hits>$4 THEN hour + interval '1 hour'
 WHEN minute_hits>$3 THEN minute + interval '1 minute'
END - statement_timestamp()))),0)::integer FROM used CROSS JOIN periods`,
		r.ID, caller, r.PerMinute, r.PerHour, r.PerDay, environment.SettingSiteTimezone, environment.DefaultSiteTimezone).Scan(&retry)
	return retry, err
}

func uuid() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = b[6]&15 | 64
	b[8] = b[8]&63 | 128
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}
