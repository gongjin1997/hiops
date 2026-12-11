package testkit

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/lib/pq"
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
		// Drop any isolated environment schemas registered by this test's control schema.
		for _, tbl := range []string{"env_storages"} {
			rows, qErr := admin.Query(`SELECT namespace FROM ` + pq.QuoteIdentifier(schema) + `.` + tbl)
			if qErr == nil {
				var namespaces []string
				for rows.Next() {
					var ns string
					if rows.Scan(&ns) == nil && (strings.HasPrefix(ns, "env_") || strings.Contains(ns, "_env_")) {
						namespaces = append(namespaces, ns)
					}
				}
				_ = rows.Err()
				_ = rows.Close()
				for _, ns := range namespaces {
					_, _ = admin.Exec("DROP SCHEMA IF EXISTS " + pq.QuoteIdentifier(ns) + " CASCADE")
				}
			}
		}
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
