package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("forbiddenterms", flag.ContinueOnError)
	fs.SetOutput(stderr)
	root := fs.String("root", ".", "repository root directory")
	rulesPath := fs.String("rules", "tools/forbidden-terms.b64", "rules file relative to root (or absolute)")
	allowPath := fs.String("allow", "tools/forbidden-terms.allow", "allowlist file relative to root (or absolute)")
	baselinePath := fs.String("baseline", "tools/forbidden-terms.baseline", "baseline file relative to root (or absolute)")
	noBaseline := fs.Bool("no-baseline", false, "enforce zero tolerance even if baseline file exists")
	writeBaseline := fs.Bool("write-baseline", false, "write current hit counts to the baseline file")
	checkStdin := fs.Bool("stdin", false, "scan stdin text with zero tolerance")
	singleFile := fs.String("file", "", "scan a single file with zero tolerance")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	absRoot, err := filepath.Abs(*root)
	if err != nil {
		fmt.Fprintf(stderr, "error: resolve root: %v\n", err)
		return 2
	}
	resolve := func(p string) (abs string, rel string) {
		if filepath.IsAbs(p) {
			abs = filepath.Clean(p)
		} else {
			abs = filepath.Join(absRoot, p)
		}
		if r, e := filepath.Rel(absRoot, abs); e == nil {
			rel = filepath.ToSlash(r)
		}
		return abs, rel
	}

	rulesAbs, rulesRel := resolve(*rulesPath)
	allowAbs, allowRel := resolve(*allowPath)
	baseAbs, baseRel := resolve(*baselinePath)

	rules, err := LoadRules(rulesAbs)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 2
	}

	if *checkStdin {
		data, err := io.ReadAll(stdin)
		if err != nil {
			fmt.Fprintf(stderr, "error: read stdin: %v\n", err)
			return 2
		}
		hits := ScanContent("stdin", data, rules, nil)
		for _, h := range hits {
			fmt.Fprintln(stdout, FormatHit(h))
		}
		if len(hits) > 0 {
			return 1
		}
		return 0
	}

	if *singleFile != "" {
		data, err := os.ReadFile(*singleFile)
		if err != nil {
			fmt.Fprintf(stderr, "error: read %s: %v\n", *singleFile, err)
			return 2
		}
		hits := ScanContent(filepath.ToSlash(*singleFile), data, rules, nil)
		for _, h := range hits {
			fmt.Fprintln(stdout, FormatHit(h))
		}
		if len(hits) > 0 {
			return 1
		}
		return 0
	}

	allow, err := LoadAllowlist(allowAbs)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 2
	}

	files, err := GitRepoFiles(absRoot)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 2
	}

	selfSkip := map[string]bool{
		rulesRel: true,
		allowRel: true,
		baseRel:  true,
	}

	var allHits []Hit
	scanned := 0
	skippedBinary := 0
	for _, rel := range files {
		if selfSkip[rel] {
			continue
		}
		full := filepath.Join(absRoot, filepath.FromSlash(rel))
		info, err := os.Lstat(full)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			fmt.Fprintf(stderr, "error: stat %s: %v\n", rel, err)
			return 2
		}
		if !info.Mode().IsRegular() {
			continue
		}
		data, err := os.ReadFile(full)
		if err != nil {
			fmt.Fprintf(stderr, "error: read %s: %v\n", rel, err)
			return 2
		}
		if IsBinary(data) {
			skippedBinary++
			continue
		}
		scanned++
		allHits = append(allHits, ScanContent(rel, data, rules, allow)...)
	}

	counts := AggregateCounts(allHits)
	totalHits := 0
	for _, n := range counts {
		totalHits += n
	}

	if *writeBaseline {
		if err := WriteBaseline(baseAbs, counts); err != nil {
			fmt.Fprintf(stderr, "error: write baseline: %v\n", err)
			return 2
		}
		fmt.Fprintf(stdout, "wrote baseline %s: %d entries, %d total hits (%d text files scanned, %d binary skipped)\n",
			baseRel, len(counts), totalHits, scanned, skippedBinary)
		return 0
	}

	var baseline map[BaselineKey]int
	hasBaseline := false
	if !*noBaseline {
		baseline, hasBaseline, err = LoadBaseline(baseAbs)
		if err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 2
		}
	}

	if !hasBaseline {
		if len(allHits) == 0 {
			fmt.Fprintf(stdout, "PASS forbidden-terms: 0 hits (%d text files scanned, %d binary skipped)\n", scanned, skippedBinary)
			return 0
		}
		for _, h := range allHits {
			fmt.Fprintln(stdout, FormatHit(h))
		}
		fmt.Fprintf(stderr, "FAIL forbidden-terms: %d hits across %d file/rule pairs\n", totalHits, len(counts))
		return 1
	}

	// Baseline mode: fail only when any (file, ruleID) hit count exceeds baseline.
	var regressions []BaselineKey
	regressedSet := make(map[BaselineKey]bool)
	for k, cur := range counts {
		if cur > baseline[k] {
			regressions = append(regressions, k)
			regressedSet[k] = true
		}
	}
	sort.Slice(regressions, func(i, j int) bool {
		if regressions[i].File != regressions[j].File {
			return regressions[i].File < regressions[j].File
		}
		return regressions[i].RuleID < regressions[j].RuleID
	})

	baseTotal := 0
	for _, n := range baseline {
		baseTotal += n
	}

	if len(regressions) > 0 {
		for _, h := range allHits {
			if regressedSet[BaselineKey{File: h.File, RuleID: h.RuleID}] {
				fmt.Fprintln(stdout, FormatHit(h))
			}
		}
		for _, k := range regressions {
			fmt.Fprintf(stderr, "REGRESSION %s: rule #%d count increased (%d -> %d)\n", k.File, k.RuleID, baseline[k], counts[k])
		}
		fmt.Fprintf(stderr, "FAIL forbidden-terms (baseline mode): %d regressions (total hits %d, baseline %d)\n", len(regressions), totalHits, baseTotal)
		return 1
	}

	fmt.Fprintf(stdout, "PASS forbidden-terms (baseline mode): %d hits <= baseline %d (%d text files scanned, %d binary skipped)\n",
		totalHits, baseTotal, scanned, skippedBinary)
	return 0
}
