package environment

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	auditpkg "hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
)

const SettingExternalURL = "server.external_url"

// RuntimeSettingsView describes platform runtime settings maintained in system_settings
// (系统管理 › 集成配置 › 运行与保留, 页面设计「集成配置」).
type RuntimeSettingsView struct {
	ExternalURL string     `json:"externalUrl"`
	UpdatedBy   string     `json:"updatedBy,omitempty"`
	UpdatedAt   *time.Time `json:"updatedAt,omitempty"`
}

// RuntimeSettingsInput is the partial-update payload for PUT /api/v1/system/settings/runtime.
type RuntimeSettingsInput struct {
	ExternalURL *string `json:"externalUrl,omitempty" label:"平台对外地址"`
}

// ReadSensitiveLogWords loads configured sensitive log words from system_settings,
// falling back to httpx.DefaultSensitiveLogWords when unset.
func ReadSensitiveLogWords(ctx context.Context, db *sql.DB) []string {
	if db == nil {
		return append([]string(nil), httpx.DefaultSensitiveLogWords...)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var raw []byte
	if err := db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key = $1`, SettingSensitiveWords).Scan(&raw); err != nil {
		return append([]string(nil), httpx.DefaultSensitiveLogWords...)
	}
	var words []string
	if json.Unmarshal(raw, &words) != nil || len(words) == 0 {
		return append([]string(nil), httpx.DefaultSensitiveLogWords...)
	}
	return normalizeKeywordList(words)
}

// ReadRuntimeSettings loads the runtime settings from system_settings.
func ReadRuntimeSettings(ctx context.Context, db *sql.DB) (RuntimeSettingsView, error) {
	var view RuntimeSettingsView
	if db == nil {
		return view, nil
	}
	var raw []byte
	var at time.Time
	err := db.QueryRowContext(ctx, `SELECT value, updated_by, updated_at FROM system_settings WHERE key = $1`, SettingExternalURL).Scan(&raw, &view.UpdatedBy, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return view, nil
	}
	if err != nil {
		return view, err
	}
	view.UpdatedAt = &at
	if json.Unmarshal(raw, &view.ExternalURL) == nil {
		view.ExternalURL = strings.TrimSpace(view.ExternalURL)
	}
	return view, nil
}

// ReadExternalURL returns the live server.external_url setting from system_settings.
func ReadExternalURL(ctx context.Context, db *sql.DB) string {
	if db == nil {
		return ""
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var raw []byte
	if err := db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key = $1`, SettingExternalURL).Scan(&raw); err != nil {
		return ""
	}
	var ext string
	if json.Unmarshal(raw, &ext) != nil {
		return ""
	}
	return strings.TrimSpace(ext)
}

// SyncRuntimeSettingsFromDB loads the log redaction words from system_settings on startup.
func SyncRuntimeSettingsFromDB(ctx context.Context, db *sql.DB) {
	if db == nil {
		return
	}
	httpx.SetSensitiveLogWords(ReadSensitiveLogWords(ctx, db))
}

// RuntimeSettingsRefreshInterval is how often each process re-reads live settings, so a
// change saved by the API process reaches separately deployed workers and the other way round.
const RuntimeSettingsRefreshInterval = 30 * time.Second

// RunRuntimeSettingsRefresh re-reads log redaction words every interval until ctx ends. A failed read keeps the values already in effect, so a brief
// database outage never drops configured words back to the defaults.
func RunRuntimeSettingsRefresh(ctx context.Context, db *sql.DB, interval time.Duration) {
	if db == nil {
		return
	}
	if interval <= 0 {
		interval = RuntimeSettingsRefreshInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_ = RefreshRuntimeSettings(ctx, db)
		}
	}
}

// RefreshRuntimeSettings applies the stored log redaction words to this process. It
// changes nothing and returns the error when the read fails.
func RefreshRuntimeSettings(ctx context.Context, db *sql.DB) error {
	var raw []byte
	err := db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key = $1`, SettingSensitiveWords).Scan(&raw)
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	words := httpx.DefaultSensitiveLogWords
	var stored []string
	if err == nil && json.Unmarshal(raw, &stored) == nil && len(stored) > 0 {
		words = normalizeKeywordList(stored)
	}
	httpx.SetSensitiveLogWords(append([]string(nil), words...))
	return nil
}

func (s *Service) readRuntimeSettings(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.IAM.Actor(w, r); !ok {
		return
	}
	view, err := ReadRuntimeSettings(r.Context(), s.DB)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, 200, view)
}

func (s *Service) updateRuntimeSettings(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.IAM.Actor(w, r)
	if !ok {
		return
	}
	var in RuntimeSettingsInput
	if !httpx.Decode(w, r, &in) {
		return
	}
	var fe httpx.FieldErrors
	var extURL string
	if in.ExternalURL != nil {
		extURL = strings.TrimSpace(*in.ExternalURL)
		if extURL != "" {
			u, err := url.Parse(extURL)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || strings.TrimSpace(u.Host) == "" {
				fe.Add("externalUrl", "平台对外地址必须为空或合法的 http/https 地址")
			}
		}
	}
	if fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}
	if in.ExternalURL == nil {
		s.readRuntimeSettings(w, r)
		return
	}

	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()

	raw, _ := json.Marshal(extURL)
	if _, err := tx.ExecContext(r.Context(), `
INSERT INTO system_settings (key, category, value, updated_by, updated_at)
VALUES ($1, 'runtime', $2::jsonb, $3, now())
ON CONFLICT (key) DO UPDATE SET value=EXCLUDED.value, updated_by=EXCLUDED.updated_by, updated_at=now()`,
		SettingExternalURL, raw, actor.ID); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err := auditpkg.RecordPlatform(r.Context(), tx, auditpkg.Event{
		ActorType:    "user",
		ActorID:      actor.ID,
		ActorName:    actor.Name,
		Action:       "system.settings.runtime.update",
		ResourceType: "system_settings",
		ResourceID:   "runtime",
		Outcome:      "success",
		Detail:       map[string]any{"externalUrl": extURL},
	}); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	updated, err := ReadRuntimeSettings(r.Context(), s.DB)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, 200, updated)
}

func normalizeKeywordList(items []string) []string {
	out := make([]string, 0, len(items))
	seen := make(map[string]bool, len(items))
	for _, raw := range items {
		v := strings.TrimSpace(raw)
		if v == "" {
			continue
		}
		key := strings.ToLower(v)
		if !seen[key] {
			seen[key] = true
			out = append(out, v)
		}
	}
	return out
}

const (
	SettingSiteName     = "site.name"
	SettingSiteTimezone = "site.timezone"
	DefaultSiteTimezone = "Asia/Shanghai"
)

// SiteSettingsView describes platform-level site metadata (P5-24 G06).
type SiteSettingsView struct {
	Name       string     `json:"name" label:"现场名称"`
	Timezone   string     `json:"timezone" label:"现场时区"`
	Configured bool       `json:"configured" label:"是否已填写"`
	UpdatedBy  string     `json:"updatedBy,omitempty" label:"更新人"`
	UpdatedAt  *time.Time `json:"updatedAt,omitempty" label:"更新时间"`
}

// SiteSettingsInput updates platform-level site name and timezone (P5-24 G06).
type SiteSettingsInput struct {
	Name     string `json:"name" label:"现场名称" required:"true" minLength:"1" maxLength:"128"`
	Timezone string `json:"timezone" label:"现场时区" required:"true" maxLength:"64"`
}

// BootstrapSiteInfo is the site payload returned inside GET /api/v1/bootstrap (P5-24 G06, D28).
type BootstrapSiteInfo struct {
	Name     string `json:"name"`
	Timezone string `json:"timezone"`
	Version  string `json:"version"`
}

func (s *Service) registerSiteSettingsRoutes(m *http.ServeMux) {
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{
		Method:     http.MethodGet,
		Pattern:    "/system/settings/site",
		Permission: perm.PermSystemIntegrationRead,
		Scope:      httpx.ScopePlatform,
		Tag:        "system",
		Summary:    "获取现场名称与时区设置",
		Response:   SiteSettingsView{},
	}, s.readSiteSettings)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{
		Method:     http.MethodPut,
		Pattern:    "/system/settings/site",
		Permission: perm.PermSystemIntegrationWrite,
		Scope:      httpx.ScopePlatform,
		Tag:        "system",
		Summary:    "保存现场名称与时区设置",
		Request:    SiteSettingsInput{},
		Response:   SiteSettingsView{},
	}, s.updateSiteSettings)
}

// LoadSiteSettings reads platform site name and timezone from system_settings (read-only, defaults to Asia/Shanghai).
func LoadSiteSettings(ctx context.Context, db *sql.DB) (SiteSettingsView, error) {
	view := SiteSettingsView{
		Timezone: DefaultSiteTimezone,
	}
	if db == nil {
		return view, nil
	}
	rows, err := db.QueryContext(ctx, `SELECT key, value, updated_by, updated_at FROM system_settings WHERE category='site' ORDER BY key`)
	if err != nil {
		// Fresh bootstrap before migrations or missing table returns safe defaults.
		return view, nil
	}
	defer rows.Close()
	for rows.Next() {
		var key, by string
		var raw []byte
		var at time.Time
		if err := rows.Scan(&key, &raw, &by, &at); err != nil {
			return view, err
		}
		var val string
		_ = json.Unmarshal(raw, &val)
		switch key {
		case SettingSiteName:
			view.Name = strings.TrimSpace(val)
		case SettingSiteTimezone:
			if tz := strings.TrimSpace(val); tz != "" {
				view.Timezone = tz
			}
		}
		if view.UpdatedAt == nil || at.After(*view.UpdatedAt) {
			t := at
			view.UpdatedAt = &t
			view.UpdatedBy = by
		}
	}
	view.Configured = view.Name != "" && view.Timezone != ""
	return view, rows.Err()
}

// QuerySiteLocation 保证总览和执行列表按同一时区划分自然日。
// 用户显式指定的无效时区返回 400，站点设置损坏时沿用默认时区。
func QuerySiteLocation(w http.ResponseWriter, r *http.Request, db *sql.DB) (*time.Location, bool) {
	if zone := r.URL.Query().Get("timezone"); zone != "" {
		if len(zone) <= 128 {
			if loc, err := time.LoadLocation(zone); err == nil {
				return loc, true
			}
		}
		httpx.Fail(w, http.StatusBadRequest, "时区无效")
		return nil, false
	}
	site, err := LoadSiteSettings(r.Context(), db)
	if err != nil {
		httpx.ReadError(w, r, err)
		return nil, false
	}
	if len(site.Timezone) <= 128 {
		if loc, err := time.LoadLocation(site.Timezone); err == nil {
			return loc, true
		}
	}
	loc, err := time.LoadLocation(DefaultSiteTimezone)
	if err != nil {
		httpx.ReadError(w, r, err)
		return nil, false
	}
	return loc, true
}

func (s *Service) readSiteSettings(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.IAM.Actor(w, r); !ok {
		return
	}
	view, err := LoadSiteSettings(r.Context(), s.DB)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, view)
}

func (s *Service) updateSiteSettings(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.IAM.AccountAdmin(w, r)
	if !ok {
		return
	}
	var in SiteSettingsInput
	if !httpx.DecodeLimit(w, r, &in, 32<<10) {
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	in.Timezone = strings.TrimSpace(in.Timezone)
	var fe httpx.FieldErrors
	if in.Name == "" {
		fe.Add("name", "现场名称不能为空")
	} else if utf8.RuneCountInString(in.Name) > 128 {
		fe.Add("name", "现场名称不能超过 128 个字符")
	}
	if in.Timezone == "" {
		fe.Add("timezone", "请选择现场时区")
	} else if _, err := time.LoadLocation(in.Timezone); err != nil {
		fe.Add("timezone", "不支持的时区标识")
	}
	if fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}

	ctx := r.Context()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()

	for _, kv := range []struct {
		key string
		val string
	}{
		{SettingSiteName, in.Name},
		{SettingSiteTimezone, in.Timezone},
	} {
		raw, _ := json.Marshal(kv.val)
		if _, err := tx.ExecContext(ctx, `INSERT INTO system_settings(key, category, value, updated_by, updated_at)
 VALUES($1, 'site', $2::jsonb, $3, now())
 ON CONFLICT (key) DO UPDATE SET category='site', value=EXCLUDED.value, updated_by=EXCLUDED.updated_by, updated_at=now()`,
			kv.key, string(raw), actor.ID); err != nil {
			httpx.InternalError(w, err)
			return
		}
	}
	if err := auditpkg.RecordPlatform(ctx, tx, auditpkg.Event{
		ActorType:    actor.SubjectType,
		ActorID:      actor.ID,
		ActorName:    actor.Name,
		Action:       "system.settings.site.update",
		ResourceType: "system.settings.site",
		ResourceID:   "site",
		Outcome:      "success",
		Detail:       map[string]any{"name": in.Name, "timezone": in.Timezone},
	}); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	view, err := LoadSiteSettings(ctx, s.DB)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, view)
}

// BuildBootstrapSiteInfo returns the G06 site summary embedded in GET /api/v1/bootstrap (D28).
func BuildBootstrapSiteInfo(ctx context.Context, db *sql.DB, version string, _ bool) BootstrapSiteInfo {
	siteView, _ := LoadSiteSettings(ctx, db)
	info := BootstrapSiteInfo{
		Name:     siteView.Name,
		Timezone: siteView.Timezone,
		Version:  version,
	}
	if info.Timezone == "" {
		info.Timezone = DefaultSiteTimezone
	}
	return info
}
