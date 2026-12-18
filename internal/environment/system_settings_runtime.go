package environment

import (
	"context"
	"database/sql"
	"encoding/json"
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
	ErrorKeywords     []string `json:"errorKeywords" label:"Salt 错误关键字列表"`
	ErrorKeywordsText *string  `json:"errorKeywordsText,omitempty" label:"Salt 错误关键字文本"`
}

// RuntimeSettingsView describes platform runtime settings maintained in system_settings
// (系统管理 › 集成配置 › 运行与保留, docs/design/页面设计.md 7.10).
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
	ExternalURL            *string `json:"externalUrl,omitempty" label:"平台对外地址"`
	ParameterArchiveMonths *int    `json:"parameterArchiveMonths,omitempty" label:"工程参数归档月数" minimum:"0" maximum:"1200"`
	ManualUpload           *bool   `json:"manualUpload,omitempty" label:"启用软件包手工上传"`
	MaintenanceTimezone    *string `json:"maintenanceTimezone,omitempty" label:"定时维护时区"`
	OperationLogDays       *int    `json:"operationLogDays,omitempty" label:"历史操作日志保留天数" minimum:"0" maximum:"36500"`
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

// RuntimeSettingsRefreshInterval is how often each process re-reads live settings, so a
// change saved by the API process reaches separately deployed workers and the other way round.
const RuntimeSettingsRefreshInterval = 30 * time.Second

// RunRuntimeSettingsRefresh re-reads log redaction words and Salt error keywords every
// interval until ctx ends. A failed read keeps the values already in effect, so a brief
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

// RefreshRuntimeSettings applies the stored log redaction words and Salt error keywords to
// this process. It changes nothing and returns the error when either read fails.
func RefreshRuntimeSettings(ctx context.Context, db *sql.DB) error {
	words, err := readKeywordSetting(ctx, db, SettingSensitiveWords, false, httpx.DefaultSensitiveLogWords)
	if err != nil {
		return err
	}
	saltKeywords, err := readKeywordSetting(ctx, db, SettingSaltErrorKeywords, true, salt.DefaultSaltErrorKeywords)
	if err != nil {
		return err
	}
	httpx.SetSensitiveLogWords(words)
	salt.ConfigureSaltErrorKeywords(strings.Join(saltKeywords, ","))
	return nil
}

func readKeywordSetting(ctx context.Context, db *sql.DB, key string, lower bool, defaults []string) ([]string, error) {
	var raw []byte
	err := db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key = $1`, key).Scan(&raw)
	if err == sql.ErrNoRows {
		return append([]string(nil), defaults...), nil
	}
	if err != nil {
		return nil, err
	}
	var words []string
	if json.Unmarshal(raw, &words) != nil || len(words) == 0 {
		return append([]string(nil), defaults...), nil
	}
	return normalizeKeywordList(words, lower), nil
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
	keywordField := "errorKeywords"
	if in.ErrorKeywordsText != nil {
		keywordField = "errorKeywordsText"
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
			httpx.FailField(w, keywordField, "单条 Salt 错误关键字长度不能超过 128 个字符")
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
	if in.ParameterArchiveMonths != nil && (*in.ParameterArchiveMonths < 0 || *in.ParameterArchiveMonths > MaxParameterArchiveMonths) {
		fe.Add("parameterArchiveMonths", "工程参数归档月数须介于 0 与 1200 之间")
	}
	var maintTZ string
	if in.MaintenanceTimezone != nil {
		maintTZ = strings.TrimSpace(*in.MaintenanceTimezone)
		if maintTZ == "" {
			maintTZ = DefaultMaintenanceTimezone
		}
		if _, err := time.LoadLocation(maintTZ); err != nil {
			fe.Add("maintenanceTimezone", "定时维护时区无效")
		}
	}
	if in.OperationLogDays != nil && (*in.OperationLogDays < 0 || *in.OperationLogDays > MaxOperationLogDays) {
		fe.Add("operationLogDays", "历史操作日志保留天数须介于 0 与 36500 之间")
	}
	if fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}
	cur, _, err := ReadRuntimeSettings(r.Context(), s.DB)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	next := cur
	if in.ExternalURL != nil {
		next.ExternalURL = extURL
	}
	if in.ParameterArchiveMonths != nil {
		next.ParameterArchiveMonths = *in.ParameterArchiveMonths
	}
	if in.ManualUpload != nil {
		next.ManualUpload = *in.ManualUpload
	}
	if in.MaintenanceTimezone != nil {
		next.MaintenanceTimezone = maintTZ
	}
	if in.OperationLogDays != nil {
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

// BootstrapSiteInfo is the site payload returned inside GET /api/v1/bootstrap (P5-24 G06, D28).
type BootstrapSiteInfo struct {
	Name     string `json:"name"`
	Timezone string `json:"timezone"`
	Version  string `json:"version"`
}

func (s *Service) registerSiteSettingsRoutes(m *http.ServeMux) {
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
