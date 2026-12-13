package contract_test

import (
	"encoding/json"
	"testing"

	"hiops/internal/deploy/contract"
)

func TestNormalizeParamTypes(t *testing.T) {
	legacyCases := []struct {
		raw  string
		want string
		ok   bool
	}{
		{"", contract.ParamTypeString, true},
		{"string", contract.ParamTypeString, true},
		{" STRING ", contract.ParamTypeString, true},
		{"hosts", contract.ParamTypeHosts, true},
		{"host", contract.ParamTypeHosts, true},
		{"boolean", contract.ParamTypeBoolean, true},
		{"bool", contract.ParamTypeBoolean, true},
		{"Boolean", contract.ParamTypeBoolean, true},
		{"number", "", false},
		{"int", "", false},
		{"secret", "", false},
		{"array", "", false},
		{"object", "", false},
		{"magic", "", false},
	}
	for _, tc := range legacyCases {
		got, ok := contract.NormalizeLegacyParamType(tc.raw)
		if got != tc.want || ok != tc.ok {
			t.Errorf("NormalizeLegacyParamType(%q) = (%q, %v), want (%q, %v)", tc.raw, got, ok, tc.want, tc.ok)
		}
	}

	apiCases := []struct {
		raw  string
		want string
		ok   bool
	}{
		{"", contract.ParamTypeString, true},
		{"string", contract.ParamTypeString, true},
		{"host", contract.ParamTypeAPIHost, true},
		{"hosts", contract.ParamTypeAPIHost, true},
		{"bool", contract.ParamTypeAPIBool, true},
		{"boolean", contract.ParamTypeAPIBool, true},
		{"BOOL", contract.ParamTypeAPIBool, true},
		{"number", "", false},
		{"secret", "", false},
		{"int", "", false},
		{"json", "", false},
		{"magic", "", false},
	}
	for _, tc := range apiCases {
		got, ok := contract.NormalizeAPIParamType(tc.raw)
		if got != tc.want || ok != tc.ok {
			t.Errorf("NormalizeAPIParamType(%q) = (%q, %v), want (%q, %v)", tc.raw, got, ok, tc.want, tc.ok)
		}
	}
}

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

func TestParseStrictBoolJSONDistinguishesOmittedNullEmptyFromFalse(t *testing.T) {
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
			val, prov, ok := contract.ParseStrictBoolJSON(json.RawMessage(tc.raw))
			if val != tc.wantVal || prov != tc.wantProv || ok != tc.wantOK {
				t.Fatalf("ParseStrictBoolJSON(%s) = (%v, %v, %v), want (%v, %v, %v)",
					tc.raw, val, prov, ok, tc.wantVal, tc.wantProv, tc.wantOK)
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
	if text, prov, ok := contract.FormatHostParamValue([]contract.Document{{"hostName": "node-a"}, {"hostName": "node-b"}}); text != "node-a,node-b" || !prov || !ok {
		t.Fatalf("docs: got (%q, %v, %v)", text, prov, ok)
	}
	if text, prov, ok := contract.FormatHostParamValue(`[{"hostName":"json-a"}]`); text != "json-a" || !prov || !ok {
		t.Fatalf("json string: got (%q, %v, %v)", text, prov, ok)
	}
	for _, invalid := range []any{false, 123, "web-01,,web-02", []any{map[string]any{"hostName": ""}}} {
		if _, _, ok := contract.FormatHostParamValue(invalid); ok {
			t.Fatalf("expected invalid host value %#v to fail", invalid)
		}
	}
}
