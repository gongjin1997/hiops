package environment

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	auditpkg "hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/node/salt"
)

const (
	SettingSaltErrorKeywords      = "exec.salt_error_keywords"
	SettingExternalURL            = "server.external_url"
	SettingParameterArchiveMonths = "delivery.parameter_archive_months"
	SettingManualUpload           = "software.manual_upload"
	SettingMaintenanceTimezone    = "maintenance.timezone"
	SettingOperationLogDays       = "audit.operation_log_days"

	DefaultMaintenanceTimezone    = "Asia/Shanghai"
	DefaultOperationLogDays       = 90
	DefaultParameterArchiveMonths = 0
	MaxOperationLogDays           = 36500
	MaxParameterArchiveMonths     = 1200
)

// SaltSettingsView describes the live Salt runtime settings maintained in system_settings
// (系统管理 › 集成配置 › Salt).
type SaltSettingsView struct {
	ErrorKeywords []string   `json:"errorKeywords"`
	UpdatedBy     string     `json:"updatedBy,omitempty"`
	UpdatedAt     *time.Time `json:"updatedAt,omitempty"`
}

// SaltSettingsInput is the request payload for PUT /api/v1/system/settings/salt.
type SaltSettingsInput struct {
	ErrorKeywords     []string `json:"errorKeywords"`
	ErrorKeywordsText *string  `json:"errorKeywordsText,omitempty"`
}

// RuntimeSettingsView describes platform runtime settings maintained in system_settings
// (系统管理 › 集成配置 › 运行与保留, DESIGN.md 7.10).
type RuntimeSettingsView struct {
	ExternalURL            string     `json:"externalUrl"`
	ParameterArchiveMonths int        `json:"parameterArchiveMonths"`
	ManualUpload           bool       `json:"manualUpload"`
	MaintenanceTimezone    string     `json:"maintenanceTimezone"`
	OperationLogDays       int        `json:"operationLogDays"`
	UpdatedBy              string     `json:"updatedBy,omitempty"`
	UpdatedAt              *time.Time `json:"updatedAt,omitempty"`
}

// RuntimeSettingsInput is the partial-update payload for PUT /api/v1/system/settings/runtime.
type RuntimeSettingsInput struct {
	ExternalURL            *string `json:"externalUrl,omitempty"`
	ParameterArchiveMonths *int    `json:"parameterArchiveMonths,omitempty"`
	ManualUpload           *bool   `json:"manualUpload,omitempty"`
	MaintenanceTimezone    *string `json:"maintenanceTimezone,omitempty"`
	OperationLogDays       *int    `json:"operationLogDays,omitempty"`
}

// RuntimeSettingsPresence tracks which runtime keys have explicit DB rows.
type RuntimeSettingsPresence struct {
	ExternalURL            bool
	ParameterArchiveMonths bool
	ManualUpload           bool
	MaintenanceTimezone    bool
	OperationLogDays       bool
}

func defaultRuntimeSettings() RuntimeSettingsView {
	return RuntimeSettingsView{
		ExternalURL:            "",
		ParameterArchiveMonths: DefaultParameterArchiveMonths,
		ManualUpload:           false,
		MaintenanceTimezone:    DefaultMaintenanceTimezone,
		OperationLogDays:       DefaultOperationLogDays,
	}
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
	return normalizeKeywordList(words, false)
}

// ReadSaltErrorKeywords loads configured Salt error keywords from system_settings,
// falling back to salt.DefaultSaltErrorKeywords when unset.
func ReadSaltErrorKeywords(ctx context.Context, db *sql.DB) []string {
	if db == nil {
		return append([]string(nil), salt.DefaultSaltErrorKeywords...)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var raw []byte
	if err := db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key = $1`, SettingSaltErrorKeywords).Scan(&raw); err != nil {
		return append([]string(nil), salt.DefaultSaltErrorKeywords...)
	}
	var words []string
	if json.Unmarshal(raw, &words) != nil || len(words) == 0 {
		return append([]string(nil), salt.DefaultSaltErrorKeywords...)
	}
	return normalizeKeywordList(words, true)
}

// ReadRuntimeSettings loads runtime settings and key presence flags from system_settings.
func ReadRuntimeSettings(ctx context.Context, db *sql.DB) (RuntimeSettingsView, RuntimeSettingsPresence, error) {
	view := defaultRuntimeSettings()
	var presence RuntimeSettingsPresence
	if db == nil {
		return view, presence, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	rows, err := db.QueryContext(ctx, `SELECT key, value, updated_by, updated_at
FROM system_settings
WHERE key IN ($1,$2,$3,$4,$5)
ORDER BY key`,
		SettingExternalURL,
		SettingParameterArchiveMonths,
		SettingManualUpload,
		SettingMaintenanceTimezone,
		SettingOperationLogDays,
	)
	if err != nil {
		return view, presence, err
	}
	defer rows.Close()
	for rows.Next() {
		var key, by string
		var raw []byte
		var at time.Time
		if err := rows.Scan(&key, &raw, &by, &at); err != nil {
			return view, presence, err
		}
		switch key {
		case SettingExternalURL:
			var s string
			if json.Unmarshal(raw, &s) == nil {
				view.ExternalURL = strings.TrimSpace(s)
				presence.ExternalURL = true
			}
		case SettingParameterArchiveMonths:
			var n int
			if json.Unmarshal(raw, &n) == nil && n >= 0 && n <= MaxParameterArchiveMonths {
				view.ParameterArchiveMonths = n
				presence.ParameterArchiveMonths = true
			}
		case SettingManualUpload:
			var b bool
			if json.Unmarshal(raw, &b) == nil {
				view.ManualUpload = b
				presence.ManualUpload = true
			}
		case SettingMaintenanceTimezone:
			var tz string
			if json.Unmarshal(raw, &tz) == nil {
				tz = strings.TrimSpace(tz)
				if tz != "" {
					if _, err := time.LoadLocation(tz); err == nil {
						view.MaintenanceTimezone = tz
						presence.MaintenanceTimezone = true
					}
				}
			}
		case SettingOperationLogDays:
			var n int
			if json.Unmarshal(raw, &n) == nil && n >= 0 && n <= MaxOperationLogDays {
				view.OperationLogDays = n
				presence.OperationLogDays = true
			}
		}
		if view.UpdatedAt == nil || at.After(*view.UpdatedAt) {
			t := at
			view.UpdatedAt = &t
			view.UpdatedBy = by
		}
	}
	return view, presence, rows.Err()
}

// ReadManualUploadEnabled returns the live software.manual_upload setting and whether it was
// explicitly persisted in system_settings.
func ReadManualUploadEnabled(ctx context.Context, db *sql.DB) (bool, bool) {
	if db == nil {
		return false, false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var raw []byte
	if err := db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key = $1`, SettingManualUpload).Scan(&raw); err != nil {
		return false, false
	}
	var enabled bool
	if json.Unmarshal(raw, &enabled) != nil {
		return false, false
	}
	return enabled, true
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

// SyncRuntimeSettingsFromDB synchronizes process-wide live settings (log redaction words
// and Salt error keywords) from system_settings on startup.
func SyncRuntimeSettingsFromDB(ctx context.Context, db *sql.DB) {
	if db == nil {
		return
	}
	words := ReadSensitiveLogWords(ctx, db)
	httpx.SetSensitiveLogWords(words)
	saltKeywords := ReadSaltErrorKeywords(ctx, db)
	salt.ConfigureSaltErrorKeywords(strings.Join(saltKeywords, ","))
}

func (s *Service) loadSaltSettingsView(ctx context.Context) (SaltSettingsView, error) {
	view := SaltSettingsView{
		ErrorKeywords: append([]string(nil), salt.DefaultSaltErrorKeywords...),
	}
	var raw []byte
	var by string
	var at time.Time
	err := s.DB.QueryRowContext(ctx, `SELECT value, updated_by, updated_at FROM system_settings WHERE key = $1`, SettingSaltErrorKeywords).Scan(&raw, &by, &at)
	if err == sql.ErrNoRows {
		return view, nil
	}
	if err != nil {
		return view, err
	}
	var words []string
	if json.Unmarshal(raw, &words) == nil && len(words) > 0 {
		view.ErrorKeywords = normalizeKeywordList(words, true)
	}
	view.UpdatedBy = by
	t := at
	view.UpdatedAt = &t
	return view, nil
}

func (s *Service) readSaltSettings(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.IAM.Actor(w, r); !ok {
		return
	}
	view, err := s.loadSaltSettingsView(r.Context())
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, 200, view)
}

func (s *Service) updateSaltSettings(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.IAM.Actor(w, r)
	if !ok {
		return
	}
	var in SaltSettingsInput
	if !httpx.Decode(w, r, &in) {
		return
	}
	var keywords []string
	if in.ErrorKeywordsText != nil {
		keywords = normalizeKeywordList(strings.Split(*in.ErrorKeywordsText, ","), true)
	} else if in.ErrorKeywords != nil {
		keywords = normalizeKeywordList(in.ErrorKeywords, true)
	} else {
		cur, err := s.loadSaltSettingsView(r.Context())
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		keywords = cur.ErrorKeywords
	}
	if len(keywords) == 0 {
		keywords = append([]string(nil), salt.DefaultSaltErrorKeywords...)
	}
	for _, kw := range keywords {
		if len(kw) > 128 {
			httpx.Fail(w, 422, "单条 Salt 错误关键字长度不能超过 128 个字符")
			return
		}
	}
	raw, _ := json.Marshal(keywords)
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(r.Context(), `
INSERT INTO system_settings (key, category, value, updated_by, updated_at)
VALUES ($1, 'salt', $2::jsonb, $3, now())
ON CONFLICT (key) DO UPDATE SET value=EXCLUDED.value, updated_by=EXCLUDED.updated_by, updated_at=now()`,
		SettingSaltErrorKeywords, raw, actor.ID); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err := auditpkg.RecordPlatform(r.Context(), tx, auditpkg.Event{
		ActorType:    "user",
		ActorID:      actor.ID,
		ActorName:    actor.Name,
		Action:       "system.settings.salt.update",
		ResourceType: "system_settings",
		ResourceID:   "salt",
		Outcome:      "success",
		Detail: map[string]any{
			"errorKeywords": keywords,
		},
	}); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	salt.ConfigureSaltErrorKeywords(strings.Join(keywords, ","))
	updated, err := s.loadSaltSettingsView(r.Context())
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, 200, updated)
}

func (s *Service) readRuntimeSettings(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.IAM.Actor(w, r); !ok {
		return
	}
	view, _, err := ReadRuntimeSettings(r.Context(), s.DB)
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
	cur, _, err := ReadRuntimeSettings(r.Context(), s.DB)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	next := cur
	if in.ExternalURL != nil {
		ext := strings.TrimSpace(*in.ExternalURL)
		if ext != "" {
			u, err := url.Parse(ext)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || strings.TrimSpace(u.Host) == "" {
				httpx.Fail(w, 422, "平台对外地址必须为空或合法的 http/https 地址")
				return
			}
		}
		next.ExternalURL = ext
	}
	if in.ParameterArchiveMonths != nil {
		if *in.ParameterArchiveMonths < 0 || *in.ParameterArchiveMonths > MaxParameterArchiveMonths {
			httpx.Fail(w, 422, "工程参数归档月数须介于 0 与 1200 之间")
			return
		}
		next.ParameterArchiveMonths = *in.ParameterArchiveMonths
	}
	if in.ManualUpload != nil {
		next.ManualUpload = *in.ManualUpload
	}
	if in.MaintenanceTimezone != nil {
		tz := strings.TrimSpace(*in.MaintenanceTimezone)
		if tz == "" {
			tz = DefaultMaintenanceTimezone
		}
		if _, err := time.LoadLocation(tz); err != nil {
			httpx.Fail(w, 422, "定时维护时区无效："+tz)
			return
		}
		next.MaintenanceTimezone = tz
	}
	if in.OperationLogDays != nil {
		if *in.OperationLogDays < 0 || *in.OperationLogDays > MaxOperationLogDays {
			httpx.Fail(w, 422, "历史操作日志保留天数须介于 0 与 36500 之间")
			return
		}
		next.OperationLogDays = *in.OperationLogDays
	}

	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()

	for _, kv := range []struct {
		key string
		val any
	}{
		{SettingExternalURL, next.ExternalURL},
		{SettingParameterArchiveMonths, next.ParameterArchiveMonths},
		{SettingManualUpload, next.ManualUpload},
		{SettingMaintenanceTimezone, next.MaintenanceTimezone},
		{SettingOperationLogDays, next.OperationLogDays},
	} {
		raw, _ := json.Marshal(kv.val)
		if _, err := tx.ExecContext(r.Context(), `
INSERT INTO system_settings (key, category, value, updated_by, updated_at)
VALUES ($1, 'runtime', $2::jsonb, $3, now())
ON CONFLICT (key) DO UPDATE SET value=EXCLUDED.value, updated_by=EXCLUDED.updated_by, updated_at=now()`,
			kv.key, raw, actor.ID); err != nil {
			httpx.InternalError(w, err)
			return
		}
	}
	if err := auditpkg.RecordPlatform(r.Context(), tx, auditpkg.Event{
		ActorType:    "user",
		ActorID:      actor.ID,
		ActorName:    actor.Name,
		Action:       "system.settings.runtime.update",
		ResourceType: "system_settings",
		ResourceID:   "runtime",
		Outcome:      "success",
		Detail: map[string]any{
			"externalUrl":            next.ExternalURL,
			"parameterArchiveMonths": next.ParameterArchiveMonths,
			"manualUpload":           next.ManualUpload,
			"maintenanceTimezone":    next.MaintenanceTimezone,
			"operationLogDays":       next.OperationLogDays,
		},
	}); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	updated, _, err := ReadRuntimeSettings(r.Context(), s.DB)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, 200, updated)
}

func normalizeKeywordList(items []string, lower bool) []string {
	out := make([]string, 0, len(items))
	seen := make(map[string]bool, len(items))
	for _, raw := range items {
		v := strings.TrimSpace(raw)
		if v == "" {
			continue
		}
		if lower {
			v = strings.ToLower(v)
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

// ReadinessItem represents one fixed site-readiness checklist entry (P5-24 A02).
type ReadinessItem struct {
	Key     string `json:"key" label:"检查项标识"`
	Name    string `json:"name" label:"检查项名称"`
	State   string `json:"state" label:"状态" enum:"done,todo,error"`
	Detail  string `json:"detail" label:"说明"`
	FixPath string `json:"fixPath" label:"配置入口"`
}

// ReadinessReport summarizes all site-readiness checks returned by GET /api/v1/system/readiness (A02).
type ReadinessReport struct {
	Done  int             `json:"done" label:"已完成数"`
	Total int             `json:"total" label:"总项数"`
	Ready bool            `json:"ready" label:"是否全部就绪"`
	Items []ReadinessItem `json:"items" label:"检查项列表"`
}

// BootstrapReadinessSummary is the compact readiness count embedded in /api/v1/bootstrap for platform admins (G06/A02).
type BootstrapReadinessSummary struct {
	Done  int `json:"done"`
	Total int `json:"total"`
}

// BootstrapSiteInfo is the site payload returned inside GET /api/v1/bootstrap (P5-24 G06).
type BootstrapSiteInfo struct {
	Name      string                     `json:"name"`
	Timezone  string                     `json:"timezone"`
	Version   string                     `json:"version"`
	Readiness *BootstrapReadinessSummary `json:"readiness,omitempty"`
}

func (s *Service) registerSiteAndReadinessRoutes(m *http.ServeMux) {
	s.registerDeclared(m, httpx.RouteSpec{
		Method:     http.MethodGet,
		Pattern:    "/system/settings/site",
		Permission: perm.PermSystemIntegrationRead,
		Scope:      httpx.ScopePlatform,
		Tag:        "system",
		Summary:    "获取现场名称与时区设置",
		Response:   SiteSettingsView{},
	}, s.readSiteSettings)
	s.registerDeclared(m, httpx.RouteSpec{
		Method:     http.MethodPut,
		Pattern:    "/system/settings/site",
		Permission: perm.PermSystemIntegrationWrite,
		Scope:      httpx.ScopePlatform,
		Tag:        "system",
		Summary:    "保存现场名称与时区设置",
		Request:    SiteSettingsInput{},
		Response:   SiteSettingsView{},
	}, s.updateSiteSettings)
	s.registerDeclared(m, httpx.RouteSpec{
		Method:     http.MethodGet,
		Pattern:    "/system/readiness",
		Permission: perm.PermSystemIntegrationRead,
		Scope:      httpx.ScopePlatform,
		Tag:        "system",
		Summary:    "获取现场准备清单检查状态",
		Response:   ReadinessReport{},
	}, s.readSiteReadiness)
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

func (s *Service) readSiteReadiness(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.IAM.Actor(w, r); !ok {
		return
	}
	rep, err := ComputeReadiness(r.Context(), s.DB)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, rep)
}

func queryCountSafe(ctx context.Context, db *sql.DB, query string, args ...any) int {
	var n int
	if err := db.QueryRowContext(ctx, query, args...).Scan(&n); err != nil {
		return 0
	}
	return n
}

func integrationReadinessState(ctx context.Context, db *sql.DB, kind string) (state, detail string) {
	var total, enabled, failed int
	rows, err := db.QueryContext(ctx, `SELECT enabled, coalesce(last_test_status,'') FROM env_integrations WHERE kind=$1`, kind)
	if err != nil {
		return "todo", "尚未配置"
	}
	defer rows.Close()
	for rows.Next() {
		var en bool
		var lastStatus string
		if err := rows.Scan(&en, &lastStatus); err != nil {
			continue
		}
		total++
		if en {
			enabled++
			if strings.EqualFold(lastStatus, "failed") || strings.EqualFold(lastStatus, "error") {
				failed++
			}
		}
	}
	if err := rows.Err(); err != nil {
		return "todo", "尚未配置"
	}
	if enabled == 0 {
		if total > 0 {
			return "todo", "已登记但未启用"
		}
		return "todo", "尚未配置"
	}
	if failed > 0 && failed == enabled {
		return "error", "最近连通性测试失败，请检查地址与凭据"
	}
	return "done", fmt.Sprintf("已启用 %d 项", enabled)
}

// ComputeReadiness evaluates the fixed site-readiness checklist in read-only mode (P5-24 A02).
func ComputeReadiness(ctx context.Context, db *sql.DB) (ReadinessReport, error) {
	rep := ReadinessReport{Items: make([]ReadinessItem, 0, 8)}
	if db == nil {
		return rep, nil
	}
	firstEnv := "main"
	_ = db.QueryRowContext(ctx, `SELECT id FROM env_environments ORDER BY CASE WHEN id='main' THEN 0 ELSE 1 END, id LIMIT 1`).Scan(&firstEnv)
	if strings.TrimSpace(firstEnv) == "" {
		firstEnv = "main"
	}

	// 1. 现场信息（名称、时区）
	siteInfo, _ := LoadSiteSettings(ctx, db)
	if siteInfo.Configured {
		rep.Items = append(rep.Items, ReadinessItem{
			Key: "site_info", Name: "现场信息", State: "done",
			Detail:  fmt.Sprintf("%s（%s）", siteInfo.Name, siteInfo.Timezone),
			FixPath: "/console/admin/integrations/runtime",
		})
	} else {
		rep.Items = append(rep.Items, ReadinessItem{
			Key: "site_info", Name: "现场信息", State: "todo",
			Detail:  "请填写现场名称并确认现场时区",
			FixPath: "/console/admin/integrations/runtime",
		})
	}

	// 2. 至少有一个环境
	envCount := queryCountSafe(ctx, db, `SELECT count(*) FROM env_environments`)
	if envCount > 0 {
		rep.Items = append(rep.Items, ReadinessItem{
			Key: "environment", Name: "运维环境", State: "done",
			Detail:  fmt.Sprintf("已创建 %d 个环境", envCount),
			FixPath: "/console/admin/environments",
		})
	} else {
		rep.Items = append(rep.Items, ReadinessItem{
			Key: "environment", Name: "运维环境", State: "todo",
			Detail:  "尚未创建任何运维环境",
			FixPath: "/console/admin/environments",
		})
	}

	// 3. 环境有成员
	memberCount := queryCountSafe(ctx, db, `SELECT count(*) FROM iam_memberships`)
	if memberCount > 0 {
		rep.Items = append(rep.Items, ReadinessItem{
			Key: "members", Name: "环境成员", State: "done",
			Detail:  fmt.Sprintf("已分配 %d 条环境成员关系", memberCount),
			FixPath: "/console/admin/environments",
		})
	} else {
		rep.Items = append(rep.Items, ReadinessItem{
			Key: "members", Name: "环境成员", State: "todo",
			Detail:  "请为环境添加管理、实施或只读成员",
			FixPath: "/console/admin/environments",
		})
	}

	// 4. 对象存储
	osState, osDetail := integrationReadinessState(ctx, db, IntegrationKindObjectStore)
	rep.Items = append(rep.Items, ReadinessItem{
		Key: "object_store", Name: "对象存储", State: osState,
		Detail:  osDetail,
		FixPath: "/console/admin/integrations/storage",
	})

	// 5. 镜像仓库（仅在登记了容器集群时检查，A02 第 5 条）
	k8sCount := queryCountSafe(ctx, db, `SELECT count(*) FROM env_integrations WHERE kind=$1 AND enabled=true`, IntegrationKindK8sCluster)
	if k8sCount > 0 {
		regState, regDetail := integrationReadinessState(ctx, db, IntegrationKindOCIRegistry)
		if regState == "todo" {
			if envRegCount := queryCountSafe(ctx, db, `SELECT count(*) FROM env_registries`); envRegCount > 0 {
				regState = "done"
				regDetail = fmt.Sprintf("已为 %d 个环境登记镜像仓库", envRegCount)
			}
		}
		rep.Items = append(rep.Items, ReadinessItem{
			Key: "image_registry", Name: "镜像仓库", State: regState,
			Detail:  regDetail,
			FixPath: "/console/admin/integrations/registry",
		})
	}

	// 6. 至少有一个在线的执行节点
	onlineNodes := queryCountSafe(ctx, db, `SELECT count(*) FROM node_agents WHERE retired_at IS NULL AND disabled_at IS NULL AND last_seen > now() - interval '5 minutes'`)
	if onlineNodes > 0 {
		rep.Items = append(rep.Items, ReadinessItem{
			Key: "online_node", Name: "在线执行节点", State: "done",
			Detail:  fmt.Sprintf("%d 个节点在线", onlineNodes),
			FixPath: "/console/env/" + firstEnv + "/assets/nodes",
		})
	} else {
		rep.Items = append(rep.Items, ReadinessItem{
			Key: "online_node", Name: "在线执行节点", State: "todo",
			Detail:  "尚无在线的节点代理，请在目标主机执行接入命令",
			FixPath: "/console/env/" + firstEnv + "/assets/nodes",
		})
	}

	// 7. 至少有一台主机
	hostCount := queryCountSafe(ctx, db, `SELECT count(*) FROM node_agents WHERE retired_at IS NULL AND disabled_at IS NULL`)
	if hostCount == 0 {
		hostCount = queryCountSafe(ctx, db, `SELECT count(*) FROM cmdb_inventory_assets WHERE retired_at IS NULL`)
	}
	if hostCount > 0 {
		rep.Items = append(rep.Items, ReadinessItem{
			Key: "hosts", Name: "纳管主机", State: "done",
			Detail:  fmt.Sprintf("已纳管 %d 台主机", hostCount),
			FixPath: "/console/env/" + firstEnv + "/assets/hosts",
		})
	} else {
		rep.Items = append(rep.Items, ReadinessItem{
			Key: "hosts", Name: "纳管主机", State: "todo",
			Detail:  "请先登记或接入至少一台主机",
			FixPath: "/console/env/" + firstEnv + "/assets/hosts",
		})
	}

	// 8. 至少有一个产品版本
	verCount := queryCountSafe(ctx, db, `SELECT count(*) FROM delivery_product_versions`)
	if verCount > 0 {
		rep.Items = append(rep.Items, ReadinessItem{
			Key: "product_versions", Name: "产品版本库", State: "done",
			Detail:  fmt.Sprintf("已引入 %d 个产品版本", verCount),
			FixPath: "/console/env/" + firstEnv + "/delivery/versions",
		})
	} else {
		rep.Items = append(rep.Items, ReadinessItem{
			Key: "product_versions", Name: "产品版本库", State: "todo",
			Detail:  "请先引入至少一个产品版本清单",
			FixPath: "/console/env/" + firstEnv + "/delivery/versions",
		})
	}

	rep.Total = len(rep.Items)
	for _, it := range rep.Items {
		if it.State == "done" {
			rep.Done++
		}
	}
	rep.Ready = rep.Total > 0 && rep.Done == rep.Total
	return rep, nil
}

// BuildBootstrapSiteInfo returns the G06 site summary embedded in GET /api/v1/bootstrap.
func BuildBootstrapSiteInfo(ctx context.Context, db *sql.DB, version string, isAdmin bool) BootstrapSiteInfo {
	siteView, _ := LoadSiteSettings(ctx, db)
	info := BootstrapSiteInfo{
		Name:     siteView.Name,
		Timezone: siteView.Timezone,
		Version:  version,
	}
	if info.Timezone == "" {
		info.Timezone = DefaultSiteTimezone
	}
	if isAdmin && db != nil {
		if rep, err := ComputeReadiness(ctx, db); err == nil {
			info.Readiness = &BootstrapReadinessSummary{Done: rep.Done, Total: rep.Total}
		}
	}
	return info
}
