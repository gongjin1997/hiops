package ociregistry_test

import (
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"hiops/internal/environment/ociregistry"
	"hiops/internal/outbound"
)

// A self-hosted Harbor answers /v2/ with a bearer challenge, checks the robot
// account at its own token service and uses a certificate signed inside the company.
func TestProbeSelfHostedHarbor(t *testing.T) {
	outbound.SetDefaultCache(nil)
	outbound.SetStaticOutboundPolicyForTest(outbound.OutboundPolicy{Allowlist: []string{"127.0.0.1"}})
	t.Cleanup(func() { outbound.SetOutboundPolicyProvider(nil) })
	const user, password, token = "robot$hiops+pusher", "HarborRobotSecret#2026", "harbor-bearer-token-2026"
	var exchanges atomic.Int32
	realm := ""
	var harbor *httptest.Server
	harbor = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/service/token" {
			u, p, _ := r.BasicAuth()
			if u != user || p != password || r.URL.Query().Get("service") != "harbor-registry" || r.URL.Query().Has("scope") {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			exchanges.Add(1)
			_, _ = w.Write([]byte(`{"token":"` + token + `"}`))
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.Header().Set("WWW-Authenticate", `Bearer realm="`+realm+`",service="harbor-registry"`)
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	defer harbor.Close()
	own := harbor.URL + "/service/token"
	ca := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: harbor.Certificate().Raw}))
	probe := func(tokenRealm, secret, cert string) error {
		realm = tokenRealm
		creds, err := json.Marshal(map[string]any{strings.TrimPrefix(harbor.URL, "https://"): map[string]any{"username": user, "password": secret}})
		if err != nil {
			t.Fatal(err)
		}
		return ociregistry.ProbeRegistry(t.Context(), harbor.URL, string(creds), cert, false)
	}
	if err := probe(own, password, ca); err != nil || exchanges.Load() != 1 {
		t.Fatalf("registered Harbor was not reachable: %v, %d token exchanges", err, exchanges.Load())
	}
	for name, err := range map[string]error{
		"unknown certificate":     probe(own, password, ""),
		"wrong password":          probe(own, "wrong", ca),
		"token service elsewhere": probe("https://elsewhere.invalid/service/token", password, ca),
	} {
		if err == nil {
			t.Errorf("%s was accepted", name)
		} else if strings.Contains(err.Error(), password) {
			t.Errorf("%s leaked the password", name)
		}
	}
	if exchanges.Load() != 1 {
		t.Fatalf("rejected probes reached the token service: %d exchanges", exchanges.Load())
	}
}

func TestPrivateHTTPRegistryNeedsOptIn(t *testing.T) {
	const address = "http://192.168.2.50:8080"
	if _, err := ociregistry.NormalizeRegistryTargetWithOptions(address, "hiops-proj", false); err == nil {
		t.Fatal("plain HTTP was accepted by default")
	}
	target, err := ociregistry.NormalizeRegistryTargetWithOptions(address, "hiops-proj", true)
	if err != nil || target.URL != address {
		t.Fatalf("opted-in HTTP registry: %+v, %v", target, err)
	}
	if _, err := ociregistry.NormalizeRegistryRealmWithOptions(address+"/service/token", true); err != nil {
		t.Fatalf("opted-in HTTP token service: %v", err)
	}
	if ociregistry.ValidateRegistryCACert("not-a-pem") == nil {
		t.Fatal("broken certificate was accepted")
	}
}
