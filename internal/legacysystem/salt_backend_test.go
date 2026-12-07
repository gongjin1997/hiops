package legacysystem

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

	"liveops/internal/legacyobject"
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
	sealed, err := legacyobject.SealCredential(key, "master/main/3", "credential-fixture")
	if err != nil {
		t.Fatal(err)
	}
	client := NewSaltBackend("main", key)
	client.http = server.Client()
	client.now = func() time.Time { return time.Unix(epoch.Load(), 0) }
	master := SaltMaster{ID: 3, Revision: 1, endpoint: server.URL, ip: "127.0.0.1", user: "fixture-user", module: "pam", credential: sealed}
	target := SaltTarget{Minion: "real-minion", Master: master}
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
	client = NewSaltBackend("main", key)
	client.http = server.Client()
	client.now = func() time.Time { return time.Unix(epoch.Load(), 0) }
	for i := range saltCacheCapacity {
		client.cache[saltMasterKey{id: int64(i) + 10, revision: 1}] = &saltToken{expires: client.now().Add(time.Duration(i+1) * time.Minute)}
	}
	loading := &saltToken{done: make(chan struct{})}
	client.cache[saltMasterKey{id: 10, revision: 1}] = loading
	if err := client.Login(t.Context(), master); err != nil || len(client.cache) != saltCacheCapacity ||
		client.cache[saltMasterKey{id: 10, revision: 1}] != loading || client.cache[saltMasterKey{id: 11, revision: 1}] != nil {
		t.Fatalf("full cache did not evict the first completed entry: %v", err)
	}
}
