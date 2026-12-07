package legacyappmodel

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
)

func TestIACDirectPackageTransfersOnlyRegisteredVerifiedBytes(t *testing.T) {
	content := "approved-package-contents"
	hash := sha256.Sum256([]byte(content))
	var escaped atomic.Int32
	foreign := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { escaped.Add(1) }))
	defer foreign.Close()
	site := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			t.Error("unexpected artifact identity")
		}
		switch r.URL.Path {
		case "/ok":
			_, _ = w.Write([]byte(content))
		case "/redirect":
			http.Redirect(w, r, foreign.URL+"/private", 302)
		case "/oversize":
			w.(http.Flusher).Flush()
			_, _ = w.Write([]byte(content + content))
		case "/invalid":
			_, _ = w.Write([]byte("different"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer site.Close()
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	spec := saltPackageRegistration{DirectURL: site.URL + "/ok", Name: "a.tar", Type: "tar", Target: "/tmp/a.tar", SHA256: hex.EncodeToString(hash[:])}
	if !spec.admitsSource("http-direct", spec.DirectURL) || spec.admitsSource("http-direct", foreign.URL+"/ok") || spec.admitsSource("http-upload", spec.DirectURL) {
		t.Fatal("invalid source scope")
	}
	if !(saltPackageRegistration{Path: "upload", Reference: "original"}).admitsSource("http-upload", "original") {
		t.Fatal("existing upload rejected")
	}
	for _, u := range []string{"https://user:pass@example.test/x", "file:///x", "https://example.test/x#frag", "ftp://example.test/x", "//example.test/x"} {
		if validIACDirectSource(u) {
			t.Error("accepted invalid source")
		}
	}
	fetch := func(name string, limit int64) error {
		return fetchIACPackage(context.Background(), root, name, spec, site.Client().Transport, limit)
	}
	if err := fetch("owned.tar", 128); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(root.Name() + "/owned.tar")
	if err != nil || string(got) != content {
		t.Fatal("downloaded bytes differ", err)
	}
	if err := fetch("owned.tar", 128); err == nil {
		t.Fatal("replaced existing package")
	}
	job := document{"bootstrapType": "http-direct", "packageSourceFingerprint": spec.directFingerprint()}
	if !spec.validForStoredJob(job) {
		t.Fatal("same binding rejected")
	}
	for _, name := range []string{"redirect", "oversize", "invalid", "404"} {
		spec.DirectURL = site.URL + "/" + name
		if spec.validForStoredJob(job) {
			t.Fatal("source change accepted", name)
		}
		if err := fetch(name+".tar", int64(len(content))); err == nil {
			t.Fatal("unexpected publication", name)
		}
	}
	if escaped.Load() != 0 {
		t.Fatal("followed artifact redirect")
	}
	entries, err := os.ReadDir(root.Name())
	if err != nil || len(entries) != 1 || entries[0].Name() != "owned.tar" {
		t.Fatal("unverified output left behind", entries, err)
	}
}
