package stackops_test

import (
	"strings"
	"testing"
)

func TestStackCheckBodyPostgres(t *testing.T) {
	f := setup(t)
	f.expect(t, "PUT", cfgURL, one, 200)
	path := newURL + checkSuffix
	original := f.read(t, newURL)
	if got := f.expect(t, "POST", path, "{}", 200); got["checkSequence"] != float64(1) || got["verdict"] != "passed" {
		t.Fatal("empty request")
	}
	f.expect(t, "POST", path, request(f.read(t, newURL)), 200)
	f.expect(t, "POST", path, request(original), 409)
	f.expect(t, "POST", path, `{"expectedBinding":"`+strings.Repeat("0", 64)+`"}`, 409)
	for _, bad := range []string{"", "false", "[]", "1", "{}\n{}", `{"hosts":[]}`, `{"expectedCheckSequence":"1"}`} {
		f.expect(t, "POST", path, bad, 400)
	}
	f.actor = "reader"
	f.expect(t, "POST", path, "{}", 403)
	f.actor = "operator"
	seed(t, f.db, "UPDATE env_environments SET environment_class='production'")
	for _, raw := range []string{"{}", request(f.read(t, newURL))} {
		f.expect(t, "POST", path, raw, 422)
	}
	if f.calls.Load() != 2 {
		t.Fatal("unexpected dispatch")
	}
	f.expect(t, "POST", path, `{"confirmEnvironment":"Main"}`, 200)
}
