package environment

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	auditpkg "hiops/internal/audit"
	"hiops/internal/httpx"

	"hiops/internal/iam/perm"
	"hiops/internal/outbound"
	"hiops/internal/retention"
)

// SystemSettingsSchema (Migration v121, PerEnvironment: false) persists platform-level
// runtime settings maintained inside "系统管理 › 集成配置" (方案 3.9, P4-15).
const SystemSettingsSchema = `
CREATE TABLE IF NOT EXISTS system_settings (
 key text PRIMARY KEY,
 category text NOT NULL,
 value jsonb NOT NULL,
 updated_by text NOT NULL DEFAULT '',
 updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS system_settings_category_idx ON system_settings(category, key);
`

const (
	SettingOutboundStrict     = "security.outbound_strict"
	SettingOutboundAllowlist  = "security.outbound_allowlist"
	SettingSensitiveWords     = "security.sensitive_words"
	SettingAuditRetentionDays = "security.audit_retention_days"
)

// SecuritySettingsView describes the live security system settings maintained in DB.
type SecuritySettingsView struct {
	OutboundStrict     bool       `json:"outboundStrict"`
	OutboundAllowlist  []string   `json:"outboundAllowlist"`
	SensitiveWords     []string   `json:"sensitiveWords"`
	AuditRetentionDays int        `json:"auditRetentionDays"`
	UpdatedBy          string     `json:"updatedBy,omitempty"`
	UpdatedAt          *time.Time `json:"updatedAt,omitempty"`
}

// SecuritySettingsInput is the request payload for PUT /api/v1/system/settings/security.
type SecuritySettingsInput struct {
	OutboundStrict     *bool    `json:"outboundStrict" label:"严格模式（仅允许白名单外链）"`
	OutboundAllowlist  []string `json:"outboundAllowlist" label:"允许外链白名单"`
	AllowlistText      *string  `json:"allowlistText,omitempty" label:"外链白名单文本"`
	SensitiveWords     []string `json:"sensitiveWords" label:"日志脱敏关键词列表"`
	SensitiveWordsText *string  `json:"sensitiveWordsText,omitempty" label:"日志脱敏关键词文本"`
	AuditRetentionDays *int     `json:"auditRetentionDays,omitempty" label:"审计日志保留天数" minimum:"180" maximum:"36500"`
}

// EnvRetentionSettingsInput is the partial-update request payload for PUT /api/v1/system/settings/retention.
type EnvRetentionSettingsInput struct {
	AuditRetentionDays       *int `json:"auditRetentionDays,omitempty" label:"审计日志保留天数" minimum:"180" maximum:"36500"`
	ExecutionLogDays         *int `json:"executionLogDays,omitempty" label:"执行日志保留天数" minimum:"1" maximum:"36500"`
	GatewayCallDays          *int `json:"gatewayCallDays,omitempty" label:"接口调用记录保留天数" minimum:"1" maximum:"36500"`
	CheckRunDays             *int `json:"checkRunDays,omitempty" label:"服务检查运行记录保留天数" minimum:"1" maximum:"36500"`
	WebhookDeliveryDays      *int `json:"webhookDeliveryDays,omitempty" label:"审批 Webhook 投递记录保留天数" minimum:"1" maximum:"36500"`
	InventorySnapshotDays    *int `json:"inventorySnapshotDays,omitempty" label:"资产采集快照保留天数" minimum:"1" maximum:"36500"`
	ManualUploadTimeoutHours *int `json:"manualUploadTimeoutHours,omitempty" label:"手工上传未完成分片超时（小时）" minimum:"1" maximum:"8760"`
	NotificationDays         *int `json:"notificationDays,omitempty" label:"站内通知保留天数" minimum:"1" maximum:"36500"`
}

func (s *Service) registerSystemSettings(m *http.ServeMux) {
	s.registerDeclared(m, httpx.RouteSpec{Method: "GET", Pattern: "/system/settings", Permission: perm.PermSystemIntegrationRead, Scope: httpx.ScopePlatform, Summary: "获取平台全部系统设置"}, s.readAllSystemSettings)
	s.registerDeclared(m, httpx.RouteSpec{Method: "GET", Pattern: "/system/settings/security", Permission: perm.PermSystemIntegrationRead, Scope: httpx.ScopePlatform, Summary: "获取平台安全设置"}, s.readSecuritySettings)
	s.registerDeclared(m, httpx.RouteSpec{Method: "PUT", Pattern: "/system/settings/security", Permission: perm.PermSystemIntegrationWrite, Scope: httpx.ScopePlatform, Summary: "保存平台安全设置", Request: SecuritySettingsInput{}}, s.updateSecuritySettings)
	s.registerDeclared(m, httpx.RouteSpec{Method: "GET", Pattern: "/system/settings/salt", Permission: perm.PermSystemIntegrationRead, Scope: httpx.ScopePlatform, Summary: "获取平台 Salt 执行设置"}, s.readSaltSettings)
	s.registerDeclared(m, httpx.RouteSpec{Method: "PUT", Pattern: "/system/settings/salt", Permission: perm.PermSystemIntegrationWrite, Scope: httpx.ScopePlatform, Summary: "保存平台 Salt 执行设置", Request: SaltSettingsInput{}}, s.updateSaltSettings)
	s.registerDeclared(m, httpx.RouteSpec{Method: "GET", Pattern: "/system/settings/runtime", Permission: perm.PermSystemIntegrationRead, Scope: httpx.ScopePlatform, Summary: "获取平台运行参数设置"}, s.readRuntimeSettings)
	s.registerDeclared(m, httpx.RouteSpec{Method: "PUT", Pattern: "/system/settings/runtime", Permission: perm.PermSystemIntegrationWrite, Scope: httpx.ScopePlatform, Summary: "保存平台运行参数设置", Request: RuntimeSettingsInput{}}, s.updateRuntimeSettings)
	s.registerDeclared(m, httpx.RouteSpec{Method: "GET", Pattern: "/system/settings/retention", Permission: perm.PermSystemIntegrationRead, Scope: httpx.ScopePlatform, Summary: "获取平台数据保留策略设置"}, s.readRetentionSettings)
	s.registerDeclared(m, httpx.RouteSpec{Method: "PUT", Pattern: "/system/settings/retention", Permission: perm.PermSystemIntegrationWrite, Scope: httpx.ScopePlatform, Summary: "保存平台数据保留策略设置", Request: EnvRetentionSettingsInput{}}, s.updateRetentionSettings)
	s.registerSiteSettingsRoutes(m)
}

// OutboundPolicyCache caches the last successfully read DB outbound SSRF policy with a
// short TTL (5s) and immediate invalidation on settings update. On any DB read failure,
// it NEVER relaxes strictness: it retains the last successfully loaded policy, or fails
// closed (strict mode, empty allowlist) if no policy has ever been loaded (Audit Issue 9).
type OutboundPolicyCache struct {
	load func(context.Context) (outbound.OutboundPolicy, error)
	ttl  time.Duration
	now  func() time.Time

	mu      sync.Mutex
	policy  outbound.OutboundPolicy
	loaded  bool
	checked time.Time
	stale   bool
}

const defaultOutboundPolicyCacheTTL = 5 * time.Second

var (
	outboundPolicyCaches sync.Map // map[*sql.DB]*OutboundPolicyCache
	outboundClientCaches sync.Map // map[*sql.DB]*outbound.Cache
)

// NewOutboundPolicyCache constructs a fail-closed outbound policy cache backed by loader.
func NewOutboundPolicyCache(load func(context.Context) (outbound.OutboundPolicy, error), ttl time.Duration) *OutboundPolicyCache {
	if ttl <= 0 {
		ttl = defaultOutboundPolicyCacheTTL
	}
	return &OutboundPolicyCache{
		load:  load,
		ttl:   ttl,
		now:   time.Now,
		stale: true,
	}
}

// Policy returns the active outbound SSRF policy. A failed DB read never relaxes the policy:
// it reuses the last successfully read policy, or returns strict mode if none was ever read.
func (c *OutboundPolicyCache) Policy(ctx context.Context) outbound.OutboundPolicy {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	if c.stale || now.Sub(c.checked) >= c.ttl {
		c.checked = now
		c.stale = false
		if c.load != nil {
			if p, err := c.load(ctx); err == nil {
				c.policy = p
				c.loaded = true
			}
		}
	}
	if !c.loaded {
		return outbound.OutboundPolicy{Strict: true}
	}
	return outbound.OutboundPolicy{
		Strict:    c.policy.Strict,
		Allowlist: append([]string(nil), c.policy.Allowlist...),
	}
}

// Invalidate forces the next Policy call to reload from the database immediately.
func (c *OutboundPolicyCache) Invalidate() {
	c.mu.Lock()
	c.stale = true
	c.mu.Unlock()
}

func outboundPolicyCacheForDB(db *sql.DB) *OutboundPolicyCache {
	if v, ok := outboundPolicyCaches.Load(db); ok {
		return v.(*OutboundPolicyCache)
	}
	c := NewOutboundPolicyCache(func(ctx context.Context) (outbound.OutboundPolicy, error) {
		return ReadOutboundPolicyStrict(ctx, db)
	}, defaultOutboundPolicyCacheTTL)
	actual, _ := outboundPolicyCaches.LoadOrStore(db, c)
	return actual.(*OutboundPolicyCache)
}

// DBOutboundCache returns the fail-closed outbound.Cache backed by db's system_settings.
func DBOutboundCache(db *sql.DB) *outbound.Cache {
	if v, ok := outboundClientCaches.Load(db); ok {
		return v.(*outbound.Cache)
	}
	c := outbound.NewCache(func(ctx context.Context) (outbound.Policy, error) {
		raw, err := ReadOutboundPolicyStrict(ctx, db)
		if err != nil {
			return outbound.StrictDefault, err
		}
		allow, err := outbound.ParseAllowlist(raw.Allowlist)
		if err != nil {
			return outbound.StrictDefault, err
		}
		return outbound.Policy{
			Strict:    raw.Strict || len(allow) > 0,
			Allowlist: allow,
		}, nil
	}, defaultOutboundPolicyCacheTTL)
	actual, _ := outboundClientCaches.LoadOrStore(db, c)
	return actual.(*outbound.Cache)
}

// InvalidateOutboundPolicyCache marks the cached outbound policy for db stale so the
// next outbound check reloads immediately.
func InvalidateOutboundPolicyCache(db *sql.DB) {
	if db == nil {
		return
	}
	if v, ok := outboundPolicyCaches.Load(db); ok {
		v.(*OutboundPolicyCache).Invalidate()
	}
	if v, ok := outboundClientCaches.Load(db); ok {
		v.(*outbound.Cache).Invalidate()
	}
}

// ReadOutboundPolicyStrict loads outbound SSRF settings from system_settings, returning an
// error on DB failure so callers can fail closed rather than silently relaxing strict mode.
func ReadOutboundPolicyStrict(ctx context.Context, db *sql.DB) (outbound.OutboundPolicy, error) {
	if db == nil {
		return outbound.OutboundPolicy{Strict: true}, errors.New("数据库连接未初始化")
	}
	return readOutboundPolicyStrict(ctx, db)
}

// ReadOutboundPolicyTx uses the caller's connection during an atomic save.
func ReadOutboundPolicyTx(ctx context.Context, tx *sql.Tx) (outbound.OutboundPolicy, error) {
	if tx == nil {
		return outbound.OutboundPolicy{Strict: true}, errors.New("数据库事务未初始化")
	}
	return readOutboundPolicyStrict(ctx, tx)
}

func readOutboundPolicyStrict(ctx context.Context, db interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}) (outbound.OutboundPolicy, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	rows, err := db.QueryContext(ctx, `SELECT key, value FROM system_settings WHERE key IN ($1, $2)`, SettingOutboundStrict, SettingOutboundAllowlist)
	if err != nil {
		return outbound.OutboundPolicy{Strict: true}, err
	}
	defer rows.Close()
	var policy outbound.OutboundPolicy
	for rows.Next() {
		var key string
		var raw []byte
		if err := rows.Scan(&key, &raw); err != nil {
			return outbound.OutboundPolicy{Strict: true}, err
		}
		switch key {
		case SettingOutboundStrict:
			var b bool
			if json.Unmarshal(raw, &b) == nil {
				policy.Strict = b
			}
		case SettingOutboundAllowlist:
			var list []string
			if json.Unmarshal(raw, &list) == nil {
				policy.Allowlist = list
			}
		}
	}
	if err := rows.Err(); err != nil {
		return outbound.OutboundPolicy{Strict: true}, err
	}
	if len(policy.Allowlist) > 0 {
		policy.Strict = true
	}
	return policy, nil
}

// ReadOutboundPolicy loads the live outbound SSRF protection settings through a short-TTL
// fail-closed cache backed by system_settings (Audit Issue 9).
func ReadOutboundPolicy(ctx context.Context, db *sql.DB) outbound.OutboundPolicy {
	if db == nil {
		return outbound.OutboundPolicy{Strict: true}
	}
	return outboundPolicyCacheForDB(db).Policy(ctx)
}

// ReadAuditRetentionDays reads the configured unified audit retention window (in days) from
// system_settings, always enforcing the compliance minimum (audit.MinAuditRetentionDays = 180).
func ReadAuditRetentionDays(ctx context.Context, db *sql.DB) int {
	if db == nil {
		return auditpkg.DefaultAuditRetentionDays
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var raw []byte
	if err := db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key = $1`, SettingAuditRetentionDays).Scan(&raw); err != nil {
		return auditpkg.DefaultAuditRetentionDays
	}
	var days int
	if json.Unmarshal(raw, &days) != nil || auditpkg.ValidateAuditRetentionDays(days) != nil {
		return auditpkg.DefaultAuditRetentionDays
	}
	return days
}

func (s *Service) loadSecuritySettingsView(ctx context.Context) (SecuritySettingsView, error) {
	view := SecuritySettingsView{
		OutboundAllowlist:  []string{},
		SensitiveWords:     append([]string(nil), httpx.DefaultSensitiveLogWords...),
		AuditRetentionDays: auditpkg.DefaultAuditRetentionDays,
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT key, value, updated_by, updated_at FROM system_settings WHERE category = 'security' ORDER BY key`)
	if err != nil {
		return view, err
	}
	defer rows.Close()
	for rows.Next() {
		var key, by string
		var raw []byte
		var at time.Time
		if err := rows.Scan(&key, &raw, &by, &at); err != nil {
			return view, err
		}
		switch key {
		case SettingOutboundStrict:
			_ = json.Unmarshal(raw, &view.OutboundStrict)
		case SettingOutboundAllowlist:
			var list []string
			if json.Unmarshal(raw, &list) == nil && list != nil {
				view.OutboundAllowlist = list
			}
		case SettingSensitiveWords:
			var words []string
			if json.Unmarshal(raw, &words) == nil && len(words) > 0 {
				view.SensitiveWords = normalizeKeywordList(words, false)
			}
		case SettingAuditRetentionDays:
			var days int
			if json.Unmarshal(raw, &days) == nil && days >= auditpkg.MinAuditRetentionDays {
				view.AuditRetentionDays = days
			}
		}
		if view.UpdatedAt == nil || at.After(*view.UpdatedAt) {
			t := at
			view.UpdatedAt = &t
			view.UpdatedBy = by
		}
	}
	return view, rows.Err()
}

func (s *Service) readAllSystemSettings(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.IAM.Actor(w, r); !ok {
		return
	}
	sec, err := s.loadSecuritySettingsView(r.Context())
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	saltView, err := s.loadSaltSettingsView(r.Context())
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	rtView, _, err := ReadRuntimeSettings(r.Context(), s.DB)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	ret, err := retention.LoadPolicy(r.Context(), s.DB)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	siteView, err := LoadSiteSettings(r.Context(), s.DB)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, 200, map[string]any{
		"site":      siteView,
		"security":  sec,
		"salt":      saltView,
		"runtime":   rtView,
		"retention": ret,
	})
}

func (s *Service) readSecuritySettings(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.IAM.Actor(w, r); !ok {
		return
	}
	sec, err := s.loadSecuritySettingsView(r.Context())
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, 200, sec)
}

func safeOutboundAllowlistError(entry string) string {
	entry = strings.TrimSpace(entry)
	if entry == "" {
		return "出站白名单项不能为空"
	}
	if strings.Contains(entry, "/") {
		if _, _, err := net.ParseCIDR(entry); err != nil {
			return "出站白名单 CIDR 格式无效"
		}
		return "出站白名单不允许放行受保护地址"
	}
	if net.ParseIP(entry) == nil {
		return "出站白名单 IP 格式无效"
	}
	return "出站白名单不允许放行受保护地址"
}

func safeAuditRetentionDaysError(days int) string {
	if days < auditpkg.MinAuditRetentionDays {
		return fmt.Sprintf("审计日志保留天数不能少于 %d 天（《网络安全法》第二十一条要求网络日志留存不少于六个月）", auditpkg.MinAuditRetentionDays)
	}
	return fmt.Sprintf("审计日志保留天数不能超过 %d 天", auditpkg.MaxAuditRetentionDays)
}

func (s *Service) updateSecuritySettings(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.IAM.Actor(w, r)
	if !ok {
		return
	}
	var in SecuritySettingsInput
	if !httpx.Decode(w, r, &in) {
		return
	}
	var fe httpx.FieldErrors
	var parsedAllowlist []string
	hasAllowlistUpdate := false
	if in.AllowlistText != nil {
		raw := strings.TrimSpace(*in.AllowlistText)
		if raw == "" {
			parsedAllowlist = []string{}
			hasAllowlistUpdate = true
		} else {
			parts := strings.Split(raw, ",")
			clean := make([]string, 0, len(parts))
			seen := make(map[string]bool, len(parts))
			valid := true
			for _, item := range parts {
				entry := strings.TrimSpace(item)
				if entry == "" {
					continue
				}
				if err := outbound.ValidateOutboundAllowlistEntry(entry); err != nil {
					fe.Add("allowlistText", safeOutboundAllowlistError(entry))
					valid = false
					break
				}
				if !seen[entry] {
					seen[entry] = true
					clean = append(clean, entry)
				}
			}
			if valid {
				parsedAllowlist = clean
				hasAllowlistUpdate = true
			}
		}
	} else if in.OutboundAllowlist != nil {
		clean := make([]string, 0, len(in.OutboundAllowlist))
		seen := make(map[string]bool, len(in.OutboundAllowlist))
		valid := true
		for _, item := range in.OutboundAllowlist {
			trimmed := strings.TrimSpace(item)
			if trimmed == "" {
				continue
			}
			if err := outbound.ValidateOutboundAllowlistEntry(trimmed); err != nil {
				fe.Add("outboundAllowlist", safeOutboundAllowlistError(trimmed))
				valid = false
				break
			}
			if !seen[trimmed] {
				seen[trimmed] = true
				clean = append(clean, trimmed)
			}
		}
		if valid {
			parsedAllowlist = clean
			hasAllowlistUpdate = true
		}
	}
	var parsedSensitiveWords []string
	hasSensitiveWordsUpdate := false
	sensitiveField := "sensitiveWords"
	if in.SensitiveWordsText != nil {
		sensitiveField = "sensitiveWordsText"
		parsedSensitiveWords = normalizeKeywordList(strings.Split(*in.SensitiveWordsText, ","), false)
		hasSensitiveWordsUpdate = true
	} else if in.SensitiveWords != nil {
		parsedSensitiveWords = normalizeKeywordList(in.SensitiveWords, false)
		hasSensitiveWordsUpdate = true
	}
	if hasSensitiveWordsUpdate {
		for _, wItem := range parsedSensitiveWords {
			if len(wItem) > 64 {
				fe.Add(sensitiveField, "单条日志脱敏词长度不能超过 64 个字符")
				break
			}
		}
	}
	if in.AuditRetentionDays != nil {
		if err := auditpkg.ValidateAuditRetentionDays(*in.AuditRetentionDays); err != nil {
			fe.Add("auditRetentionDays", safeAuditRetentionDaysError(*in.AuditRetentionDays))
		}
	}
	if fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}
	cur, err := s.loadSecuritySettingsView(r.Context())
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	strict := cur.OutboundStrict
	if in.OutboundStrict != nil {
		strict = *in.OutboundStrict
	}
	allowlist := cur.OutboundAllowlist
	if hasAllowlistUpdate {
		allowlist = parsedAllowlist
	}
	if allowlist == nil {
		allowlist = []string{}
	}
	sensitiveWords := cur.SensitiveWords
	if hasSensitiveWordsUpdate {
		sensitiveWords = parsedSensitiveWords
	}
	if len(sensitiveWords) == 0 {
		sensitiveWords = append([]string(nil), httpx.DefaultSensitiveLogWords...)
	}
	for _, wItem := range sensitiveWords {
		if len(wItem) > 64 {
			httpx.FailField(w, sensitiveField, "单条日志脱敏词长度不能超过 64 个字符")
			return
		}
	}

	auditDays := cur.AuditRetentionDays
	if auditDays < auditpkg.MinAuditRetentionDays {
		auditDays = auditpkg.DefaultAuditRetentionDays
	}
	if in.AuditRetentionDays != nil {
		auditDays = *in.AuditRetentionDays
	}

	strictRaw, _ := json.Marshal(strict)
	allowRaw, _ := json.Marshal(allowlist)
	sensitiveRaw, _ := json.Marshal(sensitiveWords)
	auditDaysRaw, _ := json.Marshal(auditDays)

	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()

	for _, kv := range []struct {
		key string
		val []byte
	}{
		{SettingOutboundStrict, strictRaw},
		{SettingOutboundAllowlist, allowRaw},
		{SettingSensitiveWords, sensitiveRaw},
		{SettingAuditRetentionDays, auditDaysRaw},
	} {
		if _, err := tx.ExecContext(r.Context(), `
INSERT INTO system_settings (key, category, value, updated_by, updated_at)
VALUES ($1, 'security', $2::jsonb, $3, now())
ON CONFLICT (key) DO UPDATE SET value=EXCLUDED.value, updated_by=EXCLUDED.updated_by, updated_at=now()`,
			kv.key, kv.val, actor.ID); err != nil {
			httpx.InternalError(w, err)
			return
		}
	}

	if err := auditpkg.RecordPlatform(r.Context(), tx, auditpkg.Event{
		ActorType:    "user",
		ActorID:      actor.ID,
		ActorName:    actor.Name,
		Action:       "system.settings.security.update",
		ResourceType: "system_settings",
		ResourceID:   "security",
		Outcome:      "success",
		Detail: map[string]any{
			"outboundStrict":     strict,
			"outboundAllowlist":  allowlist,
			"sensitiveWords":     sensitiveWords,
			"auditRetentionDays": auditDays,
		},
	}); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	InvalidateOutboundPolicyCache(s.DB)
	httpx.SetSensitiveLogWords(sensitiveWords)
	_, _ = s.DB.ExecContext(r.Context(), `SELECT pg_notify('hiops_security_settings', 'updated')`)

	updated, err := s.loadSecuritySettingsView(r.Context())
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, 200, updated)
}

func (s *Service) readRetentionSettings(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.IAM.Actor(w, r); !ok {
		return
	}
	policy, err := retention.LoadPolicy(r.Context(), s.DB)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, 200, policy)
}

func (s *Service) updateRetentionSettings(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.IAM.Actor(w, r)
	if !ok {
		return
	}
	var in EnvRetentionSettingsInput
	if !httpx.Decode(w, r, &in) {
		return
	}
	var fe httpx.FieldErrors
	if in.AuditRetentionDays != nil {
		if err := auditpkg.ValidateAuditRetentionDays(*in.AuditRetentionDays); err != nil {
			fe.Add("auditRetentionDays", safeAuditRetentionDaysError(*in.AuditRetentionDays))
		}
	}
	checkDays := func(field, label string, ptr *int) {
		if ptr != nil && (*ptr < retention.MinRetentionDays || *ptr > retention.MaxRetentionDays) {
			fe.Add(field, fmt.Sprintf("%s须介于 %d 与 %d 天之间", label, retention.MinRetentionDays, retention.MaxRetentionDays))
		}
	}
	checkDays("executionLogDays", "执行日志保留天数", in.ExecutionLogDays)
	checkDays("gatewayCallDays", "接口调用记录保留天数", in.GatewayCallDays)
	checkDays("checkRunDays", "服务检查运行记录保留天数", in.CheckRunDays)
	checkDays("webhookDeliveryDays", "审批 Webhook 投递记录保留天数", in.WebhookDeliveryDays)
	checkDays("inventorySnapshotDays", "资产采集快照保留天数", in.InventorySnapshotDays)
	if in.ManualUploadTimeoutHours != nil && (*in.ManualUploadTimeoutHours < retention.MinManualUploadTimeoutHours || *in.ManualUploadTimeoutHours > retention.MaxManualUploadTimeoutHours) {
		fe.Add("manualUploadTimeoutHours", fmt.Sprintf("手工上传未完成分片超时须介于 %d 与 %d 小时之间", retention.MinManualUploadTimeoutHours, retention.MaxManualUploadTimeoutHours))
	}
	checkDays("notificationDays", "站内通知保留天数", in.NotificationDays)
	if fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}
	patch := retention.PolicyPatch{
		AuditRetentionDays:       in.AuditRetentionDays,
		ExecutionLogDays:         in.ExecutionLogDays,
		GatewayCallDays:          in.GatewayCallDays,
		CheckRunDays:             in.CheckRunDays,
		WebhookDeliveryDays:      in.WebhookDeliveryDays,
		InventorySnapshotDays:    in.InventorySnapshotDays,
		ManualUploadTimeoutHours: in.ManualUploadTimeoutHours,
		NotificationDays:         in.NotificationDays,
	}
	cur, err := retention.LoadPolicy(r.Context(), s.DB)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	next, err := retention.ApplyPatch(cur, patch)
	if err != nil {
		var ve *retention.ValidationError
		if errors.As(err, &ve) {
			msg := strings.TrimSpace(ve.Message)
			if msg == "" {
				msg = "数据保留策略参数无效"
			}
			httpx.Fail(w, 422, msg)
			return
		}
		httpx.InternalError(w, err)
		return
	}
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	if err := retention.SavePolicyTx(r.Context(), tx, actor.ID, actor.Name, next); err != nil {
		var ve *retention.ValidationError
		if errors.As(err, &ve) {
			msg := strings.TrimSpace(ve.Message)
			if msg == "" {
				msg = "数据保留策略参数无效"
			}
			httpx.Fail(w, 422, msg)
			return
		}
		httpx.InternalError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	updated, err := retention.LoadPolicy(r.Context(), s.DB)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, 200, updated)
}
