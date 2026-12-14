package checker

import (
	"path"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

const apiV1Prefix = "/api/v1"

var httpMethods = map[string]bool{
	"GET":     true,
	"POST":    true,
	"PUT":     true,
	"PATCH":   true,
	"DELETE":  true,
	"HEAD":    true,
	"OPTIONS": true,
}

// revocationBadgeExact lists explicit standalone revocation status badges
// allowed inside heading or inline status brackets (e.g. "（已取消）", "[Deprecated]").
// Bare action verbs such as "取消" or "删除" are intentionally excluded unless
// paired with a concrete revocation date (see revocationDateExact).
var revocationBadgeExact = map[string]bool{
	"已取消":        true,
	"已废弃":        true,
	"已移除":        true,
	"已下线":        true,
	"已删除":        true,
	"不再使用":       true,
	"已废止":        true,
	"deprecated": true,
	"removed":    true,
	"cancelled":  true,
	"canceled":   true,
	"obsolete":   true,
}

// revocationDateExact lists status words accepted when immediately preceded by
// a calendar date inside a badge or predicate (e.g. "2026-12-11 取消").
var revocationDateExact = map[string]bool{
	"取消":         true,
	"已取消":        true,
	"废弃":         true,
	"已废弃":        true,
	"移除":         true,
	"已移除":        true,
	"下线":         true,
	"已下线":        true,
	"删除":         true,
	"已删除":        true,
	"废止":         true,
	"已废止":        true,
	"不再使用":       true,
	"deprecated": true,
	"removed":    true,
	"cancelled":  true,
	"canceled":   true,
}

var directRevokedAfterMarkers = []string{
	"已取消",
	"已废弃",
	"已移除",
	"已下线",
	"已删除",
	"不再使用",
	"已废止",
	"被取消",
	"被废弃",
	"被移除",
	"deprecated",
	"removed",
	"cancelled",
	"canceled",
}

var inlineRevokedBeforeMarkers = []string{
	"已取消",
	"已废弃",
	"已移除",
	"已下线",
	"已删除",
	"不再使用",
	"已废止",
	"旧接口",
	"原接口",
	"原路径",
	"旧路径",
}

type spanKind int

const (
	spanNormal spanKind = iota
	spanCode
	spanComment
	spanStrike
)

type lineSpan struct {
	start int
	end   int
	kind  spanKind
	text  string
}

type rawToken struct {
	start          int
	end            int
	method         string
	raw            string
	rawPath        string
	relativePath   string
	normalizedPath string
	queryParams    []string
	kind           RefKind
	shorthand      bool
	reason         string
}

// Extract scans Markdown content and returns all /api/v1 references (and
// immediately-adjacent sibling shorthands) with 1-based line numbers and
// structural classifications.
func Extract(data []byte) []Reference {
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	lines := strings.Split(text, "\n")

	var refs []Reference
	var (
		inFence        bool
		fenceChar      byte
		fenceLen       int
		inBlockComment bool
		inHTMLComment  bool
		currentHeading string
		revokedHeading string
		revokedLevel   int
	)

	for i, line := range lines {
		lineNum := i + 1

		if !inHTMLComment {
			if ok, ch, n := parseFenceLine(line, inFence, fenceChar, fenceLen); ok {
				if !inFence {
					inFence = true
					fenceChar = ch
					fenceLen = n
					inBlockComment = false
				} else {
					inFence = false
					fenceChar = 0
					fenceLen = 0
					inBlockComment = false
				}
				continue
			}
		}

		if inFence {
			lineRefs := extractFromFenceLine(line, lineNum, currentHeading, revokedHeading, &inBlockComment)
			refs = append(refs, lineRefs...)
			continue
		}

		if !inHTMLComment {
			if level, title, ok := parseHeading(line); ok {
				currentHeading = title
				if revokedLevel > 0 && level <= revokedLevel {
					revokedLevel = 0
					revokedHeading = ""
				}
				if isRevokedHeading(title) {
					revokedLevel = level
					revokedHeading = title
				}
				// Still scan headings in case an endpoint appears in a heading.
			}
		}

		spans := splitMarkdownSpans(line, &inHTMLComment)
		lineRefs := extractFromSpans(line, spans, lineNum, currentHeading, revokedHeading)
		refs = append(refs, lineRefs...)
	}

	return refs
}

// NormalizePathTemplate strips the /api/v1 prefix (if present), normalizes
// duplicate slashes and trailing slashes, and replaces every path parameter
// placeholder ({name}, {path...}, :name) with "{}".
func NormalizePathTemplate(rawPath string) (relative string, normalized string) {
	p := strings.TrimSpace(rawPath)
	if qIdx := strings.IndexByte(p, '?'); qIdx >= 0 {
		p = p[:qIdx]
	}
	if fIdx := strings.IndexByte(p, '#'); fIdx >= 0 {
		p = p[:fIdx]
	}

	// Collapse consecutive slashes while keeping leading slash.
	for strings.Contains(p, "//") {
		p = strings.ReplaceAll(p, "//", "/")
	}

	if p == apiV1Prefix || p == apiV1Prefix+"/" {
		return "/", "/"
	}
	if strings.HasPrefix(p, apiV1Prefix+"/") {
		p = strings.TrimPrefix(p, apiV1Prefix)
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	if len(p) > 1 {
		p = strings.TrimRight(p, "/")
		if p == "" {
			p = "/"
		}
	}
	relative = p

	segs := strings.Split(relative, "/")
	for i, seg := range segs {
		if i == 0 {
			continue
		}
		if seg == "" {
			continue
		}
		if (strings.HasPrefix(seg, "{") && strings.HasSuffix(seg, "}")) ||
			(strings.HasPrefix(seg, ":") && len(seg) > 1) {
			segs[i] = "{}"
		}
	}
	normalized = strings.Join(segs, "/")
	if normalized == "" {
		normalized = "/"
	}
	return relative, normalized
}

func parseFenceLine(line string, inFence bool, activeChar byte, activeLen int) (bool, byte, int) {
	i := 0
	for i < len(line) && i < 3 && line[i] == ' ' {
		i++
	}
	if i >= len(line) {
		return false, 0, 0
	}
	ch := line[i]
	if ch != '`' && ch != '~' {
		return false, 0, 0
	}
	j := i
	for j < len(line) && line[j] == ch {
		j++
	}
	n := j - i
	if n < 3 {
		return false, 0, 0
	}
	rest := line[j:]
	if inFence {
		if ch != activeChar || n < activeLen {
			return false, 0, 0
		}
		if strings.TrimSpace(rest) != "" {
			return false, 0, 0
		}
		return true, ch, n
	}
	// Per CommonMark, a backtick fence info string cannot contain another backtick.
	if ch == '`' && strings.ContainsRune(rest, '`') {
		return false, 0, 0
	}
	return true, ch, n
}

func parseHeading(line string) (int, string, bool) {
	i := 0
	for i < len(line) && i < 3 && line[i] == ' ' {
		i++
	}
	if i >= len(line) || line[i] != '#' {
		return 0, "", false
	}
	j := i
	for j < len(line) && line[j] == '#' {
		j++
	}
	level := j - i
	if level < 1 || level > 6 {
		return 0, "", false
	}
	if j < len(line) && line[j] != ' ' && line[j] != '\t' {
		return 0, "", false
	}
	title := strings.TrimSpace(line[j:])
	title = strings.TrimRight(title, "#")
	title = strings.TrimSpace(title)
	return level, title, true
}

// isRevokedHeading reports whether a Markdown heading explicitly marks an
// entire section as revoked/historical rather than merely naming an active
// operation (such as "取消定时任务" or "删除用户").
//
// Recognized forms:
//   - whole-heading strikethrough: "~~旧章节~~"
//   - trailing status badge: "5.33 批次编排（2026-12-11 取消）", "旧接口（已废弃）", "Legacy (Deprecated)"
//   - leading status badge (after optional numeric section number): "【已取消】审批中心", "[Deprecated] Legacy"
func isRevokedHeading(title string) bool {
	t := strings.TrimSpace(title)
	if t == "" {
		return false
	}
	if strings.HasPrefix(t, "~~") && strings.HasSuffix(t, "~~") && len(t) > 4 {
		return true
	}
	if inner, ok := trailingBadge(t); ok && matchRevocationBadge(inner) != "" {
		return true
	}
	rest := stripLeadingSectionNumber(t)
	if inner, ok := leadingBadge(rest); ok && matchRevocationBadge(inner) != "" {
		return true
	}
	return false
}

func trailingBadge(s string) (string, bool) {
	pairs := [][2]string{
		{"（", "）"},
		{"(", ")"},
		{"【", "】"},
		{"[", "]"},
	}
	for _, pair := range pairs {
		openTok, closeTok := pair[0], pair[1]
		if !strings.HasSuffix(s, closeTok) {
			continue
		}
		withoutClose := strings.TrimSuffix(s, closeTok)
		openIdx := strings.LastIndex(withoutClose, openTok)
		if openIdx < 0 {
			continue
		}
		// Ensure there is no unmatched closing delimiter inside the matched span.
		inner := withoutClose[openIdx+len(openTok):]
		if strings.Contains(inner, closeTok) {
			continue
		}
		return strings.TrimSpace(inner), true
	}
	return "", false
}

func leadingBadge(s string) (string, bool) {
	pairs := [][2]string{
		{"【", "】"},
		{"[", "]"},
	}
	for _, pair := range pairs {
		openTok, closeTok := pair[0], pair[1]
		if !strings.HasPrefix(s, openTok) {
			continue
		}
		rest := s[len(openTok):]
		closeIdx := strings.Index(rest, closeTok)
		if closeIdx > 0 {
			return strings.TrimSpace(rest[:closeIdx]), true
		}
	}
	return "", false
}

func stripLeadingSectionNumber(s string) string {
	i := 0
	for i < len(s) && ((s[i] >= '0' && s[i] <= '9') || s[i] == '.') {
		i++
	}
	if i > 0 && i < len(s) && (s[i] == ' ' || s[i] == '\t') {
		return strings.TrimSpace(s[i:])
	}
	return s
}

func matchRevocationBadge(inner string) string {
	fields := strings.FieldsFunc(inner, func(r rune) bool {
		return r == '，' || r == ',' || r == '；' || r == ';' || r == '、'
	})
	for _, raw := range fields {
		part := strings.TrimSpace(raw)
		if part == "" {
			continue
		}
		low := strings.ToLower(part)
		if revocationBadgeExact[low] {
			return part
		}
		if hasCalendarDatePrefix(part) {
			rest := strings.ToLower(strings.TrimSpace(part[10:]))
			if revocationDateExact[rest] {
				return part
			}
		}
	}
	return ""
}

func hasCalendarDatePrefix(s string) bool {
	if len(s) < 10 {
		return false
	}
	sep := s[4]
	if (sep != '-' && sep != '/') || s[7] != sep {
		return false
	}
	for _, idx := range []int{0, 1, 2, 3, 5, 6, 8, 9} {
		if s[idx] < '0' || s[idx] > '9' {
			return false
		}
	}
	if len(s) > 10 && s[10] >= '0' && s[10] <= '9' {
		return false
	}
	return true
}

func extractFromFenceLine(line string, lineNum int, heading, revokedHeading string, inBlockComment *bool) []Reference {
	var codePart, commentPart string
	trimmed := strings.TrimSpace(line)

	if *inBlockComment {
		if idx := strings.Index(line, "*/"); idx >= 0 {
			commentPart = line[:idx+2]
			codePart = line[idx+2:]
			*inBlockComment = false
		} else {
			commentPart = line
		}
	} else {
		switch {
		case strings.HasPrefix(trimmed, "#"),
			strings.HasPrefix(trimmed, "//"),
			strings.HasPrefix(trimmed, "--"),
			strings.HasPrefix(trimmed, "%%"):
			commentPart = line
		case strings.HasPrefix(trimmed, "/*"):
			if idx := strings.Index(line, "*/"); idx >= 0 {
				commentPart = line[:idx+2]
				codePart = line[idx+2:]
			} else {
				commentPart = line
				*inBlockComment = true
			}
		default:
			codePart, commentPart = splitTrailingFenceComment(line)
			if strings.Contains(commentPart, "/*") && !strings.Contains(commentPart, "*/") {
				*inBlockComment = true
			}
		}
	}

	var refs []Reference
	if codePart != "" {
		tokens := scanTokensInSegment(codePart, 0)
		for _, tok := range tokens {
			ref := tokenToReference(tok, lineNum, heading)
			if ref.Kind == KindEndpoint || ref.Kind == KindPrefixTemplate {
				if revokedHeading != "" {
					ref.Kind = KindHistorical
					ref.Reason = "位于已撤销章节：" + revokedHeading
				}
			}
			refs = append(refs, ref)
		}
	}
	if commentPart != "" {
		tokens := scanTokensInSegment(commentPart, 0)
		for _, tok := range tokens {
			ref := tokenToReference(tok, lineNum, heading)
			ref.Kind = KindComment
			ref.Reason = "代码块注释"
			refs = append(refs, ref)
		}
	}
	return refs
}

func splitTrailingFenceComment(line string) (codePart, commentPart string) {
	// Look for " // " or " # " or " /* " preceded by whitespace (so "https://", "#frag" stay intact).
	for i := 1; i < len(line); i++ {
		if line[i-1] != ' ' && line[i-1] != '\t' {
			continue
		}
		if strings.HasPrefix(line[i:], "//") || strings.HasPrefix(line[i:], "/*") {
			return line[:i], line[i:]
		}
		if line[i] == '#' && (i+1 == len(line) || line[i+1] == ' ' || line[i+1] == '\t') {
			return line[:i], line[i:]
		}
	}
	return line, ""
}

// splitMarkdownSpans partitions one Markdown line into inline-code, HTML comment,
// strikethrough, and normal text spans while tracking multi-line HTML comments.
func splitMarkdownSpans(line string, inHTMLComment *bool) []lineSpan {
	var spans []lineSpan
	n := len(line)
	i := 0
	normalStart := 0

	flushNormal := func(end int) {
		if end > normalStart {
			spans = append(spans, lineSpan{start: normalStart, end: end, kind: spanNormal, text: line[normalStart:end]})
		}
	}

	for i < n {
		if *inHTMLComment {
			if closeIdx := strings.Index(line[i:], "-->"); closeIdx >= 0 {
				end := i + closeIdx + 3
				spans = append(spans, lineSpan{start: i, end: end, kind: spanComment, text: line[i:end]})
				*inHTMLComment = false
				i = end
				normalStart = i
				continue
			}
			spans = append(spans, lineSpan{start: i, end: n, kind: spanComment, text: line[i:n]})
			return spans
		}

		if strings.HasPrefix(line[i:], "<!--") {
			flushNormal(i)
			if closeIdx := strings.Index(line[i+4:], "-->"); closeIdx >= 0 {
				end := i + 4 + closeIdx + 3
				spans = append(spans, lineSpan{start: i, end: end, kind: spanComment, text: line[i:end]})
				i = end
				normalStart = i
				continue
			}
			spans = append(spans, lineSpan{start: i, end: n, kind: spanComment, text: line[i:n]})
			*inHTMLComment = true
			return spans
		}

		if line[i] == '`' {
			ticks := 0
			for i+ticks < n && line[i+ticks] == '`' {
				ticks++
			}
			delim := line[i : i+ticks]
			if closeRel := findMatchingBackticks(line[i+ticks:], ticks); closeRel >= 0 {
				flushNormal(i)
				end := i + ticks + closeRel + ticks
				spans = append(spans, lineSpan{
					start: i,
					end:   end,
					kind:  spanCode,
					text:  line[i+ticks : i+ticks+closeRel],
				})
				i = end
				normalStart = i
				_ = delim
				continue
			}
			i += ticks
			continue
		}

		if strings.HasPrefix(line[i:], "~~") {
			if closeRel := strings.Index(line[i+2:], "~~"); closeRel >= 0 {
				flushNormal(i)
				end := i + 2 + closeRel + 2
				spans = append(spans, lineSpan{
					start: i,
					end:   end,
					kind:  spanStrike,
					text:  line[i+2 : i+2+closeRel],
				})
				i = end
				normalStart = i
				continue
			}
		}

		i++
	}

	flushNormal(n)
	return spans
}

func findMatchingBackticks(s string, count int) int {
	for i := 0; i < len(s); {
		if s[i] != '`' {
			i++
			continue
		}
		j := i
		for j < len(s) && s[j] == '`' {
			j++
		}
		if j-i == count {
			return i
		}
		i = j
	}
	return -1
}

func extractFromSpans(fullLine string, spans []lineSpan, lineNum int, heading, revokedHeading string) []Reference {
	var refs []Reference
	var lastEndpoint *Reference
	lastEndOffset := -1

	for idx, sp := range spans {
		switch sp.kind {
		case spanComment:
			tokens := scanTokensInSegment(sp.text, sp.start)
			for _, tok := range tokens {
				ref := tokenToReference(tok, lineNum, heading)
				ref.Kind = KindComment
				ref.Reason = "Markdown 注释"
				refs = append(refs, ref)
			}
			continue

		case spanStrike:
			tokens := scanTokensInSegment(sp.text, sp.start)
			for _, tok := range tokens {
				ref := tokenToReference(tok, lineNum, heading)
				ref.Kind = KindHistorical
				ref.Reason = "删除线标记（已移除）"
				refs = append(refs, ref)
			}
			lastEndpoint = nil
			continue

		case spanCode:
			// Check for an HTTP method placed immediately before the backticked code span
			// (e.g. "POST `/api/v1/login`").
			leadingMethod := ""
			if idx > 0 && spans[idx-1].kind == spanNormal {
				leadingMethod = trailingHTTPMethod(spans[idx-1].text)
			}

			tokens := scanTokensInSegment(sp.text, sp.start)
			if len(tokens) > 0 {
				for ti, tok := range tokens {
					if ti == 0 && tok.method == "" && leadingMethod != "" {
						tok.method = leadingMethod
						tok.raw = leadingMethod + " " + tok.raw
					}
					ref := classifyActiveToken(tok, fullLine, sp.start, sp.end, lineNum, heading, revokedHeading)
					refs = append(refs, ref)
					if tok.kind == KindEndpoint {
						cp := ref
						lastEndpoint = &cp
						lastEndOffset = sp.end
					} else {
						lastEndpoint = nil
					}
				}
				continue
			}

			// No explicit /api/v1 inside this code span: check for sibling shorthand
			// immediately following an /api/v1 endpoint (e.g. `POST /api/v1/login`、`/logout`
			// or `/api/v1/me/navigation` 与 `/permissions`).
			if lastEndpoint != nil && lastEndOffset >= 0 && lastEndOffset <= sp.start {
				between := fullLine[lastEndOffset:sp.start]
				if isSiblingConnector(between) {
					if shTok, ok := parseShorthandCodeSpan(sp.text, *lastEndpoint, leadingMethod); ok {
						ref := classifyActiveToken(shTok, fullLine, sp.start, sp.end, lineNum, heading, revokedHeading)
						refs = append(refs, ref)
						if shTok.kind == KindEndpoint {
							cp := ref
							lastEndpoint = &cp
							lastEndOffset = sp.end
						}
						continue
					}
				}
			}
			// Any unrelated code span breaks sibling chaining.
			lastEndpoint = nil

		case spanNormal:
			tokens := scanTokensInSegment(sp.text, sp.start)
			for _, tok := range tokens {
				ref := classifyActiveToken(tok, fullLine, tok.start, tok.end, lineNum, heading, revokedHeading)
				refs = append(refs, ref)
				if tok.kind == KindEndpoint {
					cp := ref
					lastEndpoint = &cp
					lastEndOffset = tok.end
				} else {
					lastEndpoint = nil
				}
			}
			// If this normal span is not just a connector between adjacent code spans, reset chaining.
			if len(tokens) == 0 && !isSiblingConnector(sp.text) {
				lastEndpoint = nil
			}
		}
	}

	return refs
}

func classifyActiveToken(tok rawToken, fullLine string, spanStart, spanEnd, lineNum int, heading, revokedHeading string) Reference {
	ref := tokenToReference(tok, lineNum, heading)
	if ref.Kind != KindEndpoint && ref.Kind != KindPrefixTemplate {
		return ref
	}
	if revokedHeading != "" {
		ref.Kind = KindHistorical
		ref.Reason = "位于已撤销章节：" + revokedHeading
		return ref
	}
	if reason := detectInlineRevocation(fullLine, spanStart, spanEnd); reason != "" {
		ref.Kind = KindHistorical
		ref.Reason = reason
	}
	return ref
}

func tokenToReference(tok rawToken, lineNum int, heading string) Reference {
	return Reference{
		Line:           lineNum,
		Method:         tok.method,
		Raw:            tok.raw,
		RawPath:        tok.rawPath,
		RelativePath:   tok.relativePath,
		NormalizedPath: tok.normalizedPath,
		QueryParams:    tok.queryParams,
		Kind:           tok.kind,
		Shorthand:      tok.shorthand,
		Reason:         tok.reason,
		Heading:        heading,
	}
}

func scanTokensInSegment(seg string, baseOffset int) []rawToken {
	var tokens []rawToken
	searchFrom := 0

	for searchFrom < len(seg) {
		rel := strings.Index(seg[searchFrom:], apiV1Prefix)
		if rel < 0 {
			break
		}
		pathStart := searchFrom + rel

		// Ensure "/api/v1" is not embedded inside a longer identifier like "foo/api/v1" or "/api/v10".
		if pathStart > 0 && isPathIdentChar(seg[pathStart-1]) {
			searchFrom = pathStart + len(apiV1Prefix)
			continue
		}
		afterPrefix := pathStart + len(apiV1Prefix)
		if afterPrefix < len(seg) {
			next := seg[afterPrefix]
			if isPathIdentChar(next) {
				searchFrom = afterPrefix
				continue
			}
		}

		pathEnd := scanPathEnd(seg, pathStart)
		rawPathWithQuery := trimTrailingSentencePunct(seg[pathStart:pathEnd])
		actualEnd := pathStart + len(rawPathWithQuery)

		methods, tokenStart := extractPrecedingMethods(seg, pathStart)
		raw := strings.TrimSpace(seg[tokenStart:actualEnd])

		if len(methods) == 0 {
			tok := buildToken("", raw, rawPathWithQuery, baseOffset+tokenStart, baseOffset+actualEnd, false)
			tokens = append(tokens, tok)
		} else {
			for _, m := range methods {
				tok := buildToken(m, raw, rawPathWithQuery, baseOffset+tokenStart, baseOffset+actualEnd, false)
				tokens = append(tokens, tok)
			}
		}
		searchFrom = actualEnd
	}

	return tokens
}

func buildToken(method, raw, rawPathWithQuery string, start, end int, shorthand bool) rawToken {
	tok := rawToken{
		start:     start,
		end:       end,
		method:    method,
		raw:       raw,
		shorthand: shorthand,
	}

	pathOnly := rawPathWithQuery
	var queryParams []string
	if qIdx := strings.IndexByte(rawPathWithQuery, '?'); qIdx >= 0 {
		pathOnly = rawPathWithQuery[:qIdx]
		queryParams = extractQueryParamNames(rawPathWithQuery[qIdx+1:])
	}
	if fIdx := strings.IndexByte(pathOnly, '#'); fIdx >= 0 {
		pathOnly = pathOnly[:fIdx]
	}
	tok.rawPath = pathOnly
	tok.queryParams = queryParams

	// Classify bare /api/v1 or /api/v1/.
	if pathOnly == apiV1Prefix || pathOnly == apiV1Prefix+"/" {
		tok.relativePath = "/"
		tok.normalizedPath = "/"
		tok.kind = KindPrefixOnly
		tok.reason = "协议前缀说明"
		return tok
	}

	// Classify ellipsis / wildcard prefix templates (e.g. "/api/v1/environments/{env}/…", ".../", "/*").
	if prefixBase, isTemplate := stripTemplateEllipsis(pathOnly); isTemplate {
		if prefixBase == apiV1Prefix || prefixBase == apiV1Prefix+"/" {
			tok.relativePath = "/"
			tok.normalizedPath = "/"
			tok.kind = KindPrefixOnly
			tok.reason = "协议前缀说明"
			return tok
		}
		rel, norm := NormalizePathTemplate(prefixBase)
		if !strings.HasSuffix(rel, "/") {
			rel += "/"
		}
		if !strings.HasSuffix(norm, "/") {
			norm += "/"
		}
		tok.relativePath = rel + "…"
		tok.normalizedPath = norm + "…"
		tok.kind = KindPrefixTemplate
		return tok
	}

	rel, norm := NormalizePathTemplate(pathOnly)
	tok.relativePath = rel
	tok.normalizedPath = norm
	tok.kind = KindEndpoint
	return tok
}

func stripTemplateEllipsis(p string) (string, bool) {
	switch {
	case strings.HasSuffix(p, "/…"):
		return strings.TrimSuffix(p, "/…"), true
	case strings.HasSuffix(p, "…"):
		return strings.TrimSuffix(p, "…"), true
	case strings.HasSuffix(p, "/..."):
		return strings.TrimSuffix(p, "/..."), true
	case strings.HasSuffix(p, "..."):
		// Avoid stripping Go ServeMux wildcard "{path...}" which ends with "}".
		return strings.TrimSuffix(p, "..."), true
	case strings.HasSuffix(p, "/*"):
		return strings.TrimSuffix(p, "/*"), true
	default:
		return p, false
	}
}

func scanPathEnd(s string, start int) int {
	i := start
	braceDepth := 0
	for i < len(s) {
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == '{' {
			braceDepth++
			i += size
			continue
		}
		if r == '}' {
			if braceDepth > 0 {
				braceDepth--
				i += size
				continue
			}
			break
		}
		if braceDepth > 0 {
			// Inside {param}, allow Unicode/space names (e.g. "{环境 ID}"), stop on control/backtick/pipe.
			if r == '\n' || r == '\r' || r == '`' || r == '|' {
				break
			}
			i += size
			continue
		}
		if r == '…' {
			i += size
			continue
		}
		if isAllowedPathRune(r) {
			i += size
			continue
		}
		break
	}
	return i
}

func isAllowedPathRune(r rune) bool {
	if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
		return true
	}
	switch r {
	case '/', '-', '_', '.', '~', ':', '?', '=', '&', '%', '+', '*', '{', '}':
		return true
	default:
		return false
	}
}

func trimTrailingSentencePunct(s string) string {
	for len(s) > 0 {
		if strings.HasSuffix(s, "...") {
			break
		}
		last := s[len(s)-1]
		if last == '.' || last == ':' || last == '?' || last == '&' || last == '=' {
			s = s[:len(s)-1]
			continue
		}
		break
	}
	return s
}

func isPathIdentChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '-'
}

// extractPrecedingMethods parses one or more HTTP methods directly preceding
// pathStart, e.g. "POST /api/v1/x" or "GET/PUT /api/v1/x" or "GET、PUT /api/v1/x".
func extractPrecedingMethods(seg string, pathStart int) ([]string, int) {
	pos := pathStart
	var rev []string
	earliest := pathStart

	for {
		j := pos
		for j > 0 && (seg[j-1] == ' ' || seg[j-1] == '\t') {
			j--
		}
		if len(rev) == 0 && j == pos {
			return nil, pathStart
		}
		wordEnd := j
		for j > 0 && seg[j-1] >= 'A' && seg[j-1] <= 'Z' {
			j--
		}
		if j == wordEnd {
			break
		}
		if j > 0 {
			prev, _ := utf8.DecodeLastRuneInString(seg[:j])
			if unicode.IsLetter(prev) || unicode.IsDigit(prev) || prev == '_' || prev == '-' {
				break
			}
		}
		word := seg[j:wordEnd]
		if !httpMethods[word] {
			break
		}
		rev = append(rev, word)
		earliest = j

		// Check if another method precedes via "/", "、", ",", or "，".
		sepPos := j
		for sepPos > 0 && (seg[sepPos-1] == ' ' || seg[sepPos-1] == '\t') {
			sepPos--
		}
		if sepPos == 0 {
			break
		}
		r, size := utf8.DecodeLastRuneInString(seg[:sepPos])
		if r == '/' || r == '、' || r == ',' || r == '，' {
			pos = sepPos - size
			continue
		}
		break
	}

	if len(rev) == 0 {
		return nil, pathStart
	}
	for i, k := 0, len(rev)-1; i < k; i, k = i+1, k-1 {
		rev[i], rev[k] = rev[k], rev[i]
	}
	return rev, earliest
}

func trailingHTTPMethod(normalText string) string {
	trimmed := strings.TrimRight(normalText, " \t")
	if trimmed == "" {
		return ""
	}
	j := len(trimmed)
	for j > 0 && trimmed[j-1] >= 'A' && trimmed[j-1] <= 'Z' {
		j--
	}
	if j == len(trimmed) {
		return ""
	}
	if j > 0 {
		prev, _ := utf8.DecodeLastRuneInString(trimmed[:j])
		if unicode.IsLetter(prev) || unicode.IsDigit(prev) || prev == '_' || prev == '-' {
			return ""
		}
	}
	word := trimmed[j:]
	if httpMethods[word] {
		return word
	}
	return ""
}

func isSiblingConnector(s string) bool {
	t := strings.TrimSpace(s)
	switch t {
	case "、", ",", "，", "/", "与", "和", "及", "或":
		return true
	default:
		return false
	}
}

func parseShorthandCodeSpan(code string, prev Reference, leadingMethod string) (rawToken, bool) {
	s := strings.TrimSpace(code)
	if s == "" {
		return rawToken{}, false
	}
	method := leadingMethod
	pathPart := s
	if sp := strings.IndexAny(s, " \t"); sp > 0 {
		cand := strings.TrimSpace(s[:sp])
		if httpMethods[cand] {
			method = cand
			pathPart = strings.TrimSpace(s[sp+1:])
		}
	}
	if !strings.HasPrefix(pathPart, "/") || strings.HasPrefix(pathPart, "//") {
		return rawToken{}, false
	}
	if strings.HasPrefix(pathPart, "/api/") || strings.HasPrefix(pathPart, "/console") {
		return rawToken{}, false
	}
	if strings.ContainsAny(pathPart, " \t\r\n") {
		return rawToken{}, false
	}
	// Resolve relative to parent directory of previous full /api/v1 path:
	// "/api/v1/login" -> parent "/api/v1" + "/logout" => "/api/v1/logout"
	// "/api/v1/me/navigation" -> parent "/api/v1/me" + "/permissions" => "/api/v1/me/permissions"
	parent := path.Dir(prev.RawPath)
	if !strings.HasPrefix(parent, apiV1Prefix) {
		return rawToken{}, false
	}
	fullPath := parent + pathPart
	if method == "" {
		method = prev.Method
	}
	raw := s
	tok := buildToken(method, raw, fullPath, 0, 0, true)
	return tok, true
}

func extractQueryParamNames(rawQuery string) []string {
	if rawQuery == "" {
		return nil
	}
	seen := map[string]bool{}
	var params []string
	for _, part := range strings.Split(rawQuery, "&") {
		if part == "" {
			continue
		}
		name := part
		if eq := strings.IndexByte(part, '='); eq >= 0 {
			name = part[:eq]
		}
		name = strings.TrimSpace(name)
		if name == "" || strings.HasPrefix(name, "{") || seen[name] {
			continue
		}
		seen[name] = true
		params = append(params, name)
	}
	sort.Strings(params)
	return params
}

// detectInlineRevocation checks only the tight local clause immediately
// surrounding [spanStart, spanEnd] (never crossing table pipes "|", sentence
// ends "。/；/;", or clause commas "，/,") so active endpoints whose descriptions
// mention unrelated cancelled fields (such as DESIGN.md line 2506) are never
// masked.
func detectInlineRevocation(line string, spanStart, spanEnd int) string {
	if spanStart < 0 {
		spanStart = 0
	}
	if spanEnd > len(line) {
		spanEnd = len(line)
	}

	// Look immediately after the token inside the same clause.
	after := sliceUntilClauseBreak(line[spanEnd:])
	afterTrim := strings.TrimSpace(after)
	if afterTrim != "" {
		// Parenthetical directly attached to the token, e.g. `POST /api/v1/x`（2026-12-11 取消）
		if paren, ok := leadingParenthetical(afterTrim); ok {
			if m := matchRevocationBadge(paren); m != "" {
				return "行内括号标注（" + m + "）"
			}
		}
		// Direct predicate before any other /api/v1 reference in the same clause.
		afterBeforeNext := afterTrim
		if nextAPI := strings.Index(afterBeforeNext, apiV1Prefix); nextAPI >= 0 {
			afterBeforeNext = afterBeforeNext[:nextAPI]
		}
		if m := matchDirectPredicate(afterBeforeNext); m != "" {
			return "行内撤销说明（" + m + "）"
		}
	}

	// Look immediately before the token inside the same clause.
	before := sliceFromLastClauseBreak(line[:spanStart])
	beforeTrim := strings.TrimSpace(before)
	if beforeTrim != "" {
		// Strip trailing opening brackets like "（" or "(" before checking prefix qualifier.
		cleanBefore := strings.TrimRight(beforeTrim, "（( \t")
		for _, m := range inlineRevokedBeforeMarkers {
			if strings.HasSuffix(cleanBefore, m) || strings.HasSuffix(cleanBefore, m+"的") || strings.HasSuffix(cleanBefore, m+"：") || strings.HasSuffix(cleanBefore, m+":") {
				return "行内历史标注（" + m + "）"
			}
		}
		// Check short direct prefix such as "原 " or "旧 " immediately before token.
		if strings.HasSuffix(cleanBefore, "原") || strings.HasSuffix(cleanBefore, "旧") {
			// Ensure it stands at the start of the clause or after whitespace/punctuation,
			// not the tail of an unrelated word like "还原" or "依旧".
			prefixLen := len(cleanBefore) - len("原")
			if prefixLen == 0 {
				return "行内历史标注（原/旧路径）"
			}
			r, _ := utf8.DecodeLastRuneInString(cleanBefore[:prefixLen])
			if unicode.IsSpace(r) || unicode.IsPunct(r) {
				return "行内历史标注（原/旧路径）"
			}
		}
	}

	return ""
}

func sliceUntilClauseBreak(s string) string {
	for i, r := range s {
		switch r {
		case '|', '。', '；', ';', '，', ',', '\n':
			return s[:i]
		}
	}
	return s
}

func sliceFromLastClauseBreak(s string) string {
	last := 0
	for i, r := range s {
		switch r {
		case '|', '。', '；', ';', '，', ',', '\n':
			last = i + utf8.RuneLen(r)
		}
	}
	return s[last:]
}

func leadingParenthetical(s string) (string, bool) {
	if strings.HasPrefix(s, "（") {
		if idx := strings.Index(s, "）"); idx > 0 {
			return s[len("（"):idx], true
		}
	}
	if strings.HasPrefix(s, "(") {
		if idx := strings.IndexByte(s, ')'); idx > 0 {
			return s[1:idx], true
		}
	}
	return "", false
}

func matchDirectPredicate(s string) string {
	t := strings.TrimSpace(strings.TrimLeft(s, " \t）)"))
	low := strings.ToLower(t)
	for _, m := range directRevokedAfterMarkers {
		if strings.HasPrefix(low, m) {
			return m
		}
	}
	// Allow an exact date-qualified revocation status, e.g. "2026-12-11 取消".
	if hasCalendarDatePrefix(t) {
		rest := strings.ToLower(strings.TrimSpace(t[10:]))
		if revocationDateExact[rest] {
			return t
		}
	}
	return ""
}
