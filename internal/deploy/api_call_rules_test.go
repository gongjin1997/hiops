package deploy

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestApplyAPICallAuthAllModesAndHMACVector(t *testing.T) {
	fixedTime := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

	// 1. none: must not add Authorization or X-Hiops-Signature headers.
	reqNone := httptest.NewRequest(http.MethodGet, "https://api.example.invalid/v1/health", nil)
	if err := ApplyAPICallAuth(reqNone, nil, AuthTypeNone, APICallCredentials{}, fixedTime); err != nil {
		t.Fatalf("none auth failed: %v", err)
	}
	if reqNone.Header.Get("Authorization") != "" || reqNone.Header.Get(HiopsSignatureHeader) != "" || reqNone.Header.Get(HiopsDateHeader) != "" {
		t.Fatalf("none auth unexpectedly added headers: %+v", reqNone.Header)
	}

	// 2. bearer: Authorization: Bearer <token>.
	reqBearer := httptest.NewRequest(http.MethodPost, "https://api.example.invalid/v1/deploy", nil)
	if err := ApplyAPICallAuth(reqBearer, nil, AuthTypeBearer, APICallCredentials{Token: "hiops-tok-123"}, fixedTime); err != nil {
		t.Fatalf("bearer auth failed: %v", err)
	}
	if got := reqBearer.Header.Get("Authorization"); got != "Bearer hiops-tok-123" {
		t.Fatalf("unexpected bearer header: %q", got)
	}

	// 3. basic: Authorization: Basic <base64(user:pass)>.
	reqBasic := httptest.NewRequest(http.MethodPut, "https://api.example.invalid/v1/config", nil)
	if err := ApplyAPICallAuth(reqBasic, nil, AuthTypeBasic, APICallCredentials{Username: "deployer", Password: "s3cr3t!"}, fixedTime); err != nil {
		t.Fatalf("basic auth failed: %v", err)
	}
	wantBasic := "Basic " + base64.StdEncoding.EncodeToString([]byte("deployer:s3cr3t!"))
	if got := reqBasic.Header.Get("Authorization"); got != wantBasic {
		t.Fatalf("unexpected basic header: got %q want %q", got, wantBasic)
	}

	// 4. hmac_sha256: fixed canonical test vector matching docs/接口调用签名规范.md §3.4.
	body := []byte(`{"env":"prod"}`)
	reqHMAC := httptest.NewRequest(http.MethodPost, "https://api.example.invalid/v1/deploy?z=2&a=1&a=0", strings.NewReader(string(body)))
	if err := ApplyAPICallAuth(reqHMAC, body, AuthTypeHMACSHA256, APICallCredentials{Secret: "hiops-vector-secret"}, fixedTime); err != nil {
		t.Fatalf("hmac_sha256 auth failed: %v", err)
	}
	wantBodySHA := "fdf65bc0fcace2d9faa201074629f8b59f8fed36951697309a4df91be5b0261b"
	bodySum := sha256.Sum256(body)
	if hex.EncodeToString(bodySum[:]) != wantBodySHA {
		t.Fatalf("test vector body sha mismatch: got %s", hex.EncodeToString(bodySum[:]))
	}
	wantCanonical := "POST\n/v1/deploy\na=0&a=1&z=2\n" + wantBodySHA + "\n2026-12-08T12:00:00Z"
	if gotCanonical := CanonicalHiopsHMACString(reqHMAC.Method, reqHMAC.URL, body, "2026-12-08T12:00:00Z"); gotCanonical != wantCanonical {
		t.Fatalf("canonical string mismatch:\ngot:\n%s\nwant:\n%s", gotCanonical, wantCanonical)
	}
	const fixedExpectedSig = "ae0c20e3bf7bfdc7591dd0d26524247802942bc89ada840c9fe785d6aba6aaaa"
	mac := hmac.New(sha256.New, []byte("hiops-vector-secret"))
	_, _ = mac.Write([]byte(wantCanonical))
	if hex.EncodeToString(mac.Sum(nil)) != fixedExpectedSig {
		t.Fatalf("fixed vector mismatch")
	}
	if gotDate := reqHMAC.Header.Get(HiopsDateHeader); gotDate != "2026-12-08T12:00:00Z" {
		t.Fatalf("unexpected X-Hiops-Date: %q", gotDate)
	}
	if gotSig := reqHMAC.Header.Get(HiopsSignatureHeader); gotSig != fixedExpectedSig {
		t.Fatalf("unexpected X-Hiops-Signature: got %q want %q", gotSig, fixedExpectedSig)
	}
}

func TestAPICallRuleCredentialsSealedAtRestAndValidation(t *testing.T) {
	key := strings.Repeat("ab", 32) // 64 hex chars = 32 bytes
	secretVal := "ultra-secret-bearer-token-value"
	sealed, err := sealAPICallCredentials(key, "main", "rule-1", AuthTypeBearer, APICallCredentials{Token: secretVal})
	if err != nil {
		t.Fatalf("seal failed: %v", err)
	}
	if strings.Contains(sealed, secretVal) {
		t.Fatal("sealed ciphertext must not contain plaintext secret")
	}
	opened, err := openAPICallCredentials(key, "main", "rule-1", AuthTypeBearer, sealed)
	if err != nil || opened.Token != secretVal {
		t.Fatalf("open failed: %+v err=%v", opened, err)
	}
	// Wrong rule AAD must fail closed.
	if _, err := openAPICallCredentials(key, "main", "rule-2", AuthTypeBearer, sealed); err == nil {
		t.Fatal("expected AAD mismatch to fail")
	}
	// Non-HTTPS or traversal prefixes must be rejected.
	for _, bad := range []APICallRuleInput{
		{Name: "http", HTTPSPrefix: "http://api.example.invalid/v1/", AuthType: AuthTypeNone},
		{Name: "creds", HTTPSPrefix: "https://user:pass@api.example.invalid/v1/", AuthType: AuthTypeNone},
		{Name: "trav", HTTPSPrefix: "https://api.example.invalid/v1/../admin", AuthType: AuthTypeNone},
		{Name: "badauth", HTTPSPrefix: "https://api.example.invalid/v1/", AuthType: "custom"},
		{Name: "notoken", HTTPSPrefix: "https://api.example.invalid/v1/", AuthType: AuthTypeBearer},
	} {
		in := bad
		if err := normalizeAPICallRuleInput(&in, true); err == nil {
			t.Fatalf("expected invalid rule %+v to fail", bad)
		}
	}
}
