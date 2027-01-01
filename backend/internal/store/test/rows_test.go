package store_test

import (
	"database/sql"
	"database/sql/driver"
	"errors"
	"strconv"
	"testing"

	"hiops/internal/store"
	"hiops/internal/testkit"
)

func TestRequireRows(t *testing.T) {
	if !errors.Is(store.RequireRows(nil, nil, 1), store.ErrWriteCount) {
		t.Fatal("missing write result")
	}
	for _, n := range []int{0, 1, 3} {
		if err := store.RequireRows(driver.RowsAffected(n), nil, n); err != nil {
			t.Fatalf("%d writes: %v", n, err)
		}
	}
	for _, n := range []int{0, 2} {
		if err := store.RequireOne(driver.RowsAffected(n), nil); !errors.Is(err, store.ErrWriteCount) {
			t.Fatalf("expected one write, got %d: %v", n, err)
		}
	}
	if err := store.RequireRows(driver.RowsAffected(1), nil, 2); !errors.Is(err, store.ErrWriteCount) {
		t.Fatalf("short batch: %v", err)
	}
	cause := errors.New("insert failed")
	if err := store.RequireRows(nil, cause, 2); err != cause {
		t.Fatalf("execution error: %v", err)
	}
	if err := store.RequireOne(driver.ResultNoRows, nil); err == nil || errors.Is(err, store.ErrWriteCount) {
		t.Fatalf("unavailable row count: %v", err)
	}
}

func TestCopyRowsPostgres(t *testing.T) {
	db, _ := testkit.PlatformDSN(t)
	ctx := t.Context()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `CREATE TEMP TABLE copy_items(pos int PRIMARY KEY, item text NOT NULL) ON COMMIT DROP`); err != nil {
		t.Fatal(err)
	}
	columns := []string{"pos", "item"}
	write := func(items ...string) error {
		return store.CopyRows(ctx, tx, "copy_items", columns, items, func(i int, item string) ([]any, error) { return []any{i, item}, nil })
	}
	if err := write(); err != nil {
		t.Fatal(err)
	}
	if err := store.CopyRows(ctx, tx, "copy_items", columns, []int{0}, func(i, n int) ([]any, error) { return nil, nil }); err == nil {
		t.Fatal("empty row was treated as a flush")
	}
	invalid := errors.New("invalid item")
	if err := store.CopyRows(ctx, tx, "copy_items", columns, []int{0}, func(i, n int) ([]any, error) { return nil, invalid }); !errors.Is(err, invalid) {
		t.Fatalf("lost row error: %v", err)
	}
	if err := write("first", "second"); err != nil {
		t.Fatal(err)
	}
	var got string
	if err := tx.QueryRowContext(ctx, `SELECT string_agg(item,',' ORDER BY pos) FROM copy_items`).Scan(&got); err != nil || got != "first,second" {
		t.Fatalf("order %q: %v", got, err)
	}
	if err := write("duplicate"); err == nil || errors.Is(err, store.ErrWriteCount) {
		t.Fatalf("lost constraint error: %v", err)
	}
}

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

func TestWriteAndCatalogScopePostgres(t *testing.T) {
	db := testkit.Environment(t)
	testkit.AddEnvironment(t, db, "other")
	ctx := t.Context()
	sentinel := errors.New("reject batch")
	err := store.Write(ctx, db, func(tx *sql.Tx) error {
		if err := store.LockCatalog(ctx, tx, "main", "deploy"); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE env_environments SET name='temporary' WHERE id='main'"); err != nil {
			return err
		}
		err := store.Write(ctx, db, func(peer *sql.Tx) error {
			for _, test := range []struct {
				env, catalog string
				allowed      bool
			}{{"other", "deploy", true}, {"main", "parameters", true}, {"main", "deploy", false}} {
				got, err := store.TryReadCatalog(ctx, peer, test.env, test.catalog)
				if err != nil || got != test.allowed {
					t.Fatalf("lock %s %s: %v %v", test.env, test.catalog, got, err)
				}
			}
			_, err := peer.ExecContext(ctx, "UPDATE env_environments SET name='saved' WHERE id='other'")
			return err
		})
		if err != nil {
			return err
		}
		return sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatal(err)
	}
	var names string
	if err := db.QueryRowContext(ctx, "SELECT string_agg(name,',' ORDER BY id) FROM env_environments").Scan(&names); err != nil || names != "main,saved" {
		t.Fatalf("rollback and independent commit: %s %v", names, err)
	}
}
