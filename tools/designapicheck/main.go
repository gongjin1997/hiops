// Command designapicheck verifies that the /api/v1 paths written in the living
// documents exist in the offline OpenAPI specification assembled by
// app.CollectOpenAPIDocument, and that the sections and files cited from code
// and documents exist (docrefs). With arguments it checks the paths of the one
// document given by -doc.
package main

import (
	"os"

	"hiops/internal/app"
	"hiops/internal/openapi"
	"hiops/tools/designapicheck/checker"
	"hiops/tools/designapicheck/docrefs"
)

func main() {
	if len(os.Args) > 1 {
		os.Exit(checker.Run(os.Args[1:], app.CollectOpenAPIDocument, os.Stdout, os.Stderr))
	}
	doc := app.CollectOpenAPIDocument()
	collect := func() openapi.Document { return doc }
	code := docrefs.Run(".", os.Stdout, os.Stderr)
	for _, path := range docrefs.Documents {
		code = max(code, checker.Run([]string{"-doc", path}, collect, os.Stdout, os.Stderr))
	}
	os.Exit(code)
}
