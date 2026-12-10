package modelfile_test

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/modelfile"
)

func TestModelFileSignatureEd25519(t *testing.T) {
	digest := sha256.Sum256([]byte("fixed file signature fixture"))
	digestHex := hex.EncodeToString(digest[:])
	seed := sha256.Sum256([]byte("fixture seed only"))
	private := ed25519.NewKeyFromSeed(seed[:])
	public := private.Public().(ed25519.PublicKey)
	policy := contract.ModelFileSignaturePolicy{PublicKey: base64.StdEncoding.EncodeToString(public),
		Signature: base64.StdEncoding.EncodeToString(ed25519.Sign(private, digest[:]))}
	textSignature := policy
	textSignature.Signature = base64.StdEncoding.EncodeToString(ed25519.Sign(private, []byte(digestHex)))
	other := sha256.Sum256([]byte("other file bytes"))
	for _, test := range []struct {
		name, digest, want string
		policy             *contract.ModelFileSignaturePolicy
		wantError          bool
	}{
		{name: "unconfigured", want: "unconfigured"},
		{name: "raw digest", digest: digestHex, policy: &policy, want: "verified"},
		{name: "different digest", digest: hex.EncodeToString(other[:]), policy: &policy, want: "unverified"},
		{name: "hex text not raw digest", digest: digestHex, policy: &textSignature, want: "unverified"},
		{name: "invalid digest", digest: strings.Repeat("q", 64), policy: &policy, wantError: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := modelfile.CheckModelFileSignature(t.Context(), "fixture-app", "fixture-actor", "", test.digest, test.policy)
			if got != test.want || (err != nil) != test.wantError {
				t.Fatalf("signature result %q, error %v", got, err)
			}
		})
	}
	binding := contract.ModelFileSignatureBinding(&policy)
	if len(binding) != 64 || binding == contract.ModelFileSignatureBinding(&textSignature) || contract.ModelFileSignatureBinding(nil) != "" {
		t.Fatal("offline registration binding does not identify the signature mode and fields")
	}
}

func TestModelFileSignaturePolicyValidation(t *testing.T) {
	key := base64.StdEncoding.EncodeToString(make([]byte, ed25519.PublicKeySize))
	signature := base64.StdEncoding.EncodeToString(make([]byte, ed25519.SignatureSize))
	for _, policy := range []contract.ModelFileSignaturePolicy{
		{}, {PublicKey: key}, {PublicKey: key + "\n", Signature: signature}, {PublicKey: key, Signature: "invalid"},
		{PublicKey: key, Signature: signature, Endpoint: "https://127.0.0.1/check", AppKey: "fixture"},
		{Endpoint: "http://127.0.0.1/check", AppKey: "fixture"}, {Endpoint: "https://127.0.0.1/check"},
		{Endpoint: "https://fixture@127.0.0.1/check", AppKey: "fixture"},
		{Endpoint: "https://127.0.0.1/check?source=x", AppKey: "fixture"},
		{Endpoint: "https://127.0.0.1/check#fragment", AppKey: "fixture"},
		{Endpoint: "https://127.0.0.1:70000/check", AppKey: "fixture"},
		{Endpoint: "https://127.0.0.1/check", AppKey: "fixture\n"},
	} {
		if err := contract.ValidateModelFileSignaturePolicy(&policy); err == nil {
			t.Fatal("accepted invalid file signature registration")
		}
	}
	first := contract.ModelFileSignaturePolicy{Endpoint: "https://127.0.0.1/check", AppKey: "fixture-key-one"}
	second := first
	second.AppKey = "fixture-key-two"
	binding := contract.ModelFileSignatureBinding(&first)
	if err := contract.ValidateModelFileSignaturePolicy(&first); err != nil || len(binding) != 64 ||
		binding == contract.ModelFileSignatureBinding(&second) || strings.Contains(binding, first.AppKey) || strings.Contains(binding, first.Endpoint) {
		t.Fatal("HTTPS policy validation or credential-free binding failed")
	}
}

func TestModelFileSignatureHTTPS(t *testing.T) {
	digest := sha256.Sum256([]byte("fixed TLS file fixture"))
	for _, test := range []struct {
		name, source, body, want string
		status                   int
		wantError                bool
	}{
		{name: "original S3 key and nested bool", source: "fixture/a b.txt", body: `{"code":"200","data":{"data":true}}`, want: "verified"},
		{name: "local empty source", body: `{"code":200,"data":{"data":true}}`, want: "verified"},
		{name: "boolean false", body: `{"code":200,"data":{"data":false}}`, want: "unverified"},
		{name: "business refusal", body: `{"code":201,"msg":"fixture refusal"}`, want: "unverified"},
		{name: "HTTP refusal", status: http.StatusServiceUnavailable, want: "unverified"},
		{name: "missing code", body: `{"data":{"data":true}}`, wantError: true},
		{name: "missing boolean", body: `{"code":200,"data":{}}`, wantError: true},
		{name: "text is not boolean", body: `{"code":200,"data":{"data":"true"}}`, wantError: true},
		{name: "null is not boolean", body: `{"code":200,"data":{"data":null}}`, wantError: true},
		{name: "duplicate verdict", body: `{"code":200,"data":{"data":false,"data":true}}`, wantError: true},
		{name: "trailing body", body: `{"code":200,"data":{"data":true}}{}`, wantError: true},
		{name: "chunked response too large", body: strings.Repeat(" ", contract.ModelFileSignatureResponseLimit+1), wantError: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Method != http.MethodPost || r.URL.Path != "/check" || r.Header.Get("appid") != "fixture-app" ||
					r.Header.Get("userid") != "fixture-actor" || r.Header.Get("appKey") != "fixture-key" ||
					r.Header.Get("Content-Type") != "application/json" || r.Header.Get("Authorization") != "" {
					t.Error("unexpected registered signature HTTP request")
				}
				var body map[string]string
				err := json.NewDecoder(r.Body).Decode(&body)
				source, present := body["s3FilePath"]
				if err != nil || len(body) != 1 || !present || source != test.source {
					t.Error("request body did not contain only the expected original source")
				}
				if test.status != 0 {
					w.WriteHeader(test.status)
				}
				if len(test.body) > contract.ModelFileSignatureResponseLimit {
					w.(http.Flusher).Flush()
				}
				_, _ = io.WriteString(w, test.body)
			}))
			defer server.Close()
			policy := &contract.ModelFileSignaturePolicy{Endpoint: server.URL + "/check", AppKey: "fixture-key"}
			got, err := modelfile.CheckModelFileSignatureWithTransport(t.Context(), "fixture-app", "fixture-actor", test.source,
				hex.EncodeToString(digest[:]), policy, server.Client().Transport)
			if got != test.want || (err != nil) != test.wantError || calls.Load() != 1 {
				t.Fatalf("signature result %q, error %v, calls %d", got, err, calls.Load())
			}
		})
	}
}

func TestModelFileSignatureRedirectAndCanceledRequest(t *testing.T) {
	var redirected atomic.Int32
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { redirected.Add(1) }))
	defer target.Close()
	var requested atomic.Int32
	redirector := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requested.Add(1)
		http.Redirect(w, r, target.URL+"/fixture-private-location", http.StatusTemporaryRedirect)
	}))
	defer redirector.Close()
	policy := &contract.ModelFileSignaturePolicy{Endpoint: redirector.URL, AppKey: "fixture-credential"}
	digest := sha256.Sum256([]byte("redirect fixture"))
	digestHex := hex.EncodeToString(digest[:])
	got, err := modelfile.CheckModelFileSignatureWithTransport(t.Context(), "fixture-app", "fixture-actor", "", digestHex, policy, redirector.Client().Transport)
	if got != "" || err == nil || strings.Contains(err.Error(), policy.AppKey) || strings.Contains(err.Error(), target.URL) || redirected.Load() != 0 {
		t.Fatal("signature client followed redirect or exposed private data")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	got, err = modelfile.CheckModelFileSignatureWithTransport(ctx, "fixture-app", "fixture-actor", "", digestHex, policy, redirector.Client().Transport)
	if got != "" || err == nil || requested.Load() != 1 {
		t.Fatal("canceled signature check reached registered endpoint")
	}
	got, err = modelfile.CheckModelFileSignatureWithTransport(t.Context(), "fixture-app", "fixture-actor\nreplacement", "", digestHex, policy, redirector.Client().Transport)
	if got != "" || err == nil || requested.Load() != 1 {
		t.Fatal("invalid actor was sent to registered endpoint")
	}
}

func TestModelFileSignatureHTTPSDeadline(t *testing.T) {
	started := make(chan struct{})
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Finish reading the POST so the HTTP/1 server can observe the
		// client closing the connection while its handler waits.
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			t.Error("could not read the fixture signature request")
			return
		}
		close(started)
		select {
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
			t.Error("fixture request survived caller deadline")
		}
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	policy := &contract.ModelFileSignaturePolicy{Endpoint: server.URL, AppKey: "fixture-key"}
	digest := sha256.Sum256([]byte("deadline fixture"))
	got, err := modelfile.CheckModelFileSignatureWithTransport(ctx, "fixture-app", "fixture-actor", "",
		hex.EncodeToString(digest[:]), policy, server.Client().Transport)
	select {
	case <-started:
	default:
		t.Fatal("fixture did not reach the HTTPS server before the deadline")
	}
	if got != "" || err == nil || ctx.Err() != context.DeadlineExceeded || strings.Contains(err.Error(), policy.AppKey) || strings.Contains(err.Error(), server.URL) {
		t.Fatal("in-flight deadline was not returned as a safe signature service error")
	}
}
