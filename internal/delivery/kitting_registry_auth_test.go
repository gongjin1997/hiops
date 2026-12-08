package delivery

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
)

func TestKittingSignedRegistryLoginAndScopedTokenRefresh(t *testing.T) {
	upstream := os.Getenv("HIOPS_TEST_OCI_REGISTRY")
	if upstream == "" {
		t.Skip("HIOPS_TEST_OCI_REGISTRY is unset")
	}
	repository := "fixture/authenticated-" + strings.ToLower(rand.Text())
	const user = "region-one@exampleAccess42"
	const password = "d2273be2437b41ae3de7e91933193e5dc308d6fd8ada038da789b60a99cffbc2"
	var issued, uploads atomic.Int64
	var replayed atomic.Bool
	tokenAPI := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name, secret, ok := r.BasicAuth()
		q := r.URL.Query()
		if r.URL.Path != "/token" || !ok || name != user || secret != password || q.Get("account") != user || q.Get("service") != "private-registry" ||
			q.Get("scope") != "repository:"+repository+":pull" && q.Get("scope") != "repository:"+repository+":pull,push" {
			t.Error("token service received the wrong scope or login")
			w.WriteHeader(403)
			return
		}
		json.NewEncoder(w).Encode(object{"access_token": fmt.Sprintf("grant-%d", issued.Add(1))})
	}))
	defer tokenAPI.Close()
	gateway := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		// Start with a read token, require a write token for POST, and expire
		// one token only after the entire PUT body has reached the endpoint.
		needRefresh := auth != fmt.Sprintf("Bearer grant-%d", issued.Load()) || issued.Load() == 0 || r.Method == "POST" && issued.Load() == 1
		if r.Method == "PUT" && strings.Contains(r.URL.Path, "/blobs/uploads/") && replayed.CompareAndSwap(false, true) {
			n, e := io.Copy(io.Discard, r.Body)
			if e != nil || n == 0 {
				t.Error("expected the first PUT body")
			}
			needRefresh = true
		}
		if needRefresh {
			if issued.Load() == 0 {
				n, p, ok := r.BasicAuth()
				if !ok || n != user || p != password {
					t.Error("incorrect direct signed registry login")
				}
			}
			scope := "pull,push"
			if r.Method == "HEAD" && issued.Load() == 0 {
				scope = "pull"
			}
			w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Basic realm="registry", Bearer realm="%s/token",service="private-registry",scope="repository:%s:%s"`, tokenAPI.URL, repository, scope))
			w.WriteHeader(401)
			return
		}
		if !strings.HasPrefix(r.URL.Path, "/v2/"+repository+"/") {
			http.Error(w, "scope", 403)
			return
		}
		out, e := http.NewRequestWithContext(r.Context(), r.Method, upstream+r.URL.RequestURI(), r.Body)
		if e != nil {
			t.Error(e)
			return
		}
		out.ContentLength = r.ContentLength
		out.Header.Set("Content-Type", r.Header.Get("Content-Type"))
		out.Header.Set("Accept", r.Header.Get("Accept"))
		res, e := http.DefaultClient.Do(out)
		if e != nil {
			t.Error(e)
			w.WriteHeader(502)
			return
		}
		defer res.Body.Close()
		for k, v := range res.Header {
			for _, x := range v {
				w.Header().Add(k, x)
			}
		}
		if location := res.Header.Get("Location"); location != "" {
			u, e := url.Parse(location)
			if e != nil {
				t.Error(e)
			} else {
				w.Header().Set("Location", "https://"+r.Host+u.RequestURI())
			}
		}
		if r.Method == "PUT" && res.StatusCode == 201 {
			uploads.Add(1)
		}
		w.WriteHeader(res.StatusCode)
		_, _ = io.Copy(w, res.Body)
	}))
	defer gateway.Close()
	host := strings.TrimPrefix(gateway.URL, "https://")
	credentials := document(object{host: object{"regionalProject": "region-one", "accessKey": "exampleAccess42", "secretKey": "fixture-local-only-secret", "tokenRealm": tokenAPI.URL + "/token"}})
	client, e := openKittingImageRegistry(gateway.URL, "fixture", host+"/"+repository+":checked", credentials)
	if e != nil {
		t.Fatal(e)
	}
	client.client.Transport = gateway.Client().Transport
	remaining := maxImageArchiveBytes
	img, e := stageDockerArchive(t.Context(), bytes.NewReader(ociImageFixture(t)), t.TempDir(), "amd64", &remaining, nil)
	if e != nil {
		t.Fatal(e)
	}
	if e = client.publish(t.Context(), img); e != nil {
		t.Fatal(e)
	}
	if !replayed.Load() || issued.Load() != 3 || uploads.Load() < 2 {
		t.Fatal("registry did not confirm replay", issued.Load(), uploads.Load())
	}
	want := issued.Load()
	for _, bad := range []map[string]string{
		{"realm": tokenAPI.URL + "/other", "scope": "repository:" + repository + ":push"},
		{"realm": tokenAPI.URL + "/token", "scope": "repository:other/private:push"},
		{"realm": tokenAPI.URL + "/token", "scope": "registry:catalog:*"},
	} {
		if _, e = client.exchangeRegistryToken(context.Background(), bad); e == nil {
			t.Fatal("unregistered credential destination or scope accepted")
		}
	}
	if issued.Load() != want {
		t.Fatal("credentials were sent outside registration")
	}
}
