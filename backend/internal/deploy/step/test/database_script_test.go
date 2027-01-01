package step_test

import (
	"errors"
	"strings"
	"testing"

	"hiops/internal/deploy/sqlstep"
	"hiops/internal/deploy/step"
	"hiops/internal/testkit"
)

func TestScriptRunsStatementByStatementPostgres(t *testing.T) {
	db := testkit.Postgres(t)
	run := func(script string) string {
		t.Helper()
		message, skipped, err := step.ExecuteDatabaseScript(t.Context(), db, "lab", step.DatabaseScript{}, sqlstep.Text(script))
		if err != nil || skipped {
			t.Fatalf("%s: %v (skipped %v)", script, err, skipped)
		}
		return message
	}
	message := run(`
-- first; still a comment
CREATE TABLE notes(id int, body text, "odd;name" text); /* one; /* nested; */ two; */
INSERT INTO notes VALUES (1, 'a;b''c;', 'x');
INSERT/**/INTO notes VALUES (2, E'it\'s; fine', 'y');
CREATE FUNCTION plus(int) RETURNS int LANGUAGE plpgsql AS $body$
BEGIN
  -- $1; '
  RETURN $1 + 1;
END;
$body$;
INSERT INTO notes SELECT plus(2), $$dollar; 'quoted'$$, "odd;name" FROM notes WHERE id=1;
;
-- the end`)
	if !strings.Contains(message, "共 5 条") {
		t.Fatal(message)
	}
	var got string
	if err := db.QueryRow(`SELECT string_agg(id||'='||body||'/'||"odd;name",' | ' ORDER BY id) FROM notes`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if want := `1=a;b'c;/x | 2=it's; fine/y | 3=dollar; 'quoted'/x`; got != want {
		t.Fatalf("got %s, want %s", got, want)
	}

	// One failing statement takes the whole script back, and the answer names it.
	_, _, err := step.ExecuteDatabaseScript(t.Context(), db, "lab", step.DatabaseScript{}, sqlstep.Text(`DELETE FROM notes; INSERT INTO nowhere VALUES (1);`))
	if err == nil || err.Error() != "第 2 条 SQL 执行失败，已回滚" {
		t.Fatal(err)
	}
	var rows int
	if err := db.QueryRow(`SELECT count(*) FROM notes`).Scan(&rows); err != nil || rows != 3 {
		t.Fatal(rows, err)
	}
	if _, _, err := step.ExecuteDatabaseScript(t.Context(), db, "lab", step.DatabaseScript{}, sqlstep.Text("-- nothing\n;")); err == nil || err.Error() != "SQL 脚本内容为空" {
		t.Fatal(err)
	}
}

func TestScriptFileVersionPostgres(t *testing.T) {
	db := testkit.Postgres(t)
	if _, err := db.Exec(`CREATE TABLE loaded(source text)`); err != nil {
		t.Fatal(err)
	}
	const body = "INSERT INTO loaded VALUES ('store {who}')"
	config := step.DatabaseScript{SQLFile: "s3://delivery/sql/init.sql", SQLVersion: "v1"}
	run := func() (string, bool, error) {
		t.Helper()
		return step.ExecuteDatabaseScript(t.Context(), db, "lab", config, sqlstep.Text(body))
	}
	config.Replace = append(config.Replace, struct {
		Key   string `json:"key"`
		Value string `json:"value"`
	}{"{who}", "file"})
	if _, skipped, err := run(); err != nil || skipped {
		t.Fatal(err, skipped)
	}
	// A version runs once. Another text under the same version needs the force switch.
	if _, skipped, err := run(); err != nil || !skipped {
		t.Fatal("ran twice", err)
	}
	config.Replace[0].Value = "again"
	if _, _, err := run(); !errors.Is(err, sqlstep.ErrDigestChanged) {
		t.Fatal(err)
	}
	config.ForceExecute = true
	if _, _, err := run(); err != nil {
		t.Fatal(err)
	}
	var got string
	if err := db.QueryRow(`SELECT string_agg(source,',' ORDER BY source) FROM loaded`).Scan(&got); err != nil || got != "store again,store file" {
		t.Fatal(got, err)
	}
}
