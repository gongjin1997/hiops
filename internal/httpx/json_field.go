package httpx

import (
	"encoding/json"
	"reflect"
	"strings"
)

// JSONTypeField returns the request field named by a JSON type error in the
// same form on every Go version: JSON field names joined by dots, without
// array indices or map keys ("hosts", "steps.dependsOn", "params").
//
// encoding/json changed UnmarshalTypeError.Field in Go 1.27: it now carries
// array indices and map keys ("hosts.1", "steps.0.dependsOn.1", "params.key"),
// where Go 1.26 reported "hosts", "steps.dependsOn" and "params". Field paths
// are part of the 422 contract (details.fields), so they must not depend on
// the toolchain. Callers that want indices recover them from the body
// themselves (see execution.executionTypeField).
//
// dst is the value that was being decoded into (a pointer is fine). When the
// path cannot be followed through dst's type, the remaining non-numeric
// segments are kept as they are.
func JSONTypeField(dst any, err *json.UnmarshalTypeError) string {
	if err == nil {
		return ""
	}
	field := strings.TrimSpace(err.Field)
	if field == "" {
		return ""
	}
	t := reflect.TypeOf(dst)
	out := make([]string, 0, 4)
	segments := strings.Split(field, ".")
	for i := 0; i < len(segments); i++ {
		seg := segments[i]
		t = deref(t)
		for t != nil && (t.Kind() == reflect.Slice || t.Kind() == reflect.Array) {
			t = deref(t.Elem())
			if numeric(seg) {
				seg = ""
				break
			}
		}
		if seg == "" {
			continue
		}
		if t == nil {
			if !numeric(seg) {
				out = append(out, seg)
			}
			continue
		}
		switch t.Kind() {
		case reflect.Map:
			// Go 1.27 adds the map key; Go 1.26 stops at the map field.
			return strings.Join(out, ".")
		case reflect.Struct:
			if inner, ok := embedded(t, seg); ok {
				// Some versions name the embedded struct in the path ("ExecutionCreateRequest.steps").
				t = inner
				continue
			}
			next, ok := jsonField(t, seg)
			if !ok {
				t = nil
				if !numeric(seg) {
					out = append(out, seg)
				}
				continue
			}
			out = append(out, seg)
			t = next
		default:
			t = nil
			if !numeric(seg) {
				out = append(out, seg)
			}
		}
	}
	return strings.Join(out, ".")
}

func deref(t reflect.Type) reflect.Type {
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t
}

func numeric(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// jsonField finds the field that encoding/json decodes the key name into,
// following embedded structs the way encoding/json promotes their fields.
func jsonField(t reflect.Type, name string) (reflect.Type, bool) {
	var fold reflect.Type
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		tag := f.Tag.Get("json")
		if tag == "-" {
			continue
		}
		key, _, _ := strings.Cut(tag, ",")
		if f.Anonymous && key == "" {
			if inner := deref(f.Type); inner != nil && inner.Kind() == reflect.Struct {
				if found, ok := jsonField(inner, name); ok {
					return found, true
				}
			}
			continue
		}
		if !f.IsExported() {
			continue
		}
		if key == "" {
			key = f.Name
		}
		if key == name {
			return f.Type, true
		}
		if fold == nil && strings.EqualFold(key, name) {
			fold = f.Type
		}
	}
	return fold, fold != nil
}

func embedded(t reflect.Type, name string) (reflect.Type, bool) {
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if f.Anonymous && f.Name == name && f.Tag.Get("json") == "" {
			if inner := deref(f.Type); inner != nil && inner.Kind() == reflect.Struct {
				return inner, true
			}
		}
	}
	return nil, false
}
