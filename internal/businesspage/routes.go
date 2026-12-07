// Package businesspage identifies the published documents shared by Go and the browser.
package businesspage

import (
	_ "embed"
	"encoding/json"
	"slices"
	"strings"
)

//go:embed routes.json
var manifest string

var routes struct{ Documents []string }

func init() {
	if err := json.Unmarshal([]byte(manifest), &routes); err != nil {
		panic(err)
	}
}

func IsDocument(path string) bool {
	return slices.Contains(routes.Documents, strings.TrimSuffix(path, "index.html"))
}

// Manifest is embedded in the two browser entry scripts before either router runs.
func Manifest() string { return manifest }
