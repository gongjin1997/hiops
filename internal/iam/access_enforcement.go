package iam

import (
	"regexp"
	"strings"

	"hiops/internal/httpx"
)

var sourceCode = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
var policyURI = regexp.MustCompile(`^/?[a-zA-Z0-9_*/.%&?=-]+$`)
var policyVerbs = map[string]bool{"GET": true, "POST": true, "PUT": true, "PATCH": true, "DELETE": true, "OPTIONS": true}

var nativeLibraryRule = regexp.MustCompile("^/(?:" + httpx.LegacyPathSegment + "/)?api/v1/system/environments/[a-zA-Z0-9._*-]+/delivery-files(?:/content)?$")

func validPolicyURI(uri string) bool {
	return len(uri) >= 3 && len(uri) <= 256 && policyURI.MatchString(uri) && !strings.Contains(uri, "..") && !strings.Contains(uri, "//") &&
		((!strings.HasPrefix(uri, httpx.LegacyPrefix+"/api/") && !strings.HasPrefix(uri, "/api/")) || nativeLibraryRule.MatchString(uri))
}
