package rotate_test

import (
	"encoding/base64"
	"testing"

	"hiops/internal/keyring"
	"hiops/internal/keyring/rotate"
	"hiops/internal/testkit"
)

// TestTextCredentialStoresRotatePostgres checks F-11: execution account secrets, site
// parameters, delivery parameter snapshots and CMDB system accounts are re-sealed with the
// active key and verified, so retiring the old key does not leave them unreadable.
func TestTextCredentialStoresRotatePostgres(t *testing.T) {
	ctx := t.Context()
	db := testkit.Postgres(t)
	if _, err := db.ExecContext(ctx, `
CREATE TABLE ops_execution_accounts(id text PRIMARY KEY, env_id text NOT NULL, secret_enc text NOT NULL DEFAULT '');
CREATE TABLE delivery_site_param_values(id text PRIMARY KEY, env_id text NOT NULL, product text NOT NULL, param_key text NOT NULL,
 value_text text NOT NULL DEFAULT '', sensitive boolean NOT NULL DEFAULT false);
CREATE TABLE delivery_v2_param_snapshots(id text PRIMARY KEY, values_enc text NOT NULL);
CREATE TABLE cmdb_accounts(id text PRIMARY KEY, payload jsonb NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	old, newKey := randomKey(t), randomKey(t)
	before, _ := connectionRing(t, "old", map[string]string{"old": old})
	_, both := connectionRing(t, "new", map[string]string{"old": old, "new": newKey})
	after, fresh := connectionRing(t, "new", map[string]string{"new": newKey})
	seal := func(owner, value string) string {
		raw, err := keyring.SealCredential(before, owner, value)
		if err != nil {
			t.Fatal(err)
		}
		return base64.StdEncoding.EncodeToString(raw)
	}
	type fixture struct{ store, read, owner, plain string }
	fixtures := []fixture{
		{"ops_execution_accounts", `SELECT substr(secret_enc,8) FROM ops_execution_accounts WHERE id='acc1'`, "ops_account:main:acc1", "acc-secret"},
		{"delivery_site_param_values", `SELECT substr(value_text,8) FROM delivery_site_param_values WHERE id='p1'`, "main:prod:DB_PASSWORD", "db-secret"},
		{"delivery_v2_param_snapshots", `SELECT substr(values_enc,8) FROM delivery_v2_param_snapshots WHERE id='snap1'`, "delivery_param_snapshot:snap1", `{"K":"v"}`},
		{"cmdb_accounts", `SELECT payload->>'credentialSealed' FROM cmdb_accounts WHERE id='cm1'`, "cmdb_account/main/cm1", "cmdb-secret"},
	}
	for i, q := range []string{
		`INSERT INTO ops_execution_accounts VALUES ('acc1','main','sealed:'||$1), ('acc2','main','')`,
		`INSERT INTO delivery_site_param_values VALUES ('p1','main','prod','DB_PASSWORD','sealed:'||$1,true), ('p2','main','prod','PORT','8080',false)`,
		`INSERT INTO delivery_v2_param_snapshots VALUES ('snap1','sealed:'||$1)`,
		`INSERT INTO cmdb_accounts VALUES ('cm1', jsonb_build_object('username','root','credentialSealed',$1::text)), ('cm2','{"username":"app"}')`,
	} {
		if _, err := db.ExecContext(ctx, q, seal(fixtures[i].owner, fixtures[i].plain)); err != nil {
			t.Fatal(err)
		}
	}

	// Before rotation the new key alone cannot open them, and verification says so.
	if v, err := rotate.VerifyAll(ctx, db, fresh, "main"); err != nil || v.FailedCount != int64(len(fixtures)) {
		t.Fatalf("verification before rotation: err=%v failed=%d", err, v.FailedCount)
	}
	r, err := rotate.RotateAll(ctx, db, both, "main", 1)
	if err != nil {
		t.Fatal(err)
	}
	rotated := map[string]int64{}
	for _, sc := range r.Stores {
		rotated[sc.Store] += sc.Rotated
	}
	for _, f := range fixtures {
		if rotated[f.store] != 1 {
			t.Fatalf("%s rotated %d rows, want 1", f.store, rotated[f.store])
		}
		var b64 string
		if err := db.QueryRowContext(ctx, f.read).Scan(&b64); err != nil {
			t.Fatal(err)
		}
		raw, err := base64.StdEncoding.DecodeString(b64)
		if err != nil {
			t.Fatalf("%s: stored value is no longer base64", f.store)
		}
		if got, err := keyring.OpenCredential(after, f.owner, raw); err != nil || got != f.plain {
			t.Fatalf("%s does not open with the new key alone", f.store)
		}
	}
	if v, err := rotate.VerifyAll(ctx, db, fresh, "main"); err != nil || !v.OK() || v.LegacyCount != 0 {
		t.Fatalf("verification after rotation: err=%v report=%+v", err, v)
	}
	// A second run changes nothing.
	if r, err := rotate.RotateAll(ctx, db, both, "main", 1); err != nil || r.TotalRotated != 0 {
		t.Fatalf("second rotation: err=%v rotated=%d", err, r.TotalRotated)
	}
}
