package hostref_test

import (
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
