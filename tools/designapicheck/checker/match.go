package checker

import (
	"fmt"
	"sort"
	"strings"

	"hiops/internal/openapi"
)

type openAPIEntry struct {
	originalPattern string
	normalizedPath  string
	methods         map[string]map[string]bool // METHOD -> set of declared query param names
}

// Check parses markdown references and compares every active /api/v1 endpoint
// and prefix template against doc.
func Check(docPath string, markdown []byte, doc openapi.Document, opts Options) Report {
	refs := Extract(markdown)
	index, opCount := buildOpenAPIIndex(doc)

	report := Report{
		DocPath:      docPath,
		OpenAPIPaths: len(doc.Paths),
		OpenAPIOps:   opCount,
		References:   refs,
	}

	type uniqueKey struct {
		method string
		path   string
	}
	uniqueMap := map[uniqueKey]*UniqueEndpoint{}
	uniqueQuerySeen := map[uniqueKey]map[string]bool{}

	for _, ref := range refs {
		report.Summary.TotalReferences++
		switch ref.Kind {
		case KindPrefixOnly:
			report.Summary.PrefixOnly++
		case KindComment:
			report.Summary.Comments++
		case KindHistorical:
			report.Summary.Historical++
		case KindPrefixTemplate:
			report.Summary.PrefixTemplates++
			if !matchesAnyPrefix(ref.NormalizedPath, index) {
				report.Findings = append(report.Findings, Finding{
					Kind:           FindingMissingPrefix,
					Line:           ref.Line,
					Method:         ref.Method,
					Raw:            ref.Raw,
					NormalizedPath: ref.NormalizedPath,
					Message:        fmt.Sprintf("OpenAPI 中不存在匹配前缀模板 %s 的接口路径", ref.NormalizedPath),
				})
				report.Summary.MissingPrefixes++
			}
		case KindEndpoint:
			report.Summary.ActiveEndpoints++

			key := uniqueKey{method: ref.Method, path: ref.NormalizedPath}
			ue := uniqueMap[key]
			if ue == nil {
				ue = &UniqueEndpoint{
					Method:         ref.Method,
					NormalizedPath: ref.NormalizedPath,
				}
				uniqueMap[key] = ue
				uniqueQuerySeen[key] = map[string]bool{}
			}
			ue.Count++
			ue.Lines = append(ue.Lines, ref.Line)
			for _, qp := range ref.QueryParams {
				if !uniqueQuerySeen[key][qp] {
					uniqueQuerySeen[key][qp] = true
					ue.QueryParams = append(ue.QueryParams, qp)
				}
			}

			entries := index[ref.NormalizedPath]
			if len(entries) == 0 {
				report.Findings = append(report.Findings, Finding{
					Kind:           FindingMissingPath,
					Line:           ref.Line,
					Method:         ref.Method,
					Raw:            ref.Raw,
					NormalizedPath: ref.NormalizedPath,
					Message:        fmt.Sprintf("OpenAPI 缺失路径 %s", ref.NormalizedPath),
				})
				report.Summary.MissingPaths++
				continue
			}

			matchedEntry, availableMethods := findBestEntry(entries, ref.Method)
			ue.MatchedOpenAPI = matchedEntry.originalPattern
			ue.OpenAPIMethods = availableMethods

			if ref.Method != "" {
				qSet, ok := matchedEntry.methods[ref.Method]
				if !ok {
					report.Findings = append(report.Findings, Finding{
						Kind:             FindingMissingMethod,
						Line:             ref.Line,
						Method:           ref.Method,
						Raw:              ref.Raw,
						NormalizedPath:   ref.NormalizedPath,
						MatchedOpenAPI:   matchedEntry.originalPattern,
						AvailableMethods: availableMethods,
						Message:          fmt.Sprintf("OpenAPI 路径 %s（匹配 %s）缺失方法 %s，现有方法：%s", ref.NormalizedPath, matchedEntry.originalPattern, ref.Method, strings.Join(availableMethods, ",")),
					})
					report.Summary.MissingMethods++
					continue
				}
				ue.Matched = true
				checkQueryParams(&report, ref, matchedEntry.originalPattern, qSet, opts.StrictQuery)
			} else {
				ue.Matched = true
				combinedQ := unionQueryParams(entries)
				checkQueryParams(&report, ref, matchedEntry.originalPattern, combinedQ, opts.StrictQuery)
			}
		}
	}

	uniqueList := make([]UniqueEndpoint, 0, len(uniqueMap))
	for _, ue := range uniqueMap {
		sort.Ints(ue.Lines)
		sort.Strings(ue.QueryParams)
		uniqueList = append(uniqueList, *ue)
	}
	sort.Slice(uniqueList, func(i, j int) bool {
		if uniqueList[i].NormalizedPath != uniqueList[j].NormalizedPath {
			return uniqueList[i].NormalizedPath < uniqueList[j].NormalizedPath
		}
		return uniqueList[i].Method < uniqueList[j].Method
	})

	sortFindings(report.Findings)
	sortFindings(report.QueryAdvisories)

	report.UniqueEndpoints = uniqueList
	report.Summary.UniqueEndpoints = len(uniqueList)
	report.Summary.DuplicateRefs = report.Summary.ActiveEndpoints - report.Summary.UniqueEndpoints
	report.Summary.QueryAdvisories = len(report.QueryAdvisories)
	report.Summary.TotalFindings = len(report.Findings)

	return report
}

func buildOpenAPIIndex(doc openapi.Document) (map[string][]openAPIEntry, int) {
	index := map[string][]openAPIEntry{}
	opCount := 0

	patterns := make([]string, 0, len(doc.Paths))
	for p := range doc.Paths {
		patterns = append(patterns, p)
	}
	sort.Strings(patterns)

	for _, rawPattern := range patterns {
		pathItem := doc.Paths[rawPattern]
		_, norm := NormalizePathTemplate(rawPattern)
		pathLevelQuery := extractOpenAPIQueryParams(pathItem["parameters"])

		methods := map[string]map[string]bool{}
		for k, rawOp := range pathItem {
			upper := strings.ToUpper(strings.TrimSpace(k))
			if !httpMethods[upper] {
				continue
			}
			opCount++
			qSet := map[string]bool{}
			for name := range pathLevelQuery {
				qSet[name] = true
			}
			if opMap, ok := rawOp.(map[string]any); ok {
				for name := range extractOpenAPIQueryParams(opMap["parameters"]) {
					qSet[name] = true
				}
			}
			methods[upper] = qSet
		}
		if len(methods) == 0 {
			continue
		}
		index[norm] = append(index[norm], openAPIEntry{
			originalPattern: rawPattern,
			normalizedPath:  norm,
			methods:         methods,
		})
	}

	return index, opCount
}

func extractOpenAPIQueryParams(raw any) map[string]bool {
	out := map[string]bool{}
	switch list := raw.(type) {
	case []map[string]any:
		for _, item := range list {
			if in, _ := item["in"].(string); strings.EqualFold(strings.TrimSpace(in), "query") {
				if name, _ := item["name"].(string); strings.TrimSpace(name) != "" {
					out[strings.TrimSpace(name)] = true
				}
			}
		}
	case []any:
		for _, elem := range list {
			if item, ok := elem.(map[string]any); ok {
				if in, _ := item["in"].(string); strings.EqualFold(strings.TrimSpace(in), "query") {
					if name, _ := item["name"].(string); strings.TrimSpace(name) != "" {
						out[strings.TrimSpace(name)] = true
					}
				}
			}
		}
	}
	return out
}

func matchesAnyPrefix(normalizedTemplate string, index map[string][]openAPIEntry) bool {
	base := strings.TrimSuffix(normalizedTemplate, "…")
	baseNoSlash := strings.TrimSuffix(base, "/")
	for normPath := range index {
		if strings.HasPrefix(normPath, base) || normPath == baseNoSlash {
			return true
		}
	}
	return false
}

func findBestEntry(entries []openAPIEntry, wantMethod string) (openAPIEntry, []string) {
	methodSet := map[string]bool{}
	chosen := entries[0]
	for _, e := range entries {
		for m := range e.methods {
			methodSet[m] = true
		}
		if wantMethod != "" {
			if _, ok := e.methods[wantMethod]; ok {
				chosen = e
			}
		}
	}
	avail := make([]string, 0, len(methodSet))
	for m := range methodSet {
		avail = append(avail, m)
	}
	sort.Strings(avail)
	return chosen, avail
}

func unionQueryParams(entries []openAPIEntry) map[string]bool {
	out := map[string]bool{}
	for _, e := range entries {
		for _, qSet := range e.methods {
			for k := range qSet {
				out[k] = true
			}
		}
	}
	return out
}

func checkQueryParams(report *Report, ref Reference, matchedPattern string, declared map[string]bool, strict bool) {
	if len(ref.QueryParams) == 0 {
		return
	}
	var missing []string
	for _, qp := range ref.QueryParams {
		if !declared[qp] {
			missing = append(missing, qp)
		}
	}
	if len(missing) == 0 {
		return
	}
	f := Finding{
		Kind:           FindingMissingQuery,
		Line:           ref.Line,
		Method:         ref.Method,
		Raw:            ref.Raw,
		NormalizedPath: ref.NormalizedPath,
		MatchedOpenAPI: matchedPattern,
		MissingParams:  missing,
		Message:        fmt.Sprintf("OpenAPI 路径 %s 未声明查询参数：%s", matchedPattern, strings.Join(missing, ",")),
	}
	if strict {
		report.Findings = append(report.Findings, f)
	} else {
		report.QueryAdvisories = append(report.QueryAdvisories, f)
	}
}

func sortFindings(items []Finding) {
	sort.Slice(items, func(i, j int) bool {
		if items[i].Line != items[j].Line {
			return items[i].Line < items[j].Line
		}
		if items[i].NormalizedPath != items[j].NormalizedPath {
			return items[i].NormalizedPath < items[j].NormalizedPath
		}
		if items[i].Method != items[j].Method {
			return items[i].Method < items[j].Method
		}
		return items[i].Kind < items[j].Kind
	})
}
