package dbconn_test

import (
	"net/url"
	"strings"
	"testing"

	"hiops/internal/environment/dbconn"
)

func TestTargetDSNDefaultsToVerifyFullAndKeepsTheChosenSSLMode(t *testing.T) {
	dsn, err := dbconn.TargetDSN("jdbc:postgresql://db.example.com:5432/app?currentSchema=svc", "u", "p")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if q.Get("sslmode") != "verify-full" || q.Get("search_path") != "svc" {
		t.Fatalf("unexpected DSN query: %s", u.RawQuery)
	}
	for _, mode := range []string{"disable", "require", "verify-ca", "verify-full"} {
		dsn, err := dbconn.TargetDSN("postgres://db.example.com:5432/app?sslmode="+mode, "u", "p")
		if err != nil || !strings.Contains(dsn, "sslmode="+mode) {
			t.Fatalf("sslmode=%s: %s (%v)", mode, dsn, err)
		}
	}

	// Risky JDBC properties and unsupported sslmodes are rejected.
	for _, raw := range []string{"jdbc:postgresql://db:5432/app?socketFactory=evil", "postgres://db:5432/app?sslmode=prefer"} {
		if _, err := dbconn.TargetDSN(raw, "u", "p"); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
}
