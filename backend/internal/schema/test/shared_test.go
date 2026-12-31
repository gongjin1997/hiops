package schema_test

import (
	"errors"
	"testing"

	"github.com/lib/pq"

	"hiops/internal/testkit"
)

// 同一个实例只建一次业务表。相同编号、名称和文件路径可以同时用于不同环境。
func TestSharedEnvironmentRowsPostgres(t *testing.T) {
	db := testkit.Platform(t)
	testkit.AddEnvironment(t, db, "left")
	testkit.AddEnvironment(t, db, "right")
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(t.Context(), query, args...); err != nil {
			t.Fatal(err)
		}
	}
	fails := func(code pq.ErrorCode, query string) {
		t.Helper()
		_, err := db.ExecContext(t.Context(), query)
		var pg *pq.Error
		if !errors.As(err, &pg) || pg.Code != code {
			t.Fatalf("expected %s, %s: %v", code, query, err)
		}
	}
	for _, env := range []string{"left", "right"} {
		exec("INSERT INTO cmdb_hosts(environment_id,id,name,address,lifecycle) VALUES ($1,'host','api','10.0.0.1','active')", env)
		exec("INSERT INTO config_labels(environment_id,id,name) VALUES ($1,'red','prod')", env)
		exec("INSERT INTO config_items(environment_id,id,label_id,key,value) VALUES ($1,'1','red','db',$1)", env)
		exec("INSERT INTO delivery_files(environment_id,key,contents,sha256,updated_by) VALUES ($1,'x.sql','a','b','a')", env)
	}
	fails("23502", "INSERT INTO config_labels(id,name) VALUES ('missing','empty')")
	fails("23505", "INSERT INTO config_labels(environment_id,id,name) VALUES ('left','other','prod')")
	fails("23503", "INSERT INTO config_labels(environment_id,id,name) VALUES ('missing','red','prod')")
	exec("INSERT INTO config_labels(environment_id,id,name) VALUES ('left','x','west')")
	fails("23503", "UPDATE config_items SET label_id='x' WHERE environment_id='right'")
	exec("DELETE FROM config_items WHERE environment_id='left'")
	exec("DELETE FROM config_labels WHERE environment_id='left'")
	var env, value string
	if err := db.QueryRowContext(t.Context(), "SELECT environment_id,value FROM config_items").Scan(&env, &value); err != nil || env != "right" || value != "right" {
		t.Fatalf("surviving value %q in %q: %v", value, env, err)
	}
}
