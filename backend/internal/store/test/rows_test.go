package store_test

import (
	"database/sql"
	"strconv"
	"testing"

	"hiops/internal/store"
	"hiops/internal/testkit"
)

func TestRowsPostgres(t *testing.T) {
	db, _ := testkit.PlatformDSN(t)
	db.SetMaxOpenConns(1)
	read := func(q string, args ...any) ([]int, error) {
		return store.Rows(t.Context(), db, func(row *sql.Rows, n *int) error { return row.Scan(n) }, q, args...)
	}
	for _, q := range []string{
		`SELECT v FROM (VALUES (1),(NULL::integer),(3)) AS n(v)`,
		`SELECT 10/(n-2) FROM generate_series(1,3) n`,
	} {
		if xs, err := read(q); err == nil || xs != nil {
			t.Fatalf("读到一半失败仍然返回部分结果 %v %v", xs, err)
		}
	}
	if xs, err := read(`SELECT 1 WHERE false`); err != nil || xs == nil || len(xs) != 0 {
		t.Fatalf("空列表 %v %v", xs, err)
	}
	if xs, err := read(`SELECT $1::integer`, 7); err != nil || len(xs) != 1 || xs[0] != 7 {
		t.Fatalf("读取失败后复用连接 %v %v", xs, err)
	}
}

func TestCursorPagePostgres(t *testing.T) {
	db, _ := testkit.PlatformDSN(t)
	var scanned int
	read := func(limit int, q string) ([]int, string, error) {
		scanned = 0
		return store.CursorPage(t.Context(), db, limit, func(row *sql.Rows, n *int) error {
			scanned++
			return row.Scan(n)
		}, func(last *int) string { return strconv.Itoa(*last) }, q)
	}
	for _, tc := range []struct {
		query string
		size  int
		next  string
	}{
		{`SELECT 1 WHERE false`, 0, ""},
		{`SELECT 1`, 1, ""},
		{`VALUES (1),(2)`, 2, ""},
		{`VALUES (1),(2),(NULL::integer)`, 2, "2"},
	} {
		items, next, err := read(2, tc.query)
		if err != nil || items == nil || len(items) != tc.size || scanned != tc.size || next != tc.next {
			t.Fatalf("%s 返回 %v，扫描 %d，游标 %q，错误 %v", tc.query, items, scanned, next, err)
		}
	}
	for _, q := range []string{`VALUES (1),(NULL::integer),(3)`, `SELECT 10/(n-3) FROM generate_series(1,3) n`} {
		if items, next, err := read(2, q); err == nil || items != nil || next != "" {
			t.Fatalf("读取失败仍返回分页 %v %q %v", items, next, err)
		}
	}
	if _, _, err := read(0, `SELECT 1`); err == nil {
		t.Fatal("接受了无效分页大小")
	}
}
