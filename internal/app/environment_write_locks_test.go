package app

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"hiops/internal/httpx"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"
)

func TestLegacyEnvironmentWriteLockIsolation(t *testing.T) {
	s, h := projectionServer(t, Options{})
	a := loginProjectionUser(t, h, "admin")
	b := loginProjectionUser(t, h, "admin")
	alpha := createProjectionEnvironment(t, h, a, "写锁验收甲")
	beta := createProjectionEnvironment(t, h, a, "写锁验收乙")
	selectEnvironment := func(cookie *http.Cookie, id string) {
		identityRequest(t, h, "POST", testNativeAPI+"/session/environment", httpx.PortalInput{"environmentId": id}, cookie, 200, nil)
	}
	selectEnvironment(a, alpha)
	selectEnvironment(b, beta)
	for _, id := range []string{alpha, beta} {
		if _, err := s.legacyEnvironment(t.Context(), id); err != nil {
			t.Fatal(err)
		}
	}
	alphaSchema, betaSchema := projectionSchema(t, s, alpha), projectionSchema(t, s, beta)
	global := os.Getenv("HIOPS_TEST_EXPECT_GLOBAL_WRITE_LOCK") == "1"
	for _, domain := range []struct {
		name, table, path, filter string
		oldKey                    int64
		body                      func(string) httpx.PortalInput
		ok                        func(httpx.PortalInput) bool
	}{
		{"configcenter", "config_master_data", httpx.LegacyPrefix + "/config/api/metasource/save",
			"payload->>'sourceName'", 785821901659,
			func(name string) httpx.PortalInput {
				return httpx.PortalInput{"sourceName": name, "sourceType": "enterprise", "sourceObj": httpx.PortalInput{"data": name}, "parentId": "default", "parentCode": "default", "isUsed": "yes"}
			}, func(out httpx.PortalInput) bool { return out["code"] == "200" }},
		{"runtime", "gateway_rules", httpx.LegacyPrefix + "/runtime/routerManage/save",
			"name", 785821901662,
			func(name string) httpx.PortalInput {
				return httpx.PortalInput{"name": name, "domainName": "fixture.invalid", "urlType": "https://", "isDefault": false}
			}, func(out httpx.PortalInput) bool { return out["status"] == float64(200) }},
	} {
		t.Run(domain.name, func(t *testing.T) {
			ctx := t.Context()
			const gateKey int64 = 301091194
			table := alphaSchema + "." + domain.table
			fn := alphaSchema + ".hold_environment_write"
			_, err := s.DB.ExecContext(ctx, fmt.Sprintf(`CREATE OR REPLACE FUNCTION %s() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN PERFORM pg_advisory_xact_lock(%d); RETURN NEW; END $$
 ; CREATE TRIGGER scoped_write_gate BEFORE INSERT ON %s FOR EACH ROW EXECUTE FUNCTION %s()`, fn, gateKey, table, fn))
			if err != nil {
				t.Fatal(err)
			}
			defer s.DB.ExecContext(ctx, "DROP TRIGGER scoped_write_gate ON "+table)

			lock := func(key int64) *sql.Tx {
				t.Helper()
				tx, err := s.DB.BeginTx(ctx, nil)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = tx.Rollback() })
				if _, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock($1)", key); err != nil {
					t.Fatal(err)
				}
				return tx
			}
			write := func(cookie *http.Cookie, name string) <-chan httpx.PortalInput {
				out := make(chan httpx.PortalInput, 1)
				go func() {
					raw, _ := json.Marshal(domain.body(name))
					req := httptest.NewRequest(http.MethodPost, domain.path, bytes.NewReader(raw))
					req.Header.Set("Content-Type", "application/json")
					req.AddCookie(cookie)
					rec := httptest.NewRecorder()
					h.ServeHTTP(rec, req)
					var result httpx.PortalInput
					if err := json.Unmarshal(rec.Body.Bytes(), &result); rec.Code != 200 || err != nil {
						t.Errorf("HTTP write returned status %d and error %v", rec.Code, err)
					}
					out <- result
				}()
				return out
			}
			expect := func(out <-chan httpx.PortalInput, ok bool) {
				t.Helper()
				select {
				case result := <-out:
					if domain.ok(result) != ok {
						t.Fatalf("unexpected business reply: %v", result)
					}
				case <-time.After(4 * time.Second):
					t.Fatal("HTTP write did not finish")
				}
			}
			wait := func(key int64, minimum int) {
				t.Helper()
				until := time.Now().Add(3 * time.Second)
				for time.Now().Before(until) {
					var count int
					err := s.DB.QueryRowContext(ctx, `SELECT count(*) FROM pg_locks WHERE locktype='advisory'
 AND database=(SELECT oid FROM pg_database WHERE datname=current_database())
 AND classid=((($1::bigint >> 32) & 4294967295)::oid)
 AND objid=(($1::bigint & 4294967295)::oid) AND objsubid=1 AND NOT granted`, key).Scan(&count)
					if err != nil {
						t.Fatal(err)
					}
					if count >= minimum {
						return
					}
					time.Sleep(10 * time.Millisecond)
				}
				t.Fatal("expected database lock wait did not appear")
			}
			gate := lock(gateKey)
			defer gate.Rollback()
			const same = "same-name"
			first := write(a, same)
			select {
			case reply := <-first:
				t.Fatalf("first HTTP write returned before its database trigger: %#v", reply)
			case <-time.After(120 * time.Millisecond):
			}
			wait(gateKey, 1)
			started := time.Now()
			other := write(b, same)
			if global {
				wait(domain.oldKey, 1)
				t.Log("different-environment HTTP write blocked on old global key")
			} else {
				expect(other, true)
				t.Logf("different-environment HTTP write finished while alpha remained blocked (%s)", time.Since(started))
			}
			second := write(a, same)
			if global {
				wait(domain.oldKey, 2)
			} else {
				until := time.Now().Add(3 * time.Second)
				for {
					var queued bool
					err := s.DB.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_locks w JOIN pg_locks h
 ON (w.database,w.classid,w.objid,w.objsubid)=(h.database,h.classid,h.objid,h.objsubid)
 WHERE w.locktype='advisory' AND NOT w.granted AND h.granted AND h.mode='ExclusiveLock'
 AND w.database=(SELECT oid FROM pg_database WHERE datname=current_database())
 AND w.objsubid=2 AND w.classid=$1::oid)`, domain.oldKey%1000).Scan(&queued)
					if err != nil {
						t.Fatal(err)
					}
					if queued {
						break
					}
					if time.Now().After(until) {
						t.Fatal("same-environment write did not wait on the scoped key")
					}
					time.Sleep(10 * time.Millisecond)
				}
			}
			var oldCanProceed bool
			probe, err := s.DB.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer probe.Rollback()
			if err := probe.QueryRowContext(ctx, "SELECT pg_try_advisory_xact_lock($1)", domain.oldKey).Scan(&oldCanProceed); err != nil || oldCanProceed {
				t.Fatalf("old exclusive writer could bypass the in-flight write: %t %v", oldCanProceed, err)
			}
			if err := gate.Commit(); err != nil {
				t.Fatal(err)
			}
			expect(first, true)
			expect(second, false)
			if global {
				expect(other, true)
			}
			for _, schema := range []string{alphaSchema, betaSchema} {
				var rows int
				query := fmt.Sprintf("SELECT count(*) FROM %s.%s WHERE %s=$1", schema, domain.table, domain.filter)
				if err := s.DB.QueryRowContext(ctx, query, same).Scan(&rows); err != nil || rows != 1 {
					t.Fatalf("same-name fixture did not remain independent: %d %v", rows, err)
				}
			}

			old := lock(domain.oldKey)
			defer old.Rollback()
			fromAlpha, fromBeta := write(a, "after-old"), write(b, "after-old")
			wait(domain.oldKey, 2)
			if err := old.Commit(); err != nil {
				t.Fatal(err)
			}
			expect(fromAlpha, true)
			expect(fromBeta, true)
			t.Log("same-environment duplicate rejected; old exclusive key blocks both and is blocked by a new write")
		})
	}
}
