package gateway

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"

	"hiops/internal/outbound"
)

const (
	defaultUpstreamTimeoutMs = 15000
	minUpstreamTimeoutMs     = 100
	maxUpstreamTimeoutMs     = 300000
)

var (
	// ErrUpstreamInUse indicates an upstream alias is still referenced by gateway rules.
	ErrUpstreamInUse = errors.New("上游服务仍被接口规则引用，无法删除")
	// ErrUpstreamInvalid indicates upstream fields failed validation.
	ErrUpstreamInvalid = errors.New("上游服务别名、地址、超时或健康检查路径无效")
)

// Upstream represents a registered external upstream service persisted in gateway_upstreams.
type Upstream struct {
	ID              string    `json:"id"`
	ProjectID       string    `json:"projectId,omitempty"`
	Alias           string    `json:"alias"`
	Name            string    `json:"name"`
	BaseURL         string    `json:"baseUrl"`
	TimeoutMs       int       `json:"timeoutMs"`
	HealthCheckPath string    `json:"healthCheckPath,omitempty"`
	Description     string    `json:"description,omitempty"`
	Enabled         bool      `json:"enabled"`
	Source          string    `json:"source,omitempty"`
	CreatedBy       string    `json:"createdBy,omitempty"`
	UpdatedBy       string    `json:"updatedBy,omitempty"`
	CreatedAt       time.Time `json:"createdAt"`
	UpdatedAt       time.Time `json:"updatedAt"`
}

// UpstreamInput is the request payload for creating or updating an upstream service.
type UpstreamInput struct {
	Alias           string `json:"alias"`
	Name            string `json:"name"`
	BaseURL         string `json:"baseUrl"`
	TimeoutMs       int    `json:"timeoutMs"`
	HealthCheckPath string `json:"healthCheckPath"`
	Description     string `json:"description"`
	Enabled         *bool  `json:"enabled"`
}

// ResolvedUpstream is a validated runtime upstream endpoint with its timeout.
type ResolvedUpstream struct {
	ID              string
	Alias           string
	Name            string
	URL             *url.URL
	Timeout         time.Duration
	HealthCheckPath string
	Source          string
}

func validateUpstreamInput(ctx context.Context, in UpstreamInput, requireAlias bool) (UpstreamInput, *url.URL, error) {
	in.Alias = strings.TrimSpace(in.Alias)
	in.Name = strings.TrimSpace(in.Name)
	in.BaseURL = strings.TrimSpace(in.BaseURL)
	in.HealthCheckPath = strings.TrimSpace(in.HealthCheckPath)
	in.Description = strings.TrimSpace(in.Description)
	if requireAlias && !gatewaySlug.MatchString(in.Alias) {
		return in, nil, fmt.Errorf("%w: 别名仅支持字母、数字、下划线和连字符", ErrUpstreamInvalid)
	}
	if in.Name == "" {
		in.Name = in.Alias
	}
	if !validGatewayLabel(in.Name) {
		return in, nil, fmt.Errorf("%w: 名称不能为空且不超过 150 字符", ErrUpstreamInvalid)
	}
	u, err := url.Parse(in.BaseURL)
	if err != nil || !validEnvUpstreamURL(u) || u.RawQuery != "" || u.RawPath != "" || strings.Contains(u.Path, "..") {
		return in, nil, fmt.Errorf("%w: 环境级上游服务仅支持固定 HTTPS 地址", ErrUpstreamInvalid)
	}
	if err := outbound.CheckPurposeURLForSave(ctx, nil, outbound.Purpose{
		Name:            "gateway-upstream",
		PlatformPurpose: "gateway_upstream",
	}, in.BaseURL); err != nil {
		return in, nil, fmt.Errorf("%w: %v", ErrUpstreamInvalid, err)
	}
	if in.TimeoutMs == 0 {
		in.TimeoutMs = defaultUpstreamTimeoutMs
	}
	if in.TimeoutMs < minUpstreamTimeoutMs || in.TimeoutMs > maxUpstreamTimeoutMs {
		return in, nil, fmt.Errorf("%w: 超时需在 100 至 300000 毫秒之间", ErrUpstreamInvalid)
	}
	if in.HealthCheckPath != "" && !validFixedPath(in.HealthCheckPath) {
		return in, nil, fmt.Errorf("%w: 健康检查路径格式无效", ErrUpstreamInvalid)
	}
	return in, u, nil
}

// ResolveUpstreams merges enabled DB-registered gateway_upstreams with transitional
// fallback aliases. DB records take precedence over transitional aliases (including
// explicitly disabling an alias when enabled=false in DB).
func ResolveUpstreams(ctx context.Context, db database, fallback map[string]*url.URL) (map[string]*ResolvedUpstream, error) {
	resolved := make(map[string]*ResolvedUpstream, len(fallback))
	for alias, u := range fallback {
		if u == nil {
			continue
		}
		cp := *u
		resolved[alias] = &ResolvedUpstream{
			Alias:   alias,
			Name:    alias,
			URL:     &cp,
			Timeout: time.Duration(defaultUpstreamTimeoutMs) * time.Millisecond,
			Source:  "transition",
		}
	}
	rows, err := db.QueryContext(ctx, `SELECT id, alias, name, base_url, timeout_ms, health_check_path, enabled FROM gateway_upstreams ORDER BY alias`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, alias, name, baseURL, healthPath string
		var timeoutMs int
		var enabled bool
		if err := rows.Scan(&id, &alias, &name, &baseURL, &timeoutMs, &healthPath, &enabled); err != nil {
			return nil, err
		}
		if !enabled {
			delete(resolved, alias)
			continue
		}
		u, err := url.Parse(baseURL)
		if err != nil || !validEnvUpstreamURL(u) {
			continue
		}
		if timeoutMs < minUpstreamTimeoutMs {
			timeoutMs = defaultUpstreamTimeoutMs
		}
		resolved[alias] = &ResolvedUpstream{
			ID:              id,
			Alias:           alias,
			Name:            name,
			URL:             u,
			Timeout:         time.Duration(timeoutMs) * time.Millisecond,
			HealthCheckPath: healthPath,
			Source:          "database",
		}
	}
	return resolved, rows.Err()
}

// ListUpstreams returns all persisted upstreams in gateway_upstreams plus any active
// transitional fallback aliases not shadowed by a DB entry.
func (s *Store) ListUpstreams(ctx context.Context, fallback map[string]*url.URL) ([]Upstream, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, project_id, alias, name, base_url, timeout_ms, health_check_path, description, enabled, created_by, updated_by, created_at, updated_at
FROM gateway_upstreams ORDER BY alias, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Upstream, 0)
	seen := make(map[string]bool)
	for rows.Next() {
		var u Upstream
		if err := rows.Scan(&u.ID, &u.ProjectID, &u.Alias, &u.Name, &u.BaseURL, &u.TimeoutMs, &u.HealthCheckPath, &u.Description, &u.Enabled, &u.CreatedBy, &u.UpdatedBy, &u.CreatedAt, &u.UpdatedAt); err != nil {
			return nil, err
		}
		u.Source = "database"
		seen[u.Alias] = true
		out = append(out, u)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	aliases := make([]string, 0, len(fallback))
	for alias := range fallback {
		if !seen[alias] && fallback[alias] != nil {
			aliases = append(aliases, alias)
		}
	}
	sort.Strings(aliases)
	for _, alias := range aliases {
		out = append(out, Upstream{
			ID:        "transition:" + alias,
			Alias:     alias,
			Name:      alias,
			BaseURL:   fallback[alias].String(),
			TimeoutMs: defaultUpstreamTimeoutMs,
			Enabled:   true,
			Source:    "transition",
		})
	}
	return out, nil
}

// CreateUpstream inserts a new upstream service into gateway_upstreams.
func (s *Store) CreateUpstream(ctx context.Context, projectID, actor string, in UpstreamInput) (Upstream, error) {
	clean, _, err := validateUpstreamInput(ctx, in, true)
	if err != nil {
		return Upstream{}, err
	}
	enabled := true
	if clean.Enabled != nil {
		enabled = *clean.Enabled
	}
	id := uuid()
	var out Upstream
	err = s.db.QueryRowContext(ctx, `
INSERT INTO gateway_upstreams (id, project_id, alias, name, base_url, timeout_ms, health_check_path, description, enabled, created_by, updated_by)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $10)
RETURNING id, project_id, alias, name, base_url, timeout_ms, health_check_path, description, enabled, created_by, updated_by, created_at, updated_at`,
		id, projectID, clean.Alias, clean.Name, clean.BaseURL, clean.TimeoutMs, clean.HealthCheckPath, clean.Description, enabled, actor).
		Scan(&out.ID, &out.ProjectID, &out.Alias, &out.Name, &out.BaseURL, &out.TimeoutMs, &out.HealthCheckPath, &out.Description, &out.Enabled, &out.CreatedBy, &out.UpdatedBy, &out.CreatedAt, &out.UpdatedAt)
	if err != nil {
		return Upstream{}, err
	}
	out.Source = "database"
	return out, nil
}

// UpdateUpstream modifies an existing upstream service in gateway_upstreams.
func (s *Store) UpdateUpstream(ctx context.Context, id, actor string, in UpstreamInput) (Upstream, error) {
	var current Upstream
	err := s.db.QueryRowContext(ctx, `SELECT id, project_id, alias, name, base_url, timeout_ms, health_check_path, description, enabled FROM gateway_upstreams WHERE id=$1`, id).
		Scan(&current.ID, &current.ProjectID, &current.Alias, &current.Name, &current.BaseURL, &current.TimeoutMs, &current.HealthCheckPath, &current.Description, &current.Enabled)
	if err != nil {
		return Upstream{}, err
	}
	if strings.TrimSpace(in.Alias) == "" {
		in.Alias = current.Alias
	}
	if strings.TrimSpace(in.Name) == "" {
		in.Name = current.Name
	}
	if strings.TrimSpace(in.BaseURL) == "" {
		in.BaseURL = current.BaseURL
	}
	if in.TimeoutMs == 0 {
		in.TimeoutMs = current.TimeoutMs
	}
	clean, _, err := validateUpstreamInput(ctx, in, true)
	if err != nil {
		return Upstream{}, err
	}
	if clean.Alias != current.Alias {
		var refs int
		if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM gateway_rules WHERE rule_kind='api' AND upstream_alias=$1`, current.Alias).Scan(&refs); err != nil {
			return Upstream{}, err
		}
		if refs > 0 {
			return Upstream{}, fmt.Errorf("%w: 别名已被 %d 条规则引用，不能修改别名", ErrUpstreamInUse, refs)
		}
	}
	enabled := current.Enabled
	if clean.Enabled != nil {
		enabled = *clean.Enabled
	}
	var out Upstream
	err = s.db.QueryRowContext(ctx, `
UPDATE gateway_upstreams
SET alias=$2, name=$3, base_url=$4, timeout_ms=$5, health_check_path=$6, description=$7, enabled=$8, updated_by=$9, updated_at=now()
WHERE id=$1
RETURNING id, project_id, alias, name, base_url, timeout_ms, health_check_path, description, enabled, created_by, updated_by, created_at, updated_at`,
		id, clean.Alias, clean.Name, clean.BaseURL, clean.TimeoutMs, clean.HealthCheckPath, clean.Description, enabled, actor).
		Scan(&out.ID, &out.ProjectID, &out.Alias, &out.Name, &out.BaseURL, &out.TimeoutMs, &out.HealthCheckPath, &out.Description, &out.Enabled, &out.CreatedBy, &out.UpdatedBy, &out.CreatedAt, &out.UpdatedAt)
	if err != nil {
		return Upstream{}, err
	}
	out.Source = "database"
	return out, nil
}

// DeleteUpstream removes an upstream service if no rules reference its alias.
func (s *Store) DeleteUpstream(ctx context.Context, id string) error {
	var alias string
	err := s.db.QueryRowContext(ctx, `SELECT alias FROM gateway_upstreams WHERE id=$1`, id).Scan(&alias)
	if err != nil {
		return err
	}
	var refs int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM gateway_rules WHERE rule_kind='api' AND (upstream_alias=$1 OR target_url LIKE 'svc://' || $1 || '/%' OR target_url = 'svc://' || $1)`, alias).Scan(&refs); err != nil {
		return err
	}
	if refs > 0 {
		return fmt.Errorf("%w (%d 条规则)", ErrUpstreamInUse, refs)
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM gateway_upstreams WHERE id=$1`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	return nil
}
