package keyring_test

import (
	"crypto/aes"
	"crypto/cipher"
	"database/sql"
	"encoding/hex"
	"errors"
	"strings"
	"testing"

	"hiops/examples/keyring"
	"hiops/internal/testkit"
)

var (
	key1   = strings.Repeat("11", 32)
	key2   = strings.Repeat("22", 32)
	legacy = strings.Repeat("33", 32)
)

func mustNew(t *testing.T, active string, keys map[string]string, legacyID string) *keyring.Keyring {
	t.Helper()
	k, err := keyring.New(active, keys, legacyID)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// sealLegacy seals a value the way objectstore.SealCredential does today:
// no header, the owner as authenticated data.
func sealLegacy(t *testing.T, hexKey, owner, value string) []byte {
	t.Helper()
	raw, _ := hex.DecodeString(hexKey)
	block, err := aes.NewCipher(raw)
	if err != nil {
		t.Fatal(err)
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		t.Fatal(err)
	}
	return aead.Seal(nil, nil, []byte(value), []byte(owner))
}

func TestKeyIsMandatory(t *testing.T) {
	if _, err := keyring.New("", nil, ""); !errors.Is(err, keyring.ErrNoKey) || !strings.Contains(err.Error(), "credential_key_file") {
		t.Fatalf("New without a key = %v, want ErrNoKey naming the setting", err)
	}
	for name, try := range map[string]func() error{
		"active key missing": func() error { _, err := keyring.New("k2", map[string]string{"k1": key1}, ""); return err },
		"short key":          func() error { _, err := keyring.New("k1", map[string]string{"k1": "abcd"}, ""); return err },
		"bad key id":         func() error { _, err := keyring.New("K 1", map[string]string{"K 1": key1}, ""); return err },
		"legacy key missing": func() error { _, err := keyring.New("k1", map[string]string{"k1": key1}, "old"); return err },
	} {
		if err := try(); err == nil {
			t.Errorf("%s: New succeeded", name)
		}
	}
	_, err := keyring.New("k1", map[string]string{"k1": "zz" + key1[2:]}, "")
	if err == nil || strings.Contains(err.Error(), key1[2:10]) {
		t.Errorf("bad key error %v must not echo key material", err)
	}
}

func TestSealCarriesKeyIDAndOwner(t *testing.T) {
	k1 := mustNew(t, "k1", map[string]string{"k1": key1}, "")
	sealed := k1.Seal("object_stores:42:secret_key", []byte("s3cret"))
	if got, err := k1.Open("object_stores:42:secret_key", sealed); err != nil || string(got) != "s3cret" {
		t.Fatalf("Open = %q, %v", got, err)
	}
	if _, err := k1.Open("object_stores:43:secret_key", sealed); err == nil {
		t.Fatal("a value copied to another row opened")
	}
	tampered := append([]byte(nil), sealed...)
	tampered[len(tampered)-1] ^= 1
	if _, err := k1.Open("object_stores:42:secret_key", tampered); !errors.Is(err, keyring.ErrOpen) {
		t.Fatalf("tampered value: %v, want ErrOpen", err)
	}
	// The key id is authenticated: a value relabelled with another id does
	// not open, even when both ids hold the same key material.
	aliased := mustNew(t, "k1", map[string]string{"k1": key1, "k1b": key1}, "")
	relabelled := append(keyring.Header("k1b"), sealed[len(keyring.Header("k1")):]...)
	if _, err := aliased.Open("object_stores:42:secret_key", relabelled); err == nil {
		t.Fatal("relabelled value opened")
	}
	// After the old key is removed, its values report the missing key.
	k2 := mustNew(t, "k2", map[string]string{"k2": key2}, "")
	if _, err := k2.Open("object_stores:42:secret_key", sealed); !errors.Is(err, keyring.ErrUnknownKey) {
		t.Fatalf("value of a removed key: %v, want ErrUnknownKey", err)
	}
}

func TestLegacyValuesOpen(t *testing.T) {
	k := mustNew(t, "k1", map[string]string{"k1": key1, "legacy": legacy}, "legacy")
	old := sealLegacy(t, legacy, "sso:1:client_secret", "from-before")
	if got, err := k.Open("sso:1:client_secret", old); err != nil || string(got) != "from-before" {
		t.Fatalf("legacy Open = %q, %v", got, err)
	}
}

func insert(t *testing.T, db *sql.DB, owner string, sealed []byte) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO credentials (owner, sealed) VALUES ($1, $2)`, owner, sealed); err != nil {
		t.Fatal(err)
	}
}

func TestRotateRewrapsEverythingAndResumes(t *testing.T) {
	db := testkit.Postgres(t)
	ctx := t.Context()
	if _, err := db.Exec(keyring.Schema); err != nil {
		t.Fatal(err)
	}
	before := mustNew(t, "k1", map[string]string{"k1": key1, "legacy": legacy}, "legacy")
	want := map[string]string{}
	for i, owner := range []string{"object_stores:1:secret", "api_rules:2:token", "webhooks:3:secret", "nodes:4:signing_key", "sso:5:client_secret"} {
		value := "value-" + owner
		want[owner] = value
		if i < 2 {
			insert(t, db, owner, sealLegacy(t, legacy, owner, value))
		} else {
			insert(t, db, owner, before.Seal(owner, []byte(value)))
		}
	}

	during := mustNew(t, "k2", map[string]string{"k1": key1, "k2": key2, "legacy": legacy}, "legacy")
	if n, err := keyring.RotateBatch(ctx, db, during, 2); err != nil || n != 2 {
		t.Fatalf("first batch = %d, %v", n, err)
	}
	// Interrupted here; running again picks up the rest.
	if n, err := keyring.Rotate(ctx, db, during, 2); err != nil || n != 3 {
		t.Fatalf("resumed rotation = %d, %v; want the remaining 3", n, err)
	}
	if n, err := keyring.Rotate(ctx, db, during, 2); err != nil || n != 0 {
		t.Fatalf("rotation after completion = %d, %v; want nothing left", n, err)
	}

	after := mustNew(t, "k2", map[string]string{"k2": key2}, "")
	rows, err := db.Query(`SELECT owner, sealed FROM credentials`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	seen := 0
	for rows.Next() {
		var owner string
		var sealed []byte
		if err := rows.Scan(&owner, &sealed); err != nil {
			t.Fatal(err)
		}
		if got, err := after.Open(owner, sealed); err != nil || string(got) != want[owner] {
			t.Errorf("%s with only the new key: %q, %v", owner, got, err)
		}
		seen++
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if seen != len(want) {
		t.Fatalf("saw %d rows, want %d", seen, len(want))
	}
}

func TestRotateStopsAtValuesItCannotOpen(t *testing.T) {
	db := testkit.Postgres(t)
	if _, err := db.Exec(keyring.Schema); err != nil {
		t.Fatal(err)
	}
	stranger := mustNew(t, "other", map[string]string{"other": legacy}, "")
	insert(t, db, "webhooks:9:secret", stranger.Seal("webhooks:9:secret", []byte("x")))
	k := mustNew(t, "k2", map[string]string{"k2": key2}, "")
	if _, err := keyring.Rotate(t.Context(), db, k, 10); err == nil || !strings.Contains(err.Error(), "webhooks:9:secret") {
		t.Fatalf("Rotate = %v, want an error naming the row", err)
	}
}
