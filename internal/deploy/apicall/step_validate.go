package apicall

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"mime"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"hiops/internal/deploy/urlrule"
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/outbound"
)

// ExecutionCapabilities declares whether the runtime currently provides safe,
// audited execution adapters for platform-side or host-side sendAPI steps.
// The zero value fails closed so sendAPI remains disabled until safe execution
// capability is explicitly enabled.
type ExecutionCapabilities struct {
	PlatformExecutorReady bool
	RemoteExecutorReady   bool
}

// ValidationContext supplies the environment/application ownership scope,
// sanitized API call rules snapshot (from ListAPICallRulesTx), offline outbound
// policy, and capability flags without performing any network or DB I/O.
type ValidationContext struct {
	EnvID                          string
	AppID                          string
	Rules                          []APICallRule
	OutboundPolicy                 *outbound.Policy
	AllowTemplateURL               bool
	AllowLegacyBusinessSuccessCode bool
	PolicyTimeoutSeconds           int
	Capabilities                   ExecutionCapabilities
	RequireExecutionReady          bool
}

// AvailabilityReport mirrors the step-library availability metadata expected by
// internal/deploy/api/availability.go.
type AvailabilityReport struct {
	Available         bool     `json:"available"`
	UnavailableReason string   `json:"unavailableReason,omitempty"`
	FixPath           string   `json:"fixPath,omitempty"`
	Requires          []string `json:"requires,omitempty"`
}

var (
	placeholderVarRegex   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]{0,127}$`)
	outputKeyRegex        = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]{0,63}$`)
	paramKeyRegex         = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]{0,127}$`)
	refExprRegex          = regexp.MustCompile(`^\$\{[A-Za-z_][A-Za-z0-9_.-]{0,127}\}$`)
	inlineSecretValRegex  = regexp.MustCompile(`(?i)(?:postgres|postgresql|mysql|mongodb|redis)://|-----BEGIN [A-Z ]*PRIVATE KEY-----|\b(?:bearer|basic)\s+[a-z0-9._~+/=-]{8,}`)
	nonCanonicalIPv4Regex = regexp.MustCompile(`^(?:0[xX][0-9a-fA-F]+|0[0-7]+|[0-9]+)(?:\.(?:0[xX][0-9a-fA-F]+|0[0-7]+|[0-9]+)){0,3}$`)
)

func isHTTPToken(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isAlpha := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		isDigit := c >= '0' && c <= '9'
		if isAlpha || isDigit {
			continue
		}
		switch c {
		case '!', '#', '$', '%', '&', '\'', '*', '+', '-', '.', '^', '_', '`', '|', '~':
			continue
		default:
			return false
		}
	}
	return true
}

func isForbiddenHeaderName(k string) (string, bool) {
	lower := strings.ToLower(strings.TrimSpace(k))
	switch lower {
	case "authorization", "proxy-authorization", "cookie",
		strings.ToLower(HiopsSignatureHeader), strings.ToLower(HiopsDateHeader):
		return "认证凭据和签名头由接口调用规则自动注入，不能在步骤请求头中填写", true
	case "host", "content-length", "transfer-encoding", "connection", "proxy-connection", "te", "upgrade":
		return "禁止在步骤请求头中覆盖受控传输头", true
	}
	if isCredentialFieldName(k) {
		return "认证凭据须在「环境管理 › 接口调用」规则中配置，不能写在步骤请求头中", true
	}
	return "", false
}

func replaceUnquotedJSONTemplates(s string) (sanitized string, hasDynamic bool, ok bool) {
	var b strings.Builder
	b.Grow(len(s))
	inString := false
	escaped := false
	for i := 0; i < len(s); {
		ch := s[i]
		if inString {
			b.WriteByte(ch)
			if escaped {
				escaped = false
				i++
				continue
			}
			if ch == '\\' {
				escaped = true
				i++
				continue
			}
			if ch == '"' {
				inString = false
				i++
				continue
			}
			if ch == '$' && i+1 < len(s) && s[i+1] == '{' {
				if closeIdx := strings.IndexByte(s[i+2:], '}'); closeIdx > 0 && placeholderVarRegex.MatchString(s[i+2:i+2+closeIdx]) {
					hasDynamic = true
				}
			}
			i++
			continue
		}
		if ch == '"' {
			inString = true
			b.WriteByte(ch)
			i++
			continue
		}
		if ch == '$' && i+1 < len(s) && s[i+1] == '{' {
			closeIdx := strings.IndexByte(s[i+2:], '}')
			if closeIdx < 0 {
				return "", false, false
			}
			inner := s[i+2 : i+2+closeIdx]
			if !placeholderVarRegex.MatchString(inner) {
				return "", false, false
			}
			hasDynamic = true
			b.WriteByte('0')
			i += 2 + closeIdx + 1
			continue
		}
		b.WriteByte(ch)
		i++
	}
	return b.String(), hasDynamic, true
}

func inspectJSONStreamValue(dec *json.Decoder, depth int) (string, bool) {
	if depth > 32 {
		return "请求体嵌套层级过深，无法安全校验", false
	}
	tok, err := dec.Token()
	if err != nil {
		return "JSON 请求体格式无效", false
	}
	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			for dec.More() {
				kt, err := dec.Token()
				if err != nil {
					return "JSON 请求体格式无效", false
				}
				key, ok := kt.(string)
				if !ok {
					return "JSON 请求体格式无效", false
				}
				if isCredentialFieldName(key) {
					return "请求体不能包含明文认证凭据或敏感密钥字段", false
				}
				if reason, ok := inspectJSONStreamValue(dec, depth+1); !ok {
					return reason, false
				}
			}
			endTok, err := dec.Token()
			if err != nil {
				return "JSON 请求体格式无效", false
			}
			if endDelim, ok := endTok.(json.Delim); !ok || endDelim != '}' {
				return "JSON 请求体格式无效", false
			}
		case '[':
			for dec.More() {
				if reason, ok := inspectJSONStreamValue(dec, depth+1); !ok {
					return reason, false
				}
			}
			endTok, err := dec.Token()
			if err != nil {
				return "JSON 请求体格式无效", false
			}
			if endDelim, ok := endTok.(json.Delim); !ok || endDelim != ']' {
				return "JSON 请求体格式无效", false
			}
		default:
			return "JSON 请求体格式无效", false
		}
	case string:
		if inlineSecretValRegex.MatchString(t) {
			return "请求体不能包含明文认证凭据或私钥内容", false
		}
	}
	return "", true
}

func inspectStrictJSONBody(body string) (hasDynamic bool, reason string, ok bool) {
	sanitized, hasDyn, validTmpl := replaceUnquotedJSONTemplates(body)
	if !validTmpl {
		return false, "JSON 请求体中的参数占位符格式无效", false
	}
	dec := json.NewDecoder(strings.NewReader(sanitized))
	if msg, valid := inspectJSONStreamValue(dec, 0); !valid {
		return false, msg, false
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return false, "JSON 请求体包含多余内容", false
	}
	return hasDyn, "", true
}

func materializeTemplateSegment(raw string, allowTemplates bool) (materialized string, hasDynamic bool, ok bool) {
	var b strings.Builder
	b.Grow(len(raw))
	for i := 0; i < len(raw); {
		if raw[i] == '$' && i+1 < len(raw) && raw[i+1] == '{' {
			if !allowTemplates {
				return "", false, false
			}
			closeIdx := strings.IndexByte(raw[i+2:], '}')
			if closeIdx < 0 {
				return "", false, false
			}
			inner := raw[i+2 : i+2+closeIdx]
			if !placeholderVarRegex.MatchString(inner) {
				return "", false, false
			}
			hasDynamic = true
			b.WriteString("placeholder")
			i += 2 + closeIdx + 1
			continue
		}
		b.WriteByte(raw[i])
		i++
	}
	return b.String(), hasDynamic, true
}

func inspectQueryOrFormPairs(raw string, allowTemplates bool, label string) (hasDynamic bool, reason string, ok bool) {
	if raw == "" {
		return false, "", true
	}
	if strings.ContainsRune(raw, ';') {
		return false, label + "格式无效，请使用 & 分隔参数", false
	}
	for _, seg := range strings.Split(raw, "&") {
		if seg == "" {
			continue
		}
		rawKey, rawVal, _ := strings.Cut(seg, "=")
		if strings.Contains(rawKey, "${") {
			return false, label + "参数名不支持占位符，无法安全校验敏感键名", false
		}
		key, err := url.QueryUnescape(rawKey)
		if err != nil {
			return false, label + "编码格式无效", false
		}
		if isCredentialFieldName(key) {
			return false, label + "不允许包含认证凭据或敏感密钥字段", false
		}
		matVal, dyn, validTmpl := materializeTemplateSegment(rawVal, allowTemplates)
		if !validTmpl {
			return false, label + "中的参数占位符格式无效", false
		}
		if dyn {
			hasDynamic = true
		}
		decodedVal, err := url.QueryUnescape(matVal)
		if err != nil {
			return false, label + "编码格式无效", false
		}
		if inlineSecretValRegex.MatchString(decodedVal) || inlineSecretValRegex.MatchString(rawVal) {
			return false, label + "不能包含明文认证凭据或私钥内容", false
		}
		if !dyn {
			if origVal, err := url.QueryUnescape(rawVal); err == nil && inlineSecretValRegex.MatchString(origVal) {
				return false, label + "不能包含明文认证凭据或私钥内容", false
			}
		}
	}
	matAll, dynAll, validAll := materializeTemplateSegment(raw, allowTemplates)
	if !validAll {
		return false, label + "中的参数占位符格式无效", false
	}
	if dynAll {
		hasDynamic = true
	}
	parsed, err := url.ParseQuery(matAll)
	if err != nil {
		return false, label + "编码格式无效", false
	}
	for k, vals := range parsed {
		if isCredentialFieldName(k) {
			return false, label + "不允许包含认证凭据或敏感密钥字段", false
		}
		for _, v := range vals {
			if inlineSecretValRegex.MatchString(v) {
				return false, label + "不能包含明文认证凭据或私钥内容", false
			}
		}
	}
	return hasDynamic, "", true
}

func inspectRawBodyForSecrets(body string) (string, bool) {
	tb := strings.TrimSpace(body)
	if strings.HasPrefix(tb, "{") || strings.HasPrefix(tb, "[") {
		if _, reason, ok := inspectStrictJSONBody(tb); !ok {
			if strings.Contains(reason, "认证凭据") || strings.Contains(reason, "嵌套层级") {
				return reason, false
			}
		}
	}
	// Check single-line or multi-line key=value / key: value / "key": value patterns.
	if !strings.ContainsAny(tb, "\r\n \t") && strings.Contains(tb, "=") {
		if _, reason, ok := inspectQueryOrFormPairs(tb, true, "请求体"); !ok && strings.Contains(reason, "认证凭据") {
			return reason, false
		}
	}
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if line == "" {
			continue
		}
		for _, sep := range []string{"=", ":"} {
			if k, _, ok := strings.Cut(line, sep); ok {
				k = strings.Trim(strings.TrimSpace(k), `"'`)
				if k != "" && !strings.ContainsAny(k, " \t") && isCredentialFieldName(k) {
					return "请求体不能包含明文认证凭据或敏感密钥字段", false
				}
			}
		}
	}
	return "", true
}

func sanitizeURLSyntaxErr(err error) string {
	if err == nil {
		return ""
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		return "接口地址格式不正确"
	}
	return "接口地址无效：" + err.Error()
}

func scopedRulesForApp(rules []APICallRule, appID string) []APICallRule {
	appID = strings.TrimSpace(appID)
	if appID == "" || !isValidStepPGText(appID) {
		return nil
	}
	out := make([]APICallRule, 0, len(rules))
	for _, r := range rules {
		if strings.TrimSpace(r.AppID) != "" && r.AppID == appID {
			out = append(out, r)
		}
	}
	return out
}

// EvaluateAvailability reports whether sendAPI can be offered in the current
// environment step library. It fails closed whenever safe execution capability
// is not enabled or no valid HTTPS call rule exists for the current app.
func EvaluateAvailability(envID, appID string, rules []APICallRule, caps ExecutionCapabilities) AvailabilityReport {
	envID = strings.TrimSpace(envID)
	fixPath := ""
	if envID != "" && isValidStepPGText(envID) {
		fixPath = "/console/admin/environments/" + envID + "/apicall"
	}
	if !caps.PlatformExecutorReady {
		return AvailabilityReport{
			Available:         false,
			UnavailableReason: "当前尚未启用受控 API 调用执行能力，暂保持关闭",
			Requires:          []string{"api_call_executor", "api_call_rule"},
		}
	}
	scoped := scopedRulesForApp(rules, appID)
	validCount := 0
	for _, r := range scoped {
		if _, err := urlrule.ParseHTTPSPrefix(r.HTTPSPrefix); err == nil {
			validCount++
		}
	}
	if validCount == 0 {
		return AvailabilityReport{
			Available:         false,
			UnavailableReason: "本环境尚未配置接口调用规则",
			FixPath:           fixPath,
			Requires:          []string{"api_call_rule"},
		}
	}
	return AvailabilityReport{
		Available: true,
		Requires:  []string{"api_call_rule"},
	}
}

// validateURLPlaceholdersAndTail validates placeholder syntax (${var}) and
// path-safety across the entire URL (including after the first ${...} where
// urlrule.ValidateTemplateSyntax only inspects the static prefix).
func validateURLPlaceholdersAndTail(apiURL string) (hasTemplate bool, err error) {
	if strings.Contains(apiURL, "#") {
		return false, errors.New("接口地址不能包含锚点片段（#）")
	}
	var materialized strings.Builder
	i := 0
	for i < len(apiURL) {
		if i+1 < len(apiURL) && apiURL[i] == '$' && apiURL[i+1] == '{' {
			hasTemplate = true
			closeIdx := strings.IndexByte(apiURL[i+2:], '}')
			if closeIdx < 0 {
				return true, errors.New("接口地址中的参数占位符缺少结束符")
			}
			inner := apiURL[i+2 : i+2+closeIdx]
			if !placeholderVarRegex.MatchString(inner) {
				return true, errors.New("接口地址中的参数占位符名称无效")
			}
			materialized.WriteString("placeholder")
			i += 2 + closeIdx + 1
			continue
		}
		materialized.WriteByte(apiURL[i])
		i++
	}
	if hasTemplate {
		if err := urlrule.ValidateTemplateSyntax(materialized.String(), true); err != nil {
			return true, err
		}
	}
	return hasTemplate, nil
}

// CheckStaticTargetPolicy enforces offline SSRF protection on the static host
// of an HTTPS API URL (concrete or templated) without performing any DNS lookup
// or network access. When policy is nil, outbound.StrictDefault (fail-closed)
// is enforced.
func CheckStaticTargetPolicy(apiURL string, policy *outbound.Policy) error {
	trimmed := strings.TrimSpace(apiURL)
	if trimmed == "" || !isValidStepPGText(trimmed) || strings.ContainsAny(trimmed, "\r\n") {
		return errors.New("接口地址格式无效")
	}
	if err := urlrule.ValidateTemplateSyntax(trimmed, true); err != nil {
		return errors.New(sanitizeURLSyntaxErr(err))
	}
	sample := trimmed
	if idx := strings.Index(sample, "${"); idx >= 0 {
		sample = sample[:idx]
		if !strings.Contains(sample, "://") {
			return errors.New("接口地址缺少协议与主机")
		}
		if scheme, rest, ok := strings.Cut(sample, "://"); ok {
			if end := strings.IndexAny(rest, "/?#"); end >= 0 {
				sample = scheme + "://" + rest[:end] + "/"
			}
		}
	}
	u, err := url.Parse(sample)
	if err != nil {
		return errors.New("接口地址格式无效")
	}
	host := strings.TrimSpace(u.Hostname())
	if host == "" {
		return errors.New("接口地址缺少主机")
	}
	if strings.Contains(host, "%") {
		return errors.New("接口地址主机不能包含百分号或区域标识")
	}

	pol := outbound.StrictDefault
	if policy != nil {
		pol = *policy
	}

	normHost := strings.ToLower(strings.TrimRight(host, "."))
	switch normHost {
	case "metadata.google.internal", "metadata.goog":
		return errors.New("目标接口地址不允许指向受保护元数据主机")
	case "localhost", "localhost.localdomain":
		if pol.Strict {
			return errors.New("目标接口地址不符合当前环境出站安全策略")
		}
	}
	if strings.HasSuffix(normHost, ".localhost") && pol.Strict {
		return errors.New("目标接口地址不符合当前环境出站安全策略")
	}

	if addr, err := netip.ParseAddr(host); err == nil {
		if err := pol.Check(addr); err != nil {
			return errors.New("目标接口地址不符合当前环境出站安全策略")
		}
		return nil
	}
	// Reject non-canonical numeric/octal/hex/short IPv4 literals (e.g. 2130706433, 0177.0.0.1, 127.1).
	if nonCanonicalIPv4Regex.MatchString(normHost) {
		return errors.New("接口地址主机格式无效，请使用标准域名或规范 IP 地址")
	}
	return nil
}

// MatchRuleForTarget finds the most specific HTTPS API call rule in appID
// structurally matching apiURL. Ordering mirrors ListAPICallRulesTx +
// MatchAPICallRuleTx (longest path prefix, then name ASC, id ASC).
func MatchRuleForTarget(rules []APICallRule, appID, apiURL string, allowTemplate bool) (MatchedRuleInfo, bool, error) {
	apiURL = strings.TrimSpace(apiURL)
	if apiURL == "" || !isValidStepPGText(apiURL) || len(apiURL) > MaxStepURLBytes || strings.ContainsAny(apiURL, "\r\n") {
		return MatchedRuleInfo{}, false, errors.New("接口地址无效或超出长度限制")
	}
	if err := urlrule.ValidateTemplateSyntax(apiURL, true); err != nil {
		return MatchedRuleInfo{}, false, errors.New(sanitizeURLSyntaxErr(err))
	}
	hasTemplate, err := validateURLPlaceholdersAndTail(apiURL)
	if err != nil {
		return MatchedRuleInfo{}, false, err
	}
	if hasTemplate && !allowTemplate {
		return MatchedRuleInfo{}, false, errors.New("执行前接口地址不能包含未解析的参数占位符")
	}
	scoped := scopedRulesForApp(rules, appID)
	if len(scoped) == 0 {
		return MatchedRuleInfo{}, false, errors.New("当前环境尚未配置接口调用规则，请前往「环境管理 › 接口调用」配置规则后再保存")
	}
	slices.SortFunc(scoped, func(a, b APICallRule) int {
		if a.Name != b.Name {
			return strings.Compare(a.Name, b.Name)
		}
		return strings.Compare(a.ID, b.ID)
	})

	var best APICallRule
	bestPathLen := -1
	found := false
	for _, r := range scoped {
		prefix, perr := urlrule.ParseHTTPSPrefix(r.HTTPSPrefix)
		if perr != nil {
			continue
		}
		var merr error
		if hasTemplate {
			merr = prefix.CheckTemplate(apiURL)
		} else {
			merr = prefix.Match(apiURL)
		}
		if merr == nil {
			if !found || len(prefix.Path) > bestPathLen {
				best = r
				bestPathLen = len(prefix.Path)
				found = true
			}
		}
	}
	if !found {
		return MatchedRuleInfo{}, false, errors.New("这个地址没有登记接口调用规则，请前往「环境管理 › 接口调用」配置 HTTPS 规则后再保存")
	}
	return MatchedRuleInfo{
		ID:             best.ID,
		AppID:          best.AppID,
		Name:           best.Name,
		HTTPSPrefix:    best.HTTPSPrefix,
		AuthType:       strings.ToLower(strings.TrimSpace(best.AuthType)),
		HasCredentials: best.HasCredentials,
		PreMatch:       hasTemplate,
	}, true, nil
}

// ParseAndValidateStepInput combines strict JSON decoding and pure semantic,
// rule, outbound-policy, and capability validation into one G05-reporting call.
func ParseAndValidateStepInput(raw json.RawMessage, ctx ValidationContext, path, label string, fields *httpx.FieldErrors) (NormalizedStepInput, bool) {
	var fe httpx.FieldErrors
	target := fields
	if target == nil {
		target = &fe
	}
	in, parsedOK := ParseStepInput(raw, path, label, target)
	if !parsedOK {
		return NormalizedStepInput{}, false
	}
	return ValidateStepInput(in, ctx, path, label, target)
}

// ValidateStepInput validates a decoded StepInput against environment/app
// ownership, existing API call rules, offline outbound SSRF policy, HTTP method,
// headers, receiveParams, request body, timeout, response expectations, and
// execution capability guards without making any network or database calls.
func ValidateStepInput(in StepInput, ctx ValidationContext, path, label string, fields *httpx.FieldErrors) (NormalizedStepInput, bool) {
	var fe httpx.FieldErrors
	target := fields
	if target == nil {
		target = &fe
	}
	before := len(target.List())
	add := func(field, msg string) {
		addStepField(target, path, label, field, msg)
	}

	var norm NormalizedStepInput

	// 0. Environment & app ownership context + fail-closed execution gate.
	if ctx.EnvID != "" && !isValidStepPGText(ctx.EnvID) {
		add("apiUrl", "当前环境标识无效")
	}
	appID := strings.TrimSpace(ctx.AppID)
	if appID == "" || !isValidStepPGText(ctx.AppID) {
		add("apiUrl", "当前环境未绑定有效应用，无法校验接口调用规则")
	}
	if ctx.RequireExecutionReady && !ctx.Capabilities.PlatformExecutorReady {
		add("execMachine", "当前尚未启用受控 API 调用执行能力，步骤保持关闭")
	}

	// 1. Execution side (local only; remote remains closed).
	if !isValidStepPGText(in.ExecMachine) {
		add("execMachine", "执行侧参数包含无效字符")
	} else {
		side := strings.ToLower(strings.TrimSpace(in.ExecMachine))
		switch side {
		case "", ExecMachineLocal:
			norm.ExecMachine = ExecMachineLocal
		case ExecMachineRemote:
			add("execMachine", "当前仅支持平台侧受控调用（local），目标主机侧（remote）暂未开放安全执行能力")
		default:
			add("execMachine", "执行侧仅支持 local")
		}
	}

	// 2. Legacy auth migration block (must never be cleared silently by rule match).
	if !isValidStepPGText(in.AuthMigrationStatus) {
		add("authMigrationStatus", "认证迁移状态包含无效字符")
	} else if mig := strings.TrimSpace(in.AuthMigrationStatus); mig != "" {
		if mig == SendAPIAuthMigrationRequired {
			add("authMigrationStatus", "该接口调用步骤需重新配置认证，请前往「环境管理 › 接口调用」配置接口调用规则并更新模板")
		} else {
			add("authMigrationStatus", "不支持的认证迁移状态标记")
		}
	}

	// 3. HTTP method (platform side supports GET/POST/PUT/DELETE only).
	if !isValidStepPGText(in.Method) {
		add("apiType", "请求方法包含无效字符")
	} else {
		method := strings.ToUpper(strings.TrimSpace(in.Method))
		switch method {
		case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodDelete:
			norm.Method = method
		case "":
			add("apiType", "请选择请求方法（GET、POST、PUT、DELETE）")
		default:
			add("apiType", "平台侧 API 调用仅支持 GET、POST、PUT、DELETE")
		}
	}

	// 4. Target URL syntax, placeholder safety, offline outbound policy, and environment rule match.
	validateTargetURLAndRule(in, ctx, appID, &norm, add)

	// 5. Request body format, single-source guard, structured bodyFields, and raw body.
	validateRequestBody(in, norm.Method, &norm, add)

	// 6. Request headers (case-insensitive dedup, anti-credential, Content-Type conflict).
	validateRequestHeaders(in.Headers, &norm, add)

	// 7. receiveParams (key/value limits, dedup, anti-credential).
	validateReceiveParams(in.ReceiveParams, &norm, add)

	// 8. TimeoutSeconds vs execution.MaxAPICallSeconds (300s) and PolicyTimeoutSeconds.
	validateTimeout(in, ctx.PolicyTimeoutSeconds, &norm, add)

	// 9. Response expectations: successCode, successTexts, outParam.
	validateResponseExpectations(in, ctx.AllowLegacyBusinessSuccessCode, &norm, add)

	if len(target.List()) != before {
		return NormalizedStepInput{}, false
	}
	return norm, true
}

func validateTargetURLAndRule(in StepInput, ctx ValidationContext, appID string, norm *NormalizedStepInput, add func(string, string)) {
	if !isValidStepPGText(in.APIURL) {
		add("apiUrl", "接口地址包含无效字符")
		return
	}
	apiURL := strings.TrimSpace(in.APIURL)
	if apiURL == "" {
		add("apiUrl", "接口地址不能为空")
		return
	}
	if len(apiURL) > MaxStepURLBytes || strings.ContainsAny(apiURL, "\r\n") {
		add("apiUrl", "接口地址过长或包含非法换行符")
		return
	}
	if err := urlrule.ValidateTemplateSyntax(apiURL, true); err != nil {
		add("apiUrl", sanitizeURLSyntaxErr(err))
		return
	}
	hasTemplate, err := validateURLPlaceholdersAndTail(apiURL)
	if err != nil {
		add("apiUrl", sanitizeURLSyntaxErr(err))
		return
	}
	if hasTemplate && !ctx.AllowTemplateURL {
		add("apiUrl", "执行前接口地址不能包含未解析的参数占位符")
		return
	}
	if _, rawQuery, hasQuery := strings.Cut(apiURL, "?"); hasQuery {
		if _, reason, ok := inspectQueryOrFormPairs(rawQuery, ctx.AllowTemplateURL, "接口地址查询参数"); !ok {
			add("apiUrl", reason)
			return
		}
	}
	if err := CheckStaticTargetPolicy(apiURL, ctx.OutboundPolicy); err != nil {
		add("apiUrl", err.Error())
		return
	}
	norm.APIURL = apiURL
	norm.IsTemplateURL = hasTemplate

	if !isValidStepPGText(in.RuleID) {
		add("ruleId", "接口调用规则编号包含无效字符")
	}
	if !isValidStepPGText(in.AuthType) {
		add("authType", "认证方式包含无效字符")
	}

	declaredAuth := strings.ToLower(strings.TrimSpace(in.AuthType))
	if declaredAuth != "" {
		switch declaredAuth {
		case AuthTypeNone, AuthTypeBearer, AuthTypeBasic, AuthTypeHMACSHA256:
		default:
			add("authType", "认证方式仅支持 none、bearer、basic、hmac_sha256")
			declaredAuth = ""
		}
	}

	if appID == "" || !isValidStepPGText(ctx.AppID) {
		return
	}

	matched, ok, merr := MatchRuleForTarget(ctx.Rules, appID, apiURL, ctx.AllowTemplateURL)
	if !ok {
		add("apiUrl", merr.Error())
		return
	}

	scoped := scopedRulesForApp(ctx.Rules, appID)
	ruleID := strings.TrimSpace(in.RuleID)
	if ruleID != "" && isValidStepPGText(in.RuleID) {
		var explicit *APICallRule
		for i := range scoped {
			if scoped[i].ID == ruleID {
				explicit = &scoped[i]
				break
			}
		}
		if explicit == nil {
			add("ruleId", "所选接口调用规则不存在或不属于当前环境")
			return
		}
		if explicit.ID != matched.ID {
			add("ruleId", "所选接口调用规则与目标地址的最长匹配规则不一致")
			return
		}
	}

	switch matched.AuthType {
	case AuthTypeNone, AuthTypeBearer, AuthTypeBasic, AuthTypeHMACSHA256:
	default:
		add("authType", "匹配的接口调用规则认证方式无效")
		return
	}
	if declaredAuth != "" && declaredAuth != matched.AuthType {
		add("authType", "步骤声明的认证方式与匹配接口调用规则不一致")
		return
	}
	if matched.AuthType != AuthTypeNone && !matched.HasCredentials {
		add("authType", "匹配的接口调用规则需要认证凭据，但当前环境尚未配置凭据，请前往「环境管理 › 接口调用」补齐")
		return
	}

	norm.Rule = matched
}

func validateRequestBody(in StepInput, method string, norm *NormalizedStepInput, add func(string, string)) {
	if !isValidStepPGText(in.BodyFormat) {
		add("bodyFormat", "请求体格式包含无效字符")
		return
	}
	if !isValidStepPGText(in.Body) {
		add("body", "请求体包含无效字符")
		return
	}
	format := strings.ToLower(strings.TrimSpace(in.BodyFormat))
	hasRawBody := in.Body != ""
	hasFields := len(in.BodyFields) > 0

	if format == "" {
		switch {
		case hasFields && !hasRawBody:
			format = BodyFormatJSON
		case hasRawBody && !hasFields:
			format = BodyFormatRaw
		case !hasRawBody && !hasFields:
			format = BodyFormatNone
		default:
			format = BodyFormatJSON
		}
	}
	switch format {
	case BodyFormatNone, BodyFormatJSON, BodyFormatForm, BodyFormatRaw:
	default:
		add("bodyFormat", "请求体格式仅支持 none、json、form、raw")
		return
	}

	if hasRawBody && hasFields {
		add("body", "不能同时提交原始请求体（body）和键值请求体（bodyFields），请仅保留一种来源")
		return
	}
	if method == http.MethodGet && (hasRawBody || hasFields || format != BodyFormatNone) {
		if hasRawBody {
			add("body", "GET 请求不允许携带请求体")
		} else if hasFields {
			add("bodyFields", "GET 请求不允许携带请求体")
		} else {
			add("bodyFormat", "GET 请求的请求体格式须为空或 none")
		}
		return
	}
	if format == BodyFormatNone && (hasRawBody || hasFields) {
		if hasRawBody {
			add("body", "请求体格式为 none 时不能填写 body")
		}
		if hasFields {
			add("bodyFields", "请求体格式为 none 时不能填写 bodyFields")
		}
		return
	}
	if format == BodyFormatRaw && hasFields {
		add("bodyFields", "原始请求体格式（raw）不支持同时使用 bodyFields")
		return
	}

	norm.BodyFormat = format
	if hasRawBody {
		if len(in.Body) > MaxStepBodyBytes {
			add("body", "请求体长度不能超过 64 KiB")
			return
		}
		if inlineSecretValRegex.MatchString(in.Body) {
			add("body", "请求体不能包含明文认证凭据或私钥内容")
			return
		}
		hasDynBody := false
		switch format {
		case BodyFormatJSON:
			dyn, reason, ok := inspectStrictJSONBody(in.Body)
			if !ok {
				add("body", reason)
				return
			}
			hasDynBody = dyn
		case BodyFormatForm:
			dyn, reason, ok := inspectQueryOrFormPairs(in.Body, true, "表单请求体")
			if !ok {
				add("body", reason)
				return
			}
			hasDynBody = dyn
		case BodyFormatRaw:
			if reason, ok := inspectRawBodyForSecrets(in.Body); !ok {
				add("body", reason)
				return
			}
		}
		norm.Body = in.Body
		norm.EncodedBody = in.Body
		norm.HasDynamicBodyRefs = hasDynBody
		if format == BodyFormatForm {
			norm.ContentType = "application/x-www-form-urlencoded"
		} else {
			norm.ContentType = "application/json"
		}
		return
	}

	if !hasFields {
		return
	}
	if len(in.BodyFields) > MaxStepBodyFields {
		add("bodyFields", fmt.Sprintf("键值请求体最多支持 %d 项", MaxStepBodyFields))
		return
	}

	seenKeys := map[string]bool{}
	normFields := make([]StepBodyField, 0, len(in.BodyFields))
	jsonObj := make(map[string]any, len(in.BodyFields))
	formVals := url.Values{}
	hasDynamicRef := false
	fieldsValid := true

	for i, bf := range in.BodyFields {
		rowPath := fmt.Sprintf("bodyFields[%d]", i)
		if !isValidStepPGText(bf.Key) {
			add(rowPath+".key", "字段键包含无效字符")
			fieldsValid = false
			continue
		}
		key := strings.TrimSpace(bf.Key)
		if key == "" || len(key) > MaxStepBodyFieldKeyBytes || strings.ContainsAny(key, "\r\n") {
			add(rowPath+".key", "字段键不能为空且不超过 128 字节")
			fieldsValid = false
			continue
		}
		if seenKeys[key] {
			add(rowPath+".key", "请求体字段键不能重复")
			fieldsValid = false
			continue
		}
		if isCredentialFieldName(key) {
			add(rowPath+".key", "请求体字段不允许使用敏感凭据键名，请在接口调用规则中配置认证")
			fieldsValid = false
			continue
		}
		seenKeys[key] = true

		if !isValidStepPGText(bf.Type) {
			add(rowPath+".type", "字段类型包含无效字符")
			fieldsValid = false
			continue
		}
		ft := strings.ToLower(strings.TrimSpace(bf.Type))
		switch ft {
		case BodyFieldTypeString:
			s, ok := bf.Value.(string)
			if !ok || !isValidStepPGText(s) {
				add(rowPath+".value", "文本类型字段值须为有效字符串")
				fieldsValid = false
				continue
			}
			if inlineSecretValRegex.MatchString(s) {
				add(rowPath+".value", "请求体字段值不能包含明文认证凭据或私钥内容")
				fieldsValid = false
				continue
			}
			normFields = append(normFields, StepBodyField{Key: key, Value: s, Type: ft})
			jsonObj[key] = s
			formVals.Set(key, s)
		case BodyFieldTypeNumber:
			numVal, formStr, ok := normalizeBodyNumber(bf.Value)
			if !ok {
				add(rowPath+".value", "数字类型字段值须为有限数值")
				fieldsValid = false
				continue
			}
			normFields = append(normFields, StepBodyField{Key: key, Value: numVal, Type: ft})
			jsonObj[key] = numVal
			formVals.Set(key, formStr)
		case BodyFieldTypeBoolean:
			b, ok := bf.Value.(bool)
			if !ok {
				add(rowPath+".value", "布尔类型字段值须为 true 或 false")
				fieldsValid = false
				continue
			}
			normFields = append(normFields, StepBodyField{Key: key, Value: b, Type: ft})
			jsonObj[key] = b
			formVals.Set(key, strconv.FormatBool(b))
		case BodyFieldTypeRef:
			s, ok := bf.Value.(string)
			if !ok || !isValidStepPGText(s) || !refExprRegex.MatchString(strings.TrimSpace(s)) {
				add(rowPath+".value", "引用类型字段值须为 ${参数名} 格式")
				fieldsValid = false
				continue
			}
			ref := strings.TrimSpace(s)
			hasDynamicRef = true
			normFields = append(normFields, StepBodyField{Key: key, Value: ref, Type: ft})
			jsonObj[key] = ref
			formVals.Set(key, ref)
		default:
			add(rowPath+".type", "字段类型仅支持 string、number、boolean、ref")
			fieldsValid = false
		}
	}

	if !fieldsValid {
		return
	}

	norm.BodyFields = normFields
	norm.HasDynamicBodyRefs = hasDynamicRef
	if format == BodyFormatForm {
		norm.ContentType = "application/x-www-form-urlencoded"
		encoded := formVals.Encode()
		if len(encoded) > MaxStepBodyBytes {
			add("bodyFields", "编码后的表单请求体不能超过 64 KiB")
			return
		}
		if !hasDynamicRef {
			norm.EncodedBody = encoded
		}
		return
	}

	norm.ContentType = "application/json"
	encodedBytes, err := json.Marshal(jsonObj)
	if err != nil {
		add("bodyFields", "无法编码 JSON 请求体")
		return
	}
	if len(encodedBytes) > MaxStepBodyBytes {
		add("bodyFields", "编码后的 JSON 请求体不能超过 64 KiB")
		return
	}
	if !hasDynamicRef {
		norm.EncodedBody = string(encodedBytes)
	}
}

func normalizeBodyNumber(v any) (any, string, bool) {
	switch n := v.(type) {
	case json.Number:
		f, err := strconv.ParseFloat(n.String(), 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return nil, "", false
		}
		return n, n.String(), true
	case float64:
		if math.IsNaN(n) || math.IsInf(n, 0) {
			return nil, "", false
		}
		return n, strconv.FormatFloat(n, 'f', -1, 64), true
	case int:
		return n, strconv.Itoa(n), true
	case int64:
		return n, strconv.FormatInt(n, 10), true
	default:
		return nil, "", false
	}
}

func validateRequestHeaders(headers []StepHeader, norm *NormalizedStepInput, add func(string, string)) {
	if len(headers) > MaxStepHeaders {
		add("header", fmt.Sprintf("请求头最多支持 %d 项", MaxStepHeaders))
		return
	}
	seen := map[string]bool{}
	out := make([]StepHeader, 0, len(headers))
	for i, h := range headers {
		rowPath := fmt.Sprintf("header[%d]", i)
		if !isValidStepPGText(h.Key) {
			add(rowPath+".key", "请求头名称包含无效字符")
			continue
		}
		key := strings.TrimSpace(h.Key)
		if key == "" || len(key) > MaxStepHeaderKeyBytes || !isHTTPToken(key) {
			add(rowPath+".key", "请求头名称无效或超出 256 字节限制")
			continue
		}
		lower := strings.ToLower(key)
		if seen[lower] {
			add(rowPath+".key", "请求头名称重复（不区分大小写）")
			continue
		}
		seen[lower] = true
		if reason, forbidden := isForbiddenHeaderName(key); forbidden {
			add(rowPath+".key", reason)
			continue
		}
		if !isValidStepPGText(h.Value) || len(h.Value) > MaxStepHeaderValueBytes || strings.ContainsAny(h.Value, "\r\n") {
			add(rowPath+".value", "请求头值无效、包含换行符或超出 4096 字节限制")
			continue
		}
		if inlineSecretValRegex.MatchString(h.Value) {
			add(rowPath+".value", "请求头值不能包含明文认证凭据或私钥内容")
			continue
		}
		if lower == "content-type" {
			mediaType, _, err := mime.ParseMediaType(strings.TrimSpace(h.Value))
			if err != nil || mediaType == "" {
				add(rowPath+".value", "Content-Type 请求头格式无效")
				continue
			}
			mediaType = strings.ToLower(mediaType)
			if norm.BodyFormat == BodyFormatJSON && mediaType != "application/json" && !strings.HasSuffix(mediaType, "+json") {
				add(rowPath+".value", "Content-Type 请求头与请求体格式（json）冲突")
				continue
			}
			if norm.BodyFormat == BodyFormatForm && mediaType != "application/x-www-form-urlencoded" {
				add(rowPath+".value", "Content-Type 请求头与请求体格式（form）冲突")
				continue
			}
			if norm.BodyFormat == BodyFormatRaw && norm.Body != "" {
				norm.ContentType = strings.TrimSpace(h.Value)
			}
		}
		out = append(out, StepHeader{Key: key, Value: h.Value})
	}
	norm.Headers = out
}

func validateReceiveParams(params []StepParam, norm *NormalizedStepInput, add func(string, string)) {
	if len(params) > MaxStepReceiveParams {
		add("receiveParams", fmt.Sprintf("接收参数最多支持 %d 项", MaxStepReceiveParams))
		return
	}
	seen := map[string]bool{}
	out := make([]StepParam, 0, len(params))
	for i, p := range params {
		rowPath := fmt.Sprintf("receiveParams[%d]", i)
		if !isValidStepPGText(p.Key) {
			add(rowPath+".key", "参数名称包含无效字符")
			continue
		}
		key := strings.TrimSpace(p.Key)
		if key == "" || len(key) > MaxStepParamKeyBytes || !paramKeyRegex.MatchString(key) {
			add(rowPath+".key", "参数名称无效或超出 128 字节限制")
			continue
		}
		if seen[key] {
			add(rowPath+".key", "参数名称不能重复")
			continue
		}
		seen[key] = true
		if isCredentialFieldName(key) {
			add(rowPath+".key", "参数映射不允许使用敏感凭据键名")
			continue
		}
		if !isValidStepPGText(p.Value) || len(p.Value) > MaxStepParamValueBytes {
			add(rowPath+".value", "参数值无效或超出 4096 字节限制")
			continue
		}
		if inlineSecretValRegex.MatchString(p.Value) {
			add(rowPath+".value", "参数值不能包含明文认证凭据或私钥内容")
			continue
		}
		out = append(out, StepParam{Key: key, Value: p.Value})
	}
	norm.ReceiveParams = out
}

func validateTimeout(in StepInput, policyTimeoutSeconds int, norm *NormalizedStepInput, add func(string, string)) {
	if in.explicitTimeout && in.TimeoutSeconds <= 0 {
		add("timeoutSeconds", "接口请求超时时间须为 1 至 300 秒")
		return
	}
	if in.TimeoutSeconds < 0 || in.TimeoutSeconds > execution.MaxAPICallSeconds {
		add("timeoutSeconds", "接口请求超时时间须为 1 至 300 秒")
		return
	}
	if in.TimeoutSeconds == 0 {
		eff := DefaultRequestTimeoutSeconds
		if policyTimeoutSeconds > 0 && policyTimeoutSeconds < eff {
			eff = policyTimeoutSeconds
		}
		norm.TimeoutSeconds = eff
		return
	}
	if policyTimeoutSeconds > 0 && in.TimeoutSeconds > policyTimeoutSeconds {
		add("timeoutSeconds", "接口请求超时时间不能大于步骤策略超时时间")
		return
	}
	norm.TimeoutSeconds = in.TimeoutSeconds
}

func validateResponseExpectations(in StepInput, allowLegacyBusinessCode bool, norm *NormalizedStepInput, add func(string, string)) {
	// 1. successCode: empty -> HTTP 2xx; 100..599 -> exact HTTP status; legacy business code only when explicitly allowed.
	if !isValidStepPGText(in.SuccessCode) {
		add("successCode", "期望状态码包含无效字符")
	} else {
		code := strings.TrimSpace(in.SuccessCode)
		if len(code) > MaxStepSuccessCodeBytes || strings.ContainsAny(code, "\r\n") {
			add("successCode", "期望状态码过长或包含非法换行符")
		} else if code == "" {
			norm.SuccessCodeMode = SuccessCodeModeHTTP2xx
		} else if len(code) == 3 && code[0] >= '1' && code[0] <= '5' {
			if n, err := strconv.Atoi(code); err == nil && n >= 100 && n <= 599 {
				norm.SuccessCode = code
				norm.SuccessCodeMode = SuccessCodeModeHTTPStatus
				norm.ExpectedHTTPStatus = n
			} else if allowLegacyBusinessCode {
				norm.SuccessCode = code
				norm.SuccessCodeMode = SuccessCodeModeLegacyCode
			} else {
				add("successCode", "期望状态码须为空（匹配 2xx）或 100 至 599 的 HTTP 状态码")
			}
		} else if allowLegacyBusinessCode {
			norm.SuccessCode = code
			norm.SuccessCodeMode = SuccessCodeModeLegacyCode
		} else {
			add("successCode", "期望状态码须为空（匹配 2xx）或 100 至 599 的 HTTP 状态码")
		}
	}

	// 2. successTexts.
	if len(in.SuccessTexts) > MaxStepSuccessTexts {
		add("successTexts", fmt.Sprintf("预期响应文本最多支持 %d 项", MaxStepSuccessTexts))
	} else {
		seenText := map[string]bool{}
		texts := make([]string, 0, len(in.SuccessTexts))
		for i, t := range in.SuccessTexts {
			rowPath := fmt.Sprintf("successTexts[%d]", i)
			if !isValidStepPGText(t) || strings.ContainsAny(t, "\r\n") {
				add(rowPath, "预期响应文本包含无效字符或换行符")
				continue
			}
			trimmed := strings.TrimSpace(t)
			if trimmed == "" || len(t) > MaxStepSuccessTextBytes {
				add(rowPath, "预期响应文本不能为空且不超过 256 字节")
				continue
			}
			if seenText[t] {
				add(rowPath, "预期响应文本不能重复")
				continue
			}
			seenText[t] = true
			texts = append(texts, t)
		}
		norm.SuccessTexts = texts
	}

	// 3. outParam: comma/newline/semicolon separated "key" or "key::path" / "key:path".
	if !isValidStepPGText(in.OutParam) {
		add("outParam", "输出映射包含无效字符")
		return
	}
	if len(in.OutParam) > MaxStepOutParamBytes {
		add("outParam", "输出映射长度不能超过 4096 字节")
		return
	}
	trimmedOut := strings.TrimSpace(in.OutParam)
	if trimmedOut == "" {
		return
	}
	mappings, ok := parseOutParamMappings(trimmedOut)
	if !ok {
		add("outParam", "输出映射格式无效，请使用合法变量名或「变量名::响应路径」（不可重复）")
		return
	}
	norm.OutParam = trimmedOut
	norm.Outputs = mappings
}

func parseOutParamMappings(raw string) ([]OutputMapping, bool) {
	parts := strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == '\n' || r == ';' })
	if len(parts) == 0 || len(parts) > MaxStepOutputMappings {
		return nil, false
	}
	// Reject explicit empty segments between adjacent separators like "a,,b" or "a;;b".
	if strings.Contains(raw, ",,") || strings.Contains(raw, ";;") {
		return nil, false
	}
	seen := map[string]bool{}
	out := make([]OutputMapping, 0, len(parts))
	for _, entry := range parts {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			return nil, false
		}
		var key, expr string
		hasPath := false
		if k, e, ok := strings.Cut(entry, "::"); ok {
			key, expr, hasPath = strings.TrimSpace(k), strings.TrimSpace(e), true
		} else if k, e, ok := strings.Cut(entry, ":"); ok {
			key, expr, hasPath = strings.TrimSpace(k), strings.TrimSpace(e), true
		} else {
			key = entry
		}
		if !outputKeyRegex.MatchString(key) || seen[key] {
			return nil, false
		}
		seen[key] = true
		if hasPath {
			if !validOutParamPath(expr) {
				return nil, false
			}
		}
		out = append(out, OutputMapping{Key: key, Path: expr, HasPath: hasPath})
	}
	return out, true
}

func validOutParamPath(expr string) bool {
	expr = strings.TrimPrefix(strings.TrimSpace(expr), ".")
	if expr == "" || strings.ContainsAny(expr, "\r\n\x00") {
		return false
	}
	var segments []string
	var cur strings.Builder
	inQuote := false
	for i := 0; i < len(expr); i++ {
		ch := expr[i]
		if ch == '\'' {
			inQuote = !inQuote
			continue
		}
		if ch == '.' && !inQuote {
			if cur.Len() == 0 {
				return false
			}
			segments = append(segments, cur.String())
			cur.Reset()
			continue
		}
		cur.WriteByte(ch)
	}
	if inQuote || cur.Len() == 0 {
		return false
	}
	segments = append(segments, cur.String())
	return len(segments) <= MaxStepOutputPathDepth
}
