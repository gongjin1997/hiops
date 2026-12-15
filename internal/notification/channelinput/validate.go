package channelinput

import (
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"hiops/internal/httpx"
)

// NormalizeNameKey normalizes a channel name for case-insensitive duplicate checking.
func NormalizeNameKey(name string) string {
	return strings.ToLower(strings.TrimSpace(name))
}

// ParsePurpose validates a required notification purpose query parameter (alert or task).
func ParsePurpose(raw string) (string, error) {
	v := strings.ToLower(strings.TrimSpace(raw))
	if v == "" {
		var fe httpx.FieldErrors
		fe.Add("purpose", "请指定通知用途")
		return "", fe.Err()
	}
	if v != PurposeAlert && v != PurposeTask {
		var fe httpx.FieldErrors
		fe.Add("purpose", "不支持的通知用途，仅支持告警或长任务")
		return "", fe.Err()
	}
	return v, nil
}

// CheckRevision validates that expected is positive and matches actual.
// Non-positive expected revisions return *httpx.FieldErrors on "revision";
// positive mismatches return ErrRevisionConflict.
func CheckRevision(expected, actual int64) error {
	if expected <= 0 {
		var fe httpx.FieldErrors
		fe.Add("revision", "配置版本必须为正整数")
		return fe.Err()
	}
	if expected != actual {
		return ErrRevisionConflict
	}
	return nil
}

// ValidateTest validates a channel test request (requires a positive revision).
func ValidateTest(req TestChannelRequest) error {
	if req.Revision <= 0 {
		var fe httpx.FieldErrors
		fe.Add("revision", "配置版本必须为正整数")
		return fe.Err()
	}
	return nil
}

// MaskWebhookURL extracts only host[:port] from a valid HTTPS webhook URL.
// Default HTTPS port 443 is omitted. Invalid, empty, or unsafe inputs return ""
// so raw URLs, credentials, paths, and query parameters are never echoed.
func MaskWebhookURL(raw string) string {
	_, masked, ok := parseWebhookURL(raw)
	if !ok {
		return ""
	}
	return masked
}

// ValidateCreate validates and normalizes a create-channel request.
func ValidateCreate(req CreateChannelRequest) (Normalized, error) {
	var fe httpx.FieldErrors

	name := validateName(req.Name, &fe)
	kind := validateKindCreate(req.Kind, &fe)
	purposes := normalizePurposes(req.Purposes, req.Enabled, &fe)

	normalizedURL := ""
	if strings.TrimSpace(req.URL) == "" {
		if req.Enabled {
			fe.Add("url", "启用渠道时请填写接收地址")
		}
	} else {
		u, _, ok := parseWebhookURL(req.URL)
		if !ok {
			fe.Add("url", webhookURLErrorMessage(req.URL))
		} else {
			normalizedURL = u
		}
	}

	secret := validateSigningSecret(req.SigningSecret, &fe)
	validateRobot(kind, normalizedURL, secret, &fe)

	if fe.Any() {
		return Normalized{}, fe.Err()
	}

	return Normalized{
		Name:               name,
		NameKey:            NormalizeNameKey(name),
		Kind:               kind,
		URL:                normalizedURL,
		SigningSecret:      secret,
		Enabled:            req.Enabled,
		Purposes:           purposes,
		ClearSigningSecret: false,
		ConnectionChanged:  false,
	}, nil
}

// ValidateUpdate validates and normalizes an update-channel request against the
// persisted channel snapshot passed in old.
func ValidateUpdate(req UpdateChannelRequest, old Existing) (Normalized, error) {
	var fe httpx.FieldErrors

	if req.Revision <= 0 {
		fe.Add("revision", "配置版本必须为正整数")
	} else if old.Revision > 0 && req.Revision != old.Revision {
		return Normalized{}, ErrRevisionConflict
	}

	name := validateName(req.Name, &fe)
	kind := validateKindUpdate(req.Kind, old.Kind, &fe)
	purposes := normalizePurposes(req.Purposes, req.Enabled, &fe)

	oldURL := strings.TrimSpace(old.URL)
	oldCanonical := oldURL
	if u, _, ok := parseWebhookURL(oldURL); ok {
		oldCanonical = u
	}

	effectiveURL := oldURL
	urlChanged := false
	urlInvalid := false
	if strings.TrimSpace(req.URL) != "" {
		u, _, ok := parseWebhookURL(req.URL)
		if !ok {
			urlInvalid = true
			fe.Add("url", webhookURLErrorMessage(req.URL))
		} else {
			effectiveURL = u
			urlChanged = u != oldCanonical
		}
	}

	if req.Enabled && effectiveURL == "" && !urlInvalid {
		fe.Add("url", "启用渠道时请填写接收地址")
	}

	secret := validateSigningSecret(req.SigningSecret, &fe)
	hasNewSecret := secret != ""
	validateRobot(kind, effectiveURL, secret, &fe)

	if hasNewSecret && req.ClearSigningSecret {
		fe.Add("clearSigningSecret", "填写新签名密钥时不能同时清除签名密钥")
	} else if urlChanged {
		if req.ClearSigningSecret {
			fe.Add("clearSigningSecret", "仅接收地址未变更时允许清除签名密钥")
		}
		if old.HasSigningSecret && !hasNewSecret {
			fe.Add("signingSecret", "接收地址已变更，请重新填写签名密钥")
		}
	}

	if fe.Any() {
		return Normalized{}, fe.Err()
	}

	connChanged := urlChanged || hasNewSecret || req.ClearSigningSecret

	return Normalized{
		Name:               name,
		NameKey:            NormalizeNameKey(name),
		Kind:               kind,
		URL:                effectiveURL,
		SigningSecret:      secret,
		Enabled:            req.Enabled,
		Purposes:           purposes,
		ClearSigningSecret: req.ClearSigningSecret,
		ConnectionChanged:  connChanged,
	}, nil
}

func validateName(raw string, fe *httpx.FieldErrors) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		fe.Add("name", "请填写渠道名称")
		return ""
	}
	if containsControlChar(raw) {
		fe.Add("name", "渠道名称不能包含控制字符")
		return ""
	}
	if utf8.RuneCountInString(trimmed) > MaxNameRunes {
		fe.Add("name", "渠道名称长度不能超过 128 个字符")
		return ""
	}
	return trimmed
}

func validateKindCreate(raw string, fe *httpx.FieldErrors) string {
	kind := strings.ToLower(strings.TrimSpace(raw))
	switch kind {
	case "":
		fe.Add("kind", "请选择渠道方式")
		return ""
	case KindWebhook, KindWeCom, KindDingTalk, KindFeishu:
		return kind
	case KindSMTP:
		fe.Add("kind", "邮件（SMTP）方式暂未开放，请使用 Webhook")
		return ""
	default:
		fe.Add("kind", "不支持的渠道方式")
		return ""
	}
}

func validateKindUpdate(rawReq, rawOld string, fe *httpx.FieldErrors) string {
	oldKind := strings.ToLower(strings.TrimSpace(rawOld))
	reqKind := strings.ToLower(strings.TrimSpace(rawReq))

	if reqKind == "" {
		switch oldKind {
		case KindWebhook, KindWeCom, KindDingTalk, KindFeishu:
			return oldKind
		case KindSMTP:
			fe.Add("kind", "邮件（SMTP）方式暂未开放，暂不支持保存修改")
			return ""
		default:
			fe.Add("kind", "当前渠道方式不受支持")
			return ""
		}
	}

	if oldKind != "" && reqKind != oldKind {
		fe.Add("kind", "渠道创建后不能更改渠道方式")
		return ""
	}

	switch reqKind {
	case KindWebhook, KindWeCom, KindDingTalk, KindFeishu:
		return reqKind
	case KindSMTP:
		fe.Add("kind", "邮件（SMTP）方式暂未开放，暂不支持保存修改")
		return ""
	default:
		fe.Add("kind", "不支持的渠道方式")
		return ""
	}
}

// RobotHost is also checked just before dispatch, after decrypting the URL.
func RobotHost(kind string) string {
	switch kind {
	case KindWeCom:
		return "qyapi.weixin.qq.com"
	case KindDingTalk:
		return "oapi.dingtalk.com"
	case KindFeishu:
		return "open.feishu.cn"
	}
	return ""
}

func validateRobot(kind, raw, secret string, fe *httpx.FieldErrors) {
	host := RobotHost(kind)
	if host == "" {
		return
	}
	if raw != "" && MaskWebhookURL(raw) != host {
		fe.Add("url", "请使用 "+host+" 的 HTTPS 标准端口地址")
	}
	if kind == KindWeCom && secret != "" {
		fe.Add("signingSecret", "企业微信机器人不支持签名密钥")
	}
}

func normalizePurposes(raw []string, required bool, fe *httpx.FieldErrors) []string {
	var hasAlert, hasTask, invalid bool
	for _, item := range raw {
		switch strings.ToLower(strings.TrimSpace(item)) {
		case PurposeAlert:
			hasAlert = true
		case PurposeTask:
			hasTask = true
		default:
			invalid = true
		}
	}
	if invalid {
		fe.Add("purposes", "可用范围仅支持告警和长任务")
	}

	out := make([]string, 0, 2)
	if hasAlert {
		out = append(out, PurposeAlert)
	}
	if hasTask {
		out = append(out, PurposeTask)
	}
	if required && len(out) == 0 && !invalid {
		fe.Add("purposes", "启用渠道时请至少选择一种可用范围")
	}
	return out
}

func validateSigningSecret(raw string, fe *httpx.FieldErrors) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if containsControlChar(raw) {
		fe.Add("signingSecret", "签名密钥不能包含控制字符")
		return ""
	}
	if len(trimmed) > MaxSigningSecretLength {
		fe.Add("signingSecret", "签名密钥长度不能超过 512 个字符")
		return ""
	}
	return trimmed
}

func parseWebhookURL(raw string) (normalized string, masked string, ok bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > MaxURLLength {
		return "", "", false
	}
	if containsControlChar(raw) {
		return "", "", false
	}
	if containsWhitespace(trimmed) || strings.ContainsRune(trimmed, '#') {
		return "", "", false
	}
	if !strings.HasPrefix(strings.ToLower(trimmed), "https://") {
		return "", "", false
	}

	u, err := url.Parse(trimmed)
	if err != nil {
		return "", "", false
	}
	if !strings.EqualFold(u.Scheme, "https") || u.Opaque != "" {
		return "", "", false
	}
	if u.User != nil {
		return "", "", false
	}
	if u.Fragment != "" || u.RawFragment != "" {
		return "", "", false
	}
	if u.Host == "" || strings.HasSuffix(u.Host, ":") || strings.ContainsAny(u.Host, "\\/@ \t\r\n") {
		return "", "", false
	}

	host := strings.ToLower(u.Hostname())
	if host == "" || host == "." || strings.Contains(host, "..") {
		return "", "", false
	}
	if strings.HasPrefix(u.Host, "[") {
		addr, err := netip.ParseAddr(host)
		if err != nil || !addr.Is6() || addr.Zone() != "" {
			return "", "", false
		}
	}

	port := u.Port()
	if port != "" {
		if !isValidPort(port) {
			return "", "", false
		}
	}

	if strings.Contains(host, ":") {
		if port != "" && port != "443" {
			masked = net.JoinHostPort(host, port)
		} else {
			masked = "[" + host + "]"
		}
	} else {
		if port != "" && port != "443" {
			masked = net.JoinHostPort(host, port)
		} else {
			masked = host
		}
	}

	u.Scheme = "https"
	u.Host = masked
	return u.String(), masked, true
}

func webhookURLErrorMessage(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if containsControlChar(raw) {
		return "接收地址不能包含控制字符"
	}
	if len(trimmed) > MaxURLLength {
		return "接收地址长度不能超过 2048 个字符"
	}
	if strings.Contains(trimmed, "#") {
		return "接收地址不能包含片段标识"
	}
	if u, err := url.Parse(trimmed); err == nil {
		if u.User != nil {
			return "接收地址不能包含用户信息"
		}
		if !strings.EqualFold(u.Scheme, "https") {
			return "接收地址必须使用 HTTPS 协议"
		}
		if u.Hostname() == "" {
			return "接收地址缺少有效主机名"
		}
		if strings.HasSuffix(u.Host, ":") || (u.Port() != "" && !isValidPort(u.Port())) {
			return "接收地址端口号无效"
		}
	}
	return "请填写有效的 HTTPS 接收地址"
}

func isValidPort(port string) bool {
	if port == "" || (len(port) > 1 && port[0] == '0') {
		return false
	}
	for i := 0; i < len(port); i++ {
		if port[i] < '0' || port[i] > '9' {
			return false
		}
	}
	n, err := strconv.Atoi(port)
	return err == nil && n >= 1 && n <= 65535
}

func containsControlChar(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}

func containsWhitespace(s string) bool {
	for _, r := range s {
		if unicode.IsSpace(r) {
			return true
		}
	}
	return false
}
