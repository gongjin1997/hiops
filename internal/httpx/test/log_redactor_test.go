package httpx_test

import (
	"bytes"
	"log"
	"strings"
	"testing"

	"hiops/internal/httpx"
)

func TestSensitiveLogRedactorAndGlobalWriter(t *testing.T) {
	var buf bytes.Buffer
	w := httpx.NewSensitiveLogWriter(&buf, httpx.ParseSensitiveLogWords(""))
	logger := log.New(w, "", 0)
	logger.Printf(`auth failed password=super-secret-1 token="tok-2" {"accessKey":"AK-3","secretAccessKey":"SK-4","APIC_JWT":"jwt-5"} \"seckey\":\"sec-6\" Authorization: Bearer-7 cookie=sid-8 normal=visible-ok`)

	got := buf.String()
	for _, secret := range []string{"super-secret-1", "tok-2", "AK-3", "SK-4", "jwt-5", "sec-6", "Bearer-7", "sid-8"} {
		if strings.Contains(got, secret) {
			t.Fatalf("sensitive value %q leaked into log output: %s", secret, got)
		}
	}
	if !strings.Contains(got, "normal=visible-ok") || !strings.Contains(got, "******") {
		t.Fatalf("redacted output unexpected: %s", got)
	}

	custom := httpx.NewSensitiveLogRedactor(httpx.ParseSensitiveLogWords("myCustomKey, anotherSecret"))
	out := custom.Redact(`{"myCustomKey":"hidden-val","password":"not-in-custom-list"}`)
	if strings.Contains(out, "hidden-val") || !strings.Contains(out, "not-in-custom-list") {
		t.Fatalf("custom sensitive words mismatch: %s", out)
	}
}
