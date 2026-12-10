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
	SettingAuditRetentionDays       = "security.audit_retention_days"
	SettingExecutionLogDays         = "retention.execution_log_days"
	SettingGatewayCallDays          = "retention.gateway_call_days"
	SettingCheckRunDays             = "retention.check_run_days"
	SettingWebhookDeliveryDays      = "retention.webhook_delivery_days"
	SettingInventorySnapshotDays    = "retention.inventory_snapshot_days"
	SettingManualUploadTimeoutHours = "retention.manual_upload_timeout_hours"
	SettingNotificationDays         = "retention.notification_days"
	SettingCategoryRetention        = "retention"
	SettingCategorySecurity         = "security"
	DefaultExecutionLogDays         = 90
	DefaultGatewayCallDays          = 30
	DefaultCheckRunDays             = 30
	DefaultWebhookDeliveryDays      = 30
	DefaultInventorySnapshotDays    = 30
	DefaultManualUploadTimeoutHours = 24
	DefaultNotificationDays         = 90
	MinRetentionDays                = 1
	MaxRetentionDays                = 36500
	MinManualUploadTimeoutHours     = 1
	MaxManualUploadTimeoutHours     = 8760
	DefaultPurgeBatchSize           = 500
)

// ValidationError signals an invalid retention setting value (HTTP 422).
type ValidationError struct {
	Message string
}

func (e *ValidationError) Error() string { return e.Message }

// Policy holds the configured retention windows across all growing tables.
type Policy struct {
	AuditRetentionDays       int        `json:"auditRetentionDays"`
	ExecutionLogDays         int        `json:"executionLogDays"`
	GatewayCallDays          int        `json:"gatewayCallDays"`
	CheckRunDays             int        `json:"checkRunDays"`
	WebhookDeliveryDays      int        `json:"webhookDeliveryDays"`
	InventorySnapshotDays    int        `json:"inventorySnapshotDays"`
	ManualUploadTimeoutHours int        `json:"manualUploadTimeoutHours"`
	NotificationDays         int        `json:"notificationDays"`
	UpdatedBy                string     `json:"updatedBy,omitempty"`
	UpdatedAt                *time.Time `json:"updatedAt,omitempty"`
}

// PolicyPatch holds optional partial updates for PUT /api/v1/system/settings/retention.
type PolicyPatch struct {
	AuditRetentionDays       *int `json:"auditRetentionDays,omitempty"`
	ExecutionLogDays         *int `json:"executionLogDays,omitempty"`
	GatewayCallDays          *int `json:"gatewayCallDays,omitempty"`
	CheckRunDays             *int `json:"checkRunDays,omitempty"`
	WebhookDeliveryDays      *int `json:"webhookDeliveryDays,omitempty"`
	InventorySnapshotDays    *int `json:"inventorySnapshotDays,omitempty"`
	ManualUploadTimeoutHours *int `json:"manualUploadTimeoutHours,omitempty"`
	NotificationDays         *int `json:"notificationDays,omitempty"`
}

// DefaultPolicy returns the built-in compliance-safe retention defaults.
func DefaultPolicy() Policy {
	return Policy{
		AuditRetentionDays:       auditpkg.DefaultAuditRetentionDays,
		ExecutionLogDays:         DefaultExecutionLogDays,
		GatewayCallDays:          DefaultGatewayCallDays,
		CheckRunDays:             DefaultCheckRunDays,
		WebhookDeliveryDays:      DefaultWebhookDeliveryDays,
		InventorySnapshotDays:    DefaultInventorySnapshotDays,
		ManualUploadTimeoutHours: DefaultManualUploadTimeoutHours,
		NotificationDays:         DefaultNotificationDays,
	}
}

// Validate checks every retention field, enforcing the legal >=180-day audit floor.
func Validate(p Policy) error {
	if err := auditpkg.ValidateAuditRetentionDays(p.AuditRetentionDays); err != nil {
		return &ValidationError{Message: err.Error()}
	}
	checkDays := func(label string, v int) error {
		if v < MinRetentionDays || v > MaxRetentionDays {
			return &ValidationError{Message: fmt.Sprintf("%s须介于 %d 与 %d 天之间", label, MinRetentionDays, MaxRetentionDays)}
		}
		return nil
	}
	if err := checkDays("执行日志保留天数", p.ExecutionLogDays); err != nil {
		return err
	}
	if err := checkDays("接口调用记录保留天数", p.GatewayCallDays); err != nil {
		return err
	}
	if err := checkDays("服务检查运行记录保留天数", p.CheckRunDays); err != nil {
		return err
	}
	if err := checkDays("审批 Webhook 投递记录保留天数", p.WebhookDeliveryDays); err != nil {
		return err
	}
	if err := checkDays("资产采集快照保留天数", p.InventorySnapshotDays); err != nil {
		return err
	}
	if p.ManualUploadTimeoutHours < MinManualUploadTimeoutHours || p.ManualUploadTimeoutHours > MaxManualUploadTimeoutHours {
		return &ValidationError{Message: fmt.Sprintf("手工上传未完成分片超时须介于 %d 与 %d 小时之间", MinManualUploadTimeoutHours, MaxManualUploadTimeoutHours)}
	}
	if err := checkDays("站内通知保留天数", p.NotificationDays); err != nil {
		return err
	}
	return nil
}

// ApplyPatch overlays non-nil fields from patch onto base and validates the result.
func ApplyPatch(base Policy, patch PolicyPatch) (Policy, error) {
	out := base
	if patch.AuditRetentionDays != nil {
		out.AuditRetentionDays = *patch.AuditRetentionDays
	}
	if patch.ExecutionLogDays != nil {
		out.ExecutionLogDays = *patch.ExecutionLogDays
	}
	if patch.GatewayCallDays != nil {
		out.GatewayCallDays = *patch.GatewayCallDays
	}
	if patch.CheckRunDays != nil {
		out.CheckRunDays = *patch.CheckRunDays
	}
	if patch.WebhookDeliveryDays != nil {
		out.WebhookDeliveryDays = *patch.WebhookDeliveryDays
	}
	if patch.InventorySnapshotDays != nil {
		out.InventorySnapshotDays = *patch.InventorySnapshotDays
	}
	if patch.ManualUploadTimeoutHours != nil {
		out.ManualUploadTimeoutHours = *patch.ManualUploadTimeoutHours
	}
	if patch.NotificationDays != nil {
		out.NotificationDays = *patch.NotificationDays
	}
	if err := Validate(out); err != nil {
		return Policy{}, err
	}
	return out, nil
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
WHERE key IN ($1,$2,$3,$4,$5,$6,$7,$8)
ORDER BY key`,
		SettingAuditRetentionDays,
		SettingExecutionLogDays,
		SettingGatewayCallDays,
		SettingCheckRunDays,
		SettingWebhookDeliveryDays,
		SettingInventorySnapshotDays,
		SettingManualUploadTimeoutHours,
		SettingNotificationDays)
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
		switch key {
		case SettingAuditRetentionDays:
			if auditpkg.ValidateAuditRetentionDays(val) == nil {
				p.AuditRetentionDays = val
			}
		case SettingExecutionLogDays:
			if val >= MinRetentionDays && val <= MaxRetentionDays {
				p.ExecutionLogDays = val
			}
		case SettingGatewayCallDays:
			if val >= MinRetentionDays && val <= MaxRetentionDays {
				p.GatewayCallDays = val
			}
		case SettingCheckRunDays:
			if val >= MinRetentionDays && val <= MaxRetentionDays {
				p.CheckRunDays = val
			}
		case SettingWebhookDeliveryDays:
			if val >= MinRetentionDays && val <= MaxRetentionDays {
				p.WebhookDeliveryDays = val
			}
		case SettingInventorySnapshotDays:
			if val >= MinRetentionDays && val <= MaxRetentionDays {
				p.InventorySnapshotDays = val
			}
		case SettingManualUploadTimeoutHours:
			if val >= MinManualUploadTimeoutHours && val <= MaxManualUploadTimeoutHours {
				p.ManualUploadTimeoutHours = val
			}
		case SettingNotificationDays:
			if val >= MinRetentionDays && val <= MaxRetentionDays {
				p.NotificationDays = val
			}
		}
		if p.UpdatedAt == nil || at.After(*p.UpdatedAt) {
			t := at
			p.UpdatedAt = &t
			p.UpdatedBy = by
		}
	}
	return p, rows.Err()
}

// SavePolicyTx validates and persists all retention settings into system_settings
// and writes a signed platform audit entry in the same transaction.
func SavePolicyTx(ctx context.Context, tx *sql.Tx, actorID, actorName string, p Policy) error {
	if err := Validate(p); err != nil {
		return err
	}
	entries := []struct {
		key      string
		category string
		val      int
	}{
		{SettingAuditRetentionDays, SettingCategorySecurity, p.AuditRetentionDays},
		{SettingExecutionLogDays, SettingCategoryRetention, p.ExecutionLogDays},
		{SettingGatewayCallDays, SettingCategoryRetention, p.GatewayCallDays},
		{SettingCheckRunDays, SettingCategoryRetention, p.CheckRunDays},
		{SettingWebhookDeliveryDays, SettingCategoryRetention, p.WebhookDeliveryDays},
		{SettingInventorySnapshotDays, SettingCategoryRetention, p.InventorySnapshotDays},
		{SettingManualUploadTimeoutHours, SettingCategoryRetention, p.ManualUploadTimeoutHours},
		{SettingNotificationDays, SettingCategoryRetention, p.NotificationDays},
	}
	for _, e := range entries {
		raw, _ := json.Marshal(e.val)
		if _, err := tx.ExecContext(ctx, `INSERT INTO system_settings (key, category, value, updated_by, updated_at)
VALUES ($1, $2, $3::jsonb, $4, now())
ON CONFLICT (key) DO UPDATE SET value=EXCLUDED.value, updated_by=EXCLUDED.updated_by, updated_at=now()`,
			e.key, e.category, raw, actorID); err != nil {
			return err
		}
	}
	return auditpkg.RecordPlatform(ctx, tx, auditpkg.Event{
		ActorType:    "user",
		ActorID:      actorID,
		ActorName:    actorName,
		Action:       "system.settings.retention.update",
		ResourceType: "system_settings",
		ResourceID:   "retention",
		Outcome:      "success",
		Detail: map[string]any{
			"auditRetentionDays":       p.AuditRetentionDays,
			"executionLogDays":         p.ExecutionLogDays,
			"gatewayCallDays":          p.GatewayCallDays,
			"checkRunDays":             p.CheckRunDays,
			"webhookDeliveryDays":      p.WebhookDeliveryDays,
			"inventorySnapshotDays":    p.InventorySnapshotDays,
			"manualUploadTimeoutHours": p.ManualUploadTimeoutHours,
			"notificationDays":         p.NotificationDays,
		},
	})
}
