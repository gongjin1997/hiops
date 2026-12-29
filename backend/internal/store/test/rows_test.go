package store_test

import (
	"database/sql"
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
