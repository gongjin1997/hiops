package iam_test

import (
	"strings"
	"testing"
	"time"

	"hiops/internal/iam/token"
	"hiops/internal/store"
)

func TestTokenHelpersAndExpiryValidation(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)

	if _, msg := token.ParseTokenExpiryForTest(token.IAMTokenCreateRequest{}, now); msg == "" {
		t.Fatal("missing expiry must be rejected")
	}
	if _, msg := token.ParseTokenExpiryForTest(token.IAMTokenCreateRequest{ExpiresInDays: 366}, now); msg == "" {
		t.Fatal("expiry > 365 days must be rejected")
	}
	if _, msg := token.ParseTokenExpiryForTest(token.IAMTokenCreateRequest{ExpiresAt: now.Add(-time.Hour).Format(time.RFC3339)}, now); msg == "" {
		t.Fatal("past expiry must be rejected")
	}
	if _, msg := token.ParseTokenExpiryForTest(token.IAMTokenCreateRequest{ExpiresAt: now.Add(400 * 24 * time.Hour).Format(time.RFC3339)}, now); msg == "" {
		t.Fatal("RFC3339 expiry > 1 year must be rejected")
	}
	exp, msg := token.ParseTokenExpiryForTest(token.IAMTokenCreateRequest{ExpiresInDays: 30}, now)
	if msg != "" || exp.Sub(now) != 30*24*time.Hour {
		t.Fatalf("unexpected 30-day expiry: exp=%v msg=%q", exp, msg)
	}

	raw, pref, dig, err := token.GenerateOpaqueTokenForTest(token.PATTokenPrefix)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(raw, token.PATTokenPrefix) || !strings.HasPrefix(raw, pref) || dig != store.TokenDigest(raw) {
		t.Fatalf("unexpected generated token: raw=%q pref=%q", raw, pref)
	}
	if tok, ok := token.IsIAMBearerToken("Bearer " + raw); !ok || tok != raw {
		t.Fatalf("IsIAMBearerToken failed for PAT")
	}
	if _, ok := token.IsIAMBearerToken("Bearer agent-node-token-12345"); ok {
		t.Fatal("node agent bearer token must not be treated as IAM token")
	}
	if _, ok := token.IsIAMBearerToken("Basic dXNlcjpwYXNz"); ok {
		t.Fatal("basic auth header must not be treated as IAM token")
	}
}
