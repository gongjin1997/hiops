package salt_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hiops/internal/node/salt"
	"hiops/internal/objectstore"
)

func TestScopedSaltTokenConcurrencyExpiryAndRefresh(t *testing.T) {
	var calls, ping, epoch, stale atomic.Int64
	epoch.Store(time.Now().Unix())
	var broken atomic.Bool
	var reject atomic.Bool
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" || r.Header.Get("Accept") != "application/json" || r.Header.Get("requstIp") != "127.0.0.1" {
			t.Error("unexpected fixed wire headers")
			http.Error(w, "wrong request", 400)
			return
		}
		switch r.URL.Path {
		case "/login":
			var in map[string]string
			if json.NewDecoder(r.Body).Decode(&in) != nil || len(in) != 3 || in["username"] != "fixture-user" || in["password"] != "credential-fixture" || in["eauth"] != "pam" || r.Header.Get("X-Auth-Token") != "" {
				t.Error("unexpected login fields")
				http.Error(w, "invalid fixture request", 400)
				return
			}
			id := calls.Add(1)
			if reject.Load() {
				w.WriteHeader(401)
				return
			}
			_, _ = fmt.Fprintf(w, `{"return":[{"token":"fixture-token-%d","expire":%d.5}]}`, id, epoch.Load()+60)
		case "/":
			ping.Add(1)
			var in []struct {
				Client, Fun string
				Targets     []string `json:"tgt"`
				Type        string   `json:"tgt_type"`
			}
			if json.NewDecoder(r.Body).Decode(&in) != nil || len(in) != 1 || in[0].Client != "local" || in[0].Fun != "test.ping" || in[0].Type != "list" || len(in[0].Targets) != 1 || in[0].Targets[0] != "real-minion" {
				t.Error("ping departed from the one exact registered target")
				http.Error(w, "invalid fixture request", 400)
				return
			}
			raw := strings.TrimPrefix(r.Header.Get("X-Auth-Token"), "fixture-token-")
			token, _ := strconv.ParseInt(raw, 10, 64)
			if token == 0 || token <= stale.Load() {
				w.WriteHeader(401)
				return
			}
			if broken.Load() {
				_, _ = fmt.Fprint(w, `{"return":[{"real-minion":null}]}`)
				return
			}
			_, _ = fmt.Fprint(w, `{"return":[{"real-minion":true}]}`)
		default:
			t.Error("unexpected path")
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	key := strings.Repeat("31", 32)
	sealed, err := objectstore.SealCredential(key, "master/main/3", "credential-fixture")
	if err != nil {
		t.Fatal(err)
	}
	client := salt.NewSaltBackend("main", key, salt.WithHTTPClient(server.Client()),
		salt.WithClock(func() time.Time { return time.Unix(epoch.Load(), 0) }))
	master := salt.NewSaltMaster(3, 1, server.URL, "127.0.0.1", "fixture-user", "pam", sealed)
	target := salt.SaltTarget{Minion: "real-minion", Master: master}
	concurrent := func(operation func() bool) {
		t.Helper()
		var wg sync.WaitGroup
		var successes atomic.Int32
		for range 12 {
			wg.Go(func() {
				if operation() {
					successes.Add(1)
				}
			})
		}
		wg.Wait()
		if successes.Load() != 12 {
			t.Fatalf("only %d calls succeeded", successes.Load())
		}
	}
	concurrent(func() bool { return client.Login(t.Context(), master) == nil })
	if calls.Load() != 1 {
		t.Fatalf("concurrent login called upstream %d times", calls.Load())
	}
	stale.Store(1)
	concurrent(func() bool { ok, err := client.Ping(t.Context(), target); return ok && err == nil })
	if calls.Load() != 2 || ping.Load() < 13 {
		t.Fatalf("bounded 401 refresh got %d login and %d ping", calls.Load(), ping.Load())
	}
	epoch.Add(65)
	ok, err := client.Ping(t.Context(), target)
	if !ok || err != nil || calls.Load() != 3 {
		t.Fatalf("server expiry did not renew: %t, %v, %d", ok, err, calls.Load())
	}
	master.Revision++
	if err = client.Login(t.Context(), master); err != nil || calls.Load() != 4 {
		t.Fatalf("different revision reused token: %v %d", err, calls.Load())
	}
	broken.Store(true)
	if _, err = client.Ping(t.Context(), target); err == nil {
		t.Fatal("invalid boolean accepted")
	}
	master.Revision++
	reject.Store(true)
	for range 3 {
		if client.Login(t.Context(), master) == nil {
			t.Fatal("rejected upstream credential accepted")
		}
	}
	if calls.Load() != 5 {
		t.Fatalf("concurrent failure backoff got %d login", calls.Load())
	}
	reject.Store(false)
}

// The cache is observed from outside: each master has its own endpoint path, the
// fixture counts logins per master, and a master whose token is still cached
// does not log in again. Master 10's login is held open so that it is in flight
// while the cache fills; it must survive the eviction that a new master causes.
func TestSaltTokenCacheEvictsEarliestCompletedToken(t *testing.T) {
	const firstID = 10
	epoch := time.Now().Unix()
	var mu sync.Mutex
	logins := map[int64]int{}
	started, release := make(chan struct{}), make(chan struct{})
	var startOnce sync.Once
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, ok := strings.CutSuffix(strings.TrimPrefix(r.URL.Path, "/m"), "/login")
		id, err := strconv.ParseInt(raw, 10, 64)
		if !ok || err != nil {
			t.Errorf("unexpected path %s", r.URL.Path)
			http.Error(w, "unexpected path", http.StatusNotFound)
			return
		}
		mu.Lock()
		logins[id]++
		mu.Unlock()
		if id == firstID {
			startOnce.Do(func() { close(started) })
			<-release
		}
		// Distinct lifetimes below five minutes make the eviction order exact.
		_, _ = fmt.Fprintf(w, `{"return":[{"token":"fixture-token-%d","expire":%d}]}`, id, epoch+20+id)
	}))
	defer server.Close()
	key := strings.Repeat("31", 32)
	client := salt.NewSaltBackend("main", key, salt.WithHTTPClient(server.Client()),
		salt.WithClock(func() time.Time { return time.Unix(epoch, 0) }))
	master := func(id int64) salt.SaltMaster {
		sealed, err := objectstore.SealCredential(key, "master/main/"+strconv.FormatInt(id, 10), "credential-fixture")
		if err != nil {
			t.Fatal(err)
		}
		return salt.NewSaltMaster(id, 1, server.URL+"/m"+strconv.FormatInt(id, 10), "127.0.0.1", "fixture-user", "pam", sealed)
	}
	loginsOf := func(id int64) int {
		mu.Lock()
		defer mu.Unlock()
		return logins[id]
	}

	inFlight := make(chan error, 1)
	go func() { inFlight <- client.Login(t.Context(), master(firstID)) }()
	<-started
	for id := int64(firstID + 1); id < firstID+salt.TokenCacheCapacity; id++ {
		if err := client.Login(t.Context(), master(id)); err != nil {
			t.Fatalf("login %d: %v", id, err)
		}
	}
	// The cache is full: one login in flight and the rest completed. A new master
	// evicts the completed token that expires first, which is master 11.
	if err := client.Login(t.Context(), master(3)); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := <-inFlight; err != nil {
		t.Fatal(err)
	}
	for _, check := range []struct {
		id     int64
		logins int
	}{
		{firstID + 2, 1}, // still cached
		{firstID, 1},     // was in flight during the eviction and kept
		{firstID + 1, 2}, // evicted, so it logs in again
	} {
		if err := client.Login(t.Context(), master(check.id)); err != nil {
			t.Fatal(err)
		}
		if got := loginsOf(check.id); got != check.logins {
			t.Fatalf("master %d logged in %d times, want %d", check.id, got, check.logins)
		}
	}
}
