package main

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"hiops/internal/app"
	"hiops/internal/openapi"
)

func main() {
	outPath := flag.String("out", "ui/src/api/schema.d.ts", "output TypeScript declaration path")
	checkOnly := flag.Bool("check", false, "verify output file matches generated types without modifying it")
	flag.Parse()

	doc := app.CollectOpenAPIDocument()
	if typos := openapi.CheckISS24Typos(doc); len(typos) > 0 {
		for _, t := range typos {
			fmt.Fprintln(os.Stderr, "ISS-24 typo:", t)
		}
		os.Exit(1)
	}
	generated := []byte(openapi.GenerateTypeScript(doc))

	if *checkOnly {
		existing, err := os.ReadFile(*outPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "genapitypes: read %s: %v\n", *outPath, err)
			os.Exit(1)
		}
		if !bytes.Equal(existing, generated) {
			fmt.Fprintf(os.Stderr, "genapitypes: %s is out of date; run: go run ./tools/genapitypes\n", *outPath)
			os.Exit(1)
		}
		fmt.Printf("PASS genapitypes: %s matches OpenAPI 3.1 (%d paths, %d schemas)\n", *outPath, len(doc.Paths), len(doc.Components.Schemas))
		return
	}

	if err := os.MkdirAll(filepath.Dir(*outPath), 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "genapitypes: mkdir: %v\n", err)
		os.Exit(1)
	}
	if err := os.WriteFile(*outPath, generated, 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "genapitypes: write %s: %v\n", *outPath, err)
		os.Exit(1)
	}
	fmt.Printf("generated %s (%d paths, %d schemas)\n", *outPath, len(doc.Paths), len(doc.Components.Schemas))
}
