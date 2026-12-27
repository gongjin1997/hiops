package checker

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
)

func Run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("forbiddenterms", flag.ContinueOnError)
	fs.SetOutput(stderr)
	root := fs.String("root", "..", "repository root directory")
	checkStdin := fs.Bool("stdin", false, "scan stdin")
	singleFile := fs.String("file", "", "scan a single file")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 || (*checkStdin && *singleFile != "") {
		return 2
	}
	rules, err := LoadRules(filepath.Join(*root, "backend", "tools", "forbidden-terms.b64"))
	if err != nil || len(rules) != 31 {
		fmt.Fprintln(stderr, "error: expected 31 valid rules")
		return 2
	}

	scanned, binary, total, classified := 0, 0, 0, 0
	classes := map[string]int{}
	scan := func(name string, data []byte) {
		if IsBinary(data) {
			binary++
			return
		}
		scanned++
		hits, dataMatches := Inspect(name, data, rules)
		for _, m := range dataMatches {
			fmt.Fprintf(stdout, "DATA %s %s\n", m.Kind, FormatHit(m.Hit))
			classified++
			classes[m.Kind]++
		}
		for _, h := range hits {
			fmt.Fprintln(stdout, FormatHit(h))
			total += h.Count
		}
	}
	if *checkStdin {
		data, err := io.ReadAll(stdin)
		if err != nil {
			fmt.Fprintf(stderr, "error: read stdin: %v\n", err)
			return 2
		}
		scan("stdin", data)
	} else if *singleFile != "" {
		data, err := os.ReadFile(*singleFile)
		if err != nil {
			fmt.Fprintf(stderr, "error: read file: %v\n", err)
			return 2
		}
		scan(filepath.ToSlash(*singleFile), data)
	} else {
		files, err := GitRepoFiles(*root)
		if err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 2
		}
		for _, name := range files {
			full := filepath.Join(*root, filepath.FromSlash(name))
			info, err := os.Lstat(full)
			if os.IsNotExist(err) {
				continue // tracked file deleted in the working tree
			}
			if err != nil {
				fmt.Fprintf(stderr, "error: stat %s: %v\n", name, err)
				return 2
			}
			if !info.Mode().IsRegular() {
				continue
			}
			data, err := os.ReadFile(full)
			if err != nil {
				fmt.Fprintf(stderr, "error: read %s: %v\n", name, err)
				return 2
			}
			scan(name, data)
		}
	}
	if classified > 0 {
		var types []string
		for kind := range classes {
			types = append(types, kind)
		}
		sort.Strings(types)
		fmt.Fprintf(stdout, "raw=%d identifiers=%d data=%d", total+classified, total, classified)
		for _, kind := range types {
			fmt.Fprintf(stdout, " %s=%d", kind, classes[kind])
		}
		fmt.Fprintln(stdout)
	}
	if total != 0 {
		fmt.Fprintf(stderr, "FAIL forbidden-terms: %d hits\n", total)
		return 1
	}
	if !*checkStdin && *singleFile == "" {
		fmt.Fprintf(stdout, "PASS forbidden-terms: 0 identifier hits (%d data matches, %d text files scanned, %d binary skipped)\n", classified, scanned, binary)
	}
	return 0
}
