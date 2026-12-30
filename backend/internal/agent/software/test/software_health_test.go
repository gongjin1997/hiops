package software_test

import (
	"context"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hiops/internal/agent/software"
	"hiops/internal/agent/transport"
)

func softwareHealthUnit() software.SystemdController {
	return software.NewSystemdControllerForTest("", func(_ context.Context, args ...string) ([]byte, error) {
		for _, a := range args {
			if a == "show" {
				return []byte("Id=search.service\nLoadState=loaded\nActiveState=active\n"), nil
			}
		}
		return nil, nil
	})
}

func TestSoftwareHealthTLSAndClusterState(t *testing.T) {
	var response = make(chan string, 1)
	station := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer synthetic-fixture" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		payload := <-response
		response <- payload
		_, _ = io.WriteString(w, payload)
	}))
	defer station.Close()
	dir := t.TempDir()
	ca, authorization := filepath.Join(dir, "ca.pem"), filepath.Join(dir, "authorization")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: station.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(authorization, []byte("Bearer synthetic-fixture\n"), 0600); err != nil {
		t.Fatal(err)
	}
	p := software.ServicePolicy{Application: "search", Unit: "search.service",
		HealthURL: station.URL + "/_cluster/health", HealthCAFile: ca, HealthAuthorizationFile: authorization,
		RestartSeconds: 1, HealthSeconds: 1, Package: &software.SoftwarePackagePolicy{Format: software.SoftwareElasticTar, CacheDir: dir}}
	if err := software.ValidateServicePolicy(&p); err != nil {
		t.Fatal(err)
	}
	node := software.NewManagerForTest(transport.Options{}, "", nil, nil, softwareHealthUnit(), software.LocalHealthClient())
	for _, tc := range []struct {
		payload string
		healthy bool
	}{
		{`{"status":"green","timed_out":false}`, true},
		{`{"status":"yellow","timed_out":false}`, true},
		{`{"status":"red","timed_out":false}`, false},
		{`{"status":"green","timed_out":true}`, false},
		{`{"status":"green"}`, false}, {"", false},
	} {
		response <- tc.payload
		err := node.RestartAndCheck(t.Context(), p)
		<-response
		if (err == nil) != tc.healthy {
			t.Fatalf("incorrect health verdict for %q", tc.payload)
		}
	}
	if err := os.Chmod(authorization, 0644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := node.HealthProbeClient(p); err == nil {
		t.Fatal("accepted a readable credential")
	}
	p.HealthURL = strings.Replace(station.URL, "https:", "http:", 1)
	if err := software.ValidateServicePolicy(&p); err == nil {
		t.Fatal("sent an HTTPS credential to HTTP")
	}
}
