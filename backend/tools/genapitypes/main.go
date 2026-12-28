package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"

	"hiops/internal/app"
	"hiops/internal/openapi"
)

func main() {
	jsonOutput := flag.Bool("openapi", false, "write OpenAPI 3.1 JSON to stdout instead of generating TypeScript")
	outPath := flag.String("out", "", "output TypeScript declaration path (default ../frontend/src/api/schema.d.ts)")
	checkOnly := flag.Bool("check", false, "verify output file matches generated types without modifying it")
	flag.Parse()
	if flag.NArg() != 0 || (*jsonOutput && (*checkOnly || *outPath != "")) {
		flag.Usage()
		os.Exit(2)
	}
	if *outPath == "" {
		*outPath = "../frontend/src/api/schema.d.ts"
	}

	doc := app.CollectOpenAPIDocument()
	if typos := openapi.CheckISS24Typos(doc); len(typos) > 0 {
		for _, t := range typos {
			fmt.Fprintln(os.Stderr, "ISS-24 typo:", t)
		}
		os.Exit(1)
	}
	if conflicts := openapi.SchemaConflicts(openapi.RegisteredFragments()); len(conflicts) > 0 {
		for _, c := range conflicts {
			fmt.Fprintln(os.Stderr, "组件重名，内容不同，给其中一个 Go 类型换个名字:", c)
		}
		os.Exit(1)
	}
	if missing := missingSchemas(doc); len(missing) > 0 {
		for _, name := range missing {
			fmt.Fprintln(os.Stderr, "引用了没有登记的组件:", name)
		}
		os.Exit(1)
	}
	if *jsonOutput {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(doc); err != nil {
			fmt.Fprintf(os.Stderr, "genapitypes: encode OpenAPI: %v\n", err)
			os.Exit(1)
		}
		return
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

var schemaRef = regexp.MustCompile(`"#/components/schemas/([^"]+)"`)

// missingSchemas 找出被引用、却没有登记的组件。生成的类型里它是个不存在的名字，前端用到时才会报错。
func missingSchemas(doc openapi.Document) []string {
	text, err := json.Marshal(doc)
	if err != nil {
		return []string{err.Error()}
	}
	missing := map[string]bool{}
	for _, m := range schemaRef.FindAllSubmatch(text, -1) {
		if name := string(m[1]); doc.Components.Schemas[name] == nil {
			missing[name] = true
		}
	}
	return slices.Sorted(maps.Keys(missing))
}
