package oci_test

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"hiops/internal/delivery/artifact"
	"hiops/internal/delivery/kitting/oci"
	"hiops/internal/objectstore"
)

func buildMinimalDockerArchive(t *testing.T, payload []byte) []byte {
	t.Helper()
	var layerBuf bytes.Buffer
	ltw := tar.NewWriter(&layerBuf)
	if err := ltw.WriteHeader(&tar.Header{Name: "app/hello.txt", Mode: 0644, Size: int64(len(payload))}); err != nil {
		t.Fatal(err)
	}
	if _, err := ltw.Write(payload); err != nil {
		t.Fatal(err)
	}
	if err := ltw.Close(); err != nil {
		t.Fatal(err)
	}
	layerBytes := layerBuf.Bytes()
	diffSum := sha256.Sum256(layerBytes)
	diffID := "sha256:" + hex.EncodeToString(diffSum[:])

	cfgBytes, _ := json.Marshal(map[string]any{
		"architecture": "amd64",
		"os":           "linux",
		"rootfs":       map[string]any{"type": "layers", "diff_ids": []string{diffID}},
	})
	manifestBytes, _ := json.Marshal([]map[string]any{{
		"Config": "config.json",
		"Layers": []string{"layer0/layer.tar"},
	}})

	var archive bytes.Buffer
	tw := tar.NewWriter(&archive)
	for _, entry := range []struct {
		name string
		data []byte
	}{
		{"config.json", cfgBytes},
		{"layer0/layer.tar", layerBytes},
		{"manifest.json", manifestBytes},
	} {
		if err := tw.WriteHeader(&tar.Header{Name: entry.name, Mode: 0644, Size: int64(len(entry.data))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(entry.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return archive.Bytes()
}

// TestHarborSelfSignedCAAndRobotBearerTokenAndPrivateHTTP verifies that Go's OCI
// registry client cleanly supports self-hosted Harbor (self-signed CA PEM,
// robot$proj+user Basic -> /service/token Bearer exchange, OCI + Docker Schema 2
// Accept headers, and opt-in private LAN HTTP).
func TestHarborSelfSignedCAAndRobotBearerTokenAndPrivateHTTP(t *testing.T) {
	var mu sync.Mutex
	blobs := map[string][]byte{}
	manifests := map[string][]byte{}
	seenTokenExchange := 0
	seenDockerSchema2Accept := false

	const (
		robotUser  = "robot$hiops+pusher"
		robotPass  = "HarborRobotSecret#2026"
		issuedJWT  = "harbor-bearer-token-2026"
		targetRepo = "hiops-proj/demo-app"
		targetTag  = "1.9.13.535"
	)

	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/service/token" {
			u, p, ok := r.BasicAuth()
			if !ok || u != robotUser || p != robotPass {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if r.URL.Query().Get("scope") != "repository:"+targetRepo+":pull,push" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			mu.Lock()
			seenTokenExchange++
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"token":"` + issuedJWT + `"}`))
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+issuedJWT {
			w.Header().Set("WWW-Authenticate", `Bearer realm="`+srv.URL+`/service/token",service="harbor-registry",scope="repository:`+targetRepo+`:pull,push"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}

		mu.Lock()
		defer mu.Unlock()
		prefix := "/v2/" + targetRepo + "/"
		rest := strings.TrimPrefix(r.URL.Path, prefix)
		switch {
		case r.Method == http.MethodHead && strings.HasPrefix(rest, "blobs/"):
			dgst := strings.TrimPrefix(rest, "blobs/")
			data, ok := blobs[dgst]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Docker-Content-Digest", dgst)
			w.Header().Set("Content-Length", itoaInt(len(data)))
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && rest == "blobs/uploads/":
			w.Header().Set("Location", prefix+"blobs/uploads/session-1?_state=harbor-ok")
			w.WriteHeader(http.StatusAccepted)
		case r.Method == http.MethodPut && strings.HasPrefix(rest, "blobs/uploads/"):
			dgst := r.URL.Query().Get("digest")
			data, _ := io.ReadAll(r.Body)
			sum := sha256.Sum256(data)
			actual := "sha256:" + hex.EncodeToString(sum[:])
			if dgst != actual {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			blobs[dgst] = data
			w.Header().Set("Docker-Content-Digest", dgst)
			w.WriteHeader(http.StatusCreated)
		case r.Method == http.MethodHead && strings.HasPrefix(rest, "manifests/"):
			if strings.Contains(r.Header.Get("Accept"), oci.KittingDockerV2Manifest) {
				seenDockerSchema2Accept = true
			}
			tag := strings.TrimPrefix(rest, "manifests/")
			raw, ok := manifests[tag]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			sum := sha256.Sum256(raw)
			w.Header().Set("Docker-Content-Digest", "sha256:"+hex.EncodeToString(sum[:]))
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPut && strings.HasPrefix(rest, "manifests/"):
			tag := strings.TrimPrefix(rest, "manifests/")
			raw, _ := io.ReadAll(r.Body)
			manifests[tag] = raw
			sum := sha256.Sum256(raw)
			w.Header().Set("Docker-Content-Digest", "sha256:"+hex.EncodeToString(sum[:]))
			w.WriteHeader(http.StatusCreated)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	caPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))
	u, _ := url.Parse(srv.URL)
	ref := u.Host + "/" + targetRepo + ":" + targetTag
	credsBytes, _ := json.Marshal(map[string]any{
		u.Host: map[string]any{
			"username":  robotUser,
			"password":  robotPass,
			"caCertPem": caPEM,
		},
	})

	// 1. Without custom CA PEM, self-signed Harbor TLS MUST fail cleanly (no InsecureSkipVerify!).
	credsNoCA, _ := json.Marshal(map[string]any{u.Host: map[string]any{"username": robotUser, "password": robotPass}})
	regNoCA, err := oci.OpenImageRegistryWithOptions(srv.URL, "hiops-proj", ref, string(credsNoCA), "", false)
	if err != nil {
		t.Fatalf("unexpected open error: %v", err)
	}
	dir := t.TempDir()
	budget := int64(64 << 20)
	img, err := oci.StageDockerArchive(context.Background(), bytes.NewReader(buildMinimalDockerArchive(t, []byte("harbor-test-payload"))), dir, "amd64", &budget, nil)
	if err != nil {
		t.Fatalf("StageDockerArchive failed: %v", err)
	}
	if err := regNoCA.Publish(context.Background(), img); err == nil {
		t.Fatal("expected publish to untrusted self-signed Harbor to fail without custom CA")
	}

	// 2. With custom CA PEM, Harbor robot token exchange + blob upload + OCI manifest publish MUST succeed!
	regCA, err := oci.OpenImageRegistryWithOptions(srv.URL, "hiops-proj", ref, string(credsBytes), "", false)
	if err != nil {
		t.Fatalf("OpenImageRegistryWithOptions failed: %v", err)
	}
	if err := regCA.Publish(context.Background(), img); err != nil {
		t.Fatalf("Harbor publish with custom CA failed: %v", err)
	}
	// Repeat publish must short-circuit via HEAD manifest digest match.
	if err := regCA.Publish(context.Background(), img); err != nil {
		t.Fatalf("Harbor repeat publish failed: %v", err)
	}
	if seenTokenExchange == 0 {
		t.Fatal("expected Harbor /service/token exchange")
	}
	if !seenDockerSchema2Accept {
		t.Fatal("expected HEAD manifest Accept header to include Docker v2 schema 2 media type")
	}
	if len(manifests[targetTag]) == 0 || len(blobs) < 2 {
		t.Fatalf("expected manifest and >=2 blobs uploaded to Harbor, got manifests=%d blobs=%d", len(manifests), len(blobs))
	}

	// 3. Private LAN HTTP Harbor rejected by default, allowed when explicitly enabled.
	if _, err := oci.NormalizeRegistryTarget("http://192.168.2.50:8080", "hiops-proj"); err == nil {
		t.Fatal("expected non-loopback HTTP Harbor to be rejected by default")
	}
	norm, err := oci.NormalizeRegistryTargetWithOptions("http://192.168.2.50:8080", "hiops-proj", true)
	if err != nil || norm.URL != "http://192.168.2.50:8080" {
		t.Fatalf("expected private HTTP Harbor allowed when opt-in, got %#v err=%v", norm, err)
	}
	if _, err := oci.NormalizeRegistryRealmWithOptions("http://192.168.2.50:8080/service/token", true); err != nil {
		t.Fatalf("expected private HTTP Harbor tokenRealm allowed when opt-in: %v", err)
	}
	if err := oci.ValidateRegistryCACert("not-a-pem"); err == nil {
		t.Fatal("expected invalid CA PEM to fail validation")
	}

	// 4. Verify MinIO SigV4 protocol inheritance helper for DB-loaded object store repositories.
	var child objectstore.ObjectStore
	artifact.InheritObjectStoreProtocol(&child, objectstore.ObjectStore{SignatureVersion: objectstore.SignatureV4, Region: "cn-east-1"})
	if child.SignatureVersion != objectstore.SignatureV4 || child.Region != "cn-east-1" {
		t.Fatalf("protocol inheritance failed: %#v", child)
	}
}

func itoaInt(n int) string {
	return json.Number(string(bytes.TrimSpace([]byte(mustJSONInt(n))))).String()
}

func mustJSONInt(n int) []byte {
	b, _ := json.Marshal(n)
	return b
}
