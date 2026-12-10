package salt_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"hiops/internal/node/salt"
)

func TestSaltErrorKeywordsAndFastFail(t *testing.T) {
	t.Cleanup(func() { salt.ConfigureSaltErrorKeywords("") })

	for _, phrase := range salt.DefaultSaltErrorKeywords {
		if !salt.HasSaltErrorKeyword("salt minion reported: " + phrase + " on /opt/hiops/files/app.cfg") {
			t.Fatalf("default Salt error keyword not matched: %q", phrase)
		}
	}
	if salt.HasSaltErrorKeyword("File /opt/hiops/files/app.cfg updated successfully") {
		t.Fatal("benign Salt reply falsely matched error keyword")
	}

	// A chown reply that carries a shipped error keyword is an explicit failure:
	// the change ends as failed at once instead of being left pending until an
	// observation confirms it.
	desired := salt.SaltFileAttributes{Owner: "fixture-owner", Group: "fixture-group", Mode: "0640"}
	for _, msg := range []string{
		"Permission denied: /opt/hiops/files/app.cfg",
		"No such file or directory",
		"Not a directory",
		"cannot access '/opt/hiops/files/app.cfg'",
		"command not found",
		"false",
	} {
		f := &attributesFixture{actual: salt.SaltFileAttributes{Owner: "old-owner", Group: "old-group", Mode: "0644"}, leaf: "file",
			digest: strings.Repeat("a", 64), chown: "reply:" + msg, expectedChown: []string{attributesFixturePath, desired.Owner, desired.Group}}
		server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { f.serve(t, w, r) }))
		backend, target := fileTestTarget(t, server.URL, "fixture-account", "fixed-fixture-password", salt.WithHTTPClient(server.Client()))
		before := func(context.Context) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.before++
			return nil
		}
		state, err := backend.ApplyRegisteredFileAttributes(t.Context(), target, attributesFixturePath, f.digest, desired, before)
		server.Close()
		if state != salt.SaltFileFailed || err != nil || !slices.Equal(f.writes, []string{"file.chown"}) {
			t.Fatalf("reply %q: attributes = (%s, %v) after %v, want an immediate failure", msg, state, err, f.writes)
		}
	}

	salt.ConfigureSaltErrorKeywords("custom fatal marker,  transient-fail  ")
	if !salt.HasSaltErrorKeyword("CUSTOM FATAL MARKER occurred") || salt.HasSaltErrorKeyword("permission denied") {
		t.Fatal("custom HIOPS_EXEC_SALT_ERROR_KEYWORDS override did not apply cleanly")
	}
	salt.ConfigureSaltErrorKeywords("")
	if !salt.HasSaltErrorKeyword("permission denied") {
		t.Fatal("resetting Salt error keywords did not restore defaults")
	}
}
