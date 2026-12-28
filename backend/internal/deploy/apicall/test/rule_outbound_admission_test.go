package apicall_test

import (
	"context"
	"encoding/json"
	"errors"
	"hiops/internal/iam/perm"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"hiops/internal/audit"
	"hiops/internal/deploy/apicall"
	"hiops/internal/httpx"
	"hiops/internal/outbound"
	"hiops/internal/testkit/sampleproduct"
)

func TestP608F4APICallRuleCreateAndUpdateOutboundAdmissionPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base := "/api/v1/environments/" + h.EnvID + "/api-call-rules"

	assertRuleRejected422 := func(t *testing.T, method, path, name, prefix string) {
		t.Helper()
		resp := h.DoRaw(method, path, map[string]any{
			"name":        name,
			"httpsPrefix": prefix,
			"authType":    "none",
		}, nil)
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusUnprocessableEntity {
			t.Fatalf("%s %s (%s): got HTTP %d, want 422", method, path, prefix, resp.StatusCode)
		}
		var errBody struct {
			Error struct {
				Code    string `json:"code"`
				Details struct {
					Fields []struct {
						Field   string `json:"field"`
						Message string `json:"message"`
					} `json:"fields"`
				} `json:"details"`
			} `json:"error"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&errBody); err != nil {
			t.Fatalf("%s %s decode error body: %v", method, path, err)
		}
		foundPrefixField := false
		for _, f := range errBody.Error.Details.Fields {
			if f.Field == "httpsPrefix" && strings.TrimSpace(f.Message) != "" {
				foundPrefixField = true
			}
		}
		if !foundPrefixField {
			t.Fatalf("%s %s (%s): expected field error on httpsPrefix, got %+v", method, path, prefix, errBody.Error.Details.Fields)
		}
	}

	// 1. Default strict outbound policy (no allowlist): metadata, loopback, RFC1918,
	//    localhost and non-canonical IPv4 literals must be rejected at create time
	//    with zero DNS/network calls and zero DB rows created.
	blockedByDefault := []struct {
		name   string
		prefix string
	}{
		{"meta-aws", "https://169.254.169.254/latest/"},
		{"meta-ali", "https://100.100.100.200/latest/"},
		{"meta-gcp", "https://metadata.google.internal/computeMetadata/"},
		{"loopback-v4", "https://127.0.0.1:8443/v1/"},
		{"loopback-v6", "https://[::1]:8443/v1/"},
		{"localhost", "https://localhost:8443/v1/"},
		{"sub-localhost", "https://api.localhost/v1/"},
		{"rfc1918-10", "https://10.0.0.10:8443/v1/"},
		{"rfc1918-192", "https://192.168.1.10:8443/v1/"},
		{"noncanon-octal", "https://0177.0.0.1/v1/"},
		{"noncanon-dec", "https://2130706433/v1/"},
	}
	for _, tc := range blockedByDefault {
		assertRuleRejected422(t, http.MethodPost, base, tc.name, tc.prefix)
	}

	var list struct {
		Items []apicall.APICallRule `json:"items"`
	}
	h.API(http.MethodGet, base, nil, http.StatusOK, &list)
	if len(list.Items) != 0 {
		t.Fatalf("blocked create attempts must leave 0 rules, got %d", len(list.Items))
	}

	// 2. Domain prefix passes static admission without DNS lookup (parity with template save).
	var created apicall.APICallRule
	h.API(http.MethodPost, base, map[string]any{
		"name":        "domain-rule",
		"httpsPrefix": "https://api.example.invalid/v1",
		"authType":    "none",
	}, http.StatusCreated, &created)
	if created.ID == "" || created.HTTPSPrefix != "https://api.example.invalid/v1" {
		t.Fatalf("unexpected created rule: %+v", created)
	}

	// 3. Updating an existing valid rule to any blocked target must be rejected with 422
	//    and keep the persisted rule untouched.
	for _, tc := range blockedByDefault {
		assertRuleRejected422(t, http.MethodPut, base+"/"+created.ID, "domain-rule", tc.prefix)
	}
	h.API(http.MethodGet, base, nil, http.StatusOK, &list)
	if len(list.Items) != 1 || list.Items[0].HTTPSPrefix != "https://api.example.invalid/v1" {
		t.Fatalf("rejected update mutated rule: %+v", list.Items)
	}

	// 4. Adding 10.20.30.40/32 to outboundAllowlist admits that IP on create/update,
	//    while metadata and non-allowlisted internal IPs remain blocked (parity with Platform.scope).
	h.API(http.MethodPut, "/api/v1/system/settings/security", map[string]any{
		"outboundStrict":    true,
		"outboundAllowlist": []string{"10.20.30.40/32"},
	}, http.StatusOK, nil)

	var allowlisted apicall.APICallRule
	h.API(http.MethodPost, base, map[string]any{
		"name":        "allowlisted-ip-rule",
		"httpsPrefix": "https://10.20.30.40:8443/hooks",
		"authType":    "none",
	}, http.StatusCreated, &allowlisted)
	if allowlisted.ID == "" || allowlisted.HTTPSPrefix != "https://10.20.30.40:8443/hooks" {
		t.Fatalf("unexpected allowlisted rule: %+v", allowlisted)
	}

	var updated apicall.APICallRule
	h.API(http.MethodPut, base+"/"+created.ID, map[string]any{
		"name":        "domain-rule",
		"httpsPrefix": "https://10.20.30.40:9443/v2",
		"authType":    "none",
	}, http.StatusOK, &updated)
	if updated.HTTPSPrefix != "https://10.20.30.40:9443/v2" {
		t.Fatalf("unexpected updated rule: %+v", updated)
	}

	// Unlisted internal IP and metadata IP remain rejected even with allowlist present.
	assertRuleRejected422(t, http.MethodPost, base, "still-blocked-rfc1918", "https://10.20.30.41:8443/hooks")
	assertRuleRejected422(t, http.MethodPost, base, "still-blocked-meta", "https://169.254.169.254/latest/")
	assertRuleRejected422(t, http.MethodPut, base+"/"+allowlisted.ID, "allowlisted-ip-rule", "https://127.0.0.1:8443/hooks")

	// Even if system outboundStrict is toggled false, api-call-rules stay strict (matching Platform.scope Strict:true).
	h.API(http.MethodPut, "/api/v1/system/settings/security", map[string]any{
		"outboundStrict":    false,
		"outboundAllowlist": []string{},
	}, http.StatusOK, nil)
	assertRuleRejected422(t, http.MethodPost, base, "strict-even-when-global-relaxed", "https://10.0.0.10:8443/v1/")
	assertRuleRejected422(t, http.MethodPut, base+"/"+allowlisted.ID, "allowlisted-ip-rule", "https://10.20.30.40:8443/hooks")
}

func TestP608F4OutboundPolicyReadFailureIsFailClosedAndSanitized(t *testing.T) {
	logBuf := captureAPICallLogs(t)
	mux := http.NewServeMux()
	svc := apicall.APIService{
		ProjectAuth: func(http.ResponseWriter, *http.Request, perm.Level) (httpx.Actor, bool) {
			return httpx.Actor{ID: "admin", IsAdmin: true}, true
		},
		ReadOutboundPolicy: func(context.Context) (outbound.Policy, error) {
			return outbound.Policy{}, errors.New("pq: " + apiCallSQLCanary)
		},
		OpenEnvScope: func(context.Context, string) (apicall.EnvScope, error) {
			t.Fatal("OpenEnvScope must not be called when ReadOutboundPolicy fails")
			return apicall.EnvScope{}, nil
		},
	}
	svc.RegisterRoutes(mux)

	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/api/v1/environments/main/api-call-rules"},
		{http.MethodPut, "/api/v1/environments/main/api-call-rules/rule-1"},
	} {
		logBuf.Reset()
		body := `{"name":"rule-fail-closed","httpsPrefix":"https://api.example.invalid/v1","authType":"none"}`
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(body))
		req.Header.Set(httpx.RequestIDHeader, "apicall-policy-err-001")
		w := httptest.NewRecorder()
		audit.RequestContextMiddleware(mux).ServeHTTP(w, req)

		if w.Code != http.StatusUnprocessableEntity {
			t.Fatalf("%s %s got %d want 422: %s", tc.method, tc.path, w.Code, w.Body.String())
		}
		if strings.Contains(w.Body.String(), apiCallSQLCanary) || strings.Contains(w.Body.String(), "pq:") {
			t.Fatalf("%s %s leaked raw policy error in HTTP body: %s", tc.method, tc.path, w.Body.String())
		}
		if strings.Contains(logBuf.String(), apiCallSQLCanary) {
			t.Fatalf("%s %s leaked raw policy error in logs: %s", tc.method, tc.path, logBuf.String())
		}
	}
}
