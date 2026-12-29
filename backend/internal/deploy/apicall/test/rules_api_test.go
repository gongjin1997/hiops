package apicall_test

import (
	"net/http"
	"strings"
	"testing"

	"hiops/internal/deploy/apicall"
	"hiops/internal/testkit/assettest"
	"hiops/internal/testkit/sampleproduct"
)

// ruleSet is the rules of one environment, called as the administrator.
type ruleSet struct {
	*testing.T
	h    *sampleproduct.ClusterHarness
	path string
}

func newRuleSet(t *testing.T) ruleSet {
	h := sampleproduct.NewClusterHarness(t, 0)
	return ruleSet{t, h, "/api/v1/environments/" + h.EnvID + "/api-call-rules"}
}

func (s ruleSet) list() []apicall.APICallRule {
	s.Helper()
	var out apicall.APICallRuleList
	s.h.API(http.MethodGet, s.path, nil, http.StatusOK, &out)
	return out.Items
}

// save adds a rule when id is empty and changes that rule otherwise.
func (s ruleSet) save(id string, in map[string]any) (out apicall.APICallRule) {
	s.Helper()
	if id == "" {
		s.h.API(http.MethodPost, s.path, in, http.StatusCreated, &out)
	} else {
		s.h.API(http.MethodPut, s.path+"/"+id, in, http.StatusOK, &out)
	}
	return out
}

func (s ruleSet) refused(id string, in map[string]any, field string) {
	s.Helper()
	method, path := http.MethodPost, s.path
	if id != "" {
		method, path = http.MethodPut, path+"/"+id
	}
	status, raw := assettest.JSON(s.T, s.h, method, path, in)
	assettest.RequireFields(s.T, status, raw, nil, field)
}

func rule(name, prefix string) map[string]any {
	return map[string]any{"name": name, "httpsPrefix": prefix, "authType": "none"}
}

func bearer(name, prefix, token string) map[string]any {
	in := rule(name, prefix)
	in["authType"] = "bearer"
	if token != "" {
		in["credentials"] = map[string]any{"token": token}
	}
	return in
}

func TestRulesKeepTheirSecretsPostgres(t *testing.T) {
	const secret, prefix = "synthetic-token-987654", "https://api.example.invalid/v1/"
	s := newRuleSet(t)
	stored := func(id string) (sealed string) {
		t.Helper()
		if err := s.h.EnvDB().QueryRow(`SELECT credentials_encrypted FROM env_api_call_rules WHERE id=$1`, id).Scan(&sealed); err != nil {
			t.Fatal(err)
		}
		return sealed
	}

	created := s.save("", bearer("orders", prefix, secret))
	sealed := stored(created.ID)
	if !created.HasCredentials || sealed == "" || strings.Contains(sealed, secret) {
		t.Fatalf("stored credentials: %+v %q", created, sealed)
	}
	if status, raw := assettest.JSON(t, s.h, http.MethodGet, s.path, nil); status != http.StatusOK || strings.Contains(string(raw), secret) {
		t.Fatalf("list returned the secret: %d %s", status, raw)
	}
	// A change without credentials keeps them, another way to sign in needs its own.
	if s.save(created.ID, bearer("orders-2", prefix, "")); stored(created.ID) != sealed {
		t.Fatal("renaming a rule replaced its credentials")
	}
	basic := rule("orders-2", prefix)
	basic["authType"] = "basic"
	s.refused(created.ID, basic, "credentials.username")
	if after := s.save(created.ID, rule("orders-2", prefix)); after.HasCredentials || stored(created.ID) != "" {
		t.Fatalf("credentials stayed without authentication: %+v", after)
	}

	s.save(created.ID, bearer("orders-2", prefix, secret))
	s.h.API(http.MethodDelete, s.path+"/"+created.ID, nil, http.StatusOK, nil)
	assettest.Refuse(t, s.h, http.MethodDelete, s.path+"/"+created.ID, nil, http.StatusNotFound, "接口调用规则不存在")
	assettest.Refuse(t, s.h, http.MethodPut, s.path+"/"+created.ID, rule("again", prefix), http.StatusNotFound, "接口调用规则不存在")
	if stored(created.ID) != "" || len(s.list()) != 0 {
		t.Fatal("a deleted rule still has credentials or is still listed")
	}
	if again := s.save("", rule("orders-2", prefix)); again.ID == created.ID {
		t.Fatal("a deleted rule came back")
	}
	for action, want := range map[string]int{"create": 2, "update": 3, "delete": 1} {
		if n := assettest.Audits(t, s.h, "deploy.api_call_rule."+action); n != want {
			t.Fatalf("%s audits: %d, want %d", action, n, want)
		}
	}
}

func TestRulesAreCheckedPostgres(t *testing.T) {
	const prefix = "https://api.example.invalid/v1"
	s := newRuleSet(t)
	saved := s.save("", rule("orders", prefix))
	hmac := rule("orders-hmac", prefix)
	hmac["authType"] = "hmac_sha256"
	custom := rule("orders-custom", prefix)
	custom["authType"] = "custom"
	for field, in := range map[string]map[string]any{
		"credentials.token":  bearer("orders-bearer", prefix, ""),
		"credentials.secret": hmac,
		"authType":           custom,
	} {
		s.refused("", in, field)
	}
	s.refused("", rule(" ", prefix), "name")
	s.refused("", rule("orders", prefix+"2/"), "name")

	// Only public addresses and the ones the administrator allows, whatever
	// the general outbound mode says.
	for _, bad := range []string{
		"http://api.example.invalid/v1/", "https://user:pass@api.example.invalid/v1/", "https://api.example.invalid/v1/../admin",
		"https://169.254.169.254/latest/", "https://100.100.100.200/latest/", "https://metadata.google.internal/computeMetadata/",
		"https://127.0.0.1:8443/v1/", "https://[::1]:8443/v1/", "https://localhost:8443/v1/", "https://api.localhost/v1/",
		"https://10.0.0.10:8443/v1/", "https://192.168.1.10:8443/v1/", "https://0177.0.0.1/v1/", "https://2130706433/v1/",
	} {
		s.refused("", rule("blocked", bad), "httpsPrefix")
		s.refused(saved.ID, rule("orders", bad), "httpsPrefix")
	}
	if list := s.list(); len(list) != 1 || list[0].HTTPSPrefix != prefix {
		t.Fatalf("a refused rule changed something: %+v", list)
	}
	policy := func(strict bool, allowed ...string) {
		s.h.API(http.MethodPut, "/api/v1/system/settings/security", map[string]any{"outboundStrict": strict, "outboundAllowlist": append([]string{}, allowed...)}, http.StatusOK, nil)
	}
	policy(true, "10.20.30.40/32")
	s.save(saved.ID, rule("orders", "https://10.20.30.40:8443/hooks"))
	s.refused("", rule("neighbour", "https://10.20.30.41:8443/hooks"), "httpsPrefix")
	policy(false)
	s.refused(saved.ID, rule("orders", "https://10.20.30.40:8443/hooks"), "httpsPrefix")
}

func TestRulesNeedAnEnvironmentAdministratorPostgres(t *testing.T) {
	s := newRuleSet(t)
	saved := s.save("", rule("orders", "https://api.example.invalid/v1/"))
	s.h = assettest.Member(t, s.h, "rule-operator", "operate")
	for method, path := range map[string]string{http.MethodPost: s.path, http.MethodPut: s.path + "/" + saved.ID, http.MethodDelete: s.path + "/" + saved.ID} {
		if status, raw := assettest.JSON(t, s.h, method, path, rule("orders", "https://api.example.invalid/v2/")); status != http.StatusForbidden {
			t.Fatalf("%s as an operator: %d %s", method, status, raw)
		}
	}
}
