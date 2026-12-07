package legacyruntime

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

// Schema persists each original Elasticsearch document family independently.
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
	Type        *string `json:"type,omitempty"`
	Name        *string `json:"name,omitempty"`
	Value       *string `json:"value,omitempty"`
	Source      *string `json:"source,omitempty"`
	Target      *string `json:"target,omitempty"`
	Description *string `json:"desc,omitempty"`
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

// WithTx lets the originating Go gateway and its legacy view commit the same event.
func WithTx(tx *sql.Tx) *Store { return &Store{db: tx} }

func NewStore(db *sql.DB) *Store { return &Store{db: db} }

// SaveLimitConfig imports a rule document supplied by the administration or
// migration path. Storage uses the same document identity as the old index.
func (s *Store) SaveLimitConfig(ctx context.Context, row LimitConfig) error {
	if !hasText(row.ID) {
		return fmt.Errorf("limit config id is blank")
	}
	payload, err := json.Marshal(row)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO legacy_limit_config(id,create_date,last_update_date,payload)
  VALUES($1,$2,$3,$4) ON CONFLICT(id) DO UPDATE SET create_date=EXCLUDED.create_date,last_update_date=EXCLUDED.last_update_date,payload=EXCLUDED.payload`,
		row.ID, row.CreateDate, row.LastUpdateDate, payload)
	return err
}

func (s *Store) SaveRouter(ctx context.Context, row Router) error {
	if !hasText(row.ID) {
		return fmt.Errorf("router id is blank")
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO legacy_runtime_router(id,is_default,url_type,domain_name)
  VALUES($1,$2,$3,$4) ON CONFLICT(id) DO UPDATE SET is_default=EXCLUDED.is_default,url_type=EXCLUDED.url_type,domain_name=EXCLUDED.domain_name`,
		row.ID, row.IsDefault, row.URLType, row.DomainName)
	return err
}

// SaveRequestData persists the original request preview record and returns
// its existing or generated UUID. A retry carrying the ID updates that row.
func (s *Store) SaveRequestData(ctx context.Context, row RequestData) (string, error) {
	if !hasText(row.DataID) {
		row.DataID = uuid()
	}
	payload, err := json.Marshal(row)
	if err != nil {
		return "", err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO legacy_request_data(id,api_id,create_date,payload)
  VALUES($1,$2,$3,$4) ON CONFLICT(id) DO UPDATE SET api_id=EXCLUDED.api_id,create_date=EXCLUDED.create_date,payload=EXCLUDED.payload`,
		row.DataID, row.APIID, row.CreateDate, payload)
	return row.DataID, err
}

// SaveRequestMonitor also accepts imported samples with missing days or
// statuses, which are observable through queryMonitor.
func (s *Store) SaveRequestMonitor(ctx context.Context, row RequestMonitor) (string, error) {
	if !hasText(row.DataID) {
		row.DataID = uuid()
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO legacy_request_monitor(id,api_id,create_date,status,response_info)
  VALUES($1,$2,$3,$4,$5) ON CONFLICT(id) DO UPDATE SET api_id=EXCLUDED.api_id,create_date=EXCLUDED.create_date,
  status=EXCLUDED.status,response_info=EXCLUDED.response_info`,
		row.DataID, row.APIID, row.CreateDate, row.Status, row.ResponseInfo)
	return row.DataID, err
}

// Observe stores one completed routing attempt. The caller supplies its actual
// legacy result status because the original router can mark an HTTP error response
// as success after dispatch returns. Share dataID to replace a prior sample.
func (s *Store) Observe(ctx context.Context, apiID, dataID, status string, responseInfo *string, observedAt time.Time) (string, error) {
	if !hasText(apiID) {
		return "", fmt.Errorf("monitor apiId is blank")
	}
	day := observedAt.Format("20060102")
	return s.SaveRequestMonitor(ctx, RequestMonitor{DataID: dataID, APIID: &apiID, Status: &status, ResponseInfo: responseInfo, CreateDate: &day})
}

func (s *Store) deleteData(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM legacy_request_data WHERE id=$1`, id)
	return err
}

func (s *Store) requestData(ctx context.Context, byID bool, value string) ([]RequestData, error) {
	field := "api_id"
	if byID {
		field = "id"
	}
	return readDocuments[RequestData](ctx, s.db,
		`SELECT payload FROM legacy_request_data WHERE `+field+
			`=$1 ORDER BY create_date DESC NULLS LAST,id LIMIT 9999`, value)
}

func (s *Store) config(ctx context.Context, id string) (LimitConfig, bool, error) {
	rows, err := readDocuments[LimitConfig](ctx, s.db, `SELECT payload FROM legacy_limit_config WHERE id=$1`, id)
	if err != nil || len(rows) == 0 {
		return LimitConfig{}, false, err
	}
	row := rows[0]
	if row.RouterID == nil {
		var scheme, domain *string
		err := s.db.QueryRowContext(ctx, `SELECT url_type,domain_name FROM legacy_runtime_router WHERE is_default=true ORDER BY id LIMIT 1`).Scan(&scheme, &domain)
		switch err {
		case sql.ErrNoRows:
			row.RouterURL = new("")
		case nil:
			row.RouterURL = new(javaString(scheme) + javaString(domain))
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
		predicates = append(predicates, fmt.Sprintf("(payload->>$%d) COLLATE \"C\" ~ $%d", len(args)-1, len(args)))
	}
	for field, value := range boolFilters {
		args = append(args, field, fmt.Sprintf("%t", value))
		predicates = append(predicates, fmt.Sprintf("(payload->>$%d) = $%d", len(args)-1, len(args)))
	}
	query := ` FROM legacy_limit_config WHERE true`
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
	q := fmt.Sprintf(`SELECT payload%s ORDER BY last_update_date DESC NULLS LAST,id LIMIT $%d OFFSET $%d`, query, len(args)+1, len(args)+2)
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
	rows, err := s.db.QueryContext(ctx, `SELECT id,api_id,create_date,status,response_info FROM legacy_request_monitor WHERE api_id=$1 ORDER BY create_date DESC NULLS LAST,id LIMIT 9999`, apiID)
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
