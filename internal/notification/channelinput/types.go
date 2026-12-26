// Package channelinput provides pure data models, input validation, target
// masking, revision comparison, and availability evaluation for platform
// notification channels (C/U03).
package channelinput

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strconv"
	"strings"
)

// Supported notification channel kinds.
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

// Supported SMTP transport security modes.
const (
	SMTPTLSModeStartTLS = "starttls"
	SMTPTLSModeTLS      = "tls"
	SMTPTLSModeNone     = "none"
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
	MaxSMTPHostLength      = 253
	MaxSMTPEmailLength     = 254
	MaxSMTPUsernameLength  = 256
	MaxSMTPPasswordLength  = 512
	MaxSMTPRecipients      = 20
)

// Sentinel errors distinguishing duplicate names, optimistic revision conflicts,
// and unavailable channels from field validation (*httpx.FieldErrors).
var (
	ErrDuplicateName      = errors.New("渠道名称已存在")
	ErrRevisionConflict   = errors.New("渠道配置已被更新，请刷新后重试")
	ErrChannelUnavailable = errors.New("通知渠道当前不可用")
)

// SMTPConfig is the canonical non-password connection configuration sealed in
// notification_channels.url_enc for SMTP channels.
type SMTPConfig struct {
	Host     string   `json:"host"`
	Port     int      `json:"port"`
	TLSMode  string   `json:"tlsMode"`
	From     string   `json:"from"`
	To       []string `json:"to"`
	Username string   `json:"username,omitempty"`
}

// EncodeSMTPTarget serializes a validated SMTPConfig for encrypted persistence.
func EncodeSMTPTarget(cfg SMTPConfig) (string, error) {
	raw, err := json.Marshal(cfg)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

// DecodeSMTPTarget parses a sealed SMTP target JSON payload.
func DecodeSMTPTarget(raw string) (SMTPConfig, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || !strings.HasPrefix(trimmed, "{") {
		return SMTPConfig{}, false
	}
	var cfg SMTPConfig
	if err := json.Unmarshal([]byte(trimmed), &cfg); err != nil {
		return SMTPConfig{}, false
	}
	if cfg.Host == "" || cfg.Port < 1 || cfg.Port > 65535 || cfg.From == "" || len(cfg.To) == 0 {
		return SMTPConfig{}, false
	}
	switch cfg.TLSMode {
	case SMTPTLSModeStartTLS, SMTPTLSModeTLS, SMTPTLSModeNone:
	default:
		return SMTPConfig{}, false
	}
	return cfg, true
}

// MaskSMTPTarget returns host:port for a valid SMTP target without exposing
// email addresses or authentication credentials.
func MaskSMTPTarget(cfg SMTPConfig) string {
	host := strings.ToLower(strings.TrimSpace(cfg.Host))
	if host == "" || cfg.Port < 1 || cfg.Port > 65535 || containsControlChar(host) || containsWhitespace(host) {
		return ""
	}
	return net.JoinHostPort(host, strconv.Itoa(cfg.Port))
}

// MaskTarget returns the sanitized display host for any channel kind.
func MaskTarget(kind, raw string) string {
	if strings.EqualFold(strings.TrimSpace(kind), KindSMTP) {
		cfg, ok := DecodeSMTPTarget(raw)
		if !ok {
			return ""
		}
		return MaskSMTPTarget(cfg)
	}
	return MaskWebhookURL(raw)
}

// CreateChannelRequest is the flat JSON payload for POST /api/v1/system/notification-channels.
type CreateChannelRequest struct {
	Name          string   `json:"name" label:"渠道名称" required:"true" minLength:"1" maxLength:"128"`
	Kind          string   `json:"kind" label:"渠道方式" required:"true" enum:"webhook,wecom,dingtalk,feishu,smtp"`
	Enabled       bool     `json:"enabled" label:"是否启用"`
	Purposes      []string `json:"purposes,omitempty" label:"可用范围"`
	URL           string   `json:"url,omitempty" label:"接收地址" maxLength:"2048" writeOnly:"true"`
	SigningSecret string   `json:"signingSecret,omitempty" label:"签名密钥" maxLength:"512" writeOnly:"true"`
	SMTPHost      string   `json:"smtpHost,omitempty" label:"邮件服务器主机" maxLength:"253"`
	SMTPPort      int      `json:"smtpPort,omitempty" label:"邮件服务器端口" minimum:"1" maximum:"65535"`
	SMTPTLSMode   string   `json:"smtpTlsMode,omitempty" label:"传输加密方式" enum:"starttls,tls,none"`
	SMTPFrom      string   `json:"smtpFrom,omitempty" label:"发件人地址" maxLength:"254"`
	SMTPTo        []string `json:"smtpTo,omitempty" label:"收件人地址"`
	SMTPUsername  string   `json:"smtpUsername,omitempty" label:"认证账号" maxLength:"256"`
	SMTPPassword  string   `json:"smtpPassword,omitempty" label:"认证密码" maxLength:"512" writeOnly:"true"`
}

// String formats a redacted summary without exposing raw URLs, signing secrets,
// email addresses, usernames, or SMTP passwords.
func (r CreateChannelRequest) String() string {
	return formatChannelSummary(
		strings.TrimSpace(r.Name),
		strings.TrimSpace(r.Kind),
		r.Enabled,
		r.Purposes,
		requestMaskedTarget(r.Kind, r.URL, r.SMTPHost, r.SMTPPort),
		requestHasTarget(r.Kind, r.URL, r.SMTPHost, r.SMTPPort),
		strings.TrimSpace(r.SigningSecret) != "",
		strings.TrimSpace(r.SMTPPassword) != "",
		len(r.SMTPTo),
		0,
		false,
		false,
	)
}

// LogValue emits structured slog attributes without exposing secrets or addresses.
func (r CreateChannelRequest) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("name", strings.TrimSpace(r.Name)),
		slog.String("kind", strings.TrimSpace(r.Kind)),
		slog.Bool("enabled", r.Enabled),
		slog.Any("purposes", append([]string(nil), r.Purposes...)),
		slog.Bool("hasUrl", requestHasTarget(r.Kind, r.URL, r.SMTPHost, r.SMTPPort)),
		slog.String("maskedTarget", requestMaskedTarget(r.Kind, r.URL, r.SMTPHost, r.SMTPPort)),
		slog.Bool("hasSigningSecret", strings.TrimSpace(r.SigningSecret) != ""),
		slog.Bool("hasSmtpPassword", strings.TrimSpace(r.SMTPPassword) != ""),
		slog.Int("recipientCount", len(r.SMTPTo)),
	)
}

// UpdateChannelRequest is the flat JSON payload for PUT /api/v1/system/notification-channels/{id}.
type UpdateChannelRequest struct {
	Revision           int64    `json:"revision" label:"配置版本" required:"true" minimum:"1"`
	Name               string   `json:"name" label:"渠道名称" required:"true" minLength:"1" maxLength:"128"`
	Kind               string   `json:"kind,omitempty" label:"渠道方式" enum:"webhook,wecom,dingtalk,feishu,smtp"`
	Enabled            bool     `json:"enabled" label:"是否启用"`
	Purposes           []string `json:"purposes,omitempty" label:"可用范围"`
	URL                string   `json:"url,omitempty" label:"接收地址" maxLength:"2048" writeOnly:"true"`
	SigningSecret      string   `json:"signingSecret,omitempty" label:"签名密钥" maxLength:"512" writeOnly:"true"`
	ClearSigningSecret bool     `json:"clearSigningSecret,omitempty" label:"清除签名密钥"`
	SMTPHost           string   `json:"smtpHost,omitempty" label:"邮件服务器主机" maxLength:"253"`
	SMTPPort           int      `json:"smtpPort,omitempty" label:"邮件服务器端口" minimum:"1" maximum:"65535"`
	SMTPTLSMode        string   `json:"smtpTlsMode,omitempty" label:"传输加密方式" enum:"starttls,tls,none"`
	SMTPFrom           string   `json:"smtpFrom,omitempty" label:"发件人地址" maxLength:"254"`
	SMTPTo             []string `json:"smtpTo,omitempty" label:"收件人地址"`
	SMTPUsername       string   `json:"smtpUsername,omitempty" label:"认证账号" maxLength:"256"`
	SMTPPassword       string   `json:"smtpPassword,omitempty" label:"认证密码" maxLength:"512" writeOnly:"true"`
	ClearSMTPPassword  bool     `json:"clearSmtpPassword,omitempty" label:"清除认证密码"`
}

// String formats a redacted summary without exposing raw URLs, signing secrets,
// email addresses, usernames, or SMTP passwords.
func (r UpdateChannelRequest) String() string {
	return formatChannelSummary(
		strings.TrimSpace(r.Name),
		strings.TrimSpace(r.Kind),
		r.Enabled,
		r.Purposes,
		requestMaskedTarget(r.Kind, r.URL, r.SMTPHost, r.SMTPPort),
		requestHasTarget(r.Kind, r.URL, r.SMTPHost, r.SMTPPort),
		strings.TrimSpace(r.SigningSecret) != "",
		strings.TrimSpace(r.SMTPPassword) != "",
		len(r.SMTPTo),
		r.Revision,
		r.ClearSigningSecret || r.ClearSMTPPassword,
		false,
	)
}

// LogValue emits structured slog attributes without exposing secrets or addresses.
func (r UpdateChannelRequest) LogValue() slog.Value {
	return slog.GroupValue(
		slog.Int64("revision", r.Revision),
		slog.String("name", strings.TrimSpace(r.Name)),
		slog.String("kind", strings.TrimSpace(r.Kind)),
		slog.Bool("enabled", r.Enabled),
		slog.Any("purposes", append([]string(nil), r.Purposes...)),
		slog.Bool("hasUrl", requestHasTarget(r.Kind, r.URL, r.SMTPHost, r.SMTPPort)),
		slog.String("maskedTarget", requestMaskedTarget(r.Kind, r.URL, r.SMTPHost, r.SMTPPort)),
		slog.Bool("hasSigningSecret", strings.TrimSpace(r.SigningSecret) != ""),
		slog.Bool("clearSigningSecret", r.ClearSigningSecret),
		slog.Bool("hasSmtpPassword", strings.TrimSpace(r.SMTPPassword) != ""),
		slog.Bool("clearSmtpPassword", r.ClearSMTPPassword),
		slog.Int("recipientCount", len(r.SMTPTo)),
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
	SMTP             *SMTPConfig
	HasSigningSecret bool
	Revision         int64
}

// String formats a redacted summary without exposing raw targets or addresses.
func (e Existing) String() string {
	masked := MaskTarget(e.Kind, e.URL)
	if masked == "" && e.SMTP != nil {
		masked = MaskSMTPTarget(*e.SMTP)
	}
	return fmt.Sprintf(
		"Existing{kind=%q revision=%d hasUrl=%t maskedTarget=%q hasSigningSecret=%t}",
		strings.TrimSpace(e.Kind),
		e.Revision,
		strings.TrimSpace(e.URL) != "" || e.SMTP != nil,
		masked,
		e.HasSigningSecret,
	)
}

// LogValue emits structured slog attributes without exposing raw targets or addresses.
func (e Existing) LogValue() slog.Value {
	masked := MaskTarget(e.Kind, e.URL)
	if masked == "" && e.SMTP != nil {
		masked = MaskSMTPTarget(*e.SMTP)
	}
	return slog.GroupValue(
		slog.String("kind", strings.TrimSpace(e.Kind)),
		slog.Int64("revision", e.Revision),
		slog.Bool("hasUrl", strings.TrimSpace(e.URL) != "" || e.SMTP != nil),
		slog.String("maskedTarget", masked),
		slog.Bool("hasSigningSecret", e.HasSigningSecret),
	)
}

// Normalized holds the validated, normalized channel configuration returned by
// ValidateCreate and ValidateUpdate.
//
// URL holds the effective sealed target payload (canonical HTTPS URL for HTTP
// channels or canonical JSON SMTPConfig for SMTP channels). SigningSecret holds
// only newly submitted secret input (signing secret or SMTP password); when
// empty and ClearSigningSecret is false, the caller preserves existing ciphertext.
type Normalized struct {
	Name               string
	NameKey            string
	Kind               string
	URL                string
	SMTP               *SMTPConfig
	SigningSecret      string
	Enabled            bool
	Purposes           []string
	ClearSigningSecret bool
	ConnectionChanged  bool
}

// String formats a redacted summary without exposing raw targets, emails, or secrets.
func (n Normalized) String() string {
	masked := MaskTarget(n.Kind, n.URL)
	recipients := 0
	if n.SMTP != nil {
		masked = MaskSMTPTarget(*n.SMTP)
		recipients = len(n.SMTP.To)
	}
	return formatChannelSummary(
		n.Name,
		n.Kind,
		n.Enabled,
		n.Purposes,
		masked,
		n.URL != "",
		n.Kind != KindSMTP && n.SigningSecret != "",
		n.Kind == KindSMTP && n.SigningSecret != "",
		recipients,
		0,
		n.ClearSigningSecret,
		n.ConnectionChanged,
	)
}

// LogValue emits structured slog attributes without exposing raw targets, emails, or secrets.
func (n Normalized) LogValue() slog.Value {
	masked := MaskTarget(n.Kind, n.URL)
	recipients := 0
	if n.SMTP != nil {
		masked = MaskSMTPTarget(*n.SMTP)
		recipients = len(n.SMTP.To)
	}
	return slog.GroupValue(
		slog.String("name", n.Name),
		slog.String("nameKey", n.NameKey),
		slog.String("kind", n.Kind),
		slog.Bool("enabled", n.Enabled),
		slog.Any("purposes", append([]string(nil), n.Purposes...)),
		slog.Bool("hasUrl", n.URL != ""),
		slog.String("maskedTarget", masked),
		slog.Bool("hasSigningSecret", n.Kind != KindSMTP && n.SigningSecret != ""),
		slog.Bool("hasSmtpPassword", n.Kind == KindSMTP && n.SigningSecret != ""),
		slog.Int("recipientCount", recipients),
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

func requestMaskedTarget(kind, rawURL, smtpHost string, smtpPort int) string {
	if strings.EqualFold(strings.TrimSpace(kind), KindSMTP) || (strings.TrimSpace(rawURL) == "" && strings.TrimSpace(smtpHost) != "") {
		return MaskSMTPTarget(SMTPConfig{Host: smtpHost, Port: smtpPort})
	}
	return MaskWebhookURL(rawURL)
}

func requestHasTarget(kind, rawURL, smtpHost string, smtpPort int) bool {
	if strings.EqualFold(strings.TrimSpace(kind), KindSMTP) {
		return strings.TrimSpace(smtpHost) != "" && smtpPort > 0
	}
	return strings.TrimSpace(rawURL) != ""
}

func formatChannelSummary(
	name, kind string,
	enabled bool,
	purposes []string,
	maskedTarget string,
	hasTarget bool,
	hasSecret bool,
	hasSMTPPassword bool,
	recipientCount int,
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
		hasTarget,
		maskedTarget,
		hasSecret,
	)
	if hasSMTPPassword {
		b.WriteString(" hasSmtpPassword=true")
	}
	if recipientCount > 0 {
		fmt.Fprintf(&b, " recipientCount=%d", recipientCount)
	}
	if clearSecret {
		b.WriteString(" clearSigningSecret=true")
	}
	if connChanged {
		b.WriteString(" connectionChanged=true")
	}
	b.WriteByte('}')
	return b.String()
}
