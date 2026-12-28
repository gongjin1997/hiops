package step_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hiops/internal/delivery/library"
	"hiops/internal/deploy/sqlstep"
	"hiops/internal/deploy/step"
	"hiops/internal/testkit"
)

func TestScriptRunsStatementByStatementPostgres(t *testing.T) {
	db := testkit.Postgres(t)
	run := func(script string) string {
		t.Helper()
		message, skipped, err := step.ExecuteSQL(t.Context(), db, "", script, step.DatabaseScript{})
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
	_, _, err := step.ExecuteSQL(t.Context(), db, "", `DELETE FROM notes; INSERT INTO nowhere VALUES (1);`, step.DatabaseScript{})
	if err == nil || err.Error() != "第 2 条 SQL 执行失败，已回滚" {
		t.Fatal(err)
	}
	var rows int
	if err := db.QueryRow(`SELECT count(*) FROM notes`).Scan(&rows); err != nil || rows != 3 {
		t.Fatal(rows, err)
	}
	if _, _, err := step.ExecuteSQL(t.Context(), db, "", "-- nothing\n;", step.DatabaseScript{}); err == nil || err.Error() != "SQL 脚本内容为空" {
		t.Fatal(err)
	}
}

func TestScriptFileSourcesPostgres(t *testing.T) {
	db := testkit.Environment(t)
	if _, err := db.Exec(`CREATE TABLE loaded(source text)`); err != nil {
		t.Fatal(err)
	}
	kit := t.TempDir()
	if err := os.WriteFile(filepath.Join(kit, "init.sql"), []byte(`INSERT INTO loaded VALUES ('kit')`), 0o600); err != nil {
		t.Fatal(err)
	}
	testkit.SaveDeliveryFile(t, db, "sql/init.sql", `INSERT INTO loaded VALUES ('store {who}')`)
	service := step.Service{DB: db, KitRoot: kit}
	config := step.DatabaseScript{}
	config.Replace = append(config.Replace, struct {
		Key   string `json:"key"`
		Value string `json:"value"`
	}{"{who}", "file"})
	for _, file := range []string{"init.sql", library.Scheme + "sql/init.sql"} {
		config.SQLFile, config.SQLVersion = file, file
		if _, skipped, err := service.ExecuteDatabaseScript(t.Context(), db, config); err != nil || skipped {
			t.Fatalf("%s: %v (skipped %v)", file, err, skipped)
		}
	}
	// A version runs once. Another text under the same version needs the force switch.
	if _, skipped, err := service.ExecuteDatabaseScript(t.Context(), db, config); err != nil || !skipped {
		t.Fatal("ran twice", err)
	}
	config.Replace[0].Value = "again"
	if _, _, err := service.ExecuteDatabaseScript(t.Context(), db, config); !errors.Is(err, sqlstep.ErrDigestChanged) {
		t.Fatal(err)
	}
	config.ForceExecute = true
	if _, _, err := service.ExecuteDatabaseScript(t.Context(), db, config); err != nil {
		t.Fatal(err)
	}
	var got string
	if err := db.QueryRow(`SELECT string_agg(source,',' ORDER BY source) FROM loaded`).Scan(&got); err != nil || got != "kit,store again,store file" {
		t.Fatal(got, err)
	}
	for file, want := range map[string]string{
		"../init.sql":                  "齐套目录里没有可读的 SQL 文件 ../init.sql",
		"missing.sql":                  "齐套目录里没有可读的 SQL 文件 missing.sql",
		"s3://other/init.sql":          "齐套目录里没有可读的 SQL 文件 s3://other/init.sql",
		library.Scheme + "missing.sql": "交付文件库里没有 SQL 文件 missing.sql",
		library.Scheme + "../init.sql": "交付文件库里没有 SQL 文件 ../init.sql",
	} {
		config.SQLFile = file
		if _, _, err := service.ExecuteDatabaseScript(t.Context(), db, config); err == nil || err.Error() != want {
			t.Fatalf("%s: %v", file, err)
		}
	}
}
