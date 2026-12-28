package gateway

import (
	"context"
	"crypto/rand"
	"database/sql"
	"fmt"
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

// ReserveRateLimitTx enforces per-minute, per-hour, and per-day quotas in the unified
// gateway_rate_counters table. It reports whether a quota is exceeded.
func (s *Store) ReserveRateLimitTx(ctx context.Context, ruleID, callerKey string, perMinute, perHour, perDay int) (rejected bool, err error) {
	if perMinute <= 0 && perHour <= 0 && perDay <= 0 {
		perMinute, perHour, perDay = 1000, 6000, 10000
	}
	for _, period := range []struct {
		unit    string
		seconds int64
		max     int64
	}{
		{"MINUTES", 60, int64(perMinute)},
		{"HOURS", 3600, int64(perHour)},
		{"DAYS", 86400, int64(perDay)},
	} {
		if period.max <= 0 {
			continue
		}
		var count int64
		err := s.db.QueryRowContext(ctx, `
INSERT INTO gateway_rate_counters (rule_id, caller_key, unit, period, hits, updated_at)
VALUES ($1, $2, $3, floor(extract(epoch from clock_timestamp()) / $4)::bigint, 1, now())
ON CONFLICT (rule_id, caller_key, unit) DO UPDATE SET
 hits = CASE WHEN gateway_rate_counters.period = excluded.period THEN gateway_rate_counters.hits + 1 ELSE 1 END,
 period = excluded.period,
 updated_at = now()
RETURNING hits`, ruleID, callerKey, period.unit, period.seconds).Scan(&count)
		if err != nil {
			return false, err
		}
		if count > period.max {
			return true, nil
		}
	}
	return false, nil
}

func uuid() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = b[6]&15 | 64
	b[8] = b[8]&63 | 128
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}
