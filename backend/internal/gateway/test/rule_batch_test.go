package gateway_test

import (
	"fmt"
	"slices"
	"testing"

	"hiops/internal/gateway"
	"hiops/internal/testkit"
	"hiops/internal/testkit/sampleproduct"
)

func TestNativeRuleBatchPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	env := h.EnvDB()
	if _, err := env.Exec(`INSERT INTO gateway_rules(id,environment_id,name,need_authorize,auth_app_ids)
 SELECT 'rule-'||n,$1,'rule-'||n,true,CASE WHEN n=3 THEN ARRAY['keep','new'] ELSE ARRAY['keep'] END FROM generate_series(1,200)n`, h.EnvID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.Exec(`CREATE TABLE batch_statements(op text);
 CREATE FUNCTION count_batch() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN INSERT INTO batch_statements VALUES (TG_OP); RETURN NULL; END $$;
 CREATE TRIGGER count_batch AFTER UPDATE OR DELETE ON gateway_rules FOR EACH STATEMENT EXECUTE FUNCTION count_batch()`); err != nil {
		t.Fatal(err)
	}
	call := func(data gateway.RuleBatchInput, want int) []gateway.RuleBatchItem {
		t.Helper()
		var out gateway.RuleBatchResult
		h.API("POST", "/api/v1/environments/"+h.EnvID+"/gateway/rules/batch", data, want, &out)
		return out.Items
	}
	grant := true
	add := gateway.RuleBatchInput{Action: "grant", AuthAppIDs: []string{"new", "new"}, NeedAuthorize: &grant}
	remove := gateway.RuleBatchInput{Action: "delete"}
	var want, wantRemoved []gateway.RuleBatchItem
	for i := 200; i > 0; i-- {
		id := fmt.Sprintf("rule-%d", i)
		add.Items = append(add.Items, gateway.RuleSelection{ID: id, Revision: 1})
		item := gateway.RuleBatchItem{ID: id, Revision: 1, Changed: i != 3}
		if item.Changed {
			item.Revision++
			remove.Items = append(remove.Items, gateway.RuleSelection{ID: id, Revision: 2})
			wantRemoved = append(wantRemoved, item)
		}
		want = append(want, item)
	}
	func() {
		defer testkit.SkipWrite(t, env, "UPDATE", "gateway_rules", "NEW.id='rule-1'")()
		call(add, 500)
	}()
	func() {
		defer testkit.SkipWrite(t, h.DB, "INSERT", "audit_env_events", "NEW.resource_id='rule-1'")()
		call(add, 500)
	}()
	if got := call(add, 200); !slices.Equal(got, want) {
		t.Fatalf("selection order or unchanged row: %+v", got)
	}
	call(add, 409)
	unchanged := add
	unchanged.Items = []gateway.RuleSelection{{ID: "rule-3", Revision: 1}}
	call(unchanged, 200)
	func() {
		defer testkit.SkipWrite(t, env, "DELETE", "gateway_rules", "OLD.id='rule-1'")()
		call(remove, 500)
	}()
	call(gateway.RuleBatchInput{Action: "delete", Items: []gateway.RuleSelection{{ID: "rule-1", Revision: 2}, {ID: "rule-2", Revision: 1}}}, 409)
	var n int
	if err := env.QueryRow(`SELECT count(*) FROM gateway_rules WHERE revision=2 AND auth_app_ids=ARRAY['keep','new']`).Scan(&n); err != nil || n != len(remove.Items) {
		t.Fatal("partial update", err)
	}
	if got := call(remove, 200); !slices.Equal(got, wantRemoved) {
		t.Fatalf("delete order: %+v", got)
	}
	if err := env.QueryRow("SELECT count(*) FROM gateway_rules WHERE id='rule-3' AND revision=1").Scan(&n); err != nil || n != 1 {
		t.Fatal("unchanged rule", err)
	}
	if err := h.DB.QueryRow("SELECT count(*) FROM audit_env_events WHERE environment_id=$1 AND action LIKE 'gateway.rule.batch.%'", h.EnvID).Scan(&n); err != nil || n != 2*len(remove.Items) {
		t.Fatalf("audit count=%d err=%v", n, err)
	}
	var updates, deletes int
	if err := env.QueryRow("SELECT count(*) FILTER (WHERE op='UPDATE'), count(*) FILTER (WHERE op='DELETE') FROM batch_statements").Scan(&updates, &deletes); err != nil || updates != 1 || deletes != 1 {
		t.Fatalf("updates=%d deletes=%d err=%v", updates, deletes, err)
	}
}
