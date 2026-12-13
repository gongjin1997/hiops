package rotate_test

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"

	"hiops/internal/environment/dbconn"
	"hiops/internal/keyring"
	"hiops/internal/keyring/rotate"
	"hiops/internal/testkit"
)

func connectionRing(t *testing.T, active string, keys map[string]string) (string, *keyring.Keyring) {
	t.Helper()
	spec, err := keyring.EncodeSpec(active, keys, "")
	if err != nil {
		t.Fatal("encode temporary keyring")
	}
	ring, err := keyring.ParseSpec(spec)
	if err != nil {
		t.Fatal("parse temporary keyring")
	}
	return spec, ring
}

func randomKey(t *testing.T) string {
	t.Helper()
	var key [32]byte
	if _, err := rand.Read(key[:]); err != nil {
		t.Fatal("random key generation")
	}
	return hex.EncodeToString(key[:])
}

func TestDatabaseConnectionsBefore177Postgres(t *testing.T) {
	db := testkit.Postgres(t)
	_, ring := connectionRing(t, "new", map[string]string{"new": randomKey(t)})
	if r, err := rotate.RotateAll(t.Context(), db, ring, "main", 1); err != nil || r.TotalRotated != 0 {
		t.Fatal("missing optional table broke rotation")
	}
	if v, err := rotate.VerifyAll(t.Context(), db, ring, "main"); err != nil || !v.OK() || v.TotalChecked != 0 {
		t.Fatal("missing optional table broke verification")
	}
}

func TestDatabaseConnectionsResumeAndBindingPostgres(t *testing.T) {
	ctx := t.Context()
	db := testkit.Postgres(t)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatal("fixture write failed")
		}
	}
	exec(`CREATE TABLE env_environments(id text PRIMARY KEY);
 INSERT INTO env_environments VALUES ('east'),('west');` + dbconn.Schema)
	old, newKey := randomKey(t), randomKey(t)
	before, _ := connectionRing(t, "old", map[string]string{"old": old})
	_, both := connectionRing(t, "new", map[string]string{"old": old, "new": newKey})
	after, fresh := connectionRing(t, "new", map[string]string{"new": newKey})
	for _, id := range []string{"a", "b", "c"} {
		env := "east"
		if id == "c" {
			env = "west"
		}
		c := dbconn.Connection{Env: env, ID: id, Name: "private-label-" + id, DBName: "private-db", Revision: 7, Config: dbconn.Config{Username: rand.Text()}}
		sealed, err := c.Seal(before, rand.Text(), nil)
		if err != nil {
			t.Fatal("seal fixture")
		}
		exec(`INSERT INTO env_database_connections(id,env_id,name,dbname,revision,sealed,updated_by,last_test)
 VALUES($1,$2,$3,$4,$5,$6,'operator','{"revision":7,"status":"success"}')`, c.ID, c.Env, c.Name, c.DBName, c.Revision, sealed)
	}
	verify := func(ring *keyring.Keyring, active, legacy, failed int64) {
		t.Helper()
		r, err := rotate.VerifyAll(ctx, db, ring, "main")
		if err != nil || r.TotalChecked != 3 || r.ActiveCount != active || r.LegacyCount != legacy || r.FailedCount != failed || int64(len(r.Failures)) != failed {
			t.Fatalf("unexpected counts checked=%d active=%d old=%d failed=%d", r.TotalChecked, r.ActiveCount, r.LegacyCount, r.FailedCount)
		}
		var found bool
		for _, sc := range r.Stores {
			if sc.Store == "env_database_connections" && sc.Scope == "platform" && sc.Checked == 3 && sc.Active == active && sc.Legacy == legacy {
				found = true
			}
		}
		if !found {
			t.Fatal("missing platform counts")
		}
		body, _ := json.Marshal(r.Failures)
		if strings.Contains(string(body), "private-") || strings.Contains(string(body), old) || strings.Contains(string(body), newKey) {
			t.Fatal("private data in diagnostics")
		}
	}
	verify(both, 0, 3, 0)
	verify(fresh, 0, 0, 3)
	// Moving the second row invalidates authenticated ownership. Rotation
	// must leave its entire batch intact but retain earlier committed work.
	exec("UPDATE env_database_connections SET env_id='west' WHERE id='b'")
	verify(both, 0, 2, 1)
	if _, err := rotate.RotateAll(ctx, db, both, "main", 2); err == nil || strings.Contains(err.Error(), "private-") {
		t.Fatal("expected safe batch failure")
	}
	verify(both, 0, 2, 1)
	if _, err := rotate.RotateAll(ctx, db, both, "main", 1); err == nil {
		t.Fatal("invalid binding was accepted")
	}
	verify(both, 1, 1, 1)
	exec("UPDATE env_database_connections SET env_id='east' WHERE id='b'")
	r, err := rotate.RotateAll(ctx, db, both, "main", 1)
	if err != nil || r.TotalRotated != 2 {
		t.Fatal("must resume with two remaining rows")
	}
	verify(fresh, 3, 0, 0)
	for _, id := range []string{"a", "b", "c"} {
		env := "east"
		if id == "c" {
			env = "west"
		}
		row, err := dbconn.Lookup(ctx, db, after, env, id, "")
		if err != nil || row.Revision != 7 || row.LastTest == nil || row.LastTest.Status != "success" || row.Config.Username == "" {
			t.Fatal("post-rotation lookup or metadata failed")
		}
		if _, err := dbconn.Lookup(ctx, db, before, env, id, ""); err == nil {
			t.Fatal("old key still sufficient")
		}
	}
	if _, err := dbconn.Lookup(ctx, db, after, "west", "a", ""); err != sql.ErrNoRows {
		t.Fatal("cross-environment lookup")
	}
	if r, err := rotate.RotateAll(ctx, db, fresh, "main", 1); err != nil || r.TotalRotated != 0 {
		t.Fatal("rerun must be empty")
	}
	// An active header alone is not proof of an authentic record.
	exec("UPDATE env_database_connections SET revision=8 WHERE id='c'")
	verify(fresh, 2, 0, 1)
	t.Log("3 records in 2 environments; failed batch rolled back; committed 1, resumed 2, repeated 0; 3 readable with new key only; modified active binding reported")
}
