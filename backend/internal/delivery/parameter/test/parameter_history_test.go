package parameter_test

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"hiops/internal/delivery/parameter"
	"hiops/internal/httpx"
	"hiops/internal/testkit/sampleproduct"
)

func TestParameterHistoryBatchPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	ctx := t.Context()
	for _, kind := range []string{"global", "services"} {
		t.Run(kind, func(t *testing.T) {
			category := strings.TrimSuffix(kind, "s")
			rows := []importItem{
				paramRow(kind, "FIRST", "first", false),
				paramRow(kind, "SECOND", "private-marker", true),
				paramRow(kind, "THIRD", "", false),
			}
			rows[0]["description"] = "sample"
			for _, suffix := range []string{"seed", "update", "update"} {
				if suffix == "update" {
					rows[0]["value"] = "changed"
					rows[1]["value"] = ""
				}
				importBatch(t, h, kind, "batch-history-"+kind+"-"+suffix, rows, 200)
			}
			var n, txs, kept, ordinary, masked, imports int
			if err := h.DB.QueryRowContext(ctx, `SELECT count(*),count(DISTINCT xmin::text),
 count(*) FILTER (WHERE param_key='SECOND' AND old_value='已设置' AND new_value='已设置' AND sensitive),
 count(*) FILTER (WHERE param_key='FIRST' AND old_value='first' AND new_value='changed' AND description='sample' AND NOT sensitive),
 count(*) FILTER (WHERE param_key='SECOND' AND old_value='' AND new_value='已设置' AND sensitive),
 (SELECT count(*) FROM audit_env_events WHERE environment_id=$1 AND action='delivery.param.'||$2||'.import')
 FROM delivery_param_history WHERE environment_id=$1 AND category=$2 AND action='import' AND scope=$1
 AND service_name=$3 AND actor_id<>'' AND actor_name<>''`, h.EnvID, category, map[string]string{"service": "sample-api"}[category]).Scan(&n, &txs, &kept, &ordinary, &masked, &imports); err != nil {
				t.Fatal(err)
			}
			if n != 6 || txs != 2 || kept != 1 || ordinary != 1 || masked != 1 || imports != 2 {
				t.Fatalf("history rows=%d txs=%d retained=%d updated=%d masked=%d audits=%d", n, txs, kept, ordinary, masked, imports)
			}
		})
	}
}

func TestParameterHistoryCanceledAfterCommitPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	ctx := t.Context()
	envDB := h.EnvDB()
	api := parameter.API{
		ControlDB: h.DB, Routes: httpx.NewRouteRegistry(nil),
		EnvDB: func(context.Context, string) (*sql.DB, func(), error) { return envDB, func() {}, nil },
		ProjectAuth: func(http.ResponseWriter, *http.Request, string) (httpx.Actor, bool) {
			return httpx.Actor{ID: "demo", Username: "demo", SubjectType: "user"}, true
		},
	}
	mux := http.NewServeMux()
	api.RegisterRoutes(mux)
	// Block only the control database write. The environment transaction has
	// committed by the time it requests this relation lock.
	tx, err := h.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `LOCK TABLE delivery_param_history IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	requestCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	req := httptest.NewRequestWithContext(requestCtx, http.MethodPost, importPath(h.EnvID, "global"), strings.NewReader(`{"items":[{"key":"SAVED","value":"sample"}]}`))
	done := make(chan int, 1)
	go func() {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		done <- w.Code
	}()
	deadline := time.Now().Add(10 * time.Second)
	for {
		var waiting bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pg_locks
 WHERE relation='delivery_param_history'::regclass AND NOT granted AND pg_backend_pid()=ANY(pg_blocking_pids(pid)))`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("history did not wait on the control database")
		}
		time.Sleep(10 * time.Millisecond)
	}
	var saved int
	if err := envDB.QueryRowContext(ctx, `SELECT count(*) FROM delivery_parameter_versions WHERE key_name='SAVED' AND key_value='sample'`).Scan(&saved); err != nil || saved != 1 {
		t.Fatalf("committed values=%d err=%v", saved, err)
	}
	cancel()
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case status := <-done:
		if status != 200 {
			t.Fatalf("unexpected status %d", status)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("history did not finish")
	}
	var history, events int
	if err := h.DB.QueryRowContext(ctx, `SELECT
 (SELECT count(*) FROM delivery_param_history WHERE environment_id=$1 AND param_key='SAVED'),
 (SELECT count(*) FROM audit_env_events WHERE environment_id=$1 AND action='delivery.param.global.import')`, h.EnvID).Scan(&history, &events); err != nil || history != 1 || events != 1 {
		t.Fatalf("after cancel history=%d audits=%d err=%v", history, events, err)
	}
}

func TestParameterHistoryShortWritePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	ctx := t.Context()
	if _, err := h.DB.ExecContext(ctx, `CREATE FUNCTION skip_parameter_change() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN IF NEW.param_key='SKIP_ME' THEN RETURN NULL; END IF; RETURN NEW; END $$;
 CREATE TRIGGER ignore_parameter BEFORE INSERT ON delivery_param_history FOR EACH ROW EXECUTE FUNCTION skip_parameter_change();`); err != nil {
		t.Fatal(err)
	}
	batch := []importItem{paramRow("global", "SAVE_ME", "original", false), paramRow("global", "SKIP_ME", "private-marker", true)}
	// The data committed in the environment. Repeating the same request must
	// not duplicate writes or imply full history was stored.
	for range 2 {
		importBatch(t, h, "global", "history-suppressed", batch, 200)
	}
	var saved, history, events, warnings int
	if err := h.EnvDB().QueryRowContext(ctx, `SELECT count(*) FROM delivery_parameter_versions WHERE key_name IN ('SAVE_ME','SKIP_ME')`).Scan(&saved); err != nil {
		t.Fatal(err)
	}
	if err := h.DB.QueryRowContext(ctx, `SELECT
 (SELECT count(*) FROM delivery_param_history WHERE environment_id=$1 AND param_key IN ('SAVE_ME','SKIP_ME')),
 count(*),count(*) FILTER (WHERE detail @> '{"count":2,"historyRecorded":false}' AND detail::text NOT LIKE '%private-marker%')
 FROM audit_env_events WHERE environment_id=$1 AND action='delivery.param.global.import'`, h.EnvID).Scan(&history, &events, &warnings); err != nil {
		t.Fatal(err)
	}
	if saved != 2 || history != 0 || events != 1 || warnings != 1 {
		t.Fatalf("saved=%d history=%d events=%d warnings=%d", saved, history, events, warnings)
	}
}
