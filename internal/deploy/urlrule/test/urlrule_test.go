package urlrule_test

import (
	"testing"

	"hiops/internal/deploy/urlrule"
)

func TestAuditFourHostBoundaryURLs(t *testing.T) {
	p, err := urlrule.ParseHTTPSPrefix("https://api.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if got := p.String(); got != "https://api.example.com" {
		t.Fatalf("normalized prefix = %q, want https://api.example.com", got)
	}

	cases := []struct {
		target string
		wantOK bool
	}{
		{"https://api.example.com/v1/orders", true},
		{"https://api.example.com.attacker.example/steal", false},
		{"https://api.example.com:8443/other-service", false},
		{"https://api.example.computer/x", false},
		// Case-insensitive host & default port normalization
		{"HTTPS://API.EXAMPLE.COM:443/v1/orders", true},
		{"https://api.example.com:0443/v1/orders", true},
		// Userinfo, scheme downgrade, path traversal, encoded slashes
		{"https://api.example.com@attacker.example/v1", false},
		{"http://api.example.com/v1/orders", false},
		{"https://api.example.com/v1/../admin", false},
		{"https://api.example.com/v1%2f..%2fadmin", false},
	}
	for _, tc := range cases {
		err := p.Match(tc.target)
		if (err == nil) != tc.wantOK {
			t.Errorf("Match(%q) err=%v, wantOK=%v", tc.target, err, tc.wantOK)
		}
	}
}

func TestPathSegmentBoundaryAndNormalization(t *testing.T) {
	p, err := urlrule.ParseHTTPSPrefix("HTTPS://API.Example.COM:443/v1/")
	if err != nil {
		t.Fatal(err)
	}
	if got := p.String(); got != "https://api.example.com/v1" {
		t.Fatalf("normalized prefix = %q, want https://api.example.com/v1", got)
	}
	for _, tc := range []struct {
		target string
		wantOK bool
	}{
		{"https://api.example.com/v1", true},
		{"https://api.example.com/v1/", true},
		{"https://api.example.com/v1/orders?page=1", true},
		{"https://api.example.com/v1-admin", false},
		{"https://api.example.com/v10/orders", false},
		{"https://api.example.com/v2", false},
	} {
		if (p.Match(tc.target) == nil) != tc.wantOK {
			t.Errorf("Match(%q) wantOK=%v", tc.target, tc.wantOK)
		}
	}
}

func TestTemplateCheckRejectsDynamicHostAndFullVarURL(t *testing.T) {
	hostRule, err := urlrule.ParseHTTPSPrefix("https://api.example.com")
	if err != nil {
		t.Fatal(err)
	}
	pathRule, err := urlrule.ParseHTTPSPrefix("https://api.example.com/v1/")
	if err != nil {
		t.Fatal(err)
	}

	// Host-level rule
	for _, bad := range []string{
		"${apiUrl}",
		"https://${host}/x",
		"https://api.example.com${suffix}/x",
		"https://api.example.com:${port}/v1",
		"https://api.example.com.attacker.example/${path}",
		"http://api.example.com/${path}",
	} {
		if err := hostRule.CheckTemplate(bad); err == nil {
			t.Errorf("hostRule.CheckTemplate(%q) unexpectedly succeeded", bad)
		}
	}
	for _, good := range []string{
		"https://api.example.com/${path}",
		"https://API.EXAMPLE.COM:443/v1/${id}",
		"https://api.example.com/health?token=${tok}",
	} {
		if err := hostRule.CheckTemplate(good); err != nil {
			t.Errorf("hostRule.CheckTemplate(%q) failed: %v", good, err)
		}
	}

	// Path-level rule: placeholder cannot extend the rule's last segment (/v1${x} -> /v1-admin).
	if err := pathRule.CheckTemplate("https://api.example.com/v1${suffix}"); err == nil {
		t.Error("expected /v1${suffix} to be rejected by /v1 path rule")
	}
	if err := pathRule.CheckTemplate("https://api.example.com/v1/${orderId}"); err != nil {
		t.Errorf("expected /v1/${orderId} to match /v1 path rule, got %v", err)
	}
	if err := pathRule.CheckTemplate("https://api.example.com/v1?id=${id}"); err != nil {
		t.Errorf("expected /v1?id=${id} to match /v1 path rule, got %v", err)
	}
}

func TestParsePrefixAndTemplateSyntaxNoURLLeak(t *testing.T) {
	const (
		secretPass = "SYNTHETIC_URL_PASS_9981"
		secretHost = "private-upstream-canary.invalid"
		secretTok  = "SYNTHETIC_QUERY_TOK_7721"
	)
	malformed := "https://svc:" + secretPass + "@" + secretHost + ":badport/v1?token=" + secretTok
	for name, err := range map[string]error{
		"ParsePrefix":            func() error { _, err := urlrule.ParsePrefix(malformed); return err }(),
		"ParseHTTPSPrefix":       func() error { _, err := urlrule.ParseHTTPSPrefix(malformed); return err }(),
		"ValidateTemplateSyntax": urlrule.ValidateTemplateSyntax(malformed, true),
	} {
		if err == nil {
			t.Fatalf("%s unexpectedly accepted malformed URL", name)
		}
		msg := err.Error()
		for _, forbidden := range []string{secretPass, secretHost, secretTok, "badport", "parse ", "invalid port"} {
			if len(msg) == 0 || contains(msg, forbidden) {
				t.Fatalf("%s leaked %q in error %q", name, forbidden, msg)
			}
		}
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
