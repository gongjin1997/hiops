package gateway

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"unicode"
)

// Schema retains the initial migration DDL (v15) for schema checksum compatibility;
// Migration v119 (UnifiedGatewayEnvSchema) consolidates all gateway tables into
// gateway_upstreams, gateway_rules, gateway_calls, and gateway_rate_counters.
const Schema = `
CREATE TABLE legacy_limit_config (
  id text PRIMARY KEY, create_date text COLLATE "C", last_update_date text COLLATE "C", payload jsonb NOT NULL
);
CREATE INDEX legacy_limit_config_order ON legacy_limit_config(last_update_date DESC NULLS LAST,id);
CREATE TABLE legacy_request_data (
  id text PRIMARY KEY, api_id text, create_date text COLLATE "C", payload jsonb NOT NULL
);
CREATE INDEX legacy_request_data_lookup ON legacy_request_data(api_id,create_date,id);
CREATE TABLE legacy_request_monitor (
  id text PRIMARY KEY, api_id text, create_date text COLLATE "C", status text, response_info text
);
CREATE INDEX legacy_request_monitor_lookup ON legacy_request_monitor(api_id,create_date,id);
CREATE TABLE legacy_runtime_router (
  id text PRIMARY KEY, is_default boolean, url_type text, domain_name text
);
`

type LimitConfig struct {
	ID             string                `json:"id"`
	AppKey         *string               `json:"appKey,omitempty"`
	AppID          *string               `json:"appid,omitempty"`
	AuthAppIDs     *[]map[string]*string `json:"authAppids,omitempty"`
	URL            *string               `json:"url,omitempty"`
	Method         *string               `json:"method,omitempty"`
	URIVariables   *map[string]any       `json:"uriVariables,omitempty"`
	Description    *string               `json:"desc,omitempty"`
	IsLimit        *bool                 `json:"isLimit,omitempty"`
	Limit          *map[string]*int32    `json:"limit,omitempty"`
	Parameters     *[]Parameter          `json:"parameters,omitempty"`
	RouterID       *string               `json:"routerId,omitempty"`
	RouterURL      *string               `json:"routerUrl,omitempty"`
	CreateDate     *string               `json:"createDate,omitempty"`
	CreateBy       *string               `json:"createBy,omitempty"`
	LastUpdateBy   *string               `json:"lastUpdateBy,omitempty"`
	LastUpdateDate *string               `json:"lastUpdateDate,omitempty"`
	NeedAuthorize  *bool                 `json:"needAuthorize,omitempty"`
}

type Parameter struct {
	Type        *string `json:"type,omitempty" label:"映射类型" desc:"参数映射类型，支持 query、header、static、mapping、config（省略时按旧版静态配置处理）" enum:"query,header,static,mapping,config"`
	Name        *string `json:"name,omitempty" label:"参数名" desc:"旧版 mapping 的源键名，或 static/config 静态参数的目标名称"`
	Value       *string `json:"value,omitempty" label:"参数取值" desc:"旧版 mapping 的目标键名，或 static/config 的静态取值"`
	Source      *string `json:"source,omitempty" label:"来源参数" desc:"控制台 query/header 映射的请求参数或请求头名；旧版 mapping 的来源位置（header、parameter、body）"`
	Target      *string `json:"target,omitempty" label:"目标参数" desc:"控制台 query/header 映射的后端参数或请求头名；旧版 mapping/static/config 的目标位置（header、parameter、body）"`
	Description *string `json:"desc,omitempty" label:"参数说明" desc:"参数映射用途说明"`
}

type RequestData struct {
	DataID       string              `json:"dataId"`
	Status       *string             `json:"status,omitempty"`
	APIID        *string             `json:"apiId,omitempty"`
	Headers      *map[string]*string `json:"headers,omitempty"`
	NewHeaders   *[]any              `json:"newHeaders,omitempty"`
	NewParas     *[]any              `json:"newParas,omitempty"`
	BodyContent  *string             `json:"bodyContent,omitempty"`
	IsRouter     *bool               `json:"isRouter,omitempty"`
	Info         *string             `json:"info,omitempty"`
	CreateDate   *string             `json:"createDate,omitempty"`
	Method       *string             `json:"method,omitempty"`
	ResponseTime *int64              `json:"responseTime,omitempty"`
	URL          *string             `json:"url,omitempty"`
	BodyType     *string             `json:"bodyType,omitempty"`
}

type RequestMonitor struct {
	DataID       string
	APIID        *string
	Status       *string
	ResponseInfo *string
	CreateDate   *string
}

type Router struct {
	ID         string
	Name       *string
	IsDefault  *bool
	URLType    *string
	DomainName *string
}

type database interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}
type Store struct{ db database }

// WithTx lets callers commit unified gateway mutations inside an existing transaction.
func WithTx(tx *sql.Tx) *Store { return &Store{db: tx} }

func parseSvcURL(raw string) (alias, fixedPath string) {
	if !strings.HasPrefix(raw, "svc://") {
		return "", ""
	}
	rest := strings.TrimPrefix(raw, "svc://")
	a, p, found := strings.Cut(rest, "/")
	if !gatewaySlug.MatchString(a) {
		return "", ""
	}
	if found {
		return a, "/" + p
	}
	return a, "/"
}

// SaveRequestData persists a request preview record into the unified gateway_calls table.
func (s *Store) SaveRequestData(ctx context.Context, row RequestData) (string, error) {
	if !hasText(row.DataID) {
		row.DataID = uuid()
	}
	payload, err := json.Marshal(row)
	if err != nil {
		return "", err
	}
	isRouter := row.IsRouter != nil && *row.IsRouter
	_, err = s.db.ExecContext(ctx, `
INSERT INTO gateway_calls (
 id, rule_id, method, request_path, elapsed_ms, outcome, response_info,
 is_router, has_preview, preview_date, preview_payload
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, true, $9, $10::jsonb)
ON CONFLICT (id) DO UPDATE SET
 rule_id = CASE WHEN EXCLUDED.rule_id <> '' THEN EXCLUDED.rule_id ELSE gateway_calls.rule_id END,
 method = CASE WHEN EXCLUDED.method <> '' THEN EXCLUDED.method ELSE gateway_calls.method END,
 request_path = CASE WHEN EXCLUDED.request_path <> '' THEN EXCLUDED.request_path ELSE gateway_calls.request_path END,
 elapsed_ms = COALESCE(EXCLUDED.elapsed_ms, gateway_calls.elapsed_ms),
 outcome = CASE WHEN EXCLUDED.outcome <> '' THEN EXCLUDED.outcome ELSE gateway_calls.outcome END,
 response_info = COALESCE(EXCLUDED.response_info, gateway_calls.response_info),
 is_router = gateway_calls.is_router OR EXCLUDED.is_router,
 has_preview = true,
 preview_date = EXCLUDED.preview_date,
 preview_payload = EXCLUDED.preview_payload`,
		row.DataID, val(row.APIID), val(row.Method), val(row.URL), row.ResponseTime, val(row.Status), row.Info,
		isRouter, row.CreateDate, payload)
	return row.DataID, err
}

// ReserveRateLimitTx enforces per-minute, per-hour, and per-day quotas in the unified
// gateway_rate_counters table. Returns a non-nil rateRejection when a quota is exceeded.
func (s *Store) ReserveRateLimitTx(ctx context.Context, ruleID, callerKey string, perMinute, perHour, perDay int) (*rateRejection, error) {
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
			return nil, err
		}
		if count > period.max {
			return &rateRejection{unit: period.unit, max: period.max, last: count - 1}, nil
		}
	}
	return nil, nil
}

func hasText(s string) bool {
	return strings.ContainsFunc(s, func(c rune) bool {
		return c == '\u00a0' || c == '\u2007' || c == '\u202f' || !(unicode.Is(unicode.Z, c) || c >= '\t' && c <= '\r' || c >= 0x1c && c <= 0x1f)
	})
}

func uuid() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = b[6]&15 | 64
	b[8] = b[8]&63 | 128
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}
