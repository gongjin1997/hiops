package contract_test

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"hiops/internal/deploy/contract"
	"hiops/internal/httpx"
)

func TestParseStrictBoolValueDistinguishesUnprovidedFromFalse(t *testing.T) {
	cases := []struct {
		name     string
		raw      any
		wantVal  bool
		wantProv bool
		wantOK   bool
	}{
		{"nil unprovided", nil, false, false, true},
		{"empty string unprovided", "", false, false, true},
		{"whitespace string unprovided", "   ", false, false, true},
		{"explicit bool false", false, false, true, true},
		{"explicit bool true", true, true, true, true},
		{"explicit string false", "false", false, true, true},
		{"explicit string true", "true", true, true, true},
		{"trimmed string false", " false ", false, true, true},
		{"reject uppercase TRUE", "TRUE", false, true, false},
		{"reject uppercase False", "False", false, true, false},
		{"reject numeric string 1", "1", false, true, false},
		{"reject numeric string 0", "0", false, true, false},
		{"reject yes", "yes", false, true, false},
		{"reject no", "no", false, true, false},
		{"reject on", "on", false, true, false},
		{"reject off", "off", false, true, false},
		{"reject int 0", 0, false, true, false},
		{"reject int 1", 1, false, true, false},
		{"reject slice", []any{"false"}, false, true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			val, prov, ok := contract.ParseStrictBoolValue(tc.raw)
			if val != tc.wantVal || prov != tc.wantProv || ok != tc.wantOK {
				t.Fatalf("ParseStrictBoolValue(%#v) = (%v, %v, %v), want (%v, %v, %v)",
					tc.raw, val, prov, ok, tc.wantVal, tc.wantProv, tc.wantOK)
			}
		})
	}
}

func TestResolveBooleanParameterDistinguishesOmittedNullEmptyFromFalse(t *testing.T) {
	cases := []struct {
		name     string
		raw      string
		wantVal  bool
		wantProv bool
		wantOK   bool
	}{
		{"empty raw", "", false, false, true},
		{"json null", "null", false, false, true},
		{"json empty string", `""`, false, false, true},
		{"json false", "false", false, true, true},
		{"json true", "true", true, true, true},
		{"json string false", `"false"`, false, true, true},
		{"json string true", `"true"`, true, true, true},
		{"json number 0", "0", false, true, false},
		{"json number 1", "1", false, true, false},
		{"json string yes", `"yes"`, false, true, false},
		{"json string 1", `"1"`, false, true, false},
		{"json array", `[false]`, false, true, false},
		{"json object", `{"value":false}`, false, true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var fields httpx.FieldErrors
			inputs := map[string]json.RawMessage{}
			if tc.raw != "" {
				inputs["flag"] = json.RawMessage(tc.raw)
			}
			got := contract.ResolveStackParameters(&fields, []contract.TemplateParam{{Key: "flag", Type: contract.ParamTypeBool}}, inputs)
			s, provided := got["flag"]
			if fields.Any() == tc.wantOK || tc.wantOK && (provided != tc.wantProv || provided && s != strconv.FormatBool(tc.wantVal)) {
				t.Fatalf("resolve %q: provided=%t result=%s issues=%v", tc.raw, provided, s, fields.List())
			}
		})
	}
}

func TestFormatHostParamValue(t *testing.T) {
	if text, prov, ok := contract.FormatHostParamValue(nil); text != "" || prov || !ok {
		t.Fatalf("nil: got (%q, %v, %v)", text, prov, ok)
	}
	if text, prov, ok := contract.FormatHostParamValue(" web-01 , web-02 "); text != "web-01,web-02" || !prov || !ok {
		t.Fatalf("csv: got (%q, %v, %v)", text, prov, ok)
	}
	for _, list := range []any{[]string{"node-a", " node-b "}, []any{"node-a", "node-b"}} {
		if text, prov, ok := contract.FormatHostParamValue(list); text != "node-a,node-b" || !prov || !ok {
			t.Fatalf("list: got (%q, %v, %v)", text, prov, ok)
		}
	}
	for _, invalid := range []any{false, 123, "web-01,,web-02", []any{"node-a", ""}, []any{map[string]any{"hostName": "node-a"}}} {
		if _, _, ok := contract.FormatHostParamValue(invalid); ok {
			t.Fatalf("expected invalid host value %#v to fail", invalid)
		}
	}
}

func TestTemplateReferenceScope(t *testing.T) {
	key := "app." + strings.Repeat("a", 122) + "-1"
	ref := "${" + key + "}"
	if m := contract.ParamReference.FindStringSubmatch(ref); len(m) != 2 || m[1] != key {
		t.Fatal("single SQL reference lost the full key")
	}
	mixed := "prefix/" + ref + "/${flag}"
	if contract.ParamReference.MatchString(mixed) || len(contract.EmbeddedParam.FindAllString(mixed, -1)) != 2 {
		t.Fatal("script and API strings allow embedded parameters, connection references do not")
	}
	for _, bad := range []string{"${" + key + "X}", "${1bad}", "${two words}", "${}"} {
		if contract.ParamReference.MatchString(bad) || contract.EmbeddedParam.MatchString(bad) {
			t.Errorf("invalid reference %q", bad)
		}
	}
}
