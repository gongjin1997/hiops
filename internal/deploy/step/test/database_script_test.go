package step_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/sqlstep"
	"hiops/internal/deploy/step"
	"hiops/internal/objectstore"
	"hiops/internal/software"
	"hiops/internal/store"
	"hiops/internal/testkit"
)

func TestScriptRunsStatementByStatementPostgres(t *testing.T) {
	db := testkit.Postgres(t)
	run := func(script string) string {
		t.Helper()
		message, skipped, err := step.Service{}.ExecuteDatabaseScriptText(t.Context(), db, "", script, step.DatabaseScript{})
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
	_, _, err := step.Service{}.ExecuteDatabaseScriptText(t.Context(), db, "", `DELETE FROM notes; INSERT INTO nowhere VALUES (1);`, step.DatabaseScript{})
	if err == nil || err.Error() != "第 2 条 SQL 执行失败，已回滚" {
		t.Fatal(err)
	}
	var rows int
	if err := db.QueryRow(`SELECT count(*) FROM notes`).Scan(&rows); err != nil || rows != 3 {
		t.Fatal(rows, err)
	}
	if _, _, err := (step.Service{}).ExecuteDatabaseScriptText(t.Context(), db, "", "-- nothing\n;", step.DatabaseScript{}); err == nil || err.Error() != "SQL 脚本内容为空" {
		t.Fatal(err)
	}
}

func TestScriptFileSourcesPostgres(t *testing.T) {
	db := testkit.Postgres(t)
	if _, err := db.Exec(software.TransferSchema + store.EnvTableRenamesDDL + `; CREATE TABLE loaded(source text)`); err != nil {
		t.Fatal(err)
	}
	kit := t.TempDir()
	if err := os.WriteFile(filepath.Join(kit, "init.sql"), []byte(`INSERT INTO loaded VALUES ('kit')`), 0o600); err != nil {
		t.Fatal(err)
	}
	library := objectstore.Native(db, "main")
	body := `INSERT INTO loaded VALUES ('store {who}')`
	if err := library.PutStream(t.Context(), "", "sql/init.sql", strings.NewReader(body), int64(len(body))); err != nil {
		t.Fatal(err)
	}
	service := step.New(contract.Service{DB: db, KittingKitRoot: kit, KittingBucket: objectstore.NativeBucket, Store: library})
	config := step.DatabaseScript{}
	config.Replace = append(config.Replace, struct {
		Key   string `json:"key"`
		Value string `json:"value"`
	}{"{who}", "file"})
	for _, file := range []string{"init.sql", "s3://" + objectstore.NativeBucket + "/sql/init.sql", "41:0:S3File:/sql/init.sql"} {
		config.SQLFile, config.SQLVersion = file, file
		if _, skipped, err := service.ExecuteDatabaseScript(t.Context(), db, "main", config); err != nil || skipped {
			t.Fatalf("%s: %v (skipped %v)", file, err, skipped)
		}
	}
	// A version runs once. Another text under the same version needs the force switch.
	if _, skipped, err := service.ExecuteDatabaseScript(t.Context(), db, "main", config); err != nil || !skipped {
		t.Fatal("ran twice", err)
	}
	config.Replace[0].Value = "again"
	if _, _, err := service.ExecuteDatabaseScript(t.Context(), db, "main", config); !errors.Is(err, sqlstep.ErrDigestChanged) {
		t.Fatal(err)
	}
	config.ForceExecute = true
	if _, _, err := service.ExecuteDatabaseScript(t.Context(), db, "main", config); err != nil {
		t.Fatal(err)
	}
	var got string
	if err := db.QueryRow(`SELECT string_agg(source,',' ORDER BY source) FROM loaded`).Scan(&got); err != nil || got != "kit,store again,store file,store file" {
		t.Fatal(got, err)
	}
	for _, file := range []string{"../init.sql", "s3://only-a-bucket", "s3://" + objectstore.NativeBucket + "/missing.sql", "missing.sql"} {
		config.SQLFile = file
		if _, _, err := service.ExecuteDatabaseScript(t.Context(), db, "main", config); err == nil || strings.Contains(err.Error(), file) {
			t.Fatalf("%s: %v", file, err)
		}
	}
}
