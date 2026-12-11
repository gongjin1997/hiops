package iam_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"hiops/internal/iam/sso"
)

func TestVerifyJWKSCachesAndSupportsES256(t *testing.T) {
	sso.ResetJWKSCacheForTest()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	uncompressed, err := key.PublicKey.Bytes()
	if err != nil || len(uncompressed) != 65 || uncompressed[0] != 0x04 {
		t.Fatalf("unexpected uncompressed EC key: len=%d err=%v", len(uncompressed), err)
	}
	xB64 := base64.RawURLEncoding.EncodeToString(uncompressed[1:33])
	yB64 := base64.RawURLEncoding.EncodeToString(uncompressed[33:65])

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []map[string]any{{
				"kty": "EC",
				"kid": "es-kid-1",
				"crv": "P-256",
				"x":   xB64,
				"y":   yB64,
			}},
		})
	}))
	defer srv.Close()

	input := []byte("header.payload")
	sum := sha256.Sum256(input)
	rVal, sVal, err := ecdsa.Sign(rand.Reader, key, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	sig := make([]byte, 64)
	rBytes, sBytes := rVal.Bytes(), sVal.Bytes()
	copy(sig[32-len(rBytes):32], rBytes)
	copy(sig[64-len(sBytes):64], sBytes)

	if err := sso.VerifyJWKS(t.Context(), srv.Client(), srv.URL, "ES256", "es-kid-1", input, sig); err != nil {
		t.Fatalf("first ES256 JWKS verification failed: %v", err)
	}
	if err := sso.VerifyJWKS(t.Context(), srv.Client(), srv.URL, "ES256", "es-kid-1", input, sig); err != nil {
		t.Fatalf("second cached ES256 JWKS verification failed: %v", err)
	}
	if hits.Load() != 1 {
		t.Fatalf("expected 1 JWKS HTTP fetch thanks to cache, got %d", hits.Load())
	}
}
