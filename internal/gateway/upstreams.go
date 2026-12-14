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

	"hiops/internal/httpx"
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
	ID              string    `json:"id" label:"上游编号" desc:"上游服务唯一标识"`
	ProjectID       string    `json:"projectId,omitempty" label:"所属环境" desc:"所属环境标识"`
	Alias           string    `json:"alias" label:"服务别名" desc:"环境内唯一上游别名"`
	Name            string    `json:"name" label:"上游名称" desc:"上游服务展示名称"`
	BaseURL         string    `json:"baseUrl" label:"基础地址" desc:"固定的 HTTPS 上游基础地址"`
	TimeoutMs       int       `json:"timeoutMs" label:"请求超时（毫秒）" desc:"转发请求超时时间（毫秒）"`
	HealthCheckPath string    `json:"healthCheckPath,omitempty" label:"健康检查路径" desc:"可选固定健康检查路径"`
	Description     string    `json:"description,omitempty" label:"说明" desc:"上游服务说明"`
	Enabled         bool      `json:"enabled" label:"启用上游" desc:"是否启用该上游服务"`
	Source          string    `json:"source,omitempty" label:"来源" desc:"上游配置来源（database、transition、platform）"`
	CreatedBy       string    `json:"createdBy,omitempty" label:"创建人" desc:"创建者用户编号"`
	UpdatedBy       string    `json:"updatedBy,omitempty" label:"更新人" desc:"最近更新者用户编号"`
	CreatedAt       time.Time `json:"createdAt" label:"创建时间" desc:"上游服务创建时间"`
	UpdatedAt       time.Time `json:"updatedAt" label:"更新时间" desc:"上游服务最近更新时间"`
}

// UpstreamInput is the request payload for creating an upstream service (P5-24 G01/G05).
type UpstreamInput struct {
	Alias           string `json:"alias" label:"服务别名" desc:"环境内唯一上游别名，须以字母或数字开头，仅支持字母、数字、下划线和连字符，长度 1 至 64 字符" required:"true" minLength:"1" maxLength:"64" pattern:"^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$"`
	Name            string `json:"name" label:"上游名称" desc:"展示名称，留空时默认与服务别名一致，长度不超过 150 字符" maxLength:"150"`
	BaseURL         string `json:"baseUrl" label:"基础地址" desc:"固定的 HTTPS 上游基础地址（受出站安全策略约束，不允许凭据、查询参数、片段或相对路径）" required:"true" minLength:"1" maxLength:"512"`
	TimeoutMs       int    `json:"timeoutMs" label:"请求超时（毫秒）" desc:"转发请求超时时间，范围 100 至 300000 毫秒；省略或为 0 时默认 15000 毫秒" minimum:"100" maximum:"300000"`
	HealthCheckPath string `json:"healthCheckPath" label:"健康检查路径" desc:"可选固定路径，须以 / 开头且不能包含 //、.、..、查询参数或非法字符，长度不超过 256 字符" maxLength:"256"`
	Description     string `json:"description" label:"说明" desc:"上游服务用途或变更说明，长度不超过 512 字符" maxLength:"512"`
	Enabled         *bool  `json:"enabled" label:"启用上游" desc:"是否启用该上游服务；创建时省略默认启用"`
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
	var fe httpx.FieldErrors
	clean, u := validateUpstreamInputFields(ctx, &fe, in, requireAlias, nil)
	if fe.Any() {
		return clean, nil, &upstreamValidationError{fields: &fe}
	}
	return clean, u, nil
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
