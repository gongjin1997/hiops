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

const (
	SettingOutboundStrict    = "security.outbound_strict"
	SettingOutboundAllowlist = "security.outbound_allowlist"
	SettingSensitiveWords    = "security.sensitive_words"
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
	SensitiveWords     []string `json:"sensitiveWords" label:"日志脱敏关键词列表"`
	AuditRetentionDays *int     `json:"auditRetentionDays,omitempty" label:"审计日志保留天数" minimum:"180" maximum:"36500"`
}

type SystemSettingsView struct {
	Site      SiteSettingsView     `json:"site" label:"现场设置"`
	Security  SecuritySettingsView `json:"security" label:"安全策略"`
	Runtime   RuntimeSettingsView  `json:"runtime" label:"运行设置"`
	Retention retention.Policy     `json:"retention" label:"业务数据保留策略"`
}

func (s *Service) registerSystemSettings(m *http.ServeMux) {
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Method: "GET", Pattern: "/system/settings", Permission: perm.PermSystemIntegrationRead, Scope: httpx.ScopePlatform, Summary: "获取平台全部系统设置", Response: SystemSettingsView{}}, s.readAllSystemSettings)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Method: "PUT", Pattern: "/system/settings/security", Permission: perm.PermSystemIntegrationWrite, Scope: httpx.ScopePlatform, Summary: "保存平台安全设置", Request: SecuritySettingsInput{}, Response: SecuritySettingsView{}}, s.updateSecuritySettings)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Method: "GET", Pattern: "/system/settings/runtime", Permission: perm.PermSystemIntegrationRead, Scope: httpx.ScopePlatform, Summary: "获取平台运行参数设置", Response: RuntimeSettingsView{}}, s.readRuntimeSettings)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Method: "PUT", Pattern: "/system/settings/runtime", Permission: perm.PermSystemIntegrationWrite, Scope: httpx.ScopePlatform, Summary: "保存平台运行参数设置", Request: RuntimeSettingsInput{}, Response: RuntimeSettingsView{}}, s.updateRuntimeSettings)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Method: "PUT", Pattern: "/system/settings/retention", Permission: perm.PermSystemIntegrationWrite, Scope: httpx.ScopePlatform, Summary: "保存平台数据保留策略设置", Request: retention.PolicyPatch{}, Response: retention.Policy{}}, s.updateRetentionSettings)
	s.registerSiteSettingsRoutes(m)
}

var outboundClientCaches sync.Map // map[*sql.DB]*outbound.Cache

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
		return raw.Compile()
	}, 5*time.Second)
	actual, _ := outboundClientCaches.LoadOrStore(db, c)
	return actual.(*outbound.Cache)
}

// InvalidateOutboundPolicyCache marks the cached outbound policy for db stale so the
// next outbound check reloads immediately.
func InvalidateOutboundPolicyCache(db *sql.DB) {
	if db == nil {
		return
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
				view.SensitiveWords = normalizeKeywordList(words)
			}
		case retention.SettingAuditRetentionDays:
			var days int
			if json.Unmarshal(raw, &days) == nil && auditpkg.ValidateAuditRetentionDays(days) == nil {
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
	rtView, err := ReadRuntimeSettings(r.Context(), s.DB)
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
	httpx.WriteJSON(w, 200, SystemSettingsView{
		Site: siteView, Security: sec, Runtime: rtView, Retention: ret,
	})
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
	allowlist := make([]string, 0, len(in.OutboundAllowlist))
	seen := make(map[string]bool, len(in.OutboundAllowlist))
	for _, item := range in.OutboundAllowlist {
		entry := strings.TrimSpace(item)
		if entry == "" || seen[entry] {
			continue
		}
		if err := outbound.ValidateOutboundAllowlistEntry(entry); err != nil {
			fe.Add("outboundAllowlist", safeOutboundAllowlistError(entry))
			break
		}
		seen[entry] = true
		allowlist = append(allowlist, entry)
	}
	sensitiveWords := normalizeKeywordList(in.SensitiveWords)
	for _, word := range sensitiveWords {
		if len(word) > 64 {
			fe.Add("sensitiveWords", "单条日志脱敏词长度不能超过 64 个字符")
			break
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
	if in.OutboundAllowlist == nil {
		allowlist = cur.OutboundAllowlist
	}
	if in.SensitiveWords == nil {
		sensitiveWords = cur.SensitiveWords
	}
	if len(sensitiveWords) == 0 {
		sensitiveWords = append([]string(nil), httpx.DefaultSensitiveLogWords...)
	}
	for _, wItem := range sensitiveWords {
		if len(wItem) > 64 {
			httpx.FailField(w, "sensitiveWords", "单条日志脱敏词长度不能超过 64 个字符")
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
		{retention.SettingAuditRetentionDays, auditDaysRaw},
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

func (s *Service) updateRetentionSettings(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.IAM.Actor(w, r)
	if !ok {
		return
	}
	var in retention.PolicyPatch
	if !httpx.Decode(w, r, &in) {
		return
	}
	var fe httpx.FieldErrors
	checkDays := func(field, label string, ptr *int) {
		if ptr == nil {
			return
		}
		if message := retention.DaysError(label, *ptr); message != "" {
			fe.Add(field, message)
		}
	}
	checkDays("executionLogDays", "执行日志保留天数", in.ExecutionLogDays)
	checkDays("gatewayCallDays", "接口调用记录保留天数", in.GatewayCallDays)
	checkDays("checkRunDays", "服务检查运行记录保留天数", in.CheckRunDays)
	checkDays("webhookDeliveryDays", "通知投递记录保留天数", in.WebhookDeliveryDays)
	if fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	if err := retention.SavePolicyTx(r.Context(), tx, actor.ID, actor.Name, in); err != nil {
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
