package version_test

import (
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"hiops/internal/delivery/version"
)

// The example in the format document must import, and every field the parser
// knows must be described there.
func TestManifestFormatDocument(t *testing.T) {
	raw, err := os.ReadFile("../../../../../docs/交付清单格式.md")
	if err != nil {
		t.Fatal(err)
	}
	doc := string(raw)
	m := regexp.MustCompile("(?s)<!-- example:manifest -->\n```json\n(.*?)```").FindStringSubmatch(doc)
	if m == nil {
		t.Fatal("the document has no example manifest")
	}
	manifest, _, _, err := version.ParseAndValidateManifestV2([]byte(m[1]), nil, false)
	if err != nil {
		t.Fatalf("the example is rejected: %v", err)
	}
	if len(manifest.Services) != 2 || len(manifest.Scripts) != 1 || len(manifest.Connections) != 1 {
		t.Fatalf("the example lost content: %+v", manifest)
	}
	_, rules, _ := strings.Cut(doc, "<!-- /example:manifest -->")
	seen := map[reflect.Type]bool{}
	var check func(reflect.Type)
	check = func(typ reflect.Type) {
		for typ.Kind() == reflect.Slice || typ.Kind() == reflect.Pointer {
			typ = typ.Elem()
		}
		if typ.Kind() != reflect.Struct || seen[typ] {
			return
		}
		seen[typ] = true
		for i := range typ.NumField() {
			name, _, _ := strings.Cut(typ.Field(i).Tag.Get("json"), ",")
			switch typ.Name() + "." + name {
			// Filled in by the import, not read from the file.
			case "ArtifactEntry.size", "ArtifactEntry.storageLocation", "ArtifactEntry.transferred", "ServiceSpec.templateDoc", "ScriptEntry.content":
				continue
			}
			if !strings.Contains(rules, "`"+name+"`") {
				t.Errorf("%s.%s is not described", typ.Name(), name)
			}
			check(typ.Field(i).Type)
		}
	}
	check(reflect.TypeFor[version.ManifestV2]())
}
