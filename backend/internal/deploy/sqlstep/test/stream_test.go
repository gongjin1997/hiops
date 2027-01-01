package sqlstep_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"testing/iotest"

	"hiops/internal/deploy/sqlstep"
)

func TestSQLStreamSubstitution(t *testing.T) {
	for _, key := range []string{"xyz", "汉得", "aaaaa", strings.Repeat("a", 37000)} {
		data := strings.Repeat("x", (32<<10)-1) + key + "--" + key + key + "abc"
		source := sqlstep.Text(data).Replace(key, "abc").Replace("abc", "甲").Replace("--", "")
		want := strings.ReplaceAll(strings.ReplaceAll(strings.ReplaceAll(data, key, "abc"), "abc", "甲"), "--", "")
		for range 2 {
			actual, err := io.ReadAll(source())
			if err != nil || string(actual) != want {
				t.Fatalf("key length %d, got %d bytes, want %d: %v", len(key), len(actual), len(want), err)
			}
		}
	}
}

func TestSQLStreamBoundary(t *testing.T) {
	for _, script := range []string{
		"SELECT 1; /* outer /* nested */ ; */ START /* split */ TRANSACTION;",
		"SELECT $tag$; COMMIT; $tag$; -- continue\nEND;",
		"SELECT E'it\\'s; ok';abort;",
		`SELECT "a;""b" FROM x; ROLLBACK`,
		"SELECT cost$usd FROM rates;PREPARE TRANSACTION 'id'",
	} {
		if err := sqlstep.ValidateScript(t.Context(), iotest.OneByteReader(strings.NewReader(script))); !errors.Is(err, sqlstep.ErrTransactionControl) {
			t.Fatalf("not rejected: %q %v", script, err)
		}
	}
	for _, s := range []string{"select 'unclosed", "select 1; /* /* nested */", "DO $tag$ broken", "select \"name", "SELECT 1\x00"} {
		if err := sqlstep.ValidateScript(t.Context(), strings.NewReader(s)); err == nil {
			t.Errorf("invalid input accepted: %q", s)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := sqlstep.ValidateScript(ctx, strings.NewReader("select 1;")); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	// An I/O error immediately following lookahead is not an ordinary EOF.
	fail := errors.New("read interrupted")
	for _, suffix := range []string{"", "-", "/", "$tag", "'text'"} {
		r := io.MultiReader(strings.NewReader("SELECT 1"+suffix), iotest.ErrReader(fail))
		if err := sqlstep.ValidateScript(t.Context(), r); !errors.Is(err, fail) {
			t.Fatalf("read error %q: %v", suffix, err)
		}
	}
}

func TestSQLStreamApplyPostgres(t *testing.T) {
	db := openIsolatedSchema(t)
	owner := sqlstep.Scope{Environment: "lab"}
	// No complete copy of the source is built. The comment spans the former
	// limits for both a library SQL file and a product migration.
	block := strings.Repeat("a", 64<<10)
	prefix := strings.Repeat(" ", (32<<10)-1)
	suffix := " */; CREATE TABLE stream_note(msg text); INSERT INTO stream_note VALUES ($msg$汉得;OK$msg$);"
	source := sqlstep.Source(func() io.Reader {
		blocks := []io.Reader{strings.NewReader(prefix + "/* comment")}
		for range 224 {
			blocks = append(blocks, strings.NewReader(block))
		}
		return io.MultiReader(append(blocks, strings.NewReader(suffix))...)
	}).Replace("汉得", "跨块")
	h := sha256.New()
	size, err := io.Copy(h, source())
	if err != nil || size < 14<<20 {
		t.Fatal(size, err)
	}
	step := sqlstep.Step{Script: source, Version: "1", File: "main.sql"}
	result, err := sqlstep.Apply(t.Context(), db, owner, step)
	if err != nil || result.Statements != 2 || result.Digest != fmt.Sprintf("%x", h.Sum(nil)) {
		t.Fatalf("apply %#v %v", result, err)
	}
	var value string
	if err = db.QueryRow("SELECT msg FROM stream_note").Scan(&value); err != nil || value != "跨块;OK" {
		t.Fatalf("value %q %v", value, err)
	}
	if again, err := sqlstep.Apply(t.Context(), db, owner, step); err != nil || !again.Skipped {
		t.Fatalf("retry %#v %v", again, err)
	}
	changed := false
	step.Version = "2"
	step.Script = func() io.Reader {
		if !changed {
			changed = true
			return strings.NewReader("SELECT 1")
		}
		return strings.NewReader("DELETE FROM stream_note")
	}
	if _, err := sqlstep.Apply(t.Context(), db, owner, step); !errors.Is(err, sqlstep.ErrDigestChanged) {
		t.Fatal(err)
	}
	if err = db.QueryRow("SELECT msg FROM stream_note").Scan(&value); err != nil {
		t.Fatal("changed script was committed")
	}
}
