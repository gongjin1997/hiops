package urlrule_test

import (
	"errors"
	"testing"

	"hiops/examples/urlrule"
)

func mustPrefix(t *testing.T, raw string) urlrule.Prefix {
	t.Helper()
	p, err := urlrule.ParsePrefix(raw)
	if err != nil {
		t.Fatalf("ParsePrefix(%q): %v", raw, err)
	}
	return p
}

// The four addresses from the audit: only the first is under the rule.
func TestAuditAddresses(t *testing.T) {
	rule := mustPrefix(t, "https://api.example.com")
	for target, want := range map[string]bool{
		"https://api.example.com/v1/orders":              true,
		"https://api.example.com.attacker.example/steal": false,
		"https://api.example.com:8443/other-service":     false,
		"https://api.example.computer/x":                 false,
	} {
		if got := rule.Match(target) == nil; got != want {
			t.Errorf("Match(%q) = %v, want %v", target, got, want)
		}
	}
}

func TestMatchByStructure(t *testing.T) {
	rule := mustPrefix(t, "https://api.example.com/v1")
	for target, want := range map[string]bool{
		"https://api.example.com/v1":            true,
		"https://api.example.com/v1/":           true,
		"https://api.example.com/v1/orders?q=1": true,
		"https://API.Example.COM/v1/orders":     true, // host is case-insensitive
		"HTTPS://api.example.com/v1":            true,
		"https://api.example.com:443/v1":        true, // default port
		"https://api.example.com:0443/v1":       true,
		"https://api.example.com/v1-admin":      false, // segment boundary
		"https://api.example.com/v10":           false,
		"https://api.example.com/V1":            false, // paths are case-sensitive
		"https://api.example.com/":              false,
		"http://api.example.com/v1":             false, // scheme
		"https://api.example.com:8443/v1":       false, // port
		"https://api.example.com./v1":           false,
		"https://user@api.example.com/v1":       false, // user information
		"https://api.example.com@evil.example/": false,
		"https://api.example.com/v1/../admin":   false, // dot segments
		"https://api.example.com/v1/%2e%2e/x":   false,
		"https://api.example.com/v1%2fadmin":    false, // encoded slash
		"https://api.example.com/v1%5cadmin":    false,
		"ftp://api.example.com/v1":              false,
		"/v1/orders":                            false,
	} {
		if got := rule.Match(target) == nil; got != want {
			t.Errorf("Match(%q) = %v, want %v", target, got, want)
		}
	}
	if err := rule.Match("https://api.example.com/v1-admin"); !errors.Is(err, urlrule.ErrOutside) {
		t.Errorf("Match outside the rule: %v, want ErrOutside", err)
	}
}

func TestMatchIPv6AndExplicitPort(t *testing.T) {
	rule := mustPrefix(t, "http://[FD00::1]:8080/api/")
	if got, want := rule.String(), "http://[fd00::1]:8080/api"; got != want {
		t.Fatalf("String() = %q, want %q", got, want)
	}
	if err := rule.Match("http://[fd00::1]:8080/api/x"); err != nil {
		t.Errorf("Match: %v", err)
	}
	if err := rule.Match("http://[fd00::1]/api/x"); err == nil {
		t.Error("Match without the explicit port succeeded")
	}
}

func TestParsePrefixNormalizesAndRejects(t *testing.T) {
	for raw, want := range map[string]string{
		"https://API.example.com:443/v1/":  "https://api.example.com/v1",
		"https://api.example.com/":         "https://api.example.com",
		"http://api.example.com:80":        "http://api.example.com",
		"https://api.example.com:8443/a/b": "https://api.example.com:8443/a/b",
	} {
		if got := mustPrefix(t, raw).String(); got != want {
			t.Errorf("ParsePrefix(%q).String() = %q, want %q", raw, got, want)
		}
	}
	for _, raw := range []string{
		"", "api.example.com", "ftp://api.example.com", "https://",
		"https://user:pw@api.example.com", "https://api.example.com/v1?x=1",
		"https://api.example.com/v1#top", "https://api.example.com/${path}",
		"https://api.example.com:99999", "https://api.example.com/a/../b",
	} {
		if _, err := urlrule.ParsePrefix(raw); err == nil {
			t.Errorf("ParsePrefix(%q) succeeded", raw)
		}
	}
}

func TestCheckTemplate(t *testing.T) {
	host := mustPrefix(t, "https://api.example.com")
	v1 := mustPrefix(t, "https://api.example.com/v1")
	cases := []struct {
		rule     urlrule.Prefix
		template string
		ok       bool
	}{
		{host, "https://${host}/x", false},
		{host, "${apiUrl}", false},
		{host, "https://api.example.com${suffix}", false}, // could become api.example.com.attacker.example
		{host, "https://api.example.com:${port}/x", false},
		{host, "https://api.example.com/${path}", true},
		{v1, "https://api.example.com/v1/${path}", true},
		{v1, "https://api.example.com/v1/orders?id=${id}", true},
		{v1, "https://api.example.com/v1?id=${id}", true},
		{v1, "https://api.example.com/v1${suffix}", false}, // could become /v1-admin
		{v1, "https://api.example.com/v2/${path}", false},
		{v1, "https://api.example.com/v1/../${path}", false},
		{v1, "https://other.example.com/v1/${path}", false},
		{v1, "https://api.example.com@evil.example/v1/${path}", false},
		{v1, "https://api.example.com/v1/orders", true}, // no parameter: plain Match
		{v1, "https://api.example.com/v2/orders", false},
	}
	for _, c := range cases {
		if err := c.rule.CheckTemplate(c.template); (err == nil) != c.ok {
			t.Errorf("rule %s: CheckTemplate(%q) = %v, want ok=%v", c.rule, c.template, err, c.ok)
		}
	}
	// A saved template is checked again after substitution: a parameter
	// value can still carry "../".
	if err := v1.Match("https://api.example.com/v1/" + "../admin"); err == nil {
		t.Error("Match after substituting ../admin succeeded")
	}
}
