package channelinput

import (
	"net"
	"net/mail"
	"net/netip"
	"net/url"
	"slices"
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

	if kind == KindSMTP {
		return validateSMTPCreate(req, name, purposes, &fe)
	}
	rejectUnexpectedSMTPFields(req.SMTPHost, req.SMTPPort, req.SMTPTLSMode, req.SMTPFrom, req.SMTPTo, req.SMTPUsername, req.SMTPPassword, false, &fe)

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

	if kind == KindSMTP {
		return validateSMTPUpdate(req, old, name, purposes, &fe)
	}
	rejectUnexpectedSMTPFields(req.SMTPHost, req.SMTPPort, req.SMTPTLSMode, req.SMTPFrom, req.SMTPTo, req.SMTPUsername, req.SMTPPassword, req.ClearSMTPPassword, &fe)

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

func rejectUnexpectedSMTPFields(host string, port int, tlsMode, from string, to []string, username, password string, clearPassword bool, fe *httpx.FieldErrors) {
	if strings.TrimSpace(host) != "" {
		fe.Add("smtpHost", "当前渠道方式不支持邮件服务器配置")
	}
	if port != 0 {
		fe.Add("smtpPort", "当前渠道方式不支持邮件服务器端口")
	}
	if strings.TrimSpace(tlsMode) != "" {
		fe.Add("smtpTlsMode", "当前渠道方式不支持邮件传输加密配置")
	}
	if strings.TrimSpace(from) != "" {
		fe.Add("smtpFrom", "当前渠道方式不支持发件人地址")
	}
	if len(to) > 0 {
		fe.Add("smtpTo", "当前渠道方式不支持收件人地址")
	}
	if strings.TrimSpace(username) != "" {
		fe.Add("smtpUsername", "当前渠道方式不支持邮件认证账号")
	}
	if strings.TrimSpace(password) != "" {
		fe.Add("smtpPassword", "当前渠道方式不支持邮件认证密码")
	}
	if clearPassword {
		fe.Add("clearSmtpPassword", "当前渠道方式不支持清除邮件认证密码")
	}
}

func validateSMTPCreate(req CreateChannelRequest, name string, purposes []string, fe *httpx.FieldErrors) (Normalized, error) {
	if strings.TrimSpace(req.URL) != "" {
		fe.Add("url", "邮件渠道请填写邮件服务器主机与端口")
	}
	if strings.TrimSpace(req.SigningSecret) != "" {
		fe.Add("signingSecret", "邮件渠道请使用认证密码字段")
	}

	hasInput := hasSMTPFields(req.SMTPHost, req.SMTPPort, req.SMTPTLSMode, req.SMTPFrom, req.SMTPTo, req.SMTPUsername, req.SMTPPassword, false)
	if !req.Enabled && !hasInput {
		if fe.Any() {
			return Normalized{}, fe.Err()
		}
		return Normalized{
			Name:     name,
			NameKey:  NormalizeNameKey(name),
			Kind:     KindSMTP,
			Enabled:  false,
			Purposes: purposes,
		}, nil
	}

	host := validateSMTPHost(req.SMTPHost, fe)
	port := validateSMTPPort(req.SMTPPort, fe)
	tlsMode := validateSMTPTLSMode(req.SMTPTLSMode, fe)
	from := validateSMTPEmail("smtpFrom", req.SMTPFrom, "请填写有效的发件人邮箱地址", fe)
	to := validateSMTPRecipients(req.SMTPTo, fe)
	username := validateSMTPUsername(req.SMTPUsername, fe)
	password := validateSMTPPassword(req.SMTPPassword, fe)

	if password != "" && username == "" {
		fe.Add("smtpUsername", "填写认证密码时请同时填写认证账号")
	}
	if username != "" && password == "" {
		fe.Add("smtpPassword", "填写认证账号时请同时填写认证密码")
	}

	if fe.Any() {
		return Normalized{}, fe.Err()
	}

	cfg := SMTPConfig{
		Host:     host,
		Port:     port,
		TLSMode:  tlsMode,
		From:     from,
		To:       to,
		Username: username,
	}
	encoded, err := EncodeSMTPTarget(cfg)
	if err != nil {
		fe.Add("smtpHost", "邮件服务器配置无效")
		return Normalized{}, fe.Err()
	}
	return Normalized{
		Name:              name,
		NameKey:           NormalizeNameKey(name),
		Kind:              KindSMTP,
		URL:               encoded,
		SMTP:              &cfg,
		SigningSecret:     password,
		Enabled:           req.Enabled,
		Purposes:          purposes,
		ConnectionChanged: false,
	}, nil
}

func validateSMTPUpdate(req UpdateChannelRequest, old Existing, name string, purposes []string, fe *httpx.FieldErrors) (Normalized, error) {
	if strings.TrimSpace(req.URL) != "" {
		fe.Add("url", "邮件渠道请填写邮件服务器主机与端口")
	}
	if strings.TrimSpace(req.SigningSecret) != "" {
		fe.Add("signingSecret", "邮件渠道请使用认证密码字段")
	}
	if req.ClearSigningSecret {
		fe.Add("clearSigningSecret", "邮件渠道请使用清除认证密码字段")
	}

	var oldSMTP *SMTPConfig
	if old.SMTP != nil {
		cp := *old.SMTP
		cp.To = append([]string(nil), old.SMTP.To...)
		oldSMTP = &cp
	} else if decoded, ok := DecodeSMTPTarget(old.URL); ok {
		oldSMTP = &decoded
	}

	hasInput := hasSMTPFields(req.SMTPHost, req.SMTPPort, req.SMTPTLSMode, req.SMTPFrom, req.SMTPTo, req.SMTPUsername, req.SMTPPassword, req.ClearSMTPPassword)
	if !hasInput {
		if req.Enabled && oldSMTP == nil {
			fe.Add("smtpHost", "启用邮件渠道时请填写邮件服务器主机")
			fe.Add("smtpPort", "启用邮件渠道时请填写邮件服务器端口")
			fe.Add("smtpFrom", "启用邮件渠道时请填写发件人邮箱地址")
			fe.Add("smtpTo", "启用邮件渠道时请至少填写一个收件人邮箱地址")
		}
		if fe.Any() {
			return Normalized{}, fe.Err()
		}
		var encoded string
		if oldSMTP != nil {
			var err error
			encoded, err = EncodeSMTPTarget(*oldSMTP)
			if err != nil {
				fe.Add("smtpHost", "邮件服务器配置无效")
				return Normalized{}, fe.Err()
			}
		}
		return Normalized{
			Name:              name,
			NameKey:           NormalizeNameKey(name),
			Kind:              KindSMTP,
			URL:               encoded,
			SMTP:              oldSMTP,
			Enabled:           req.Enabled,
			Purposes:          purposes,
			ConnectionChanged: false,
		}, nil
	}

	rawHost := req.SMTPHost
	if strings.TrimSpace(rawHost) == "" && oldSMTP != nil {
		rawHost = oldSMTP.Host
	}
	rawPort := req.SMTPPort
	if rawPort == 0 && oldSMTP != nil {
		rawPort = oldSMTP.Port
	}
	rawTLSMode := req.SMTPTLSMode
	if strings.TrimSpace(rawTLSMode) == "" && oldSMTP != nil {
		rawTLSMode = oldSMTP.TLSMode
	}
	rawFrom := req.SMTPFrom
	if strings.TrimSpace(rawFrom) == "" && oldSMTP != nil {
		rawFrom = oldSMTP.From
	}
	rawTo := req.SMTPTo
	if len(rawTo) == 0 && oldSMTP != nil {
		rawTo = oldSMTP.To
	}

	host := validateSMTPHost(rawHost, fe)
	port := validateSMTPPort(rawPort, fe)
	tlsMode := validateSMTPTLSMode(rawTLSMode, fe)
	from := validateSMTPEmail("smtpFrom", rawFrom, "请填写有效的发件人邮箱地址", fe)
	to := validateSMTPRecipients(rawTo, fe)
	newPassword := validateSMTPPassword(req.SMTPPassword, fe)

	var username string
	if req.ClearSMTPPassword {
		if newPassword != "" {
			fe.Add("clearSmtpPassword", "填写新认证密码时不能同时清除认证密码")
		}
		if strings.TrimSpace(req.SMTPUsername) != "" {
			fe.Add("clearSmtpPassword", "清除认证密码时请清空认证账号")
		}
		username = ""
	} else if strings.TrimSpace(req.SMTPUsername) != "" {
		username = validateSMTPUsername(req.SMTPUsername, fe)
	} else if oldSMTP != nil {
		username = oldSMTP.Username
	}

	hostPortChanged := oldSMTP != nil && (host != oldSMTP.Host || port != oldSMTP.Port)
	usernameChanged := oldSMTP != nil && !req.ClearSMTPPassword && username != oldSMTP.Username
	endpointChanged := hostPortChanged || usernameChanged
	if hostPortChanged && req.ClearSMTPPassword {
		fe.Add("clearSmtpPassword", "仅邮件服务器主机和端口未变更时允许清除认证密码")
	}
	if endpointChanged && old.HasSigningSecret && newPassword == "" && username != "" {
		fe.Add("smtpPassword", "邮件服务器或认证账号已变更，请重新填写认证密码")
	}

	if newPassword != "" && username == "" {
		fe.Add("smtpUsername", "填写认证密码时请同时填写认证账号")
	}
	hasEffectivePassword := newPassword != "" || (old.HasSigningSecret && !endpointChanged && !req.ClearSMTPPassword)
	if username != "" && !hasEffectivePassword && !endpointChanged {
		fe.Add("smtpPassword", "填写认证账号时请同时填写认证密码")
	}

	if fe.Any() {
		return Normalized{}, fe.Err()
	}

	next := SMTPConfig{
		Host:     host,
		Port:     port,
		TLSMode:  tlsMode,
		From:     from,
		To:       to,
		Username: username,
	}
	encoded, err := EncodeSMTPTarget(next)
	if err != nil {
		fe.Add("smtpHost", "邮件服务器配置无效")
		return Normalized{}, fe.Err()
	}

	targetChanged := oldSMTP == nil ||
		next.Host != oldSMTP.Host ||
		next.Port != oldSMTP.Port ||
		next.TLSMode != oldSMTP.TLSMode ||
		next.From != oldSMTP.From ||
		!slices.Equal(next.To, oldSMTP.To) ||
		next.Username != oldSMTP.Username
	connChanged := targetChanged || newPassword != "" || req.ClearSMTPPassword

	return Normalized{
		Name:               name,
		NameKey:            NormalizeNameKey(name),
		Kind:               KindSMTP,
		URL:                encoded,
		SMTP:               &next,
		SigningSecret:      newPassword,
		Enabled:            req.Enabled,
		Purposes:           purposes,
		ClearSigningSecret: req.ClearSMTPPassword,
		ConnectionChanged:  connChanged,
	}, nil
}

func hasSMTPFields(host string, port int, tlsMode, from string, to []string, username, password string, clearPassword bool) bool {
	return strings.TrimSpace(host) != "" ||
		port != 0 ||
		strings.TrimSpace(tlsMode) != "" ||
		strings.TrimSpace(from) != "" ||
		len(to) > 0 ||
		strings.TrimSpace(username) != "" ||
		strings.TrimSpace(password) != "" ||
		clearPassword
}

func validateSMTPHost(raw string, fe *httpx.FieldErrors) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		fe.Add("smtpHost", "请填写邮件服务器主机")
		return ""
	}
	if containsControlChar(raw) || containsWhitespace(trimmed) || len(trimmed) > MaxSMTPHostLength {
		fe.Add("smtpHost", "邮件服务器主机格式无效")
		return ""
	}
	if strings.ContainsAny(trimmed, "/\\@#?\"'") {
		fe.Add("smtpHost", "请填写邮件服务器主机名或地址，不要包含协议、路径或端口")
		return ""
	}
	candidate := trimmed
	if strings.HasPrefix(candidate, "[") && strings.HasSuffix(candidate, "]") {
		candidate = candidate[1 : len(candidate)-1]
	}
	if addr, err := netip.ParseAddr(candidate); err == nil {
		if addr.Zone() != "" {
			fe.Add("smtpHost", "邮件服务器主机地址无效")
			return ""
		}
		return addr.Unmap().String()
	}
	if strings.Contains(trimmed, ":") {
		fe.Add("smtpHost", "请分别填写邮件服务器主机与端口")
		return ""
	}
	lower := strings.ToLower(trimmed)
	if lower == "." || strings.HasPrefix(lower, ".") || strings.HasSuffix(lower, ".") || strings.Contains(lower, "..") {
		fe.Add("smtpHost", "邮件服务器主机名无效")
		return ""
	}
	for _, label := range strings.Split(lower, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			fe.Add("smtpHost", "邮件服务器主机名无效")
			return ""
		}
		for i := 0; i < len(label); i++ {
			ch := label[i]
			if !((ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9') || ch == '-') {
				fe.Add("smtpHost", "邮件服务器主机名无效")
				return ""
			}
		}
	}
	return lower
}

func validateSMTPPort(port int, fe *httpx.FieldErrors) int {
	if port < 1 || port > 65535 {
		fe.Add("smtpPort", "邮件服务器端口须在 1 至 65535 之间")
		return 0
	}
	return port
}

func validateSMTPTLSMode(raw string, fe *httpx.FieldErrors) string {
	v := strings.ToLower(strings.TrimSpace(raw))
	if v == "" {
		return SMTPTLSModeStartTLS
	}
	switch v {
	case SMTPTLSModeStartTLS, SMTPTLSModeTLS, SMTPTLSModeNone:
		return v
	default:
		fe.Add("smtpTlsMode", "传输加密方式仅支持 starttls、tls 或 none")
		return ""
	}
}

func parseStrictEmail(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > MaxSMTPEmailLength || containsControlChar(raw) || containsWhitespace(trimmed) {
		return "", false
	}
	if strings.ContainsAny(trimmed, "<>,;\"\\") {
		return "", false
	}
	parsed, err := mail.ParseAddress(trimmed)
	if err != nil || parsed.Name != "" || parsed.Address != trimmed {
		return "", false
	}
	at := strings.LastIndexByte(trimmed, '@')
	if at <= 0 || at == len(trimmed)-1 {
		return "", false
	}
	local, domain := trimmed[:at], strings.ToLower(trimmed[at+1:])
	if len(local) > 64 || len(domain) > 253 || strings.HasPrefix(domain, ".") || strings.HasSuffix(domain, ".") || strings.Contains(domain, "..") {
		return "", false
	}
	for _, label := range strings.Split(domain, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", false
		}
		for i := 0; i < len(label); i++ {
			ch := label[i]
			if !((ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9') || ch == '-') {
				return "", false
			}
		}
	}
	return local + "@" + domain, true
}

func validateSMTPEmail(field, raw, msg string, fe *httpx.FieldErrors) string {
	email, ok := parseStrictEmail(raw)
	if !ok {
		fe.Add(field, msg)
		return ""
	}
	return email
}

func validateSMTPRecipients(raw []string, fe *httpx.FieldErrors) []string {
	if len(raw) == 0 {
		fe.Add("smtpTo", "请至少填写一个收件人邮箱地址")
		return nil
	}
	out := make([]string, 0, len(raw))
	seen := make(map[string]struct{}, len(raw))
	for _, item := range raw {
		email, ok := parseStrictEmail(item)
		if !ok {
			fe.Add("smtpTo", "收件人列表中包含无效的邮箱地址")
			return nil
		}
		key := strings.ToLower(email)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, email)
	}
	if len(out) == 0 {
		fe.Add("smtpTo", "请至少填写一个收件人邮箱地址")
		return nil
	}
	if len(out) > MaxSMTPRecipients {
		fe.Add("smtpTo", "收件人数量不能超过 20 个")
		return nil
	}
	return out
}

func validateSMTPUsername(raw string, fe *httpx.FieldErrors) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if containsControlChar(raw) {
		fe.Add("smtpUsername", "认证账号不能包含控制字符")
		return ""
	}
	if len(trimmed) > MaxSMTPUsernameLength {
		fe.Add("smtpUsername", "认证账号长度不能超过 256 个字符")
		return ""
	}
	return trimmed
}

func validateSMTPPassword(raw string, fe *httpx.FieldErrors) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if containsControlChar(raw) {
		fe.Add("smtpPassword", "认证密码不能包含控制字符")
		return ""
	}
	if len(trimmed) > MaxSMTPPasswordLength {
		fe.Add("smtpPassword", "认证密码长度不能超过 512 个字符")
		return ""
	}
	return trimmed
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
	case KindWebhook, KindWeCom, KindDingTalk, KindFeishu, KindSMTP:
		return kind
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
		case KindWebhook, KindWeCom, KindDingTalk, KindFeishu, KindSMTP:
			return oldKind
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
	case KindWebhook, KindWeCom, KindDingTalk, KindFeishu, KindSMTP:
		return reqKind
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
