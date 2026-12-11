package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
	"hiops/internal/objectstore"
)

func TestKittingPublishRequiresCurrentDirectoryAndAccess(t *testing.T) {
	const resolvePath = httpx.LegacyPrefix + "/model/api/project/manage/resolve"
	const manifestPath = "1.0/fixture/package.json"
	type pausedRead struct {
		entered, resume, ended chan struct{}
	}
	reads := make(chan pausedRead, 1)
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/source/"+manifestPath {
			http.NotFound(w, r)
			return
		}
		name := "fresh"
		select {
		case pause := <-reads:
			name = "stale"
			close(pause.entered)
			defer close(pause.ended)
			select {
			case <-pause.resume:
			case <-r.Context().Done():
				return
			}
		default:
		}
		fmt.Fprintf(w, `{"version":"1.0","name":"fixture","artifactory":[{"type":"file","path":"%s.txt","tag_info":"Metadata"}]}`, name)
	}))
	t.Cleanup(source.Close)
	srv, handler := projectionServer(t, Options{Delivery: wire.Options{
		VersionSourceBucket: "source",
		Storage:             objectstore.ObjectStore{Endpoint: source.URL, DefaultBucket: "target", AccessKey: "fixture", SecretKey: "fixture"},
	}})
	srv.DB.SetMaxOpenConns(1)
	admin := loginProjectionUser(t, handler, "admin")
	operator := grantProjectionUser(t, handler, admin, "main", "kitting-resolution-operator", "operator")
	user := loginProjectionUser(t, handler, operator.Username)

	create := func(t *testing.T, name string) string {
		t.Helper()
		var out httpx.PortalInput
		identityRequest(t, handler, http.MethodPost, wire.Prefix, httpx.PortalInput{"name": name, "version": "9.0", "type": "deploy"}, admin, 200, &out)
		id := httpx.PortalText(out, "data")
		if httpx.PortalText(out, "code") != "200" || id == "" {
			t.Fatalf("create engineering project: %v", out)
		}
		return id
	}
	resolve := func(t *testing.T, id string, cookie *http.Cookie) *httptest.ResponseRecorder {
		ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
		defer cancel()
		raw, _ := json.Marshal(httpx.PortalInput{"projectId": id, "version": "1.0", "jsonPath": manifestPath})
		request := httptest.NewRequest(http.MethodPost, resolvePath, bytes.NewReader(raw)).WithContext(ctx)
		request.AddCookie(cookie)
		out := httptest.NewRecorder()
		handler.ServeHTTP(out, request)
		return out
	}
	checkCode := func(t *testing.T, out *httptest.ResponseRecorder, want string) {
		t.Helper()
		var body httpx.PortalInput
		if err := json.Unmarshal(out.Body.Bytes(), &body); err != nil || out.Code != http.StatusOK || httpx.PortalText(body, "code") != want {
			t.Fatalf("resolve: HTTP %d %s, wanted business status %s", out.Code, out.Body, want)
		}
	}
	checkPath := func(t *testing.T, id string) {
		t.Helper()
		var path string
		if err := mainEnvDB(t, srv).QueryRowContext(t.Context(), "SELECT metadata->>'origpath' FROM delivery_package_items WHERE version_id=$1 AND metadata->>'type'<>'json'", id).Scan(&path); err != nil || path != "1.0/fixture/fresh.txt" {
			t.Fatalf("accepted source path %q: %v", path, err)
		}
	}
	pauseAndRun := func(t *testing.T, id string, duringRead func()) *httptest.ResponseRecorder {
		t.Helper()
		pause := pausedRead{make(chan struct{}), make(chan struct{}), make(chan struct{})}
		resume := sync.OnceFunc(func() { close(pause.resume) })
		defer resume()
		reads <- pause
		finished := make(chan *httptest.ResponseRecorder, 1)
		go func() { finished <- resolve(t, id, user) }()
		select {
		case <-pause.entered:
		case <-time.After(3 * time.Second):
			t.Fatal("resolution did not begin reading the fixture")
		}
		duringRead()
		select {
		case <-pause.ended:
			t.Fatal("source read ended before the second request finished")
		default:
		}
		resume()
		select {
		case out := <-finished:
			return out
		case <-time.After(3 * time.Second):
			t.Fatal("resolution did not finish after receiving its source")
			return nil
		}
	}

	t.Run("existing directory", func(t *testing.T) {
		id := create(t, "existing-directory")
		checkCode(t, resolve(t, id, admin), "200")
		out := pauseAndRun(t, id, func() { checkCode(t, resolve(t, id, admin), "200") })
		checkCode(t, out, "201")
		checkPath(t, id)
	})
	t.Run("first directory", func(t *testing.T) {
		id := create(t, "first-directory")
		out := pauseAndRun(t, id, func() { checkCode(t, resolve(t, id, admin), "200") })
		checkCode(t, out, "201")
		checkPath(t, id)
	})
	t.Run("permission withdrawn", func(t *testing.T) {
		id := create(t, "permission-withdrawn")
		checkCode(t, resolve(t, id, admin), "200")
		out := pauseAndRun(t, id, func() {
			identityRequest(t, handler, http.MethodPut, testSystemEnvironments+"/main/members/"+operator.ID, httpx.PortalInput{"role": "viewer"}, admin, 200, nil)
		})
		checkCode(t, out, "201")
		checkPath(t, id)
	})
}
