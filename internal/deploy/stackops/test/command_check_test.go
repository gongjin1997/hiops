package stackops_test

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestStackCommand301CheckBodyPostgres(t *testing.T) {
	f := setup(t)
	f.expect(t, "PUT", cfgURL, one, 200)
	path := oldURL + checkSuffix
	nilWire, err := json.Marshal(nil)
	if err != nil || string(nilWire) != "null" {
		t.Fatal("legacy nil wire")
	}
	original := f.read(t, oldURL)
	for i, raw := range []string{"", "{}", string(nilWire), " \nnull\t"} {
		got := f.expect(t, "POST", path, raw, 200)
		if got["checkSequence"] != float64(i+1) || got["verdict"] != "passed" {
			t.Fatal("legacy check")
		}
	}
	current := request(f.read(t, oldURL))
	f.expect(t, "POST", path, current, 200)
	f.expect(t, "POST", path, request(original), 409)
	f.expect(t, "POST", path, `{"expectedBinding":"`+strings.Repeat("0", 64)+`"}`, 409)
	for _, bad := range []string{"false", "true", "[]", "1", "\"null\"", " ", "null null", "null[]", "null.", "nullx", "{}\nnull", "null" + strings.Repeat(" ", 64<<10),
		`{"confirmEnvironment":null}`, `{"expectedCheckSequence":null}`, `{"expectedBinding":null}`, `{"hosts":[]}`, `{"expectedCheckSequence":0,"expectedCheckSequence":1}`} {
		f.expect(t, "POST", path, bad, 400)
	}
	f.actor = "reader"
	f.expect(t, "POST", path, string(nilWire), 403)
	f.actor = "operator"
	seed(t, f.db, "UPDATE env_environments SET environment_class='production'")
	for _, raw := range []string{"", string(nilWire), "{}", request(f.read(t, oldURL))} {
		f.expect(t, "POST", path, raw, 422)
	}
	if f.calls.Load() != 5 {
		t.Fatal("unexpected dispatch")
	}
	f.expect(t, "POST", path, `{"confirmEnvironment":"Main"}`, 200)
	t.Log("evidence empty body, {}, JSON nil and current object accepted, invalid or trailing 400, dedicated permission 403, stale or wrong binding 409, production confirmation still required")
}
