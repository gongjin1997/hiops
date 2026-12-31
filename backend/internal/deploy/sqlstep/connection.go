package sqlstep

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
)

var (
	riskyJDBCProps = []string{"allowloadlocalinfile", "allowurlinlocalinfile", "socketfactory"}
)

func deepURLDecode(input string) string {
	decoded := input
	for range 5 {
		next, err := url.QueryUnescape(decoded)
		if err != nil || next == decoded {
			break
		}
		decoded = next
	}
	return decoded
}

// TargetDSN turns a jdbc:postgresql:// or postgres:// data source into a lib/pq DSN.
// A source without sslmode is connected with verify-full.
func TargetDSN(raw, username, password string) (string, error) {
	decoded := strings.TrimSpace(deepURLDecode(raw))
	if decoded == "" {
		return "", errors.New("连接串不能为空")
	}
	lower := strings.ToLower(decoded)
	for _, prop := range riskyJDBCProps {
		if strings.Contains(lower, prop) {
			return "", errors.New("连接地址包含不安全的属性")
		}
	}
	var pgURL string
	switch {
	case strings.HasPrefix(lower, "jdbc:postgresql://"):
		pgURL = "postgres://" + decoded[len("jdbc:postgresql://"):]
	case strings.HasPrefix(lower, "postgres://"), strings.HasPrefix(lower, "postgresql://"):
		pgURL = decoded
	default:
		return "", errors.New("只支持 PostgreSQL 协议的数据源")
	}
	u, err := url.Parse(pgURL)
	if err != nil || u.Host == "" {
		return "", errors.New("数据库连接串格式无效")
	}
	if u.User == nil || username != "" {
		u.User = url.UserPassword(username, password)
	}
	q := u.Query()
	if cs := strings.TrimSpace(q.Get("currentSchema")); cs != "" {
		q.Del("currentSchema")
		if q.Get("search_path") == "" {
			q.Set("search_path", cs)
		}
	}
	switch mode := strings.ToLower(strings.TrimSpace(q.Get("sslmode"))); mode {
	case "":
		q.Set("sslmode", "verify-full")
	case "verify-full", "verify-ca", "require", "disable":
	default:
		return "", fmt.Errorf("不支持的 sslmode：%s", mode)
	}
	if q.Get("connect_timeout") == "" {
		q.Set("connect_timeout", "10")
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// HasParentPathSegment reports whether any slash-delimited path segment equals "..".
func HasParentPathSegment(p string) bool {
	if strings.ContainsRune(p, '\x00') {
		return true
	}
	norm := strings.ReplaceAll(p, "\\", "/")
	for _, seg := range strings.Split(norm, "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}
