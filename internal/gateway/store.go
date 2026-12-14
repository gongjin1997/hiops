package gateway

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"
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

const searchLimit = 9999
const maxResultWindow = 10000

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

func NewStore(db *sql.DB) *Store { return &Store{db: db} }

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

func extractLimitFields(row LimitConfig) (isLimit bool, perMin, perHour, perDay int) {
	if row.IsLimit != nil {
		isLimit = *row.IsLimit
	}
	if row.Limit != nil {
		if v := (*row.Limit)["MINUTES"]; v != nil && *v > 0 {
			perMin = int(*v)
		}
		if v := (*row.Limit)["HOURS"]; v != nil && *v > 0 {
			perHour = int(*v)
		}
		if v := (*row.Limit)["DAYS"]; v != nil && *v > 0 {
			perDay = int(*v)
		}
	}
	return isLimit, perMin, perHour, perDay
}

// SaveLimitConfig persists a rule document into the unified gateway_rules table.
func (s *Store) SaveLimitConfig(ctx context.Context, row LimitConfig) error {
	if !hasText(row.ID) {
		return fmt.Errorf("limit config id is blank")
	}
	payload, err := json.Marshal(row)
	if err != nil {
		return err
	}
	return s.upsertLimitPayload(ctx, row.ID, row, payload)
}

func (s *Store) upsertLimitPayload(ctx context.Context, id string, row LimitConfig, payload []byte) error {
	targetURL := val(row.URL)
	upstreamAlias, fixedPath := parseSvcURL(targetURL)
	isLimit, perMin, perHour, perDay := extractLimitFields(row)
	needAuth := row.NeedAuthorize != nil && *row.NeedAuthorize

	uriVarsJSON := []byte("{}")
	if row.URIVariables != nil {
		if b, err := json.Marshal(*row.URIVariables); err == nil {
			uriVarsJSON = b
		}
	}
	paramsJSON := []byte("[]")
	if row.Parameters != nil {
		if b, err := json.Marshal(*row.Parameters); err == nil {
			paramsJSON = b
		}
	}
	authAppsJSON := []byte("[]")
	if row.AuthAppIDs != nil {
		if b, err := json.Marshal(*row.AuthAppIDs); err == nil {
			authAppsJSON = b
		}
	}
	updatedBy := val(row.LastUpdateBy)
	if updatedBy == "" {
		updatedBy = val(row.CreateBy)
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO gateway_rules (
 id, project_id, rule_kind, app_id, app_key, upstream_alias, router_id, router_url,
 method, target_url, fixed_path, uri_variables, parameters, description,
 is_limit, per_minute, per_hour, per_day, need_authorize, auth_app_ids,
 enabled, legacy_payload, created_by, updated_by, created_date_text, updated_date_text, updated_at
) VALUES (
 $1, $2, 'api', $2, $3, $4, $5, $6,
 $7, $8, $9, $10::jsonb, $11::jsonb, $12,
 $13, $14, $15, $16, $17, $18::jsonb,
 true, $19::jsonb, $20, $21, $22, $23, now()
)
ON CONFLICT (id) DO UPDATE SET
 app_id = EXCLUDED.app_id,
 app_key = EXCLUDED.app_key,
 upstream_alias = CASE WHEN EXCLUDED.upstream_alias <> '' THEN EXCLUDED.upstream_alias ELSE gateway_rules.upstream_alias END,
 router_id = EXCLUDED.router_id,
 router_url = EXCLUDED.router_url,
 method = EXCLUDED.method,
 target_url = EXCLUDED.target_url,
 fixed_path = CASE WHEN EXCLUDED.fixed_path <> '' THEN EXCLUDED.fixed_path ELSE gateway_rules.fixed_path END,
 uri_variables = EXCLUDED.uri_variables,
 parameters = EXCLUDED.parameters,
 description = EXCLUDED.description,
 is_limit = EXCLUDED.is_limit,
 per_minute = EXCLUDED.per_minute,
 per_hour = EXCLUDED.per_hour,
 per_day = EXCLUDED.per_day,
 need_authorize = EXCLUDED.need_authorize,
 auth_app_ids = EXCLUDED.auth_app_ids,
 legacy_payload = EXCLUDED.legacy_payload,
 created_by = CASE WHEN EXCLUDED.created_by <> '' THEN EXCLUDED.created_by ELSE gateway_rules.created_by END,
 updated_by = EXCLUDED.updated_by,
 created_date_text = EXCLUDED.created_date_text,
 updated_date_text = EXCLUDED.updated_date_text,
 updated_at = now()`,
		id, val(row.AppID), val(row.AppKey), upstreamAlias, val(row.RouterID), val(row.RouterURL),
		strings.ToUpper(val(row.Method)), targetURL, fixedPath, uriVarsJSON, paramsJSON, val(row.Description),
		isLimit, perMin, perHour, perDay, needAuth, authAppsJSON,
		payload, val(row.CreateBy), updatedBy, row.CreateDate, row.LastUpdateDate)
	return err
}

func (s *Store) SaveRouter(ctx context.Context, row Router) error {
	if !hasText(row.ID) {
		return fmt.Errorf("router id is blank")
	}
	isDefault := row.IsDefault != nil && *row.IsDefault
	_, err := s.db.ExecContext(ctx, `
INSERT INTO gateway_rules (id, rule_kind, name, is_default, url_type, domain_name, enabled, updated_at)
VALUES ($1, 'router', $2, $3, $4, $5, true, now())
ON CONFLICT (id) DO UPDATE SET
 rule_kind = 'router',
 name = CASE WHEN $2 <> '' THEN $2 ELSE gateway_rules.name END,
 is_default = EXCLUDED.is_default,
 url_type = EXCLUDED.url_type,
 domain_name = EXCLUDED.domain_name,
 updated_at = now()`,
		row.ID, val(row.Name), isDefault, val(row.URLType), val(row.DomainName))
	return err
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

// SaveRequestMonitor persists a monitoring sample into the unified gateway_calls table.
func (s *Store) SaveRequestMonitor(ctx context.Context, row RequestMonitor) (string, error) {
	if !hasText(row.DataID) {
		row.DataID = uuid()
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO gateway_calls (id, rule_id, outcome, response_info, has_monitor, monitor_day)
VALUES ($1, $2, $3, $4, true, $5)
ON CONFLICT (id) DO UPDATE SET
 rule_id = CASE WHEN EXCLUDED.rule_id <> '' THEN EXCLUDED.rule_id ELSE gateway_calls.rule_id END,
 outcome = CASE WHEN EXCLUDED.outcome <> '' THEN EXCLUDED.outcome ELSE gateway_calls.outcome END,
 response_info = COALESCE(EXCLUDED.response_info, gateway_calls.response_info),
 has_monitor = true,
 monitor_day = EXCLUDED.monitor_day`,
		row.DataID, val(row.APIID), val(row.Status), row.ResponseInfo, row.CreateDate)
	return row.DataID, err
}

// Observe stores one completed routing attempt in the unified gateway_calls table.
func (s *Store) Observe(ctx context.Context, apiID, dataID, status string, responseInfo *string, observedAt time.Time) (string, error) {
	if !hasText(apiID) {
		return "", fmt.Errorf("monitor apiId is blank")
	}
	day := observedAt.Format("20060102")
	return s.SaveRequestMonitor(ctx, RequestMonitor{DataID: dataID, APIID: &apiID, Status: &status, ResponseInfo: responseInfo, CreateDate: &day})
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

func (s *Store) deleteData(ctx context.Context, id string) error {
	if _, err := s.db.ExecContext(ctx, `
UPDATE gateway_calls
SET has_preview = false, preview_date = NULL, preview_payload = NULL
WHERE id = $1 AND (has_receipt OR has_monitor)`, id); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `
DELETE FROM gateway_calls
WHERE id = $1 AND NOT has_receipt AND NOT has_monitor`, id)
	return err
}

func (s *Store) requestData(ctx context.Context, byID bool, value string) ([]RequestData, error) {
	field := "rule_id"
	if byID {
		field = "id"
	}
	return readDocuments[RequestData](ctx, s.db,
		`SELECT preview_payload FROM gateway_calls WHERE has_preview AND preview_payload IS NOT NULL AND `+field+
			`=$1 ORDER BY preview_date DESC NULLS LAST,id LIMIT 9999`, value)
}

func (s *Store) config(ctx context.Context, id string) (LimitConfig, bool, error) {
	rows, err := readDocuments[LimitConfig](ctx, s.db, `SELECT legacy_payload FROM gateway_rules WHERE rule_kind='api' AND id=$1`, id)
	if err != nil || len(rows) == 0 {
		return LimitConfig{}, false, err
	}
	row := rows[0]
	if row.ID == "" {
		row.ID = id
	}
	if row.RouterID == nil {
		var scheme, domain sql.NullString
		err := s.db.QueryRowContext(ctx, `SELECT NULLIF(url_type,''), NULLIF(domain_name,'') FROM gateway_rules WHERE rule_kind='router' AND is_default=true ORDER BY id LIMIT 1`).Scan(&scheme, &domain)
		switch err {
		case sql.ErrNoRows:
			row.RouterURL = new("")
		case nil:
			var sp, dp *string
			if scheme.Valid {
				s := scheme.String
				if norm, ok := normalizeRouterURLType(s); ok {
					s = norm
				}
				sp = &s
			}
			if domain.Valid {
				dp = &domain.String
			}
			row.RouterURL = new(javaString(sp) + javaString(dp))
		default:
			return LimitConfig{}, false, err
		}
	}
	return row, true, nil
}

func (s *Store) configurations(ctx context.Context, filters map[string]string, boolFilters map[string]bool, page *pagination) ([]LimitConfig, error) {
	var predicates []string
	var args []any
	for field, value := range filters {
		args = append(args, field, esWildcard(value))
		predicates = append(predicates, fmt.Sprintf("(legacy_payload->>$%d) COLLATE \"C\" ~ $%d", len(args)-1, len(args)))
	}
	for field, value := range boolFilters {
		args = append(args, field, fmt.Sprintf("%t", value))
		predicates = append(predicates, fmt.Sprintf("(legacy_payload->>$%d) = $%d", len(args)-1, len(args)))
	}
	query := ` FROM gateway_rules WHERE rule_kind='api'`
	if len(predicates) > 0 {
		query += " AND " + strings.Join(predicates, " AND ")
	}
	size, offset := int32(searchLimit), int32(0)
	if page != nil {
		size, offset = min(page.PageSize, searchLimit), max(page.Start, 0)
		if int64(offset)+int64(size) > maxResultWindow {
			return nil, fmt.Errorf("result window exceeds %d", maxResultWindow)
		}
		if err := s.db.QueryRowContext(ctx, `SELECT LEAST(count(*),10000)`+query, args...).Scan(&page.TotalSize); err != nil {
			return nil, err
		}
	}
	q := fmt.Sprintf(`SELECT legacy_payload%s ORDER BY updated_date_text DESC NULLS LAST,id LIMIT $%d OFFSET $%d`, query, len(args)+1, len(args)+2)
	result, err := readDocuments[LimitConfig](ctx, s.db, q, append(args, size, offset)...)
	if err == nil && page != nil {
		for i := range result {
			if result[i].LastUpdateBy == nil {
				result[i].LastUpdateBy = result[i].CreateBy
			}
		}
	}
	return result, err
}

func (s *Store) samples(ctx context.Context, apiID string) ([]RequestMonitor, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT id, NULLIF(rule_id,''), monitor_day, NULLIF(outcome,''), response_info
FROM gateway_calls
WHERE has_monitor AND rule_id=$1
ORDER BY monitor_day DESC NULLS LAST,id LIMIT 9999`, apiID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]RequestMonitor, 0)
	for rows.Next() {
		var row RequestMonitor
		if err := rows.Scan(&row.DataID, &row.APIID, &row.CreateDate, &row.Status, &row.ResponseInfo); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

func readDocuments[T any](ctx context.Context, db database, query string, args ...any) ([]T, error) {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]T, 0)
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var value T
		if err := json.Unmarshal(raw, &value); err != nil {
			return nil, err
		}
		out = append(out, value)
	}
	return out, rows.Err()
}

func esWildcard(text string) string {
	var out strings.Builder
	out.WriteString("(?s)^.*")
	escaped := false
	for _, c := range text {
		switch {
		case escaped:
			out.WriteString(regexp.QuoteMeta(string(c)))
			escaped = false
		case c == '\\':
			escaped = true
		case c == '*':
			out.WriteString(".*")
		case c == '?':
			out.WriteByte('.')
		default:
			out.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	if escaped {
		out.WriteString(`\*`)
		out.WriteByte('$')
	} else {
		out.WriteString(".*$")
	}
	return out.String()
}

func javaString(s *string) string {
	if s == nil {
		return "null"
	}
	return *s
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
