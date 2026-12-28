package app_test

import (
	"context"
	"database/sql"
	"os"
	"testing"
)

func TestIncidentEpisodeAndIsolation(t *testing.T) {
	dsn := os.Getenv("HIOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set HIOPS_TEST_DATABASE_URL")
	}
	db := freshIntegrationDB(t, dsn)
	ctx := context.Background()
	s, e := New(ctx, db, Options{AdminPassword: "fixture-admin-password"})
	if e != nil {
		t.Fatal(e)
	}
	_, e = db.ExecContext(ctx, "INSERT INTO node_agents(id,environment_id,name,address,token_hash,last_seen) VALUES ('n1','main','local','loopback','unused',now()-interval '10 minutes')")
	if e != nil {
		t.Fatal(e)
	}
	check := func(count int) {
		t.Helper()
		if e := s.ObserveService().SyncIncidents(ctx, "main"); e != nil {
			t.Fatal(e)
		}
		var actual int
		if e := db.QueryRow("SELECT count(*) FROM observe_incidents WHERE environment_id='main'").Scan(&actual); e != nil || actual != count {
			t.Fatalf("incidents %d want %d err %v", actual, count, e)
		}
	}
	check(1)
	check(1)
	if _, e = db.Exec("UPDATE observe_incidents SET state='closed' WHERE environment_id='main'"); e != nil {
		t.Fatal(e)
	}
	check(1)
	if _, e = db.Exec("UPDATE node_agents SET last_seen=now() WHERE id='n1'"); e != nil {
		t.Fatal(e)
	}
	check(1)
	var at sql.NullTime
	if e = db.QueryRow("SELECT source_resolved_at FROM observe_incidents").Scan(&at); e != nil || !at.Valid {
		t.Fatal("missing resolution")
	}
	if _, e = db.Exec("UPDATE node_agents SET last_seen=now()-interval '5 minutes' WHERE id='n1'"); e != nil {
		t.Fatal(e)
	}
	check(2)
	var wrong int
	if e = db.QueryRow("SELECT count(*) FROM observe_incidents WHERE environment_id='other'").Scan(&wrong); e != nil || wrong != 0 {
		t.Fatal("scope mix")
	}
}
