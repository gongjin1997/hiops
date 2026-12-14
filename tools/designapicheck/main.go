// Command designapicheck verifies that active /api/v1 paths documented in
// DESIGN.md exist in the offline OpenAPI specification assembled by
// app.CollectOpenAPIDocument.
package main

import (
	"os"

	"hiops/internal/app"
	"hiops/tools/designapicheck/checker"
)

func main() {
	os.Exit(checker.Run(os.Args[1:], app.CollectOpenAPIDocument, os.Stdout, os.Stderr))
}
