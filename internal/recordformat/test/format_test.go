package recordformat_test

import (
	"bytes"
	"reflect"

	"hiops/internal/recordformat"
	"os"
	"testing"
)

// Release 0.9.0. Changes require a different format version, never a new
// checksum for the same version. Historical test material stays external.
func TestFrozenRecordFormat(t *testing.T) {
	raw, err := os.ReadFile("../v1.json")
	if err != nil {
		t.Fatal(err)
	}
	spec, ok := recordformat.Decode(raw)
	if !ok || spec != recordformat.V1() {
		t.Fatal("descriptor did not round-trip")
	}
	// Test the compatibility check independently of the embedded document.
	if !spec.Compatible() {
		t.Fatal("unrecognized publication")
	}
	obj := reflect.ValueOf(&spec).Elem()
	for i := 0; i < obj.NumField(); i++ {
		section := obj.Field(i)
		if section.Kind() != reflect.Struct {
			continue
		}
		for j := 0; j < section.NumField(); j++ {
			field := section.Field(j)
			original := field.String()
			field.SetString(original + "2")
			if spec.Compatible() {
				t.Fatalf("mutable ABI field %d.%d", i, j)
			}
			field.SetString(original)
		}
	}
	for _, bad := range [][]byte{append(raw, ' '), bytes.Replace(raw, []byte(`"version": 1`), []byte(`"version": 2`), 1), bytes.Replace(raw, []byte(`"version": 1`), []byte(`"extra": 1, "version": 1`), 1)} {
		if _, ok := recordformat.Decode(bad); ok {
			t.Fatal("accepted altered format")
		}
	}
}

func TestProtectedParameterVersions(t *testing.T) {
	v := recordformat.V1()
	for _, prefix := range []string{v.Envelope.Parameter, recordformat.ParameterPrefix} {
		raw, ok := recordformat.CutParameter(prefix + "payload")
		if !ok || raw != "payload" || !recordformat.Protected(prefix+"payload") {
			t.Fatal("protected parameter lost")
		}
	}
	for _, unknown := range []string{"hiops:v9:unknown", "future:v1:abcdefghijklmnopqrstuvwxyz0123456789"} {
		if _, ok := recordformat.CutParameter(unknown); ok || !recordformat.Protected(unknown) {
			t.Fatal("unknown parameter handled as plain text")
		}
	}
	for _, plain := range []string{"release:v1:notes", "v1.2.3", " " + recordformat.ParameterPrefix + "text"} {
		if recordformat.Protected(plain) {
			t.Fatal("ordinary parameter blocked")
		}
	}
}
