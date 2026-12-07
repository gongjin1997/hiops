package platform

import (
	"database/sql"
	"net/url"
	"testing"
)

func freshIntegrationDB(t *testing.T, dsn string) *sql.DB {
	t.Helper()
	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Close() })
	schema := "relay_it_" + uid()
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
