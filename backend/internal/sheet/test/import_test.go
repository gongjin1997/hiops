package sheet_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"hiops/internal/sheet"
	"hiops/internal/testkit"
)

func TestSheetWriterPostgres(t *testing.T) {
	db := testkit.Postgres(t)
	begin := func(t *testing.T) *sql.Tx {
		t.Helper()
		tx, err := db.BeginTx(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback() })
		return tx
	}
	upload := parse(t, "主机名\nfirst\nsecond\nthird\n")
	rejected := errors.New("invalid name")
	explain := func(err error) (string, bool) { return err.Error(), errors.Is(err, rejected) }
	t.Run("savepoint isolates failed row", func(t *testing.T) {
		tx := begin(t)
		if _, err := tx.Exec("CREATE TEMP TABLE imported(name text)"); err != nil {
			t.Fatal(err)
		}
		writer := sheet.Writer{Save: func(row sheet.Row) (sheet.Outcome, error) {
			name := row.Values["name"]
			out := sheet.Outcome{Name: name, After: row.Values}
			if _, err := tx.Exec("INSERT INTO imported VALUES ($1)", name); err != nil {
				return out, err
			}
			if name == "second" {
				return out, rejected
			}
			return out, nil
		}}
		got, err := upload.Run(t.Context(), tx, writer, explain)
		if !errors.Is(err, sheet.ErrPreview) || got.Applied || got.PreviewID != "" || got.Created != 2 || got.Failed != 1 || got.Rows[1].Action != sheet.Failed {
			t.Fatalf("preview = %+v, err = %v", got, err)
		}
		var names string
		if err := tx.QueryRow("SELECT string_agg(name, ',' ORDER BY name) FROM imported").Scan(&names); err != nil || names != "first,third" {
			t.Fatalf("rows in transaction = %q, err = %v", names, err)
		}
		// ROLLBACK TO on its own leaves the failed row's savepoint active.
		if _, err := tx.Exec("RELEASE SAVEPOINT import_row"); err == nil {
			t.Fatal("leaked a savepoint after validation failure")
		}
	})
	failed := errors.New("flush failed")
	for _, tc := range []struct {
		name                            string
		rowError, flushError, wantError error
		cancelLast                      bool
		saves, flushes                  int
		token                           bool
	}{
		{"preview exercises real writer", nil, nil, sheet.ErrPreview, false, 3, 1, true},
		{"invalid rows never flushed", rejected, nil, sheet.ErrPreview, false, 3, 0, false},
		{"unexpected error stops immediately", failed, nil, failed, false, 2, 0, false},
		{"flush failure cannot issue token", nil, failed, failed, false, 3, 1, false},
		{"canceled before flush", nil, nil, context.Canceled, true, 3, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			saves, flushes := 0, 0
			writer := sheet.Writer{
				Save: func(row sheet.Row) (sheet.Outcome, error) {
					saves++
					out := sheet.Outcome{Name: row.Values["name"], After: row.Values}
					if saves == 2 {
						return out, tc.rowError
					}
					if saves == 3 && tc.cancelLast {
						cancel()
					}
					return out, nil
				},
				Flush: func([]sheet.Outcome) error { flushes++; return tc.flushError },
			}
			got, err := upload.Run(ctx, begin(t), writer, explain)
			if !errors.Is(err, tc.wantError) || saves != tc.saves || flushes != tc.flushes || (got.PreviewID != "") != tc.token || got.Applied {
				t.Fatalf("got %+v, error %v (saves %d, flushes %d)", got, err, saves, flushes)
			}
		})
	}
}
