// Package urlrule matches the target of an API call step against the
// address prefix of an API call rule by URL structure, not by string prefix
// (audit 2026-12-09, problem 8).
//
// A string prefix check lets https://api.example.com match
// https://api.example.com.attacker.example, and the step then sends the
// rule's credentials to that host. Here a target matches only when the
// scheme, host and port are equal and its path is the rule's path or lies
// below it at a segment boundary.
package urlrule

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
)

// ErrOutside is returned when an address does not fall under the rule.
var ErrOutside = errors.New("地址不在接口调用规则的范围内")

// Prefix is a rule's address prefix in normalized form.
type Prefix struct {
	Scheme string // "http" or "https"
	Host   string // lower case, without brackets for IPv6
	Port   string // always set; the scheme's default port when the rule has none
	Path   string // "" for the whole host, otherwise "/a/b" without a trailing slash
}

// ParsePrefix validates and normalizes a rule prefix when the rule is saved.
// Store Prefix.String(), not the text the user typed.
func ParsePrefix(raw string) (Prefix, error) {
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
	p := Prefix{Scheme: u.Scheme, Host: strings.ToLower(u.Hostname()), Port: portOf(u)}
	path, err := cleanPath(u)
	if err != nil {
		return Prefix{}, err
	}
	p.Path = strings.TrimRight(path, "/")
	return p, nil
}

// String returns the canonical form: the default port is left out.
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

// Match reports whether a concrete target URL falls under the prefix. Call
// it on the final address, after parameters are substituted, right before
// the request is sent.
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

// CheckTemplate validates a step address that contains ${...} parameters
// when the template is saved. The scheme and host must be static, the
// static path must already be inside the rule, and a parameter may not
// continue the rule's last path segment. Match still runs on the final
// address, because a parameter value can carry "../".
func (p Prefix) CheckTemplate(template string) error {
	i := strings.Index(template, "${")
	if i < 0 {
		return p.Match(template)
	}
	static := template[:i]
	scheme, rest, ok := strings.Cut(static, "://")
	if !ok {
		return errors.New("地址的协议和主机部分不能是参数，保存时无法核对规则")
	}
	end := strings.IndexAny(rest, "/?#")
	if end < 0 {
		return errors.New("地址的协议和主机部分不能是参数，保存时无法核对规则")
	}
	authority, tail := rest[:end], rest[end:]
	head, err := parseAbsolute(scheme + "://" + authority + "/")
	if err != nil {
		return err
	}
	if head.Scheme != p.Scheme || !strings.EqualFold(head.Hostname(), p.Host) || portOf(head) != p.Port {
		return ErrOutside
	}
	// When "?" or "#" comes before the parameter the path is complete;
	// otherwise the parameter continues the path after the last "/".
	if j := strings.IndexAny(tail, "?#"); j >= 0 {
		if path := tail[:j]; !underPath(path, p.Path) || hasDotSegment(path) {
			return ErrOutside
		}
		return nil
	}
	if hasDotSegment(tail) || (p.Path != "" && !strings.HasPrefix(tail, p.Path+"/")) {
		return ErrOutside
	}
	return nil
}

// parseAbsolute accepts only http and https URLs with a host and without
// user information, which some clients send to the host after the "@".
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

// cleanPath returns the decoded path. It rejects dot segments and encoded
// slashes or backslashes, which servers may resolve to a path outside the
// rule.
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

// underPath reports whether path equals base or lies below it at a segment
// boundary: /v1 covers /v1 and /v1/x, not /v1-admin.
func underPath(path, base string) bool {
	return base == "" || path == base || strings.HasPrefix(path, base+"/")
}

func portOf(u *url.URL) string {
	if n, err := strconv.Atoi(u.Port()); err == nil {
		return strconv.Itoa(n) // "0443" and "443" are the same port
	}
	return defaultPort(u.Scheme)
}

func defaultPort(scheme string) string {
	if scheme == "http" {
		return "80"
	}
	return "443"
}
