// Package channelinput provides pure data models, input validation, URL
// masking, revision comparison, and availability evaluation for platform
// notification channels (C/U03).
package channelinput

import (
	"errors"
	"fmt"
	"log/slog"
	"strings"
)

// Supported and staged notification channel kinds.
// SMTP remains unavailable.
const (
	KindWebhook  = "webhook"
	KindWeCom    = "wecom"
	KindDingTalk = "dingtalk"
	KindFeishu   = "feishu"
	KindSMTP     = "smtp"
)

// Supported notification channel purposes, ordered canonically.
const (
	PurposeAlert = "alert"
	PurposeTask  = "task"
)

// Availability reason codes returned when a channel cannot be used or tested.
const (
	CodeDisabled         = "disabled"
	CodeKindUnsupported  = "kind_unsupported"
	CodePurposeMismatch  = "purpose_mismatch"
	CodeIncompleteConfig = "incomplete_config"
)

// Input bounds enforced by pure field validation.
const (
	MaxNameRunes           = 128
	MaxURLLength           = 2048
	MaxSigningSecretLength = 512
)

// Sentinel errors distinguishing duplicate names, optimistic revision conflicts,
// and unavailable channels from field validation (*httpx.FieldErrors).
var (
	ErrDuplicateName      = errors.New("渠道名称已存在")
	ErrRevisionConflict   = errors.New("渠道配置已被更新，请刷新后重试")
	ErrChannelUnavailable = errors.New("通知渠道当前不可用")
)

// CreateChannelRequest is the flat JSON payload for POST /api/v1/system/notification-channels.
type CreateChannelRequest struct {
	Name          string   `json:"name" label:"渠道名称" required:"true" minLength:"1" maxLength:"128"`
	Kind          string   `json:"kind" label:"渠道方式" required:"true" enum:"webhook,wecom,dingtalk,feishu"`
	Enabled       bool     `json:"enabled" label:"是否启用"`
	Purposes      []string `json:"purposes,omitempty" label:"可用范围"`
	URL           string   `json:"url,omitempty" label:"接收地址" maxLength:"2048" writeOnly:"true"`
	SigningSecret string   `json:"signingSecret,omitempty" label:"签名密钥" maxLength:"512" writeOnly:"true"`
}

// String formats a redacted summary without exposing the raw URL, path, query, or signing secret.
func (r CreateChannelRequest) String() string {
	return formatChannelSummary(
		strings.TrimSpace(r.Name),
		strings.TrimSpace(r.Kind),
		r.Enabled,
		r.Purposes,
		r.URL,
		strings.TrimSpace(r.SigningSecret) != "",
		0,
		false,
		false,
	)
}

// LogValue emits structured slog attributes without exposing raw URLs or signing secrets.
func (r CreateChannelRequest) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("name", strings.TrimSpace(r.Name)),
		slog.String("kind", strings.TrimSpace(r.Kind)),
		slog.Bool("enabled", r.Enabled),
		slog.Any("purposes", append([]string(nil), r.Purposes...)),
		slog.Bool("hasUrl", strings.TrimSpace(r.URL) != ""),
		slog.String("maskedTarget", MaskWebhookURL(r.URL)),
		slog.Bool("hasSigningSecret", strings.TrimSpace(r.SigningSecret) != ""),
	)
}

// UpdateChannelRequest is the flat JSON payload for PUT /api/v1/system/notification-channels/{id}.
type UpdateChannelRequest struct {
	Revision           int64    `json:"revision" label:"配置版本" required:"true" minimum:"1"`
	Name               string   `json:"name" label:"渠道名称" required:"true" minLength:"1" maxLength:"128"`
	Kind               string   `json:"kind,omitempty" label:"渠道方式" enum:"webhook,wecom,dingtalk,feishu"`
	Enabled            bool     `json:"enabled" label:"是否启用"`
	Purposes           []string `json:"purposes,omitempty" label:"可用范围"`
	URL                string   `json:"url,omitempty" label:"接收地址" maxLength:"2048" writeOnly:"true"`
	SigningSecret      string   `json:"signingSecret,omitempty" label:"签名密钥" maxLength:"512" writeOnly:"true"`
	ClearSigningSecret bool     `json:"clearSigningSecret,omitempty" label:"清除签名密钥"`
}

// String formats a redacted summary without exposing the raw URL, path, query, or signing secret.
func (r UpdateChannelRequest) String() string {
	return formatChannelSummary(
		strings.TrimSpace(r.Name),
		strings.TrimSpace(r.Kind),
		r.Enabled,
		r.Purposes,
		r.URL,
		strings.TrimSpace(r.SigningSecret) != "",
		r.Revision,
		r.ClearSigningSecret,
		false,
	)
}

// LogValue emits structured slog attributes without exposing raw URLs or signing secrets.
func (r UpdateChannelRequest) LogValue() slog.Value {
	return slog.GroupValue(
		slog.Int64("revision", r.Revision),
		slog.String("name", strings.TrimSpace(r.Name)),
		slog.String("kind", strings.TrimSpace(r.Kind)),
		slog.Bool("enabled", r.Enabled),
		slog.Any("purposes", append([]string(nil), r.Purposes...)),
		slog.Bool("hasUrl", strings.TrimSpace(r.URL) != ""),
		slog.String("maskedTarget", MaskWebhookURL(r.URL)),
		slog.Bool("hasSigningSecret", strings.TrimSpace(r.SigningSecret) != ""),
		slog.Bool("clearSigningSecret", r.ClearSigningSecret),
	)
}

// TestChannelRequest is the flat JSON payload for POST /api/v1/system/notification-channels/{id}/test.
type TestChannelRequest struct {
	Revision int64 `json:"revision" label:"配置版本" required:"true" minimum:"1"`
}

// String formats a concise summary of the test request.
func (r TestChannelRequest) String() string {
	return fmt.Sprintf("TestChannelRequest{revision=%d}", r.Revision)
}

// LogValue emits structured slog attributes for the test request.
func (r TestChannelRequest) LogValue() slog.Value {
	return slog.GroupValue(slog.Int64("revision", r.Revision))
}

// Existing carries the current persisted channel snapshot passed in memory by
// the service layer during update validation.
type Existing struct {
	Kind             string
	URL              string
	HasSigningSecret bool
	Revision         int64
}

// String formats a redacted summary without exposing the raw URL, path, or query.
func (e Existing) String() string {
	return fmt.Sprintf(
		"Existing{kind=%q revision=%d hasUrl=%t maskedTarget=%q hasSigningSecret=%t}",
		strings.TrimSpace(e.Kind),
		e.Revision,
		strings.TrimSpace(e.URL) != "",
		MaskWebhookURL(e.URL),
		e.HasSigningSecret,
	)
}

// LogValue emits structured slog attributes without exposing raw URLs.
func (e Existing) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("kind", strings.TrimSpace(e.Kind)),
		slog.Int64("revision", e.Revision),
		slog.Bool("hasUrl", strings.TrimSpace(e.URL) != ""),
		slog.String("maskedTarget", MaskWebhookURL(e.URL)),
		slog.Bool("hasSigningSecret", e.HasSigningSecret),
	)
}

// Normalized holds the validated, normalized channel configuration returned by
// ValidateCreate and ValidateUpdate.
//
// URL holds the effective validated URL (preserving Existing.URL when omitted
// on update). SigningSecret holds only newly submitted secret input; when empty
// and ClearSigningSecret is false, the caller preserves existing ciphertext.
type Normalized struct {
	Name               string
	NameKey            string
	Kind               string
	URL                string
	SigningSecret      string
	Enabled            bool
	Purposes           []string
	ClearSigningSecret bool
	ConnectionChanged  bool
}

// String formats a redacted summary without exposing the raw URL, path, query, or signing secret.
func (n Normalized) String() string {
	return formatChannelSummary(
		n.Name,
		n.Kind,
		n.Enabled,
		n.Purposes,
		n.URL,
		n.SigningSecret != "",
		0,
		n.ClearSigningSecret,
		n.ConnectionChanged,
	)
}

// LogValue emits structured slog attributes without exposing raw URLs or signing secrets.
func (n Normalized) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("name", n.Name),
		slog.String("nameKey", n.NameKey),
		slog.String("kind", n.Kind),
		slog.Bool("enabled", n.Enabled),
		slog.Any("purposes", append([]string(nil), n.Purposes...)),
		slog.Bool("hasUrl", n.URL != ""),
		slog.String("maskedTarget", MaskWebhookURL(n.URL)),
		slog.Bool("hasSigningSecret", n.SigningSecret != ""),
		slog.Bool("clearSigningSecret", n.ClearSigningSecret),
		slog.Bool("connectionChanged", n.ConnectionChanged),
	)
}

// State describes the persisted channel attributes needed to evaluate
// usability and testability without exposing credentials.
type State struct {
	Kind     string
	Enabled  bool
	Purposes []string
	HasURL   bool
}

// Availability reports whether a saved channel is usable for a purpose or test.
type Availability struct {
	Available bool
	Code      string
	Reason    string
}

func formatChannelSummary(
	name, kind string,
	enabled bool,
	purposes []string,
	rawURL string,
	hasSecret bool,
	revision int64,
	clearSecret bool,
	connChanged bool,
) string {
	var b strings.Builder
	b.WriteString("ChannelInput{")
	if revision != 0 {
		fmt.Fprintf(&b, "revision=%d ", revision)
	}
	fmt.Fprintf(&b, "name=%q kind=%q enabled=%t purposes=%v hasUrl=%t maskedTarget=%q hasSigningSecret=%t",
		name,
		kind,
		enabled,
		purposes,
		strings.TrimSpace(rawURL) != "",
		MaskWebhookURL(rawURL),
		hasSecret,
	)
	if clearSecret {
		b.WriteString(" clearSigningSecret=true")
	}
	if connChanged {
		b.WriteString(" connectionChanged=true")
	}
	b.WriteByte('}')
	return b.String()
}
