// Package urlrule validates and matches API call step URLs against configured
// API call rule prefixes by URL structure (scheme, case-insensitive host,
// normalized port, and path-segment boundary) rather than raw string prefixes
// (方案 5.7, Audit Issue 8).
package urlrule

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
)

// ErrOutside is returned when a target or template URL falls outside the rule prefix.
var ErrOutside = errors.New("地址不在接口调用规则的范围内")

// Prefix is a normalized API call rule prefix.
type Prefix struct {
	Scheme string // "http" or "https"
	Host   string // lowercase hostname without IPv6 brackets
	Port   string // normalized decimal port (defaults: https->443, http->80)
	Path   string // "" for whole host, otherwise "/a/b" without trailing slash
}

// ParsePrefix validates and normalizes an http/https rule prefix.
func ParsePrefix(raw string) (Prefix, error) {
	raw = strings.TrimSpace(raw)
	if strings.Contains(raw, "${") {
		return Prefix{}, errors.New("规则地址不能含参数")
	}
	u, err := parseAbsolute(raw)
	if err != nil {
		return Prefix{}, err
	}
	if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return Prefix{}, errors.New("规则地址不能带查询参数或锚点")
	}
	path, err := cleanPath(u)
	if err != nil {
		return Prefix{}, err
	}
	return Prefix{
		Scheme: u.Scheme,
		Host:   strings.ToLower(u.Hostname()),
		Port:   portOf(u),
		Path:   strings.TrimRight(path, "/"),
	}, nil
}

// ParseHTTPSPrefix validates and normalizes an HTTPS-only API call rule prefix.
func ParseHTTPSPrefix(raw string) (Prefix, error) {
	p, err := ParsePrefix(raw)
	if err != nil {
		return Prefix{}, err
	}
	if p.Scheme != "https" {
		return Prefix{}, errors.New("接口调用规则前缀仅支持 HTTPS 地址")
	}
	return p, nil
}

// String returns the canonical normalized prefix (default port and trailing slash omitted).
func (p Prefix) String() string {
	host := p.Host
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if p.Port != defaultPort(p.Scheme) {
		host = net.JoinHostPort(p.Host, p.Port)
	}
	return p.Scheme + "://" + host + p.Path
}

// Match reports whether a resolved concrete target URL falls under the prefix.
func (p Prefix) Match(target string) error {
	u, err := parseAbsolute(target)
	if err != nil {
		return err
	}
	if u.Scheme != p.Scheme || !strings.EqualFold(u.Hostname(), p.Host) || portOf(u) != p.Port {
		return ErrOutside
	}
	path, err := cleanPath(u)
	if err != nil {
		return err
	}
	if !underPath(path, p.Path) {
		return ErrOutside
	}
	return nil
}

// ValidateTemplateSyntax checks that a step URL (with or without ${...} placeholders)
// has a static HTTPS scheme and static host so it can be verified against rules at save time.
func ValidateTemplateSyntax(template string, httpsOnly bool) error {
	template = strings.TrimSpace(template)
	if template == "" {
		return errors.New("接口地址不能为空")
	}
	idx := strings.Index(template, "${")
	if idx < 0 {
		u, err := parseAbsolute(template)
		if err != nil {
			return err
		}
		if httpsOnly && u.Scheme != "https" {
			return errors.New("接口调用规则仅支持 HTTPS 地址")
		}
		_, err = cleanPath(u)
		return err
	}
	static := template[:idx]
	scheme, rest, ok := strings.Cut(static, "://")
	if !ok {
		return errors.New("地址的协议和主机部分不能含参数，保存时无法核对规则")
	}
	end := strings.IndexAny(rest, "/?#")
	if end < 0 {
		return errors.New("地址的协议和主机部分不能含参数，保存时无法核对规则")
	}
	authority, tail := rest[:end], rest[end:]
	head, err := parseAbsolute(scheme + "://" + authority + "/")
	if err != nil {
		return err
	}
	if httpsOnly && head.Scheme != "https" {
		return errors.New("接口调用规则仅支持 HTTPS 地址")
	}
	if strings.Contains(strings.ToLower(tail), "%2f") || strings.Contains(strings.ToLower(tail), "%5c") || strings.Contains(tail, `\`) {
		return errors.New("地址路径不能含编码的斜杠或反斜杠")
	}
	if hasDotSegment(tail) {
		return errors.New("地址路径不能含 . 或 .. 段")
	}
	return nil
}

// CheckTemplate validates a step URL (possibly containing ${...} placeholders) at save time.
// Scheme and host must be static; static path must already be within the rule prefix at a
// segment boundary so a placeholder cannot expand across host or path-prefix boundaries.
func (p Prefix) CheckTemplate(template string) error {
	template = strings.TrimSpace(template)
	idx := strings.Index(template, "${")
	if idx < 0 {
		return p.Match(template)
	}
	static := template[:idx]
	scheme, rest, ok := strings.Cut(static, "://")
	if !ok {
		return errors.New("地址的协议和主机部分不能含参数，保存时无法核对规则")
	}
	end := strings.IndexAny(rest, "/?#")
	if end < 0 {
		return errors.New("地址的协议和主机部分不能含参数，保存时无法核对规则")
	}
	authority, tail := rest[:end], rest[end:]
	head, err := parseAbsolute(scheme + "://" + authority + "/")
	if err != nil {
		return err
	}
	if head.Scheme != p.Scheme || !strings.EqualFold(head.Hostname(), p.Host) || portOf(head) != p.Port {
		return ErrOutside
	}
	lowerTail := strings.ToLower(tail)
	if strings.Contains(lowerTail, "%2f") || strings.Contains(lowerTail, "%5c") || strings.Contains(tail, `\`) {
		return errors.New("地址路径不能含编码的斜杠或反斜杠")
	}
	if j := strings.IndexAny(tail, "?#"); j >= 0 {
		path := tail[:j]
		if hasDotSegment(path) || !underPath(path, p.Path) {
			return ErrOutside
		}
		return nil
	}
	if hasDotSegment(tail) {
		return ErrOutside
	}
	if p.Path != "" && !strings.HasPrefix(tail, p.Path+"/") {
		return ErrOutside
	}
	return nil
}

func parseAbsolute(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, fmt.Errorf("地址格式不正确：%w", err)
	}
	u.Scheme = strings.ToLower(u.Scheme)
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, errors.New("只支持 http 和 https 地址")
	}
	if u.Opaque != "" || u.Hostname() == "" {
		return nil, errors.New("地址缺少主机")
	}
	if u.User != nil {
		return nil, errors.New("地址不能带用户信息")
	}
	if port := u.Port(); port != "" {
		if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
			return nil, errors.New("端口不正确")
		}
	}
	return u, nil
}

func cleanPath(u *url.URL) (string, error) {
	escaped := strings.ToLower(u.EscapedPath())
	if strings.Contains(escaped, "%2f") || strings.Contains(escaped, "%5c") || strings.Contains(u.Path, `\`) {
		return "", errors.New("地址路径不能含编码的斜杠或反斜杠")
	}
	if hasDotSegment(u.Path) {
		return "", errors.New("地址路径不能含 . 或 .. 段")
	}
	return u.Path, nil
}

func hasDotSegment(path string) bool {
	for _, segment := range strings.Split(path, "/") {
		if segment == "." || segment == ".." {
			return true
		}
	}
	return false
}

func underPath(path, base string) bool {
	return base == "" || path == base || strings.HasPrefix(path, base+"/")
}

func portOf(u *url.URL) string {
	if n, err := strconv.Atoi(u.Port()); err == nil {
		return strconv.Itoa(n)
	}
	return defaultPort(u.Scheme)
}

func defaultPort(scheme string) string {
	if scheme == "http" {
		return "80"
	}
	return "443"
}
