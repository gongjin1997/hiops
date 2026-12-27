package definition_test

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"hiops/internal/testkit/assettest"

	"github.com/lib/pq"

	"hiops/internal/cmdb/catalog"
	"hiops/internal/cmdb/definition"
	"hiops/internal/httpx"
	"hiops/internal/testkit"
	"hiops/internal/testkit/sampleproduct"
)

func modelDeletePath(env, id string) string {
	return "/api/v1/environments/" + url.PathEscape(env) + "/cmdb/models/" + url.PathEscape(id)
}

func seedDeleteModel(t *testing.T, db *sql.DB, id string, fields map[string]any) {
	t.Helper()
	raw, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.ExecContext(t.Context(), `INSERT INTO cmdb_models(id,payload)
 VALUES($1,jsonb_build_object('id',$1::text,'uniqueId',$1::text,'name','private-marker') || $2::jsonb)`, id, string(raw))
	if err != nil {
		t.Fatal(err)
	}
}

func modelDeleteState(t *testing.T, h *sampleproduct.ClusterHarness, id string) (string, int, string) {
	t.Helper()
	var row, actor string
	var successes int
	if err := h.EnvDB().QueryRowContext(t.Context(), `SELECT coalesce((SELECT to_jsonb(m)::text FROM cmdb_models m WHERE id=$1),'')`, id).Scan(&row); err != nil {
		t.Fatal(err)
	}
	if err := h.DB.QueryRowContext(t.Context(), `SELECT count(*),coalesce(max(actor_id),'') FROM audit_env_events
 WHERE environment_id=$1 AND action='cmdb.model.delete' AND resource_type='cmdb' AND resource_id=$2 AND outcome='success'`, h.EnvID, id).Scan(&successes, &actor); err != nil {
		t.Fatal(err)
	}
	return row, successes, actor
}

func requireDeleteResponse(t *testing.T, id string, status int, raw []byte) {
	t.Helper()
	var reply struct {
		ID      string `json:"id"`
		Deleted bool   `json:"deleted"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if status != 200 || dec.Decode(&reply) != nil || !reply.Deleted || reply.ID != id {
		t.Fatalf("unexpected DELETE success response for %q: HTTP %d", id, status)
	}
}

func TestModelDeleteOwnershipPG16(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	app, env := h.EnvServer().LegacyAppID(), h.EnvID
	db := h.EnvDB()
	status, missing := assettest.JSON(t, h, "DELETE", modelDeletePath(env, "absent"), nil)
	var envelope httpx.ErrorEnvelope
	if status != 404 || json.Unmarshal(missing, &envelope) != nil || envelope.Error.Code != httpx.ErrCodeNotFound {
		t.Fatal("expected generic missing model")
	}
	cases := []struct {
		name  string
		doc   map[string]any
		allow bool
	}{
		{"legacy", map[string]any{}, true},
		{"empty", map[string]any{"appid": "", "appId": "", "envId": "", "environmentId": "", "projectId": "", "scope": ""}, true},
		{"null", map[string]any{"appid": nil, "appId": nil, "envId": nil, "environmentId": nil, "projectId": nil, "scope": nil}, true},
		{"legacy-local", map[string]any{"appId": app, "scope": "1"}, true},
		{"positive", map[string]any{"scope": 2}, true},
		{"local", map[string]any{"appid": app, "appId": app, "envId": env, "environmentId": env, "projectId": env, "scope": json.RawMessage("1.0")}, true},
		{"system", map[string]any{"appid": "cmdb_system"}, false},
		{"system-alias", map[string]any{"appId": "cmdb_system"}, false},
		{"builtin-code", map[string]any{"uniqueId": "m_host"}, false},
		{"conflict-app", map[string]any{"appid": app, "appId": "elsewhere"}, false},
		{"conflict-lower", map[string]any{"appId": app, "appid": "elsewhere"}, false},
		{"conflict-env", map[string]any{"envId": env, "projectId": env, "environmentId": "elsewhere"}, false},
		{"conflict-project", map[string]any{"envId": env, "projectId": "elsewhere"}, false},
		{"foreign-env", map[string]any{"envId": "elsewhere"}, false},
		{"space", map[string]any{"appid": " "}, false},
	}
	check := func(t *testing.T, id string, doc map[string]any, allow bool) {
		t.Helper()
		if doc != nil {
			seedDeleteModel(t, db, id, doc)
		}
		before, n, _ := modelDeleteState(t, h, id)
		if before == "" || n != 0 {
			t.Fatal("invalid fixture")
		}
		status, body := assettest.JSON(t, h, "DELETE", modelDeletePath(env, id), nil)
		after, n, _ := modelDeleteState(t, h, id)
		if allow {
			requireDeleteResponse(t, id, status, body)
			if after != "" || n != 1 {
				t.Fatalf("%s: expected one deletion and success audit", id)
			}
		} else if status != 404 || !bytes.Equal(body, missing) || before != after || n != 0 {
			t.Fatalf("%s: protected row status=%d unchanged=%t success audits=%d", id, status, before == after, n)
		}
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) { check(t, tc.name, tc.doc, tc.allow) })
	}
	for _, key := range []string{"appid", "appId", "envId", "environmentId", "projectId"} {
		for n, v := range []any{true, 12, []string{app}, map[string]string{"id": env}} {
			name := fmt.Sprintf("bad-%s-%d", key, n)
			t.Run(name, func(t *testing.T) { check(t, name, map[string]any{key: v}, false) })
		}
	}
	for n, v := range []any{"0", 0, json.RawMessage("-0.0"), json.RawMessage("0.00"), "0.0", "unknown", false, []int{1}, map[string]int{"n": 1}, 1.5, -1} {
		name := fmt.Sprintf("bad-scope-%d", n)
		t.Run(name, func(t *testing.T) { check(t, name, map[string]any{"scope": v}, false) })
	}
	var builtIn string
	if err := db.QueryRowContext(t.Context(), `SELECT id FROM cmdb_models WHERE payload->>'appid'='cmdb_system' AND payload->>'uniqueId'='m_host'`).Scan(&builtIn); err != nil {
		t.Fatal(err)
	}
	t.Run("seeded-system", func(t *testing.T) { check(t, builtIn, nil, false) })
	t.Log("seeded built-in, both application aliases, three environment aliases, malformed fields, legacy and local controls")
}

func TestModelDeletePermissionsAndRetryPG16(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	other := *h
	other.EnvID = assettest.Environment(t, h, "delete-other")
	const id = "same-id"
	for _, env := range []*sampleproduct.ClusterHarness{h, &other} {
		seedDeleteModel(t, env.EnvDB(), id, map[string]any{})
		env.API("PUT", modelDeletePath(env.EnvID, id), map[string]string{"code": "local-model", "name": "同编号模型"}, 200, nil)
	}
	first, _, _ := modelDeleteState(t, h, id)
	second, _, _ := modelDeleteState(t, &other, id)
	guest := *h
	guest.AdminCookie, guest.CSRFCookie = nil, nil
	path := modelDeletePath(h.EnvID, id)
	if code, _ := assettest.JSON(t, &guest, "DELETE", path, nil); code != 401 {
		t.Fatalf("anonymous status %d", code)
	}
	member, uid := assettest.Login(t, h, "model-delete")
	role := "/api/v1/system/environments/" + h.EnvID + "/members/" + uid
	grant := func(level string) { h.API("PUT", role, map[string]string{"level": level}, 200, nil) }
	for _, level := range []string{"read", "operate"} {
		grant(level)
		if code, _ := assettest.JSON(t, member, "DELETE", path, nil); code != 403 {
			t.Fatalf("%s status %d", level, code)
		}
	}
	grant("manage")
	if code, _ := assettest.JSON(t, member, "DELETE", modelDeletePath(other.EnvID, id), nil); code != 404 {
		t.Fatalf("unbound status %d", code)
	}
	h.API("DELETE", role, nil, 200, nil)
	if code, _ := assettest.JSON(t, member, "DELETE", path, nil); code != 404 {
		t.Fatalf("revoked status %d", code)
	}
	if row, n, _ := modelDeleteState(t, h, id); row != first || n != 0 {
		t.Fatal("denied request changed the local model or audit")
	}
	grant("manage")
	code, body := assettest.Raw(t, member, "DELETE", path, nil, map[string]string{"X-Project-Id": other.EnvID, "X-User-Id": "forged"})
	requireDeleteResponse(t, id, code, body)
	if code, _ = assettest.JSON(t, member, "DELETE", path, nil); code != 404 {
		t.Fatal("retry should see a missing row")
	}
	if row, n, actor := modelDeleteState(t, h, id); row != "" || n != 1 || actor != uid {
		t.Fatal("unexpected audit after retry")
	}
	if row, n, _ := modelDeleteState(t, &other, id); row != second || n != 0 {
		t.Fatal("same ID in another environment was touched")
	}
	t.Log("anonymous 401, read/operate 403, unbound/revoked 404, manage 200, retry 404, one actor-bound audit, other environment unchanged")
}

func TestModelDeleteContentionPG16(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	db := h.EnvDB()
	type result struct {
		status int
		raw    []byte
		err    error
	}
	for _, changeOwner := range []bool{true, false} {
		t.Run(fmt.Sprintf("transfer=%t", changeOwner), func(t *testing.T) {
			id := "contended-" + fmt.Sprint(changeOwner)
			seedDeleteModel(t, db, id, map[string]any{"appid": h.EnvServer().LegacyAppID()})
			ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
			defer cancel()
			tx, err := db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			// Hold the row until we observe the DELETE itself waiting on the lock.
			workers := 2
			if changeOwner {
				workers = 1
				_, err = tx.ExecContext(ctx, `UPDATE cmdb_models SET payload=payload||'{"appId":"foreign"}'::jsonb WHERE id=$1`, id)
			} else {
				_, err = tx.ExecContext(ctx, `SELECT id FROM cmdb_models WHERE id=$1 FOR UPDATE`, id)
			}
			if err != nil {
				t.Fatal(err)
			}
			path := modelDeletePath(h.EnvID, id)
			done := make(chan result, workers)
			for range workers {
				req, err := http.NewRequestWithContext(ctx, "DELETE", h.HTTP.URL+path, nil)
				if err != nil {
					t.Fatal(err)
				}
				req.AddCookie(h.AdminCookie)
				req.AddCookie(h.CSRFCookie)
				req.Header.Set("X-CSRF-Token", h.CSRFCookie.Value)
				go func() {
					resp, e := h.HTTP.Client().Do(req)
					if e != nil {
						done <- result{err: e}
						return
					}
					defer resp.Body.Close()
					raw, e := io.ReadAll(resp.Body)
					done <- result{resp.StatusCode, raw, e}
				}()
			}
			for {
				var waiting int
				if err = h.DB.QueryRowContext(ctx, `SELECT count(*) FROM pg_stat_activity WHERE datname=current_database()
 AND pid<>pg_backend_pid() AND wait_event_type='Lock' AND query ILIKE '%DELETE FROM cmdb_models%'`).Scan(&waiting); err != nil {
					t.Fatal(err)
				}
				if waiting == workers {
					break
				}
				select {
				case r := <-done:
					t.Fatalf("request ended before lock release: %d %v", r.status, r.err)
				case <-ctx.Done():
					t.Fatal("missing lock wait")
				case <-time.After(15 * time.Millisecond):
				}
			}
			if err = tx.Commit(); err != nil {
				t.Fatal(err)
			}
			successes := 0
			for range workers {
				r := <-done
				if r.err != nil {
					t.Fatal(r.err)
				}
				switch r.status {
				case 200:
					requireDeleteResponse(t, id, r.status, r.raw)
					successes++
				case 404:
				default:
					t.Fatalf("unexpected status %d", r.status)
				}
			}
			if code, _ := assettest.JSON(t, h, "DELETE", path, nil); code != 404 {
				t.Fatal("retry not rejected")
			}
			row, n, _ := modelDeleteState(t, h, id)
			if n != successes || successes != workers-1 || changeOwner != (row != "") {
				t.Fatalf("successes=%d audits=%d row present=%t", successes, n, row != "")
			}
			t.Logf("blocked DELETEs=%d changed_owner=%t HTTP 200=%d success audits=%d retry=404", workers, changeOwner, successes, n)
		})
	}
}

// Wrap the real PostgreSQL driver so a failed RowsAffected happens after the
// statement reached the database. The transaction must roll it back.
type modelDeleteConnector struct{ driver.Connector }
type modelDeleteConn struct{ driver.Conn }
type modelDeleteResult struct{ driver.Result }

func (c modelDeleteConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return modelDeleteConn{conn}, nil
}

func (c modelDeleteConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	result, err := c.Conn.(driver.ExecerContext).ExecContext(ctx, query, args)
	if err != nil {
		return nil, err
	}
	return modelDeleteResult{result}, nil
}

func (modelDeleteResult) RowsAffected() (int64, error) { return 1, errors.New("private-marker") }

func TestModelDeleteReadFailuresPG16(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	dsn := testkit.PostgresDSN(t)
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// 审计和改动写在同一个事务里，所以这个库也要有审计表。
	if _, err = db.Exec(`CREATE TABLE cmdb_models(id text PRIMARY KEY,payload jsonb NOT NULL);
 CREATE TABLE audit_env_events(id bigserial,environment_id text,occurred_at timestamptz,actor_type text,actor_id text,actor_name text,action text,resource_type text,
 resource_id text,outcome text,source_ip text,request_id text,detail jsonb,signature text,sign_algorithm text,sign_key_id text,legacy_ref text)`); err != nil {
		t.Fatal(err)
	}
	seedDeleteModel(t, db, "target", map[string]any{"appid": "123", "envId": h.EnvID})
	connector, err := pq.NewConnector(dsn)
	if err != nil {
		t.Fatal(err)
	}
	faulty := sql.OpenDB(modelDeleteConnector{connector})
	defer faulty.Close()
	run := func(target *sql.DB, app string, openErr error, id string, want int) {
		t.Helper()
		mux := http.NewServeMux()
		definition.API{API: catalog.API{
			Routes: httpx.NewRouteRegistry(nil),
			ProjectAuth: func(w http.ResponseWriter, r *http.Request, role string) (httpx.Actor, bool) {
				if role != "operator" {
					t.Fatal("authorization changed")
				}
				return httpx.Actor{ID: "actor", Username: "synthetic", SubjectType: "user"}, true
			},
			OpenEnvDB: func(_ context.Context, env string) (*sql.DB, string, error) {
				if env != h.EnvID {
					t.Fatal("wrong environment")
				}
				return target, app, openErr
			},
		}}.Register(mux)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("DELETE", modelDeletePath(h.EnvID, id), nil))
		if w.Code != want {
			t.Fatalf("DELETE status=%d want=%d", w.Code, want)
		}
		if want == 200 {
			requireDeleteResponse(t, id, w.Code, w.Body.Bytes())
			return
		}
		var body httpx.ErrorEnvelope
		if json.Unmarshal(w.Body.Bytes(), &body) != nil || body.Error.Code != httpx.DefaultErrorCode(want) {
			t.Fatal("expected generic error")
		}
		for _, leak := range []string{"private-marker", "cmdb_models", "pq:", "SQLSTATE", "deleted"} {
			if strings.Contains(w.Body.String(), leak) {
				t.Fatal("failure leaked database detail")
			}
		}
	}
	run(nil, "", errors.New("private-marker"), "target", 500)
	run(faulty, "123", nil, "target", 500)
	var n int
	if err = db.QueryRow("SELECT count(*) FROM cmdb_models WHERE id='target'").Scan(&n); err != nil || n != 1 {
		t.Fatal("RowsAffected error did not roll back", err)
	}
	run(db, "", nil, "target", 404)
	run(db, "cmdb_system", nil, "target", 404)
	seedDeleteModel(t, db, "number", map[string]any{"appid": 123, "envId": h.EnvID})
	run(db, "123", nil, "number", 404)
	// A deferred trigger makes the DELETE affect a row but rejects its commit.
	seedDeleteModel(t, db, "deferred", map[string]any{"appId": "123"})
	if _, err = db.Exec(`CREATE FUNCTION reject_model_delete() RETURNS trigger LANGUAGE plpgsql AS $delete_probe$
 BEGIN RAISE EXCEPTION 'private-marker'; END; $delete_probe$;
 CREATE CONSTRAINT TRIGGER reject_model_delete AFTER DELETE ON cmdb_models
 DEFERRABLE INITIALLY DEFERRED FOR EACH ROW WHEN (OLD.id='deferred') EXECUTE FUNCTION reject_model_delete()`); err != nil {
		t.Fatal(err)
	}
	run(db, "123", nil, "deferred", 500)
	if err = db.QueryRow("SELECT count(*) FROM cmdb_models").Scan(&n); err != nil || n != 3 {
		t.Fatal("error path changed a row", err)
	}
	run(db, "123", nil, "target", 200)
	if _, err = db.Exec("ALTER TABLE cmdb_models RENAME TO hidden_models"); err != nil {
		t.Fatal(err)
	}
	run(db, "123", nil, "number", 500)
	var total, actual int
	if err = db.QueryRowContext(t.Context(), `SELECT count(*),count(*) FILTER (WHERE resource_id='target' AND actor_id='actor')
 FROM audit_env_events WHERE environment_id=$1 AND action='cmdb.model.delete' AND outcome='success'`, h.EnvID).Scan(&total, &actual); err != nil || total != 1 || actual != 1 {
		t.Fatal("only the confirmed delete may be audited as successful", err)
	}
	t.Log("open, execution, RowsAffected and deferred commit errors sanitized; failures rolled back, only the successful deletion audited")
}
