package retention

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	auditpkg "hiops/internal/audit"
)

const (
	// System setting keys stored in system_settings.
	SettingAuditRetentionDays  = "security.audit_retention_days"
	SettingExecutionLogDays    = "retention.execution_log_days"
	SettingGatewayCallDays     = "retention.gateway_call_days"
	SettingCheckRunDays        = "retention.check_run_days"
	SettingWebhookDeliveryDays = "retention.webhook_delivery_days"
	SettingCategoryRetention   = "retention"

	DefaultExecutionLogDays    = 90
	DefaultGatewayCallDays     = 30
	DefaultCheckRunDays        = 30
	DefaultWebhookDeliveryDays = 30
	MinRetentionDays           = 1
	MaxRetentionDays           = 36500
	DefaultPurgeBatchSize      = 500
)

// Policy holds the configured retention windows across all growing tables.
type Policy struct {
	AuditRetentionDays  int        `json:"-"` // The security form owns this value.
	ExecutionLogDays    int        `json:"executionLogDays"`
	GatewayCallDays     int        `json:"gatewayCallDays"`
	CheckRunDays        int        `json:"checkRunDays"`
	WebhookDeliveryDays int        `json:"webhookDeliveryDays"`
	UpdatedBy           string     `json:"updatedBy,omitempty"`
	UpdatedAt           *time.Time `json:"updatedAt,omitempty"`
}

// PolicyPatch holds optional partial updates for PUT /api/v1/system/settings/retention.
type PolicyPatch struct {
	ExecutionLogDays    *int `json:"executionLogDays,omitempty" label:"执行日志保留天数" minimum:"1" maximum:"36500"`
	GatewayCallDays     *int `json:"gatewayCallDays,omitempty" label:"接口调用记录保留天数" minimum:"1" maximum:"36500"`
	CheckRunDays        *int `json:"checkRunDays,omitempty" label:"服务检查运行记录保留天数" minimum:"1" maximum:"36500"`
	WebhookDeliveryDays *int `json:"webhookDeliveryDays,omitempty" label:"通知投递记录保留天数" minimum:"1" maximum:"36500"`
}

// DefaultPolicy returns the built-in compliance-safe retention defaults.
func DefaultPolicy() Policy {
	return Policy{
		AuditRetentionDays:  auditpkg.DefaultAuditRetentionDays,
		ExecutionLogDays:    DefaultExecutionLogDays,
		GatewayCallDays:     DefaultGatewayCallDays,
		CheckRunDays:        DefaultCheckRunDays,
		WebhookDeliveryDays: DefaultWebhookDeliveryDays,
	}
}

// DaysError returns the field message for a business record window.
func DaysError(label string, days int) string {
	if days < MinRetentionDays || days > MaxRetentionDays {
		return fmt.Sprintf("%s须介于 %d 与 %d 天之间", label, MinRetentionDays, MaxRetentionDays)
	}
	return ""
}

// Validate checks every retention field, enforcing the legal >=180-day audit floor.
func Validate(p Policy) error {
	if err := auditpkg.ValidateAuditRetentionDays(p.AuditRetentionDays); err != nil {
		return err
	}
	for _, field := range []struct {
		label string
		days  int
	}{
		{"执行日志保留天数", p.ExecutionLogDays},
		{"接口调用记录保留天数", p.GatewayCallDays},
		{"服务检查运行记录保留天数", p.CheckRunDays},
		{"通知投递记录保留天数", p.WebhookDeliveryDays},
	} {
		if message := DaysError(field.label, field.days); message != "" {
			return errors.New(message)
		}
	}
	return nil
}

// LoadPolicy loads active retention settings from system_settings, falling back to
// DefaultPolicy() for any unset key and always honoring the >=180-day audit floor.
func LoadPolicy(ctx context.Context, db *sql.DB) (Policy, error) {
	p := DefaultPolicy()
	if db == nil {
		return p, errors.New("数据库连接为空")
	}
	rows, err := db.QueryContext(ctx, `SELECT key, value, updated_by, updated_at
FROM system_settings
WHERE key IN ($1,$2,$3,$4,$5)
ORDER BY key`,
		SettingAuditRetentionDays,
		SettingExecutionLogDays,
		SettingGatewayCallDays,
		SettingCheckRunDays,
		SettingWebhookDeliveryDays)
	if err != nil {
		return p, err
	}
	defer rows.Close()
	for rows.Next() {
		var key, by string
		var raw []byte
		var at time.Time
		if err := rows.Scan(&key, &raw, &by, &at); err != nil {
			return p, err
		}
		var val int
		if json.Unmarshal(raw, &val) != nil {
			continue
		}
		if key == SettingAuditRetentionDays {
			if auditpkg.ValidateAuditRetentionDays(val) == nil {
				p.AuditRetentionDays = val
			}
			continue // Audit edits do not change the modifier of the record retention policy.
		}
		if val < MinRetentionDays || val > MaxRetentionDays {
			continue
		}
		switch key {
		case SettingExecutionLogDays:
			p.ExecutionLogDays = val
		case SettingGatewayCallDays:
			p.GatewayCallDays = val
		case SettingCheckRunDays:
			p.CheckRunDays = val
		case SettingWebhookDeliveryDays:
			p.WebhookDeliveryDays = val
		}
		if p.UpdatedAt == nil || at.After(*p.UpdatedAt) {
			t := at
			p.UpdatedAt = &t
			p.UpdatedBy = by
		}
	}
	return p, rows.Err()
}

// SavePolicyTx writes only the record windows in this request. The audit
// window is read by the purge job but belongs to the security settings.
func SavePolicyTx(ctx context.Context, tx *sql.Tx, actorID, actorName string, patch PolicyPatch) error {
	detail := map[string]any{}
	for _, entry := range []struct {
		key, field string
		days       *int
	}{
		{SettingExecutionLogDays, "executionLogDays", patch.ExecutionLogDays},
		{SettingGatewayCallDays, "gatewayCallDays", patch.GatewayCallDays},
		{SettingCheckRunDays, "checkRunDays", patch.CheckRunDays},
		{SettingWebhookDeliveryDays, "webhookDeliveryDays", patch.WebhookDeliveryDays},
	} {
		if entry.days == nil {
			continue
		}
		days := *entry.days
		if message := DaysError(entry.field, days); message != "" {
			return errors.New(message)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO system_settings (key, category, value, updated_by, updated_at)
VALUES ($1, $2, to_jsonb($3::int), $4, now())
ON CONFLICT (key) DO UPDATE SET value=EXCLUDED.value, updated_by=EXCLUDED.updated_by, updated_at=now()`,
			entry.key, SettingCategoryRetention, days, actorID); err != nil {
			return err
		}
		detail[entry.field] = days
	}
	if len(detail) == 0 {
		return nil
	}
	return auditpkg.RecordPlatform(ctx, tx, auditpkg.Event{
		ActorType:    "user",
		ActorID:      actorID,
		ActorName:    actorName,
		Action:       "system.settings.retention.update",
		ResourceType: "system_settings",
		ResourceID:   "retention",
		Outcome:      "success",
		Detail:       detail,
	})
}
