package filestore_test

import (
	"slices"
	"strings"
	"testing"
	"unicode"

	"hiops/internal/app"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/openapi"
)

func TestFileStoreWriteContractsG01(t *testing.T) {
	doc, specs := app.CollectOpenAPIWithSpecs()
	const base = "/system/integrations/object-stores"
	const binding = "/environments/{environment}/integrations/storage-bindings/file_collect"
	routes := map[string]string{
		"POST " + base:                   "createFileStore",
		"PUT " + base + "/{store}":       "updateFileStore",
		"POST " + base + "/{store}/test": "testFileStore",
		"DELETE " + base + "/{store}":    "deleteFileStore",
		"PUT " + binding:                 "setFileCollectionBinding",
	}
	match := func(s httpx.RouteSpec) bool { return routes[s.Method+" "+s.Pattern] != "" }
	if problems := openapi.ValidateDomainWriteContracts(specs, doc, match); len(problems) > 0 {
		t.Fatal(problems)
	}

	// Follow actual component references, including the nested types shared
	// between provisioning and editing a store.
	fields := func(ref any, required ...string) map[string]any {
		t.Helper()
		name := strings.TrimPrefix(ref.(string), "#/components/schemas/")
		schema := doc.Components.Schemas[name].(map[string]any)
		if !slices.Equal(schema["required"].([]string), required) {
			t.Fatalf("%s required fields changed", name)
		}
		props := schema["properties"].(map[string]any)
		for key, val := range props {
			title, _ := val.(map[string]any)["title"].(string)
			if !strings.ContainsFunc(title, func(r rune) bool { return unicode.Is(unicode.Han, r) }) {
				t.Fatalf("%s.%s needs a Chinese title", name, key)
			}
		}
		return props
	}
	for _, s := range specs {
		if !match(s) {
			continue
		}
		key := s.Method + " " + s.Pattern
		id := routes[key]
		delete(routes, key)
		permission := perm.PermSystemIntegrationWrite
		if s.Pattern == binding {
			permission = perm.PermEnvSettingsWrite
		}
		if s.OperationID != id || s.Permission != permission || s.Idempotent != (id != "testFileStore") {
			t.Fatalf("%s route metadata changed", key)
		}
		op := doc.Paths[s.Pattern][strings.ToLower(s.Method)].(map[string]any)
		body := op["requestBody"].(map[string]any)
		if body["required"] != true {
			t.Fatalf("%s body must be required", key)
		}
		ref := body["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)["$ref"]
		switch id {
		case "createFileStore", "updateFileStore":
			p := fields(ref, "envId", "name", "config")
			config := fields(p["config"].(map[string]any)["$ref"], "endpoint", "bucket")
			if !slices.Equal(config["signatureVersion"].(map[string]any)["enum"].([]string), []string{"v4"}) {
				t.Fatal("signature enum changed")
			}
			credentials := p["credentials"].(map[string]any)
			secrets := fields(credentials["$ref"], "accessKey", "secretKey")
			if credentials["writeOnly"] != true || secrets["accessKey"].(map[string]any)["writeOnly"] != true || secrets["secretKey"].(map[string]any)["writeOnly"] != true {
				t.Fatal("credentials must remain write-only")
			}
		case "deleteFileStore", "testFileStore":
			if ref != "#/components/schemas/FileStoreRevision" || fields(ref, "revision")["revision"].(map[string]any)["type"] != "integer" {
				t.Fatal("expected shared revision request")
			}
		case "setFileCollectionBinding":
			p := fields(ref, "revision", "storeId", "storeRevision")
			if p["revision"].(map[string]any)["title"] == p["storeRevision"].(map[string]any)["title"] {
				t.Fatal("binding and store revisions need distinct titles")
			}
		}
	}
	if len(routes) != 0 {
		t.Fatalf("missing operations: %v", routes)
	}
}
