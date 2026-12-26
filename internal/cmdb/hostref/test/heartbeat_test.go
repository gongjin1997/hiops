package hostref_test

import (
	"database/sql"
	"testing"

	"hiops/internal/cmdb/hostref"
	"hiops/internal/testkit"
)

func TestHeartbeatBoundaryPostgres(t *testing.T) {
	db := testkit.Postgres(t)
	rows, err := db.QueryContext(t.Context(), `WITH cmdb_inventory_assets(project_id,node_id,retired_at) AS (
  SELECT 'env','old',now()
 ), nodes(id, last_seen,disabled_at,token_hash,retired_at) AS (VALUES
  ('first', NULL,NULL,'agent',NULL),
  ('fresh',now(),NULL,'agent',NULL),
  ('boundary',now()-interval '2 min',NULL,'agent',NULL),
  ('late',now()-interval '2 min 1 microsecond',NULL,'agent',NULL),
  ('future',now()+interval '1 microsecond',NULL,'agent',NULL),
  ('disabled',now(),now(),'agent',NULL),
  ('pending',now()-interval '1 hour',NULL,'',NULL),
  ('old',now()-interval '1 hour',NULL,'agent',NULL),
  ('retired',now(),NULL,'agent',now())
 )
 SELECT n.id,`+hostref.NodeOnline("n")+`,`+hostref.NodeStale("n")+`
 FROM (SELECT nodes.*,'env' project_id FROM nodes) n`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var count int
	for rows.Next() {
		var id string
		var online, stale bool
		if err := rows.Scan(&id, &online, &stale); err != nil {
			t.Fatal(err)
		}
		if online != (id == "fresh" || id == "boundary") || stale != (id == "late") {
			t.Errorf("node %s online=%t stale=%t", id, online, stale)
		}
		count++
	}
	if err := rows.Err(); err != nil || count != 9 {
		t.Fatalf("rows=%d err=%v", count, err)
	}
}

func TestHeartbeatBeforeFirstSnapshotPostgres(t *testing.T) {
	ctx := t.Context()
	db := testkit.Postgres(t)
	if _, err := db.ExecContext(ctx, `
 CREATE TABLE cmdb_inventory_assets (project_id text,node_id text,retired_at timestamptz);
 CREATE TABLE node_agents (id text,project_id text,last_seen timestamptz,disabled_at timestamptz,token_hash text,retired_at timestamptz);
 INSERT INTO node_agents(id,project_id,token_hash) VALUES ('node','env','enrolled')`); err != nil {
		t.Fatal(err)
	}
	// The precheck starts its transaction before it reads the hosts. An agent
	// can refresh last_seen on another connection before the first snapshot.
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := db.ExecContext(ctx, "UPDATE node_agents SET last_seen=clock_timestamp()"); err != nil {
		t.Fatal(err)
	}
	var afterBegin, online, stale bool
	if err := tx.QueryRowContext(ctx, `SELECT n.last_seen>now(),`+hostref.NodeOnline("n")+`,`+hostref.NodeStale("n")+`
 FROM node_agents n`).Scan(&afterBegin, &online, &stale); err != nil {
		t.Fatal(err)
	}
	if !afterBegin || !online || stale {
		t.Fatalf("committed heartbeat after BEGIN: afterBegin=%v online=%v stale=%v", afterBegin, online, stale)
	}
}
