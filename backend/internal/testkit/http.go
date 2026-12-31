package testkit

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"hiops/internal/httpx"
)

// AttachCSRF attaches the CSRF cookie value from client's jar onto req's X-CSRF-Token header.
func AttachCSRF(client *http.Client, req *http.Request) {
	if client == nil || client.Jar == nil || req == nil || req.URL == nil {
		return
	}
	for _, c := range client.Jar.Cookies(req.URL) {
		if c.Name == httpx.CSRFCookieName && c.Value != "" {
			req.Header.Set("X-CSRF-Token", c.Value)
			return
		}
	}
}

// FreshDB opens an isolated schema in dsn and registers cleanup to drop it.
func FreshDB(t testing.TB, dsn string) *sql.DB {
	t.Helper()
	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Close() })
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		t.Fatal(err)
	}
	schema := "relay_it_" + hex.EncodeToString(random[:])
	if _, err = admin.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, e := admin.Exec("DROP SCHEMA " + schema + " CASCADE"); e != nil {
			t.Errorf("cleanup test schema: %v", e)
		}
	})
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	var scoped string
	if u.Scheme == "postgres" || u.Scheme == "postgresql" {
		params := u.Query()
		params.Set("search_path", schema)
		u.RawQuery = params.Encode()
		scoped = u.String()
	} else {
		scoped = dsn + " search_path=" + schema
	}
	db, err := sql.Open("postgres", scoped)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// CheckCanceledWrite 在 GET 同步状态的写入真正被锁住后取消。写失败必须保留请求编号。
func CheckCanceledWrite(t *testing.T, db *sql.DB, h http.Handler, admin *http.Cookie, path, lock string) {
	t.Helper()
	ctx, done := context.WithTimeout(t.Context(), 15*time.Second)
	defer done()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, lock); err != nil {
		t.Fatal(err)
	}
	reqCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	req := httptest.NewRequestWithContext(reqCtx, http.MethodGet, path, nil)
	req.AddCookie(admin)
	w := httptest.NewRecorder()
	finished := make(chan struct{})
	go func() { defer close(finished); h.ServeHTTP(w, req) }()
	defer func() {
		cancel()
		_ = tx.Rollback()
		<-finished
	}()
	if err := WaitBlockedWriter(ctx, tx, finished); err != nil {
		t.Fatalf("%s writer did not reach the lock: %v", path, err)
	}
	cancel()
	select {
	case <-ctx.Done():
		t.Fatal("database write ignored cancellation")
	case <-finished:
	}
	if w.Code != 500 || w.Body.Len() == 0 || w.Header().Get(httpx.RequestIDHeader) == "" {
		t.Fatalf("canceled %s write not reported: status=%d bytes=%d", path, w.Code, w.Body.Len())
	}
}
