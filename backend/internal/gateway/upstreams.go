package gateway

import (
	"context"
	"database/sql"
	"net/url"
	"sort"
	"time"

	"hiops/internal/environment"
	"hiops/internal/httpx"
	"hiops/internal/store"
)

const (
	defaultUpstreamTimeoutMs = 15000
	minUpstreamTimeoutMs     = 100
	maxUpstreamTimeoutMs     = 300000
)

type GatewayUpstreamList struct {
	Items []Upstream `json:"items" label:"上游服务" desc:"当前环境登记的服务与未被覆盖的集成配置"`
	Total int        `json:"total" label:"服务总数" desc:"按别名合并后的服务数"`
}

type Upstream struct {
	ID              string    `json:"id" label:"上游编号" desc:"上游服务唯一标识"`
	Alias           string    `json:"alias" label:"服务别名" desc:"环境内唯一上游别名"`
	Name            string    `json:"name" label:"上游名称" desc:"上游服务展示名称"`
	BaseURL         string    `json:"baseUrl" label:"基础地址" desc:"固定的 HTTPS 上游基础地址"`
	TimeoutMs       int       `json:"timeoutMs" label:"请求超时（毫秒）" desc:"转发请求超时时间（毫秒）"`
	HealthCheckPath string    `json:"healthCheckPath,omitempty" label:"健康检查路径" desc:"可选固定健康检查路径"`
	Description     string    `json:"description,omitempty" label:"说明" desc:"上游服务说明"`
	Enabled         bool      `json:"enabled" label:"启用上游" desc:"是否启用该上游服务"`
	Source          string    `json:"source" label:"配置来源" desc:"环境登记或集成配置" enum:"environment,integration"`
	CreatedBy       string    `json:"createdBy,omitempty" label:"创建人" desc:"创建者用户编号"`
	UpdatedBy       string    `json:"updatedBy,omitempty" label:"更新人" desc:"最近更新者用户编号"`
	CreatedAt       time.Time `json:"createdAt,omitzero" label:"创建时间" desc:"上游服务创建时间"`
	UpdatedAt       time.Time `json:"updatedAt,omitzero" label:"更新时间" desc:"上游服务最近更新时间"`
}

type UpstreamInput struct {
	Alias           string `json:"alias" label:"服务别名" desc:"环境内唯一上游别名，须以字母或数字开头，仅支持字母、数字、下划线和连字符，长度 1 至 64 字符" required:"true" minLength:"1" maxLength:"64" pattern:"^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$"`
	Name            string `json:"name" label:"上游名称" desc:"展示名称，留空时默认与服务别名一致，长度不超过 150 字符" maxLength:"150"`
	BaseURL         string `json:"baseUrl" label:"基础地址" desc:"固定的 HTTPS 上游基础地址（受出站安全策略约束，不允许凭据、查询参数、片段或相对路径）" required:"true" minLength:"1" maxLength:"512"`
	TimeoutMs       int    `json:"timeoutMs" label:"请求超时（毫秒）" desc:"转发请求超时时间，范围 100 至 300000 毫秒；省略时默认 15000 毫秒" minimum:"100" maximum:"300000"`
	HealthCheckPath string `json:"healthCheckPath" label:"健康检查路径" desc:"可选固定路径，须以 / 开头且不能包含 //、.、..、查询参数或非法字符，长度不超过 256 字符" maxLength:"256"`
	Description     string `json:"description" label:"说明" desc:"上游服务用途或变更说明，长度不超过 512 字符" maxLength:"512"`
	Enabled         *bool  `json:"enabled" label:"启用上游" desc:"是否启用该上游服务；创建时省略默认启用"`
}

// resolvedUpstream is a validated runtime upstream endpoint with its timeout.
type resolvedUpstream struct {
	URL     *url.URL
	Timeout time.Duration
}

// Environment rows override defaults, including explicit disablement.
// Requests with an alias need just one registration, regardless of environment size.
func resolveUpstreams(ctx context.Context, db *sql.Tx, env, service string) (map[string]*resolvedUpstream, error) {
	resolved := make(map[string]*resolvedUpstream)
	registered := make(map[string]bool)
	rows, err := db.QueryContext(ctx, `SELECT alias,base_url,timeout_ms,enabled FROM gateway_upstreams WHERE environment_id=$1 AND ($2='' OR alias=$2)`, env, service)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var alias, baseURL string
		var timeoutMs int
		var enabled bool
		if err := rows.Scan(&alias, &baseURL, &timeoutMs, &enabled); err != nil {
			return nil, err
		}
		registered[alias] = true
		if !enabled {
			continue
		}
		u, err := url.Parse(baseURL)
		if err != nil || !validEnvUpstreamURL(u) {
			continue
		}
		resolved[alias] = &resolvedUpstream{
			URL:     u,
			Timeout: time.Duration(timeoutMs) * time.Millisecond,
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if service != "" && registered[service] {
		return resolved, nil
	}
	defaults, err := environment.ResolveUpstreamDefaults(ctx, db, env)
	if err != nil {
		return nil, err
	}
	for alias, item := range defaults {
		if registered[alias] || (service != "" && service != alias) {
			continue
		}
		u, err := url.Parse(item.BaseURL)
		if err == nil && u.Hostname() != "" {
			resolved[alias] = &resolvedUpstream{URL: u, Timeout: time.Duration(item.TimeoutMs) * time.Millisecond}
		}
	}
	return resolved, nil
}

const upstreamColumns = "id,alias,name,base_url,timeout_ms,health_check_path,description,enabled,created_by,updated_by,created_at,updated_at"

func (u *Upstream) scan(scan func(...any) error) error {
	u.Source = "environment"
	return scan(&u.ID, &u.Alias, &u.Name, &u.BaseURL, &u.TimeoutMs, &u.HealthCheckPath, &u.Description, &u.Enabled, &u.CreatedBy, &u.UpdatedBy, &u.CreatedAt, &u.UpdatedAt)
}

func (list *GatewayUpstreamList) load(ctx context.Context, tx *sql.Tx, env string) error {
	var err error
	list.Items, err = store.Rows(ctx, tx, func(row *sql.Rows, item *Upstream) error {
		return item.scan(row.Scan)
	}, "SELECT "+upstreamColumns+" FROM gateway_upstreams WHERE environment_id=$1 ORDER BY alias", env)
	return err
}

// A disabled registration also masks the integration with the same alias.
func (list *GatewayUpstreamList) includeDefaults(defaults map[string]environment.UpstreamDefault) {
	if len(defaults) > 0 {
		registered := make(map[string]bool, len(list.Items))
		for _, u := range list.Items {
			registered[u.Alias] = true
		}
		for alias, item := range defaults {
			if !registered[alias] {
				list.Items = append(list.Items, Upstream{
					ID: "integration:" + alias, Alias: alias, Name: item.Name, BaseURL: item.BaseURL, TimeoutMs: item.TimeoutMs,
					HealthCheckPath: item.HealthCheckPath, Description: item.Description, Enabled: true, Source: "integration",
				})
			}
		}
		sort.Slice(list.Items, func(i, j int) bool { return list.Items[i].Alias < list.Items[j].Alias })
	}
	list.Total = len(list.Items)
}

func saveUpstream(ctx context.Context, tx *sql.Tx, env string, id, actor string, in upstreamChange, saved *Upstream) error {
	if id == "" {
		return saved.scan(tx.QueryRowContext(ctx, `
INSERT INTO gateway_upstreams (environment_id,id,alias,name,base_url,timeout_ms,health_check_path,description,enabled,created_by,updated_by)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,COALESCE($9,true),$10,$10)
RETURNING `+upstreamColumns, env, store.UID(), in.Alias, in.Name, in.BaseURL, in.TimeoutMs, in.HealthCheckPath, in.Description, in.Enabled, actor).Scan)
	}
	return saved.scan(tx.QueryRowContext(ctx, `
UPDATE gateway_upstreams SET
 name=COALESCE(NULLIF($3,''),name), base_url=COALESCE(NULLIF($4,''),base_url),
 timeout_ms=COALESCE(NULLIF($5,0),timeout_ms),
 health_check_path=CASE WHEN $6 THEN $7 ELSE health_check_path END,
 description=CASE WHEN $8 THEN $9 ELSE description END,
 enabled=COALESCE($10,enabled),updated_by=$11,updated_at=clock_timestamp()
WHERE environment_id=$1 AND id=$2 RETURNING `+upstreamColumns, env, id, in.Name, in.BaseURL, in.TimeoutMs, in.setHealth, in.HealthCheckPath, in.setDescription, in.Description, in.Enabled, actor).Scan)
}

func deleteUpstream(ctx context.Context, tx *sql.Tx, env, id string) error {
	// saveRule holds a shared lock until the reference is committed.
	var alias string
	if err := tx.QueryRowContext(ctx, "SELECT alias FROM gateway_upstreams WHERE environment_id=$1 AND id=$2 FOR UPDATE", env, id).Scan(&alias); err != nil {
		return err
	}
	var used bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM gateway_rules WHERE environment_id=$1 AND rule_kind='api' AND upstream_alias=$2)", env, alias).Scan(&used); err != nil {
		return err
	}
	if used {
		return &httpx.ReleaseError{Status: 409, Message: "上游服务仍被接口规则引用，无法删除"}
	}
	return store.RequireOne(tx.ExecContext(ctx, "DELETE FROM gateway_upstreams WHERE environment_id=$1 AND id=$2", env, id))
}
