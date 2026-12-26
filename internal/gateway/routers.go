package gateway

import (
	"regexp"
	"strings"
)

var routerNamePattern = regexp.MustCompile(`^[\x{4e00}-\x{9fa5}a-zA-Z0-9._-]*$`)
var routerDomainPattern = regexp.MustCompile(`^[\x{4e00}-\x{9fa5}A-Za-z0-9_.:{}/-]+$`)

// normalizeRouterURLType accepts canonical "http://" / "https://" as well as bare
// "http" / "https" submitted by the console router form, returning canonical "http://"
// or "https://" for storage and URL assembly. Unknown schemes are strictly rejected.
func normalizeRouterURLType(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "http", "http://":
		return "http://", true
	case "https", "https://":
		return "https://", true
	default:
		return "", false
	}
}

func javaBlank(value *string) bool {
	return value == nil || strings.TrimFunc(*value, func(r rune) bool { return r <= ' ' }) == ""
}
